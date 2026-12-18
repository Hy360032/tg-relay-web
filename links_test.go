package main

// test_bot.py 的 Parse 测试、test_telegraph.py 的 Telegraph 用例和
// _message_text 的 UTF-16 实体偏移用例的 Go 版本。

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

func linkTestAssertCore(t *testing.T, got []Link, want []Link) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("got %d links, want %d: %#v", len(got), len(want), got)
	}
	for i := range want {
		if got[i].Kind != want[i].Kind || got[i].Value != want[i].Value || got[i].Password != want[i].Password {
			t.Fatalf("link %d = (kind=%q value=%q password=%q), want (kind=%q value=%q password=%q)",
				i, got[i].Kind, got[i].Value, got[i].Password,
				want[i].Kind, want[i].Value, want[i].Password)
		}
	}
}

func TestParseMulti(t *testing.T) {
	text := "链接：https://115.com/s/Sabc?password=A123#\n" +
		"https://115cdn.com/s/b\n提取码：abcd\n" +
		"anxia.com/s/c#\nhttps://www.115.com/s/d 访问码:4321\n" +
		"115.com/s/Sabc"
	want := []Link{
		{Kind: "share", Value: "Sabc", Password: "A123"},
		{Kind: "share", Value: "b", Password: "abcd"},
		{Kind: "share", Value: "c"},
		{Kind: "share", Value: "d", Password: "4321"},
	}
	got := Parse(text)
	linkTestAssertCore(t, got, want)
	if got[0].Line == "" {
		t.Fatalf("line should be populated: %#v", got[0])
	}
	if !strings.Contains(got[0].Line, "链接") {
		t.Fatalf("unexpected line/caption: line=%q caption=%q", got[0].Line, got[0].Caption)
	}
}

func TestParseOffline(t *testing.T) {
	magnet := "magnet:?xt=urn:btih:" + strings.Repeat("a", 40) + "&dn=hello%20world"
	ed2k := "ed2k://|file|测试 1.mkv|123|" + strings.Repeat("0", 32) + "|/"
	got := Parse(magnet + "，" + ed2k + "\n" + magnet)
	want := []Link{{Kind: "magnet", Value: magnet}, {Kind: "ed2k", Value: ed2k}}
	linkTestAssertCore(t, got, want)
}

func TestParseInvalid(t *testing.T) {
	got := Parse("https://not115.com/s/abc https://bad.test/115.com/s/hi " +
		"magnet:?dn=nothing ed2k://|file|bad|/")
	if len(got) != 0 {
		t.Fatalf("expected no links, got %#v", got)
	}
}

func TestParseRepr(t *testing.T) {
	l := Link{Kind: "share", Value: "unsafe", Password: "unsafe"}
	if strings.Contains(fmt.Sprint(l), "unsafe") {
		t.Fatalf("Link String() leaks sensitive fields: %q", fmt.Sprint(l))
	}
}

func TestParseEncodedAndInvisible(t *testing.T) {
	ed := "ed2k://|file|Example-C.mkv|5649544814|" + strings.Repeat("A1", 16) + "|/"
	values := []string{
		strings.ReplaceAll(ed, "|", "%7C"),
		url.QueryEscape(ed),
		strings.ReplaceAll(ed, "|", " | "),
		strings.Replace(ed, "file", "fi\u200ble", 1),
	}
	for _, value := range values {
		got := Parse(value)
		if len(got) == 0 || got[0].Value != ed {
			t.Fatalf("Parse(%q) did not recover ED2K: %#v", value, got)
		}
	}
}

func TestMessageTextUTF16Offsets(t *testing.T) {
	msg := map[string]any{
		"caption": "😀甲 提取码:1234 乙 密码:5678",
		"caption_entities": []any{
			map[string]any{"type": "text_link", "offset": float64(2), "length": float64(1), "url": "https://115.com/s/a"},
			map[string]any{"type": "text_link", "offset": float64(13), "length": float64(1), "url": "https://115.com/s/b"},
		},
	}
	text := BotMessageText(msg)
	if !strings.Contains(text, "😀 https://115.com/s/a 甲") {
		t.Fatalf("first UTF-16 offset was not applied after the surrogate pair: %q", text)
	}
	if !strings.Contains(text, "1234  https://115.com/s/b 乙") {
		t.Fatalf("second UTF-16 offset was not applied: %q", text)
	}
	linkTestAssertCore(t, Parse(text), []Link{
		{Kind: "share", Value: "a", Password: "1234"},
		{Kind: "share", Value: "b", Password: "5678"},
	})
}

func TestMessageTextTextFieldEntity(t *testing.T) {
	msg := map[string]any{
		"text": "😀点击 提取码:Ab12",
		"entities": []any{
			map[string]any{"type": "text_link", "offset": float64(2), "length": float64(2), "url": "https://115.com/s/t"},
		},
	}
	text := BotMessageText(msg)
	if !strings.HasPrefix(text, "😀 https://115.com/s/t 点击") {
		t.Fatalf("text_link offset should count UTF-16 code units: %q", text)
	}
	if got := Parse(text); len(got) != 1 || got[0].Value != "t" || got[0].Password != "Ab12" {
		t.Fatalf("unexpected links: %#v", got)
	}
}

func TestMessageTextKeyboardURLs(t *testing.T) {
	u := "https://115.com/s/demo?password=A123"
	msg := map[string]any{
		"caption": "电影 1080P",
		"reply_markup": map[string]any{
			"inline_keyboard": []any{
				[]any{map[string]any{"text": "🔎 链接地址", "url": u}},
				[]any{map[string]any{"url": u}, map[string]any{"callback_data": "only_a_callback"}},
			},
		},
	}
	text := BotMessageText(msg)
	want := "\n电影 1080P\n" + u + "\n" + u
	if text != want {
		t.Fatalf("BotMessageText = %q, want %q", text, want)
	}
	got := Parse(text)
	if len(got) != 1 || got[0].Value != "demo" || got[0].Password != "A123" {
		t.Fatalf("unexpected links: %#v", got)
	}
	if !strings.Contains(got[0].Caption, "电影") {
		t.Fatalf("caption should carry caption text: %q", got[0].Caption)
	}
}

func TestMessageTextEntityBoundaries(t *testing.T) {
	// 越界/负 offset 被忽略；offset 恰好等于 UTF-16 长度时允许插在末尾。
	msg := map[string]any{
		"text": "abc",
		"entities": []any{
			map[string]any{"type": "text_link", "offset": float64(-1), "url": "https://115.com/s/neg"},
			map[string]any{"type": "text_link", "offset": float64(99), "url": "https://115.com/s/over"},
			map[string]any{"type": "text_link", "offset": float64(1), "url": "https://115.com/s/in"},
			map[string]any{"type": "bold", "offset": float64(0), "url": "https://115.com/s/bold"},
			map[string]any{"type": "text_link", "offset": float64(0)},
		},
	}
	text := BotMessageText(msg)
	if strings.Contains(text, "neg") || strings.Contains(text, "over") || strings.Contains(text, "bold") {
		t.Fatalf("invalid entities should be ignored: %q", text)
	}
	if !strings.Contains(text, "a https://115.com/s/in bc") {
		t.Fatalf("offset 1 insertion wrong: %q", text)
	}
}

// ---------------------------------------------------------------------------
// Telegraph
// ---------------------------------------------------------------------------

const (
	linkTestPage = "https://telegra.ph/Example-12-16"
	linkTestED   = "ed2k://|file|Example-C.mkv|5649544814|A1A1A1A1A1A1A1A1A1A1A1A1A1A1A1A1|/"
	linkTestMAG  = "magnet:?xt=urn:btih:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
)

type linkTestRoundTripFunc func(*http.Request) (*http.Response, error)

func (f linkTestRoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func linkTestHTTPResponse(status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Status:     fmt.Sprintf("%d %s", status, http.StatusText(status)),
		Header:     make(http.Header),
		Body:       io.NopCloser(strings.NewReader(body)),
		Request:    nil,
	}
}

// linkTelegraphStub 模拟 test_telegraph.py 的 setUp：api.telegra.ph 返回 JSON
// nodes，telegra.ph 返回 html。
type linkTelegraphStub struct {
	calls []string
	nodes any
	html  string
}

func (s *linkTelegraphStub) handle(req *http.Request) (*http.Response, error) {
	s.calls = append(s.calls, req.URL.Hostname())
	if req.URL.Hostname() == "telegra.ph" {
		return linkTestHTTPResponse(200, s.html), nil
	}
	payload := map[string]any{
		"ok": true,
		"result": map[string]any{
			"title":   "测试标题",
			"content": s.nodes,
		},
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	return linkTestHTTPResponse(200, string(body)), nil
}

func linkTestUseTelegraphStub(t *testing.T, s *linkTelegraphStub) {
	t.Helper()
	old := linkNewClientVar
	linkNewClientVar = func(proxy string, timeout time.Duration) (*http.Client, error) {
		return &http.Client{Transport: linkTestRoundTripFunc(s.handle)}, nil
	}
	t.Cleanup(func() { linkNewClientVar = old })
}

func linkTestInitialNodes(ed string) []any {
	return []any{
		map[string]any{"tag": "p", "children": []any{
			ed[:17],
			map[string]any{"tag": "b", "children": []any{ed[17:]}},
		}},
	}
}

func TestTelegraphButtonToED2K(t *testing.T) {
	stub := &linkTelegraphStub{nodes: linkTestInitialNodes(linkTestED)}
	linkTestUseTelegraphStub(t, stub)

	msg := map[string]any{
		"chat":    map[string]any{"id": 7, "type": "private"},
		"from":    map[string]any{"id": 7},
		"caption": "测试标题\n分辨率：1080P",
		"reply_markup": map[string]any{"inline_keyboard": []any{
			[]any{map[string]any{"text": "🔎 链接地址", "url": linkTestPage}},
		}},
	}
	links, notice := ResolveLinks(BotMessageText(msg), "")
	if notice != "" {
		t.Fatalf("unexpected notice %q", notice)
	}
	if len(links) != 1 || links[0].Value != linkTestED || links[0].Kind != "ed2k" {
		t.Fatalf("unexpected links: %#v", links)
	}
	if !strings.Contains(links[0].Caption, "1080p") {
		t.Fatalf("caption missing lowercased outer text: %q", links[0].Caption)
	}
	if len(stub.calls) != 1 || stub.calls[0] != "api.telegra.ph" {
		t.Fatalf("calls = %v", stub.calls)
	}
}

func TestTelegraphArticleMixedAndDuplicate(t *testing.T) {
	nodes := linkTestInitialNodes(linkTestED)
	nodes = append(nodes,
		map[string]any{"tag": "p", "children": []any{
			map[string]any{"tag": "a", "attrs": map[string]any{"href": "https://115.com/s/demo"}, "children": []any{"分享"}},
			" 提取码: Ab12",
		}},
		map[string]any{"tag": "p", "children": []any{linkTestMAG + "&dn=title"}},
		map[string]any{"tag": "p", "children": []any{linkTestPage}},
	)
	stub := &linkTelegraphStub{nodes: nodes}
	linkTestUseTelegraphStub(t, stub)

	links, notice := ResolveLinks(linkTestMAG+"\n"+linkTestPage+"\n"+linkTestPage+"?via=test\n"+strings.ToLower(linkTestED), "")
	if notice != "" {
		t.Fatalf("unexpected notice %q", notice)
	}
	if len(links) != 3 || links[0].Kind != "magnet" || links[1].Kind != "ed2k" || links[2].Kind != "share" {
		t.Fatalf("unexpected kinds: %#v", links)
	}
	if links[2].Password != "Ab12" {
		t.Fatalf("share password = %q", links[2].Password)
	}
	if len(stub.calls) != 1 {
		t.Fatalf("calls = %v", stub.calls)
	}
}

func TestTelegraphInstantViewAndAliases(t *testing.T) {
	stub := &linkTelegraphStub{nodes: linkTestInitialNodes(linkTestED)}
	linkTestUseTelegraphStub(t, stub)

	urls := []string{
		strings.Replace(linkTestPage, "telegra.ph", "graph.org", 1),
		strings.Replace(linkTestPage, "telegra.ph", "te.legra.ph", 1),
		"https://t.me/iv?url=" + url.QueryEscape(linkTestPage) + "&rhash=xyz",
	}
	for _, u := range urls {
		links, notice := ResolveLinks(u, "")
		if notice != "" || len(links) == 0 || links[0].Value != linkTestED {
			t.Fatalf("ResolveLinks(%q) = %#v, %q", u, links, notice)
		}
	}
}

func TestTelegraphHTMLFallback(t *testing.T) {
	stub := &linkTelegraphStub{
		nodes: nil,
		html:  "<p>" + linkTestMAG + "</p><article><script>" + linkTestMAG + "</script><p>" + strings.ReplaceAll(linkTestED, "|", "&#124;") + "</p></article>",
	}
	linkTestUseTelegraphStub(t, stub)

	links, notice := ResolveLinks(linkTestPage, "")
	if notice != "" {
		t.Fatalf("unexpected notice %q", notice)
	}
	if len(links) != 1 || links[0].Value != linkTestED {
		t.Fatalf("unexpected links: %#v", links)
	}
	if len(stub.calls) != 2 || stub.calls[0] != "api.telegra.ph" || stub.calls[1] != "telegra.ph" {
		t.Fatalf("calls = %v", stub.calls)
	}
}

func TestTelegraphOneNestedHopAndLoop(t *testing.T) {
	old := linkFetchPageVar
	defer func() { linkFetchPageVar = old }()

	calls := 0
	linkFetchPageVar = func(client *http.Client, slug string) (string, error) {
		calls++
		if calls == 1 {
			return "https://telegra.ph/next", nil
		}
		if calls == 2 {
			return linkTestED, nil
		}
		return "", fmt.Errorf("unexpected call %d for %s", calls, slug)
	}
	links, notice := ResolveLinks(linkTestPage, "")
	if notice != "" || len(links) == 0 || links[0].Value != linkTestED {
		t.Fatalf("nested hop failed: %#v, %q", links, notice)
	}
	if calls != 2 {
		t.Fatalf("fetch called %d times, want 2", calls)
	}

	loopCalls := 0
	linkFetchPageVar = func(client *http.Client, slug string) (string, error) {
		loopCalls++
		return linkTestPage, nil
	}
	links, notice = ResolveLinks(linkTestPage, "")
	if len(links) != 0 || !strings.Contains(notice, "未找到") {
		t.Fatalf("loop should end empty: %#v, %q", links, notice)
	}
	if loopCalls != 1 {
		t.Fatalf("loop fetch called %d times, want 1", loopCalls)
	}
}

func TestTelegraphFailedPageKeepsDirect(t *testing.T) {
	stub := &linkTelegraphStub{nodes: nil, html: "unavailable"}
	linkTestUseTelegraphStub(t, stub)

	links, notice := ResolveLinks(linkTestMAG+"\n"+linkTestPage, "")
	if len(links) == 0 || links[0].Value != linkTestMAG {
		t.Fatalf("direct link lost: %#v", links)
	}
	if !strings.Contains(notice, "读取失败") {
		t.Fatalf("notice = %q", notice)
	}
	if strings.Contains(notice, "Example") {
		t.Fatalf("notice leaked page name: %q", notice)
	}
}

func TestTelegraphUntrustedAndLimits(t *testing.T) {
	for _, u := range []string{
		"https://telegra.ph.evil.test/post",
		"https://telegra.ph@localhost/path",
		"https://telegra.ph/../post",
		"https://t.me/iv?url=http://localhost/abc",
	} {
		if got := linkPages(u); len(got) != 0 {
			t.Fatalf("linkPages(%q) = %v, want none", u, got)
		}
	}

	stub := &linkTelegraphStub{nodes: linkTestInitialNodes(linkTestED)}
	linkTestUseTelegraphStub(t, stub)
	var parts []string
	for i := 0; i < 6; i++ {
		parts = append(parts, linkTestPage+fmt.Sprint(i))
	}
	links, notice := ResolveLinks(strings.Join(parts, "\n"), "")
	if len(links) != 0 || !strings.Contains(notice, "5 篇") {
		t.Fatalf("limit: %#v, %q", links, notice)
	}
	if len(stub.calls) != 0 {
		t.Fatalf("limit should not fetch: %v", stub.calls)
	}
}

func TestTelegraphReadLimit(t *testing.T) {
	big := strings.Repeat("a", 512*1024+1)
	client := &http.Client{Transport: linkTestRoundTripFunc(func(*http.Request) (*http.Response, error) {
		return linkTestHTTPResponse(200, big), nil
	})}
	if _, err := linkRead(t.Context(), client, "https://telegra.ph/x"); !errors.Is(err, errLinkTooLarge) {
		t.Fatalf("expected errLinkTooLarge, got %v", err)
	}
	ok := strings.Repeat("a", 512*1024)
	client2 := &http.Client{Transport: linkTestRoundTripFunc(func(*http.Request) (*http.Response, error) {
		return linkTestHTTPResponse(200, ok), nil
	})}
	if _, err := linkRead(t.Context(), client2, "https://telegra.ph/x"); err != nil {
		t.Fatalf("exact limit should pass: %v", err)
	}
}

// ---------------------------------------------------------------------------
// newProxyHTTPClient
// ---------------------------------------------------------------------------

func TestLinkNewProxyHTTPClientConfig(t *testing.T) {
	c, err := newProxyHTTPClient("", time.Second)
	if err != nil {
		t.Fatal(err)
	}
	tr, ok := c.Transport.(*http.Transport)
	if !ok {
		t.Fatalf("transport type %T", c.Transport)
	}
	if tr.Proxy != nil {
		t.Fatal("empty proxy must not read environment proxy settings")
	}
	if c.Timeout != time.Second {
		t.Fatalf("timeout = %v", c.Timeout)
	}
	req, _ := http.NewRequest("GET", "http://example.com", nil)
	if err := c.CheckRedirect(req, nil); !errors.Is(err, http.ErrUseLastResponse) {
		t.Fatalf("CheckRedirect = %v, want ErrUseLastResponse", err)
	}
	if _, err := newProxyHTTPClient("socks5://user:pass@127.0.0.1:1080", time.Second); err != nil {
		t.Fatalf("socks5 proxy: %v", err)
	}
	if _, err := newProxyHTTPClient("ftp://127.0.0.1:21", time.Second); err == nil {
		t.Fatal("unsupported proxy scheme should error")
	}
}

func TestLinkNewProxyHTTPClientNoRedirect(t *testing.T) {
	hits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/start" {
			http.Redirect(w, r, "/end", http.StatusFound)
			return
		}
		hits++
		w.Write([]byte("end"))
	}))
	defer srv.Close()

	c, err := newProxyHTTPClient("", 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := c.Get(srv.URL + "/start")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusFound || hits != 0 {
		t.Fatalf("redirect should not be followed: status=%d hits=%d", resp.StatusCode, hits)
	}
}

func TestLinkNewProxyHTTPClientHTTPProxy(t *testing.T) {
	var gotHost, gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotHost = r.Host
		gotAuth = r.Header.Get("Proxy-Authorization")
		w.Write([]byte("ok"))
	}))
	defer srv.Close()
	proxyURL := strings.Replace(srv.URL, "http://", "http://user:pass@", 1)
	c, err := newProxyHTTPClient(proxyURL, 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := c.Get("http://example.invalid/a")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if gotHost != "example.invalid" || gotAuth == "" {
		t.Fatalf("proxy not used with auth: host=%q auth=%q", gotHost, gotAuth)
	}
}

func TestResolveLinksDirectLimit(t *testing.T) {
	var parts []string
	for i := 0; i < 31; i++ {
		parts = append(parts, "https://115.com/s/x"+fmt.Sprint(i))
	}
	links, notice := ResolveLinks(strings.Join(parts, "\n"), "")
	if len(links) != 0 || notice != "识别到超过 30 条链接，未提交，请拆分发送。" {
		t.Fatalf("limit: %d links, notice %q", len(links), notice)
	}
}
