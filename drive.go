package main

// 115 web client. Never persist cookies, follow redirects or echo upstream text.
//
// Contracts: ChenyangGao/p115client (user_info3, share_snap, share_receive,
// _clouddownload_web_request).

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const driveOfflineWeb = "https://clouddownload.115.com/web/"

// DriveError 是 115 客户端唯一会返回给调用方的错误类型。
// 它的文案只能是固定的用户可读文案，绝不能混入上游返回的原始文本。
type DriveError struct {
	Message string
}

func (e *DriveError) Error() string { return e.Message }

func driveErr(message string) *DriveError { return &DriveError{Message: message} }

var (
	driveIDPattern       = regexp.MustCompile(`\A[1-9][0-9]{0,19}\z`)
	driveCountPattern    = regexp.MustCompile(`\A[0-9]{1,12}\z`)
	driveCodePattern     = regexp.MustCompile(`\A-?[1-9][0-9]{0,9}\z`)
	driveShareCodePat    = regexp.MustCompile(`\A[a-zA-Z0-9_-]{1,128}\z`)
	drivePasswordPattern = regexp.MustCompile(`\A[a-zA-Z0-9]{0,32}\z`)
	driveHashPattern     = regexp.MustCompile(`\A[a-fA-F0-9]{32}\z`)
	driveOfflineURLPat   = regexp.MustCompile(`(?i)\A(?:magnet:\?[^\s]+|ed2k://\|file\|[^|\r\n]+\|[0-9]+\|[0-9a-f]{32}\|(?:[^|\r\n]+\|)*/)\z`)

	driveRejectionReasons = map[string]string{
		"99":    "登录已失效，请重新连接 115",
		"911":   "请在 115 官方客户端完成账号验证",
		"1001":  "请求参数有误",
		"10004": "链接无效或不受支持，请检查完整链接",
		"10014": "目标目录不存在，请重新选择目录",
	}
)

// driveHTTPClientFactory makes the HTTP client used for one request. Tests may
// replace it to inject a custom RoundTripper.
var driveHTTPClientFactory = func() *http.Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil // never read HTTP(S)_PROXY / NO_PROXY
	return &http.Client{
		Timeout: 30 * time.Second,
		CheckRedirect: func(next *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse
		},
		Transport: transport,
	}
}

// Drive is a stateless-ish 115 web client bound to one login cookie.
type Drive struct {
	cookie string
}

// NewDrive validates the cookie exactly like Drive.__init__ does.
func NewDrive(cookie string) (*Drive, error) {
	if !driveValidCookie(cookie) || !strings.Contains(cookie, "=") {
		return nil, driveErr("请配置有效的 115 登录信息")
	}
	return &Drive{cookie: strings.TrimSpace(cookie)}, nil
}

func driveValidCookie(cookie string) bool {
	if cookie == "" {
		return false
	}
	for _, r := range cookie {
		if r < 0x20 || r > 0x7e {
			return false
		}
	}
	return true
}

// ---------------------------------------------------------------------------
// small Python-ish value helpers: the upstream JSON is loose about types and
// drive.py relies on Python's str(), truthiness and equality rules.
// ---------------------------------------------------------------------------

func drivePyStr(v any) string {
	switch x := v.(type) {
	case nil:
		return "None"
	case string:
		return x
	case bool:
		if x {
			return "True"
		}
		return "False"
	case json.Number:
		return x.String()
	case float64:
		return strconv.FormatFloat(x, 'g', -1, 64)
	case float32:
		return strconv.FormatFloat(float64(x), 'g', -1, 32)
	case int:
		return strconv.Itoa(x)
	case int64:
		return strconv.FormatInt(x, 10)
	default:
		return fmt.Sprint(x)
	}
}

func driveTruthy(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case bool:
		return x
	case string:
		return x != ""
	case json.Number:
		f, err := x.Float64()
		if err != nil {
			return x.String() != ""
		}
		return f != 0
	case float64:
		return x != 0
	case int:
		return x != 0
	case int64:
		return x != 0
	case []any:
		return len(x) > 0
	case map[string]any:
		return len(x) > 0
	default:
		return true
	}
}

// driveZeroish reports whether v is one of the "no value" idioms found in the
// upstream API (None, "", 0, "0") by Python == comparison.
func driveZeroish(v any) bool {
	switch x := v.(type) {
	case nil:
		return true
	case bool:
		return !x // Python: False == 0
	case string:
		return x == "" || x == "0"
	case json.Number:
		f, err := x.Float64()
		return err == nil && f == 0
	case float64:
		return x == 0
	case int:
		return x == 0
	case int64:
		return x == 0
	default:
		return false
	}
}

func driveMap(v any) (map[string]any, bool) {
	m, ok := v.(map[string]any)
	return m, ok
}

func driveList(v any) ([]any, bool) {
	l, ok := v.([]any)
	return l, ok
}

// driveText is str(m.get(key, "")) with the Python default semantics.
func driveText(m map[string]any, key string) string {
	if v, ok := m[key]; ok {
		return drivePyStr(v)
	}
	return ""
}

func driveGetOr(m map[string]any, key string, fallback any) any {
	if v, ok := m[key]; ok {
		return v
	}
	return fallback
}

func driveStateOK(v any) bool {
	m, ok := v.(map[string]any)
	if !ok {
		return false
	}
	switch s := m["state"].(type) {
	case bool:
		return s
	case string:
		return s == "1" || s == "true"
	case json.Number:
		f, err := s.Float64()
		return err == nil && f == 1
	case float64:
		return s == 1
	case int:
		return s == 1
	}
	return false
}

func driveStateIsTrue(v any) bool {
	b, ok := v.(bool)
	return ok && b
}

func driveJSONInt(v any) (int, bool) {
	switch x := v.(type) {
	case json.Number:
		// Python isinstance(x, int) is false for floats such as 1.0 or 1e2.
		s := x.String()
		if strings.ContainsAny(s, ".eE") {
			return 0, false
		}
		n, err := strconv.Atoi(s)
		if err != nil {
			return 0, false
		}
		return n, true
	case int:
		return x, true
	case int64:
		return int(x), true
	case bool:
		// Python bool is an int subclass: True is 1.
		if x {
			return 1, true
		}
		return 0, true
	}
	return 0, false
}

// ---------------------------------------------------------------------------
// HTTP transport
// ---------------------------------------------------------------------------

func driveTransportFailure(err error) error {
	var netErr net.Error
	if (errors.As(err, &netErr) && netErr.Timeout()) || errors.Is(err, context.DeadlineExceeded) {
		return driveErr("115 请求超时，请先确认网盘状态再重试")
	}
	return driveErr("115 网络连接失败，请先检查网络和网盘记录")
}

func driveDecodeJSON(body []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	var value any
	if err := dec.Decode(&value); err != nil {
		return nil, err
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		if err == nil {
			return nil, errors.New("multiple JSON values")
		}
		return nil, err
	}
	return value, nil
}

// driveRequest mirrors Drive._request. params are query string parameters for
// GET; a non-nil data means POST with an application/x-www-form-urlencoded body.
func (d *Drive) driveRequest(ctx context.Context, target, message string, params, data url.Values) (map[string]any, error) {
	method := http.MethodGet
	var body io.Reader
	if data != nil {
		method = http.MethodPost
		body = strings.NewReader(data.Encode())
	}

	u, err := url.Parse(target)
	if err != nil {
		return nil, driveErr("115 网络连接失败，请先检查网络和网盘记录")
	}
	if params != nil {
		q := u.Query()
		for key, values := range params {
			for _, value := range values {
				q.Add(key, value)
			}
		}
		u.RawQuery = q.Encode()
	}

	req, err := http.NewRequestWithContext(ctx, method, u.String(), body)
	if err != nil {
		return nil, driveErr("115 网络连接失败，请先检查网络和网盘记录")
	}
	req.Header.Set("Cookie", d.cookie)
	req.Header.Set("Referer", "https://115.com/")
	req.Header.Set("Accept", "application/json")
	if data != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}

	baseClient := driveHTTPClientFactory()
	if baseClient == nil {
		baseClient = &http.Client{Timeout: 30 * time.Second}
	}
	client := *baseClient
	client.CheckRedirect = func(next *http.Request, via []*http.Request) error {
		return http.ErrUseLastResponse
	}
	if client.Timeout == 0 {
		client.Timeout = 30 * time.Second
	}

	resp, err := client.Do(req)
	if err != nil {
		return nil, driveTransportFailure(err)
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, driveErr(fmt.Sprintf("115 请求返回 HTTP %d，请先核对网盘状态", resp.StatusCode))
	}
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, driveTransportFailure(err)
	}
	value, err := driveDecodeJSON(raw)
	if err != nil {
		return nil, driveErr("115 返回非预期格式，无法确认结果，请先查看网盘记录")
	}

	if target == driveOfflineWeb {
		if obj, ok := driveMap(value); ok && !driveStateOK(value) {
			return nil, driveErr(driveRejection(obj))
		}
	}
	if !driveStateOK(value) {
		return nil, driveErr(message)
	}
	obj, ok := driveMap(value)
	if !ok {
		return nil, driveErr(message)
	}
	return obj, nil
}

// ---------------------------------------------------------------------------
// 115 error rejection mapping
// ---------------------------------------------------------------------------

func driveRejection(obj map[string]any) string {
	records := []map[string]any{obj}
	if rows, ok := driveList(obj["result"]); ok && len(rows) > 0 {
		if first, ok := driveMap(rows[0]); ok {
			records = append([]map[string]any{first}, records...)
		}
	}

	code := ""
	for _, record := range records {
		for _, key := range []string{"errcode", "errno", "code"} {
			if value, ok := record[key]; ok {
				text := drivePyStr(value)
				if driveCodePattern.MatchString(text) {
					code = text
					break
				}
			}
		}
		if code != "" {
			break
		}
	}

	reason := driveRejectionReasons[code]
	if reason == "" {
		parts := make([]string, 0, len(records)*4)
		for _, record := range records {
			for _, key := range []string{"error_msg", "error", "msg", "message"} {
				if value, ok := record[key]; ok {
					parts = append(parts, drivePyStr(value))
				} else {
					parts = append(parts, "")
				}
			}
		}
		text := strings.Join(parts, " ")
		for _, rule := range []struct {
			pattern string
			label   string
		}{
			{"重复|已存在|已经添加", "任务已存在，请查看离线列表"},
			{"配额|次数|额度|上限", "离线配额不足或已达上限"},
			{"空间不足", "网盘空间不足"},
			{"验证|风控", "请在 115 官方客户端完成账号验证"},
			{"登录", "请重新连接 115"},
			{"会员|权限", "请检查账号离线权限"},
		} {
			if regexp.MustCompile(rule.pattern).MatchString(text) {
				reason = rule.label
				break
			}
		}
	}
	if reason == "" {
		reason = "未受理，请检查离线列表"
	}
	result := "115 离线：" + reason
	if code != "" {
		result += fmt.Sprintf("（错误码 %s）", code)
	}
	return result
}

// ---------------------------------------------------------------------------
// resource recognition (for offline duplicate detection)
// ---------------------------------------------------------------------------

func driveQueryUnescape(s string) string {
	if v, err := url.QueryUnescape(s); err == nil {
		return v
	}
	return s
}

func driveParseQSL(qs string) [][2]string {
	var out [][2]string
	for _, field := range strings.Split(qs, "&") {
		if field == "" {
			continue
		}
		name, value, _ := strings.Cut(field, "=")
		name = driveQueryUnescape(name)
		value = driveQueryUnescape(value)
		if name == "" || value == "" {
			continue
		}
		out = append(out, [2]string{name, value})
	}
	return out
}

// driveResource returns a comparable canonical tuple string, mirroring _resource.
func driveResource(v any) (string, bool) {
	s, ok := v.(string)
	if !ok {
		return "", false
	}
	lower := strings.ToLower(s)
	if strings.HasPrefix(lower, "ed2k://|file|") {
		fields := strings.Split(s, "|")
		if len(fields) >= 6 && driveHashPattern.MatchString(fields[4]) {
			return "ed2k\x00" + fields[3] + "\x00" + strings.ToLower(fields[4]), true
		}
	}
	if strings.HasPrefix(lower, "magnet:?") {
		for _, pair := range driveParseQSL(s[8:]) {
			key := strings.ToLower(pair[0])
			value := strings.ToLower(pair[1])
			if key == "xt" && (strings.HasPrefix(value, "urn:btih:") || strings.HasPrefix(value, "urn:btmh:")) {
				return "magnet\x00" + value, true
			}
		}
	}
	return "", false
}

// ---------------------------------------------------------------------------
// IDs
// ---------------------------------------------------------------------------

func driveID(value any, root bool) (string, error) {
	text := drivePyStr(value)
	if (root && text == "0") || driveIDPattern.MatchString(text) {
		return text, nil
	}
	return "", driveErr("115 目录或文件 ID 无效")
}

// ---------------------------------------------------------------------------
// Public API
// ---------------------------------------------------------------------------

func (d *Drive) Account(ctx context.Context) (string, error) {
	result, err := d.driveRequest(ctx, "https://my.115.com/", "115 登录已失效，请重新登录",
		url.Values{"ct": {"ajax"}, "ac": {"nav"}}, nil)
	if err != nil {
		return "", err
	}
	data, ok := driveMap(result["data"])
	if ok {
		var uidValue any = ""
		if v := data["user_id"]; driveTruthy(v) {
			uidValue = v
		} else if v := data["uid"]; driveTruthy(v) {
			uidValue = v
		}
		uid := drivePyStr(uidValue)
		if driveIDPattern.MatchString(uid) {
			return uid, nil
		}
	}
	return "", driveErr("未能确认 115 账号 ID，请检查登录状态")
}

// FolderItem is one directory entry in a FolderPage.
type FolderItem struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// FolderPage is one page of a 115 Web directory listing.
type FolderPage struct {
	CID   string       `json:"cid"`
	Path  []FolderItem `json:"path"`
	Items []FolderItem `json:"items"`
	Next  *int         `json:"next"`
}

func (d *Drive) Folders(ctx context.Context, cid string, offset int) (*FolderPage, error) {
	cid, err := driveID(cid, true)
	if err != nil {
		return nil, err
	}
	if offset < 0 || offset > 2147483647 {
		return nil, driveErr("115 目录分页位置无效")
	}
	result, err := d.driveRequest(ctx, "https://webapi.115.com/files", "115 无法读取目录，请检查登录状态和目录权限",
		url.Values{
			"aid":           {"1"},
			"cid":           {cid},
			"cur":           {"1"},
			"strict_cid":    {"1"},
			"nf":            {"1"},
			"show_dir":      {"1"},
			"count_folders": {"1"},
			"fc_mix":        {"0"},
			"o":             {"file_name"},
			"asc":           {"1"},
			"offset":        {strconv.Itoa(offset)},
			"limit":         {"100"},
			"format":        {"json"},
		}, nil)
	if err != nil {
		return nil, err
	}

	entries, entriesOK := driveList(result["data"])
	ancestorsAny, hasPath := result["path"]
	if !hasPath {
		ancestorsAny = []any{}
	}
	ancestors, ancestorsOK := driveList(ancestorsAny)
	countText := driveText(result, "count")
	offsetValue := driveGetOr(result, "offset", offset)
	if !entriesOK || !ancestorsOK || !driveCountPattern.MatchString(countText) ||
		drivePyStr(offsetValue) != strconv.Itoa(offset) {
		return nil, driveErr("115 目录列表或分页信息异常，请刷新重试")
	}
	if drivePyStr(driveGetOr(result, "cid", cid)) != cid {
		return nil, driveErr("115 返回了其他目录，请重新选择")
	}

	folder := func(row map[string]any) (FolderItem, error) {
		nameValue := row["n"]
		if !driveTruthy(nameValue) {
			nameValue = row["name"]
		}
		name, ok := nameValue.(string)
		if !ok || name == "" {
			return FolderItem{}, driveErr("115 目录名称异常")
		}
		for _, r := range name {
			if r >= 0xD800 && r <= 0xDFFF {
				return FolderItem{}, driveErr("115 目录名称异常")
			}
		}
		id, err := driveID(row["cid"], false)
		if err != nil {
			return FolderItem{}, err
		}
		return FolderItem{ID: id, Name: name}, nil
	}

	path := make([]FolderItem, 0, len(ancestors)+1)
	path = append(path, FolderItem{ID: "0", Name: "根目录"})
	for _, ancestor := range ancestors {
		row, ok := driveMap(ancestor)
		if !ok {
			return nil, driveErr("115 目录路径异常")
		}
		if drivePyStr(row["cid"]) != "0" {
			item, err := folder(row)
			if err != nil {
				return nil, err
			}
			path = append(path, item)
		}
	}
	if path[len(path)-1].ID != cid {
		return nil, driveErr("115 目录路径不匹配，请重新选择")
	}

	items := make([]FolderItem, 0, len(entries))
	for _, entry := range entries {
		row, ok := driveMap(entry)
		if !ok {
			return nil, driveErr("115 目录条目异常")
		}
		// File rows also have cid, but it identifies their parent, not a directory.
		if fidValue, present := row["fid"]; present && !driveZeroish(fidValue) {
			continue
		}
		item, err := folder(row)
		if err != nil {
			return nil, err
		}
		items = append(items, item)
	}

	page := &FolderPage{CID: cid, Path: path, Items: items}
	count, _ := strconv.Atoi(countText)
	end := offset + len(entries)
	if len(entries) > 0 && end < count {
		next := end
		page.Next = &next
	}
	return page, nil
}

func (d *Drive) Save(ctx context.Context, code, password, folder string) (string, error) {
	folderID, err := driveID(folder, true)
	if err != nil {
		return "", err
	}
	if !driveShareCodePat.MatchString(code) {
		return "", driveErr("115 分享码格式不正确")
	}
	if !drivePasswordPattern.MatchString(password) {
		return "", driveErr("115 提取码格式不正确")
	}

	share := url.Values{"share_code": {code}, "receive_code": {password}}
	ids := make([]string, 0)
	seen := make(map[string]bool)
	for {
		params := url.Values{
			"share_code":   {code},
			"receive_code": {password},
			"cid":          {"0"},
			"offset":       {strconv.Itoa(len(ids))},
			"limit":        {"100"},
		}
		result, err := d.driveRequest(ctx, "https://webapi.115.com/share/snap", "115 无法读取分享，请检查有效期和提取码", params, nil)
		if err != nil {
			return "", err
		}
		data, ok := driveMap(result["data"])
		if !ok {
			return "", driveErr("115 分享列表异常")
		}
		entries, ok := driveList(data["list"])
		if !ok {
			return "", driveErr("115 分享列表异常")
		}
		countText := driveText(data, "count")
		if !driveCountPattern.MatchString(countText) {
			return "", driveErr("115 未返回有效的分享数量")
		}
		count, _ := strconv.Atoi(countText)
		if count > 1000 {
			return "", driveErr("分享顶层超过 1000 项，请拆分后转存")
		}
		for _, entry := range entries {
			item, ok := driveMap(entry)
			if !ok {
				return "", driveErr("115 分享条目格式异常")
			}
			var idValue any
			if v := item["fid"]; driveTruthy(v) {
				idValue = v
			} else {
				idValue = item["cid"]
			}
			ident, err := driveID(idValue, false)
			if err != nil {
				return "", err
			}
			if seen[ident] {
				return "", driveErr("115 分享列表重复，请稍后重试")
			}
			seen[ident] = true
			ids = append(ids, ident)
		}
		if len(ids) == count {
			break
		}
		if len(entries) == 0 || len(ids) > count {
			return "", driveErr("115 分享列表不完整，未转存")
		}
	}
	if len(ids) == 0 {
		return "", driveErr("115 分享为空")
	}

	receiveData := url.Values{
		"share_code":   {share.Get("share_code")},
		"receive_code": {share.Get("receive_code")},
		"file_id":      {strings.Join(ids, ",")},
		"cid":          {folderID},
	}
	if _, err := d.driveRequest(ctx, "https://webapi.115.com/share/receive",
		"115 转存失败，请检查登录状态、目录和剩余空间", nil, receiveData); err != nil {
		return "", err
	}
	return fmt.Sprintf("115 已受理转存，共 %d 项", len(ids)), nil
}

func (d *Drive) Offline(ctx context.Context, link, folder string) (string, error) {
	folderID, err := driveID(folder, true)
	if err != nil {
		return "", err
	}
	if utf8.RuneCountInString(link) > 16384 || !driveOfflineURLPat.MatchString(link) {
		return "", driveErr("请提供有效的磁力或 ed2k 文件链接")
	}
	if strings.HasPrefix(strings.ToLower(link), "ed2k:") {
		link = strings.ReplaceAll(link, " ", "%20")
	}

	lookup := func(infoHash string) (map[string]any, error) {
		resource, hasResource := driveResource(link)
		for page := 1; page <= 10; page++ {
			current, err := d.driveRequest(ctx, driveOfflineWeb, "115 离线列表响应异常", nil, url.Values{
				"ac":        {"task_lists"},
				"page":      {strconv.Itoa(page)},
				"page_size": {"100"},
			})
			if err != nil {
				return nil, err
			}
			tasks, tasksOK := driveList(current["tasks"])
			pages, pagesOK := driveJSONInt(current["page_count"])
			if !tasksOK || !pagesOK || pages < 1 || !driveStateIsTrue(current["state"]) {
				return nil, driveErr("115 离线列表格式异常，请先在网盘核对")
			}
			if page == 1 && pages > 10 {
				return nil, driveErr("115 离线任务较多，无法安全排重；请先检查网盘任务列表")
			}
			for _, taskValue := range tasks {
				task, ok := driveMap(taskValue)
				if !ok {
					continue
				}
				matches := false
				if infoHash != "" && strings.ToLower(driveText(task, "info_hash")) == strings.ToLower(infoHash) {
					matches = true
				}
				if !matches && hasResource {
					if other, ok := driveResource(task["url"]); ok && other == resource {
						matches = true
					}
				}
				if !matches && infoHash == "" {
					if s, ok := task["url"].(string); ok && s == link {
						matches = true
					}
				}
				if matches {
					return task, nil
				}
			}
			if page >= pages {
				return nil, nil
			}
		}
		return nil, nil
	}

	existing, err := lookup("")
	if err != nil {
		return "", err
	}
	if existing != nil {
		return "", driveErr("115 最近任务已有相同资源，未重复提交，请核对原任务目录")
	}

	result, err := d.driveRequest(ctx, driveOfflineWeb, "115 离线提交响应异常", nil, url.Values{
		"ac":         {"add_task_urls"},
		"wp_path_id": {folderID},
		"url[0]":     {link},
	})
	if err != nil {
		return "", err
	}

	item := map[string]any{}
	if rows, ok := driveList(result["result"]); ok && len(rows) == 1 {
		if one, ok := driveMap(rows[0]); ok {
			item = one
		}
	}
	if _, hasState := item["state"]; hasState && !driveStateOK(item) {
		return "", driveErr(driveRejection(result))
	}

	var receiptValue any
	if v := item["info_hash"]; driveTruthy(v) {
		receiptValue = v
	} else if v := result["info_hash"]; driveTruthy(v) {
		receiptValue = v
	}
	receipt, _ := receiptValue.(string)

	var task map[string]any
	found, lookupErr := lookup(receipt)
	if lookupErr == nil {
		task = found
	} else {
		var de *DriveError
		if !errors.As(lookupErr, &de) {
			return "", lookupErr
		}
	}
	if task != nil {
		if folderID != "0" {
			wp := task["wp_path_id"]
			if wp != nil {
				if s, ok := wp.(string); !ok || s != "" {
					if drivePyStr(wp) != folderID {
						return "", driveErr("115 已有任务，但返回目录与指定目录不同，请勿重复提交")
					}
				}
			}
		}
		return "115 已提交离线任务，已在任务列表确认", nil
	}
	if receipt != "" {
		return "115 已受理，暂未在列表确认，请勿重复提交", nil
	}
	return "", driveErr("115 未返回可核实的任务，请先检查离线列表，勿重复提交")
}
