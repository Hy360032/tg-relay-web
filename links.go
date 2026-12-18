package main

// 链接解析与 Telegraph 页面抓取：从 bot.py 的 parse / _pages / _article_text /
// _ArticleHTML / _read / _fetch_page / _identity / resolve_links / _message_text
// 逐条迁移到 Go。

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf16"

	"github.com/dlclark/regexp2"
	"golang.org/x/net/html"
	xnetproxy "golang.org/x/net/proxy"
)

// Link is one recognized download link.
type Link struct {
	Kind     string
	Value    string
	Password string
	Line     string
	Caption  string
}

// String mirrors the Python dataclass repr: sensitive fields are not printed.
func (l Link) String() string {
	return fmt.Sprintf("Link(kind=%q)", l.Kind)
}

var (
	// Python: re.compile(..., re.I | re.ASCII)。regexp2 的 RE2 选项让 \d \s \w
	// 回到 ASCII 语义（与 re.ASCII 一致），同时保留 lookbehind / lookahead。
	linkReLink = regexp2.MustCompile(
		`(?<![a-z0-9.@_/-])(?:(?:https?://)?(?:[a-z0-9-]+\.)*(?:115|115cdn|anxia|115wangpan)\.com/s/(?P<share>[a-z0-9_-]+)(?![a-z0-9_/-])|(?P<magnet>magnet:\?[^\s<>"'，。；！、【】（）《》]+)|(?P<ed2k>ed2k://\|file\|[^|\r\n]+\|\d+\|[a-f0-9]{32}\|(?:[^\r\n|]+\|)*/))`,
		regexp2.IgnoreCase|regexp2.RE2,
	)
	linkRePassword = regexp2.MustCompile(
		`(?:[?&#](?:password|pwd|passcode|receive_code)=|(?:提取码|访问码|接收码|密码|提取碼|密碼|password|pwd)\s*[:：=]?\s*)([a-zA-Z0-9]{4})(?![a-zA-Z0-9])`,
		regexp2.IgnoreCase,
	)
	linkRePage = regexp2.MustCompile(
		`(?<![\w.@/=-])(?:https?://)?(?:telegra\.ph|te\.legra\.ph|graph\.org|t\.me/iv\?)[^\s<>"'，。；！、【】（）《》]*`,
		regexp2.IgnoreCase|regexp2.RE2,
	)
	linkReEncoded = regexp2.MustCompile(
		`\bed2k%3a%2f%2f[^\s<>]+|\bmagnet%3a%3f[^\s<>]+`,
		regexp2.IgnoreCase|regexp2.RE2,
	)
	linkRePercent7C = regexp2.MustCompile(`%7c`, regexp2.IgnoreCase|regexp2.RE2)
	linkRePipeSlash = regexp2.MustCompile(`\|%2f`, regexp2.IgnoreCase|regexp2.RE2)
	linkReEd2kNorm  = regexp2.MustCompile(
		`ed2k://\s*\|\s*file\s*\|\s*([^|\r\n]+?)\s*\|\s*([0-9]+)\s*\|\s*([a-f0-9]{32})\s*\|\s*/`,
		regexp2.IgnoreCase|regexp2.RE2,
	)
	linkReHTTPScheme = regexp2.MustCompile(`https?://`, regexp2.IgnoreCase|regexp2.RE2)
	linkReXT         = regexp2.MustCompile(`^urn:(?:btih|btmh):[a-z0-9]+$`, regexp2.IgnoreCase|regexp2.RE2)
)

// linkReplaceAll 用回调形式做全局替换，工作单位是 rune，和 Python 的字符下标一致。
func linkReplaceAll(re *regexp2.Regexp, s string, repl func(*regexp2.Match) string) string {
	rs := []rune(s)
	var b strings.Builder
	pos := 0
	m, err := re.FindStringMatch(s)
	for err == nil && m != nil {
		b.WriteString(string(rs[pos:m.Index]))
		b.WriteString(repl(m))
		pos = m.Index + m.Length
		m, err = re.FindNextMatch(m)
	}
	b.WriteString(string(rs[pos:]))
	return b.String()
}

func linkFindAll(re *regexp2.Regexp, s string) []*regexp2.Match {
	var out []*regexp2.Match
	m, err := re.FindStringMatch(s)
	for err == nil && m != nil {
		out = append(out, m)
		m, err = re.FindNextMatch(m)
	}
	return out
}

func linkHasMatch(re *regexp2.Regexp, s string) bool {
	ok, err := re.MatchString(s)
	return err == nil && ok
}

func linkPasswordSub(s string) string {
	return linkReplaceAll(linkRePassword, s, func(*regexp2.Match) string { return "" })
}

func linkHexValue(c byte) (byte, bool) {
	switch {
	case c >= '0' && c <= '9':
		return c - '0', true
	case c >= 'a' && c <= 'f':
		return c - 'a' + 10, true
	case c >= 'A' && c <= 'F':
		return c - 'A' + 10, true
	}
	return 0, false
}

// linkUnquote 近似 urllib.parse.unquote：%XX 按 UTF-8 解码，非法序列替换为
// U+FFFD；不会像 unquote_plus 那样把 '+' 变成空格。
func linkUnquote(s string) string {
	if !strings.Contains(s, "%") {
		return s
	}
	b := make([]byte, 0, len(s))
	for i := 0; i < len(s); i++ {
		if s[i] == '%' && i+2 < len(s) {
			hi, ok1 := linkHexValue(s[i+1])
			lo, ok2 := linkHexValue(s[i+2])
			if ok1 && ok2 {
				b = append(b, hi<<4|lo)
				i += 2
				continue
			}
		}
		b = append(b, s[i])
	}
	return strings.ToValidUTF8(string(b), "\uFFFD")
}

// linkParseQSL 是 urllib.parse.parse_qsl 的子集（默认参数）：'&' 分隔，
// keep_blank_values=False，'+' 变空格，百分号解码。
func linkParseQSL(qs string) [][2]string {
	if qs == "" {
		return nil
	}
	var out [][2]string
	for _, part := range strings.Split(qs, "&") {
		if part == "" {
			continue
		}
		name, value := part, ""
		if i := strings.IndexByte(part, '='); i >= 0 {
			name, value = part[:i], part[i+1:]
		}
		if value == "" {
			continue
		}
		name = linkUnquote(strings.ReplaceAll(name, "+", " "))
		value = linkUnquote(strings.ReplaceAll(value, "+", " "))
		out = append(out, [2]string{name, value})
	}
	return out
}

type linkFoundKey struct {
	kind  string
	value string
}

// Parse 按消息中的出现顺序返回去重（kind+value 相同）后的链接。
func Parse(text string) []Link {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	text = strings.ReplaceAll(text, "\r", "\n")
	text = strings.NewReplacer("\u200b", "", "\u2060", "", "\ufeff", "").Replace(text)

	text = linkReplaceAll(linkReEncoded, text, func(m *regexp2.Match) string {
		return linkUnquote(m.String())
	})
	if strings.Contains(strings.ToLower(text), "%7c") {
		lines := strings.Split(text, "\n")
		for i, line := range lines {
			if strings.Contains(strings.ToLower(line), "ed2k://") {
				lines[i] = linkReplaceAll(linkRePercent7C, line, func(*regexp2.Match) string { return "|" })
			}
		}
		text = strings.Join(lines, "\n")
		text = linkReplaceAll(linkRePipeSlash, text, func(*regexp2.Match) string { return "|/" })
	}
	text = linkReplaceAll(linkReEd2kNorm, text, func(m *regexp2.Match) string {
		return "ed2k://|file|" + m.GroupByNumber(1).String() + "|" + m.GroupByNumber(2).String() + "|" + m.GroupByNumber(3).String() + "|/"
	})

	matches := linkFindAll(linkReLink, text)
	if len(matches) == 0 {
		return []Link{}
	}

	runes := []rune(text)
	lines := strings.Split(text, "\n")
	prefix := make([]int, len(runes)+1)
	for i, r := range runes {
		prefix[i+1] = prefix[i]
		if r == '\n' {
			prefix[i+1]++
		}
	}

	type linkMatch struct {
		start, end int
		kind       string
		value      string
	}
	items := make([]linkMatch, 0, len(matches))
	locations := make([]int, 0, len(matches))
	for _, m := range matches {
		kind, value := "", ""
		for _, name := range []string{"share", "magnet", "ed2k"} {
			if g := m.GroupByName(name); g != nil && g.Length > 0 {
				kind, value = name, g.String()
				break
			}
		}
		if kind == "" {
			continue
		}
		items = append(items, linkMatch{m.Index, m.Index + m.Length, kind, value})
		locations = append(locations, prefix[m.Index])
	}
	if len(items) == 0 {
		return []Link{}
	}

	linked := make(map[int]bool, len(locations))
	for _, n := range locations {
		linked[n] = true
	}
	var captionParts []string
	for n, s := range lines {
		if !linked[n] {
			captionParts = append(captionParts, linkPasswordSub(s))
		}
	}
	caption := strings.ToLower(strings.Join(captionParts, "\n"))

	clean := make(map[int]string, len(linked))
	for n := range linked {
		if n >= 0 && n < len(lines) {
			s := linkReplaceAll(linkReLink, lines[n], func(*regexp2.Match) string { return " " })
			s = linkPasswordSub(s)
			clean[n] = strings.ToLower(s)
		}
	}

	var result []Link
	found := make(map[linkFoundKey]int)
	for i, it := range items {
		kind, value := it.kind, it.value
		title, password := "", ""
		switch kind {
		case "share":
			stop := len(runes)
			if i+1 < len(items) {
				stop = items[i+1].start
			}
			end := it.end + 200
			if end > stop {
				end = stop
			}
			tail := string(runes[it.end:end])
			if sm, _ := linkReHTTPScheme.FindStringMatch(tail); sm != nil {
				tail = string([]rune(tail)[:sm.Index])
			}
			if c, _ := linkRePassword.FindStringMatch(tail); c != nil {
				if g := c.GroupByNumber(1); g != nil {
					password = g.String()
				}
			}
		case "magnet":
			value = strings.TrimRight(value, ".,;!)]}")
			params := linkParseQSL(value[8:])
			validXT := false
			for _, kv := range params {
				if strings.ToLower(kv[0]) == "xt" && linkHasMatch(linkReXT, kv[1]) {
					validXT = true
					break
				}
			}
			if !validXT {
				continue
			}
			var titleParts []string
			for _, kv := range params {
				if strings.ToLower(kv[0]) == "dn" {
					titleParts = append(titleParts, kv[1])
				}
			}
			title = strings.Join(titleParts, " ")
		case "ed2k":
			f := strings.SplitN(value, "|", 4)
			if len(f) > 2 {
				title = linkUnquote(f[2])
			}
		}
		key := linkFoundKey{kind, value}
		idx, exists := found[key]
		if !exists || (password != "" && result[idx].Password == "") {
			l := Link{
				Kind:     kind,
				Value:    value,
				Password: password,
				Line:     clean[locations[i]] + "\n" + strings.ToLower(title),
				Caption:  caption,
			}
			if exists {
				result[idx] = l
			} else {
				found[key] = len(result)
				result = append(result, l)
			}
		}
	}
	return result
}

// ---------------------------------------------------------------------------
// Telegraph 页面
// ---------------------------------------------------------------------------

func linkIsScheme(s string) bool {
	if s == "" {
		return false
	}
	for i, r := range s {
		if i == 0 {
			if !((r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z')) {
				return false
			}
		} else if !((r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '+' || r == '-' || r == '.') {
			return false
		}
	}
	return true
}

// linkURLSplit 是 urllib.parse.urlsplit 的简化实现，足够覆盖 _pages 的输入。
func linkURLSplit(raw string) (scheme, netloc, path, query, fragment string) {
	raw = strings.TrimLeftFunc(raw, func(r rune) bool { return r <= 0x20 })
	raw = strings.NewReplacer("\t", "", "\n", "", "\r", "").Replace(raw)
	rest := raw
	for i := 0; i < len(rest); i++ {
		c := rest[i]
		if c == ':' {
			if linkIsScheme(rest[:i]) {
				scheme = strings.ToLower(rest[:i])
				rest = rest[i+1:]
			}
			break
		}
		if c == '/' || c == '?' || c == '#' {
			break
		}
	}
	if strings.HasPrefix(rest, "//") {
		after := rest[2:]
		cut := strings.IndexAny(after, "/?#")
		if cut < 0 {
			netloc, rest = after, ""
		} else {
			netloc, rest = after[:cut], after[cut:]
		}
	}
	if i := strings.IndexByte(rest, '#'); i >= 0 {
		fragment, rest = rest[i+1:], rest[:i]
	}
	if i := strings.IndexByte(rest, '?'); i >= 0 {
		query, rest = rest[i+1:], rest[:i]
	}
	path = rest
	return
}

func linkValidSlug(s string) bool {
	n := 0
	for _, r := range s {
		n++
		if r == '_' || r == '-' || unicode.IsLetter(r) || unicode.IsNumber(r) {
			continue
		}
		return false
	}
	return n >= 1 && n <= 256
}

// linkPages 对应 _pages：按出现顺序产出可用的 Telegraph slug（可重复）。
func linkPages(text string) []string {
	out := []string{}
	for _, m := range linkFindAll(linkRePage, text) {
		raw := strings.TrimRight(m.String(), ".,;!)]}")
		low := strings.ToLower(raw)
		if !strings.HasPrefix(low, "http://") && !strings.HasPrefix(low, "https://") {
			raw = "https://" + raw
		}
		scheme, netloc, path, query, _ := linkURLSplit(raw)
		if strings.ToLower(netloc) == "t.me" && path == "/iv" {
			target := ""
			for _, kv := range linkParseQSL(query) {
				if kv[0] == "url" {
					target = kv[1]
				}
			}
			scheme, netloc, path, query, _ = linkURLSplit(target)
		}
		if scheme != "http" && scheme != "https" {
			continue
		}
		switch strings.ToLower(netloc) {
		case "telegra.ph", "te.legra.ph", "graph.org":
		default:
			continue
		}
		slug := linkUnquote(strings.Trim(path, "/"))
		if linkValidSlug(slug) {
			out = append(out, slug)
		}
	}
	return out
}

var errLinkArticleDepth = errors.New("telegraph: article nesting too deep")

func linkPyStr(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case bool:
		if x {
			return "True"
		}
		return "False"
	case float64:
		return fmt.Sprintf("%v", x)
	case nil:
		return "None"
	default:
		return fmt.Sprint(x)
	}
}

func linkPyTruthy(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case bool:
		return x
	case string:
		return x != ""
	case float64:
		return x != 0
	case []any:
		return len(x) > 0
	case map[string]any:
		return len(x) > 0
	}
	return true
}

func linkIsBlockTag(tag string) bool {
	switch tag {
	case "p", "br", "li", "pre", "h3", "h4", "blockquote", "figcaption", "div":
		return true
	}
	return false
}

func linkIsSkipTag(tag string) bool {
	switch tag {
	case "script", "style", "iframe", "img", "video":
		return true
	}
	return false
}

func linkArticleWalk(node any, depth int, parts *[]string) error {
	if depth > 48 {
		return errLinkArticleDepth
	}
	switch n := node.(type) {
	case string:
		*parts = append(*parts, n)
	case map[string]any:
		tag, _ := n["tag"].(string)
		if linkIsSkipTag(tag) {
			return nil
		}
		block := linkIsBlockTag(tag)
		if block {
			*parts = append(*parts, "\n")
		}
		if tag == "a" {
			if attrs, ok := n["attrs"].(map[string]any); ok {
				if href, ok := attrs["href"].(string); ok {
					*parts = append(*parts, " ", href, " ")
				}
			}
		}
		children := n["children"]
		if children != nil {
			if list, ok := children.([]any); ok {
				for _, child := range list {
					if err := linkArticleWalk(child, depth+1, parts); err != nil {
						return err
					}
				}
			} else if s, ok := children.(string); ok {
				for _, r := range s {
					*parts = append(*parts, string(r))
				}
			}
		}
		if block {
			*parts = append(*parts, "\n")
		}
	}
	return nil
}

// linkArticleText 对应 _article_text：只读 text 节点和 a[href]。
func linkArticleText(page map[string]any) (string, error) {
	title := ""
	if v, ok := page["title"]; ok && linkPyTruthy(v) {
		title = linkPyStr(v)
	}
	parts := []string{title, "\n"}
	content, ok := page["content"].([]any)
	if !ok {
		return "", errors.New("telegraph: content is not a list")
	}
	for _, node := range content {
		if err := linkArticleWalk(node, 0, &parts); err != nil {
			return "", err
		}
	}
	return strings.Join(parts, ""), nil
}

// linkArticleHTML 对应 _ArticleHTML：只读 <article> 内的文本与 a[href]。
func linkArticleHTML(doc string) string {
	z := html.NewTokenizer(strings.NewReader(doc))
	inside, skip := false, ""
	var parts []string
	for {
		tt := z.Next()
		if tt == html.ErrorToken {
			break
		}
		tok := z.Token()
		tag := strings.ToLower(tok.Data)
		switch tt {
		case html.StartTagToken, html.SelfClosingTagToken:
			if tag == "article" {
				inside = true
			}
			if inside && skip == "" {
				if linkHTMLSkipTag(tag) {
					skip = tag
				} else if linkHTMLBlockTag(tag) {
					parts = append(parts, "\n")
				} else if tag == "a" {
					href := ""
					for _, a := range tok.Attr {
						if strings.ToLower(a.Key) == "href" {
							href = a.Val
						}
					}
					if href != "" {
						parts = append(parts, " ", href, " ")
					}
				}
			}
			if tt == html.SelfClosingTagToken {
				if tag == "article" {
					inside = false
				}
				if tag == skip {
					skip = ""
				}
			}
		case html.EndTagToken:
			if tag == "article" {
				inside = false
			}
			if tag == skip {
				skip = ""
			}
		case html.TextToken:
			if inside && skip == "" {
				parts = append(parts, tok.Data)
			}
		}
	}
	return strings.Join(parts, "")
}

func linkHTMLSkipTag(tag string) bool {
	switch tag {
	case "script", "style", "iframe", "video":
		return true
	}
	return false
}

func linkHTMLBlockTag(tag string) bool {
	switch tag {
	case "br", "p", "li", "h1", "h3", "h4", "pre", "div", "blockquote", "figcaption":
		return true
	}
	return false
}

var errLinkTooLarge = errors.New("telegraph: response exceeds 512KB")

// linkRead 对应 _read：GET、status>=400 视为失败、总量 512KB 上限。
func linkRead(ctx context.Context, client *http.Client, rawurl string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawurl, nil)
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("telegraph: HTTP %d", resp.StatusCode)
	}
	const limit = 512 * 1024
	b, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, err
	}
	if len(b) > limit {
		return nil, errLinkTooLarge
	}
	return b, nil
}

// linkFetchPage 对应 _fetch_page：先 api.telegra.ph JSON，失败退到 telegra.ph
// 的 HTML article；整体 15s 超时。
func linkFetchPage(client *http.Client, slug string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	body, err := linkRead(ctx, client, "https://api.telegra.ph/getPage/"+slug+"?return_content=true")
	if err == nil {
		var data any
		if json.Unmarshal(body, &data) == nil {
			if m, ok := data.(map[string]any); ok {
				if okv, ok := m["ok"].(bool); ok && okv {
					if result, ok := m["result"].(map[string]any); ok {
						if _, ok := result["content"].([]any); ok {
							if text, terr := linkArticleText(result); terr == nil {
								return text, nil
							}
						}
					}
				}
			}
		}
	}

	htmlBody, err2 := linkRead(ctx, client, "https://telegra.ph/"+slug)
	if err2 != nil {
		return "", err2
	}
	out := linkArticleHTML(string(htmlBody))
	if out == "" {
		return "", errors.New("telegraph: empty article")
	}
	return out, nil
}

// 供测试注入（默认就是真实实现）。
var (
	linkFetchPageVar = linkFetchPage
	linkNewClientVar = newProxyHTTPClient
)

// ---------------------------------------------------------------------------
// resolve_links
// ---------------------------------------------------------------------------

type linkIdentityKey struct {
	kind string
	a    string
	b    string
}

func linkIdentity(link Link) linkIdentityKey {
	if link.Kind == "ed2k" {
		fields := strings.Split(link.Value, "|")
		if len(fields) > 4 {
			return linkIdentityKey{"ed2k", fields[3], strings.ToLower(fields[4])}
		}
		return linkIdentityKey{"ed2k", link.Value, ""}
	}
	if link.Kind == "magnet" {
		if len(link.Value) >= 8 {
			for _, kv := range linkParseQSL(link.Value[8:]) {
				lower := strings.ToLower(kv[1])
				if strings.ToLower(kv[0]) == "xt" && (strings.HasPrefix(lower, "urn:btih:") || strings.HasPrefix(lower, "urn:btmh:")) {
					return linkIdentityKey{"magnet", lower, ""}
				}
			}
		}
	}
	return linkIdentityKey{link.Kind, link.Value, ""}
}

func linkSplitLines(s string) []string {
	if s == "" {
		return nil
	}
	rs := []rune(s)
	var out []string
	start := 0
	for i := 0; i < len(rs); i++ {
		r := rs[i]
		isBreak := r == '\n' || r == '\v' || r == '\f' || r == '\x1c' || r == '\x1d' || r == '\x1e' || r == '\x85' || r == '\u2028' || r == '\u2029'
		if r == '\r' {
			out = append(out, string(rs[start:i]))
			if i+1 < len(rs) && rs[i+1] == '\n' {
				i++
			}
			start = i + 1
			continue
		}
		if isBreak {
			out = append(out, string(rs[start:i]))
			start = i + 1
		}
	}
	if start < len(rs) {
		out = append(out, string(rs[start:]))
	}
	return out
}

type linkFetchResult struct {
	text string
	err  error
}

func linkFetchMany(client *http.Client, slugs []string) []linkFetchResult {
	results := make([]linkFetchResult, len(slugs))
	var wg sync.WaitGroup
	for i, slug := range slugs {
		wg.Add(1)
		go func(i int, slug string) {
			defer wg.Done()
			text, err := linkFetchPageVar(client, slug)
			results[i] = linkFetchResult{text: text, err: err}
		}(i, slug)
	}
	wg.Wait()
	return results
}

// ResolveLinks 返回识别到的链接以及一条可选的部分失败提示。
func ResolveLinks(text, proxy string) ([]Link, string) {
	text = strings.NewReplacer("\u200b", "", "\u2060", "", "\ufeff", "").Replace(text)

	var direct []Link
	identityIndex := make(map[linkIdentityKey]int)
	for _, link := range Parse(text) {
		k := linkIdentity(link)
		if _, ok := identityIndex[k]; !ok {
			identityIndex[k] = len(direct)
			direct = append(direct, link)
		}
	}
	if len(direct) > 30 {
		return []Link{}, "识别到超过 30 条链接，未提交，请拆分发送。"
	}
	// Python 的 direct = list(found.values()) 是当时那份 dict 的快照；之后文章
	// 链接写进 found 不会改动它。中途超限时返回的仍是这份快照。
	directSnapshot := append([]Link(nil), direct...)

	var pages []string
	pageSeen := make(map[string]bool)
	for _, p := range linkPages(text) {
		if !pageSeen[p] {
			pageSeen[p] = true
			pages = append(pages, p)
		}
	}
	if len(pages) == 0 {
		return direct, ""
	}
	if len(pages) > 5 {
		return direct, "一次最多解析 5 篇 Telegraph 文章，请分批发送；本次仅处理消息直链。"
	}

	var outerParts []string
	for _, line := range linkSplitLines(text) {
		if !linkHasMatch(linkReLink, line) {
			outerParts = append(outerParts, linkReplaceAll(linkRePage, line, func(*regexp2.Match) string { return "" }))
		}
	}
	outer := strings.ToLower(strings.Join(outerParts, "\n"))

	failed, empty := 0, 0
	results := []linkFetchResult(nil)
	client, clientErr := linkNewClientVar(proxy, 8*time.Second)
	if clientErr != nil {
		return direct, "Telegraph 连接失败，请检查 Telegram 代理。"
	}
	defer client.CloseIdleConnections()

	results = linkFetchMany(client, pages)

	// 只对没有直链的页面，沿唯一一个 Telegraph 目标再跟一层。
	seen := make(map[string]bool, len(pages))
	for _, p := range pages {
		seen[p] = true
	}
	type nestedEntry struct {
		index int
		slug  string
	}
	var nested []nestedEntry
	for i, res := range results {
		if res.err != nil || linkHasMatch(linkReLink, res.text) {
			continue
		}
		pathSet := make(map[string]bool)
		for _, p := range linkPages(res.text) {
			pathSet[p] = true
		}
		if len(pathSet) != 1 || len(seen) >= 5 {
			continue
		}
		var only string
		for p := range pathSet {
			only = p
		}
		if seen[only] {
			continue
		}
		nested = append(nested, nestedEntry{index: i, slug: only})
		seen[only] = true
	}
	if len(nested) > 0 {
		extraSlugs := make([]string, len(nested))
		for i, n := range nested {
			extraSlugs[i] = n.slug
		}
		extra := linkFetchMany(client, extraSlugs)
		for i, child := range extra {
			if child.err != nil {
				results[nested[i].index] = child
			} else {
				results[nested[i].index].text += "\n" + child.text
			}
		}
	}

	for _, res := range results {
		if res.err != nil {
			failed++
			continue
		}
		links := Parse(res.text)
		if len(links) == 0 {
			empty++
		}
		for _, link := range links {
			key := linkIdentity(link)
			idx, exists := identityIndex[key]
			if !exists || (link.Password != "" && direct[idx].Password == "") {
				l := Link{
					Kind:     link.Kind,
					Value:    link.Value,
					Password: link.Password,
					Line:     link.Line,
					Caption:  link.Caption + "\n" + outer,
				}
				if exists {
					direct[idx] = l
				} else {
					identityIndex[key] = len(direct)
					direct = append(direct, l)
				}
			}
			if len(direct) > 30 {
				return directSnapshot, "文章合计超过 30 条链接，本次只处理消息中的直链，请拆分发送。"
			}
		}
	}

	var warnings []string
	if failed > 0 {
		warnings = append(warnings, fmt.Sprintf("%d 篇 Telegraph 文章读取失败，请检查页面或代理。", failed))
	}
	if empty > 0 {
		warnings = append(warnings, fmt.Sprintf("%d 篇 Telegraph 文章未找到 115、磁力或 ED2K 直链。", empty))
	}
	return direct, strings.Join(warnings, " ")
}

// ---------------------------------------------------------------------------
// _message_text
// ---------------------------------------------------------------------------

func linkToUTF16(s string) []uint16 {
	return utf16.Encode([]rune(s))
}

func linkFromUTF16(u []uint16) string {
	return string(utf16.Decode(u))
}

func linkAsInt(v any) (int, bool) {
	switch x := v.(type) {
	case int:
		return x, true
	case int64:
		return int(x), true
	case float64:
		return int(x), true
	case json.Number:
		n, err := x.Int64()
		return int(n), err == nil
	}
	return 0, false
}

// BotMessageText 对应 _message_text：按 UTF-16 code unit 的实体 offset 把
// text_link 的 url 注入到标签旁，再附上 inline_keyboard 里的显式 url。
func BotMessageText(msg map[string]any) string {
	var parts []string
	for _, pair := range [][2]string{{"text", "entities"}, {"caption", "caption_entities"}} {
		name, entitiesName := pair[0], pair[1]
		textVal := ""
		if v, ok := msg[name]; ok && v != nil {
			if s, ok := v.(string); ok {
				textVal = s
			}
		}
		data := linkToUTF16(textVal)

		type insertion struct {
			pos int
			url []uint16
		}
		var inserts []insertion
		if ev, ok := msg[entitiesName].([]any); ok {
			for _, item := range ev {
				entity, ok := item.(map[string]any)
				if !ok {
					continue
				}
				if typ, _ := entity["type"].(string); typ != "text_link" {
					continue
				}
				urlStr, _ := entity["url"].(string)
				if urlStr == "" {
					continue
				}
				offset, ok := linkAsInt(entity["offset"])
				if !ok {
					continue
				}
				// data 是 []uint16（UTF-16 code unit），offset 本身就是 code unit 数；
				// 原 Python 代码里是 UTF-16-LE 的 byte 串，所以写的是 2*offset。
				pos := offset
				if pos < 0 || pos > len(data) {
					continue
				}
				inserts = append(inserts, insertion{pos, linkToUTF16(" " + urlStr + " ")})
			}
		}
		// 与原实现一样，从后往前插；同位置时按内容降序（Python 元组排序的近似）。
		for i := len(inserts); i > 1; i-- {
			for j := 0; j < i-1; j++ {
				a, b := inserts[j], inserts[j+1]
				if a.pos < b.pos || (a.pos == b.pos && linkUTF16Less(a.url, b.url)) {
					inserts[j], inserts[j+1] = b, a
				}
			}
		}
		for _, ins := range inserts {
			newData := make([]uint16, 0, len(data)+len(ins.url))
			newData = append(newData, data[:ins.pos]...)
			newData = append(newData, ins.url...)
			newData = append(newData, data[ins.pos:]...)
			data = newData
		}
		parts = append(parts, linkFromUTF16(data))
	}

	if rm, ok := msg["reply_markup"].(map[string]any); ok && rm != nil {
		if kb, ok := rm["inline_keyboard"].([]any); ok {
			for _, rowAny := range kb {
				row, ok := rowAny.([]any)
				if !ok {
					continue
				}
				for _, buttonAny := range row {
					button, ok := buttonAny.(map[string]any)
					if !ok {
						continue
					}
					if urlStr, ok := button["url"].(string); ok && urlStr != "" {
						parts = append(parts, urlStr)
					}
				}
			}
		}
	}
	return strings.Join(parts, "\n")
}

func linkUTF16Less(a, b []uint16) bool {
	n := len(a)
	if len(b) < n {
		n = len(b)
	}
	for i := 0; i < n; i++ {
		if a[i] != b[i] {
			return a[i] < b[i]
		}
	}
	return len(a) < len(b)
}

// ---------------------------------------------------------------------------
// newProxyHTTPClient
// ---------------------------------------------------------------------------

// newProxyHTTPClient 构造与 httpx.AsyncClient(proxy=..., follow_redirects=False,
// trust_env=False, timeout=...) 语义一致的 *http.Client：
//   - proxy 为空：直连，不读 HTTP_PROXY 等环境变量；
//   - http:// / https://：走 HTTP 代理（可带 user:pass）；
//   - socks5:// / socks5h://：走 SOCKS5 代理（可带 user:pass）；
//   - 不自动跟随重定向（CheckRedirect 返回 http.ErrUseLastResponse）。
func newProxyHTTPClient(proxy string, timeout time.Duration) (*http.Client, error) {
	dialer := &net.Dialer{Timeout: timeout, KeepAlive: 30 * time.Second}
	tr := &http.Transport{
		Proxy:                 nil, // 显式 nil：绝不读环境变量
		DialContext:           dialer.DialContext,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          100,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   timeout,
		ExpectContinueTimeout: time.Second,
		ResponseHeaderTimeout: timeout,
	}

	proxy = strings.TrimSpace(proxy)
	if proxy != "" {
		u, err := url.Parse(proxy)
		if err != nil {
			return nil, err
		}
		switch strings.ToLower(u.Scheme) {
		case "http", "https":
			tr.Proxy = http.ProxyURL(u)
		case "socks5", "socks5h":
			var auth *xnetproxy.Auth
			if u.User != nil {
				pw, _ := u.User.Password()
				auth = &xnetproxy.Auth{User: u.User.Username(), Password: pw}
			}
			sd, err := xnetproxy.SOCKS5("tcp", u.Host, auth, dialer)
			if err != nil {
				return nil, err
			}
			if cd, ok := sd.(xnetproxy.ContextDialer); ok {
				tr.DialContext = cd.DialContext
			} else {
				tr.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
					return sd.Dial(network, addr)
				}
			}
		default:
			return nil, fmt.Errorf("unsupported proxy scheme %q", u.Scheme)
		}
	}

	return &http.Client{
		Transport: tr,
		Timeout:   timeout,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}, nil
}
