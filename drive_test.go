package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"reflect"
	"regexp"
	"strings"
	"testing"
)

// ---------------------------------------------------------------------------
// Test harness: a scriptable http.RoundTripper in the spirit of httpx.MockTransport.
// ---------------------------------------------------------------------------

type driveTestRequest struct {
	method string
	url    *url.URL
	header http.Header
	body   string
}

type driveTestReply struct {
	hasJSON   bool
	jsonValue any
	text      string
	status    int
	header    http.Header
	err       error
}

type driveTestTransport struct {
	t        *testing.T
	requests []driveTestRequest
	replies  []driveTestReply
}

func (tr *driveTestTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	tr.t.Helper()
	var body string
	if req.Body != nil {
		raw, err := io.ReadAll(req.Body)
		if err != nil {
			tr.t.Fatalf("read request body: %v", err)
		}
		body = string(raw)
	}
	clone := *req.URL
	tr.requests = append(tr.requests, driveTestRequest{
		method: req.Method,
		url:    &clone,
		header: req.Header.Clone(),
		body:   body,
	})
	if len(tr.replies) == 0 {
		tr.t.Fatalf("unexpected request: %s %s", req.Method, req.URL)
		return nil, errors.New("drive test: no reply queued")
	}
	reply := tr.replies[0]
	tr.replies = tr.replies[1:]
	if reply.err != nil {
		return nil, reply.err
	}

	status := reply.status
	if status == 0 {
		status = http.StatusOK
	}
	payload := []byte(reply.text)
	if reply.hasJSON {
		var err error
		payload, err = json.Marshal(reply.jsonValue)
		if err != nil {
			tr.t.Fatalf("marshal reply: %v", err)
		}
	}
	header := reply.header
	if header == nil {
		header = make(http.Header)
	}
	return &http.Response{
		StatusCode:    status,
		Status:        fmt.Sprintf("%d %s", status, http.StatusText(status)),
		Proto:         "HTTP/1.1",
		ProtoMajor:    1,
		ProtoMinor:    1,
		Header:        header,
		Body:          io.NopCloser(bytes.NewReader(payload)),
		ContentLength: int64(len(payload)),
		Request:       req,
	}, nil
}

func (tr *driveTestTransport) replyJSON(v any) {
	tr.replies = append(tr.replies, driveTestReply{hasJSON: true, jsonValue: v})
}

func (tr *driveTestTransport) replyText(s string) {
	tr.replies = append(tr.replies, driveTestReply{text: s})
}

func (tr *driveTestTransport) replyStatus(code int) {
	tr.replies = append(tr.replies, driveTestReply{status: code})
}

func (tr *driveTestTransport) replyErr(err error) {
	tr.replies = append(tr.replies, driveTestReply{err: err})
}

// driveTestTimeoutError mimics httpx.ReadTimeout: a timeout whose message must
// never leak into a DriveError.
type driveTestTimeoutError struct{}

func (driveTestTimeoutError) Error() string   { return "do-not-expose" }
func (driveTestTimeoutError) Timeout() bool   { return true }
func (driveTestTimeoutError) Temporary() bool { return true }

func newDriveTestHarness(t *testing.T) (*Drive, *driveTestTransport) {
	t.Helper()
	tr := &driveTestTransport{t: t}
	old := driveHTTPClientFactory
	driveHTTPClientFactory = func() *http.Client { return &http.Client{Transport: tr} }
	t.Cleanup(func() { driveHTTPClientFactory = old })
	drive, err := NewDrive("UID=sample; SEID=do-not-expose")
	if err != nil {
		t.Fatalf("NewDrive(valid cookie): %v", err)
	}
	return drive, tr
}

func driveRequireDriveError(t *testing.T, err error, contains string) *DriveError {
	t.Helper()
	if err == nil {
		t.Fatal("expected a DriveError, got nil")
	}
	var de *DriveError
	if !errors.As(err, &de) {
		t.Fatalf("error type = %T, want *DriveError: %v", err, err)
	}
	if contains != "" && !strings.Contains(err.Error(), contains) {
		t.Fatalf("error = %q, want substring %q", err.Error(), contains)
	}
	return de
}

// ---------------------------------------------------------------------------
// Ports of test_drive.py
// ---------------------------------------------------------------------------

func TestDriveCookie(t *testing.T) {
	for _, bad := range []string{"", "x=y\r\nX: y", "bad"} {
		drive, err := NewDrive(bad)
		if drive != nil {
			t.Fatalf("NewDrive(%q) returned a drive", bad)
		}
		driveRequireDriveError(t, err, "请配置有效的 115 登录信息")
	}

	// A valid cookie is stored stripped and sent as the Cookie header.
	drive, tr := newDriveTestHarness(t)
	trimmed, err := NewDrive(" UID=1; SEID=2 ")
	if err != nil {
		t.Fatalf("NewDrive spaced cookie: %v", err)
	}
	tr.replyJSON(map[string]any{"state": true, "data": map[string]any{"user_id": 1}})
	if _, err := trimmed.Account(context.Background()); err != nil {
		t.Fatalf("Account: %v", err)
	}
	if got := tr.requests[0].header.Get("Cookie"); got != "UID=1; SEID=2" {
		t.Fatalf("Cookie header = %q, want trimmed cookie", got)
	}
	_ = drive
}

func TestDriveAccount(t *testing.T) {
	drive, tr := newDriveTestHarness(t)
	tr.replyJSON(map[string]any{"state": true, "data": map[string]any{"user_id": 123}})
	account, err := drive.Account(context.Background())
	if err != nil {
		t.Fatalf("Account: %v", err)
	}
	if account != "123" {
		t.Fatalf("account = %q, want 123", account)
	}
	req := tr.requests[0]
	if req.method != http.MethodGet || req.url.Host != "my.115.com" {
		t.Fatalf("first request = %s %s", req.method, req.url)
	}
	if got := req.url.Query().Get("ac"); got != "nav" {
		t.Fatalf("ac = %q, want nav", got)
	}
	if got := req.url.Query().Get("ct"); got != "ajax" {
		t.Fatalf("ct = %q, want ajax", got)
	}
	if req.header.Get("Referer") != "https://115.com/" || req.header.Get("Accept") != "application/json" {
		t.Fatalf("missing expected request headers: %#v", req.header)
	}
}

func TestDriveReceivePaginationAndForm(t *testing.T) {
	drive, tr := newDriveTestHarness(t)
	tr.replyJSON(map[string]any{"state": true, "data": map[string]any{
		"count": "2", "list": []any{map[string]any{"fid": "15", "cid": "0"}},
	}})
	tr.replyJSON(map[string]any{"state": true, "data": map[string]any{
		"count": "2", "list": []any{map[string]any{"cid": "24"}},
	}})
	tr.replyJSON(map[string]any{"state": true})

	message, err := drive.Save(context.Background(), "sample", "123a", "4")
	if err != nil {
		t.Fatalf("Save: %v", err)
	}
	if !strings.Contains(message, "2 项") {
		t.Fatalf("message = %q, want 2 项", message)
	}
	if len(tr.requests) != 3 {
		t.Fatalf("requests = %d, want 3", len(tr.requests))
	}
	if got := tr.requests[1].url.Query().Get("offset"); got != "1" {
		t.Fatalf("second page offset = %q, want 1", got)
	}
	if got := tr.requests[0].url.Query().Get("offset"); got != "0" {
		t.Fatalf("first page offset = %q, want 0", got)
	}
	if tr.requests[0].url.Path != "/share/snap" || tr.requests[1].url.Path != "/share/snap" {
		t.Fatalf("snap paths = %q %q", tr.requests[0].url.Path, tr.requests[1].url.Path)
	}
	for i := 0; i < 2; i++ {
		q := tr.requests[i].url.Query()
		if q.Get("share_code") != "sample" || q.Get("receive_code") != "123a" || q.Get("cid") != "0" || q.Get("limit") != "100" {
			t.Fatalf("snap query %d = %v", i, q)
		}
		if tr.requests[i].method != http.MethodGet {
			t.Fatalf("snap request %d method = %s, want GET", i, tr.requests[i].method)
		}
	}

	request := tr.requests[len(tr.requests)-1]
	if request.method != http.MethodPost {
		t.Fatalf("receive method = %s, want POST", request.method)
	}
	if request.url.Path != "/share/receive" {
		t.Fatalf("receive path = %q", request.url.Path)
	}
	form, err := url.ParseQuery(request.body)
	if err != nil {
		t.Fatalf("parse receive form: %v", err)
	}
	want := url.Values{
		"cid":          {"4"},
		"file_id":      {"15,24"},
		"share_code":   {"sample"},
		"receive_code": {"123a"},
	}
	if !reflect.DeepEqual(form, want) {
		t.Fatalf("receive form = %#v, want %#v", form, want)
	}
}

func TestDriveNoPartialSave(t *testing.T) {
	drive, tr := newDriveTestHarness(t)
	for i := 0; i < 2; i++ {
		tr.replyJSON(map[string]any{"state": true, "data": map[string]any{
			"count": 2, "list": []any{map[string]any{"fid": 1}},
		}})
	}
	_, err := drive.Save(context.Background(), "sample", "", "0")
	driveRequireDriveError(t, err, "")
	if len(tr.requests) == 0 {
		t.Fatal("expected requests")
	}
	for i, req := range tr.requests {
		if req.method != http.MethodGet {
			t.Fatalf("request %d method = %s, want GET (must not partially save)", i, req.method)
		}
	}
}

func TestDriveSafeFailure(t *testing.T) {
	drive, tr := newDriveTestHarness(t)
	tr.replies = append(tr.replies,
		driveTestReply{status: 302, header: http.Header{"Location": {"https://example.org"}}},
		driveTestReply{err: driveTestTimeoutError{}},
		driveTestReply{hasJSON: true, jsonValue: map[string]any{"state": false, "error": "do-not-expose"}},
		driveTestReply{text: "do-not-expose"},
		driveTestReply{hasJSON: true, jsonValue: map[string]any{"state": true, "data": map[string]any{}}},
	)
	leak := regexp.MustCompile(`do-not-expose|sample|123a|http`)
	for i := 0; i < 5; i++ {
		_, err := drive.Save(context.Background(), "sample", "123a", "0")
		driveRequireDriveError(t, err, "")
		if leak.MatchString(err.Error()) {
			t.Fatalf("error leaked upstream text: %q", err.Error())
		}
	}
	for _, req := range tr.requests {
		if req.url.Host != "webapi.115.com" {
			t.Fatalf("request escaped to host %q", req.url.Host)
		}
	}
}

func TestDriveOffline(t *testing.T) {
	links := []string{
		"magnet:?xt=urn:btih:" + strings.Repeat("a", 40),
		"ed2k://|file|a b.txt|1|" + strings.Repeat("b", 32) + "|/",
	}
	for _, link := range links {
		t.Run(link[:7], func(t *testing.T) {
			drive, tr := newDriveTestHarness(t)
			tr.replyJSON(map[string]any{"state": true, "tasks": []any{}, "page_count": 1})
			tr.replyJSON(map[string]any{"state": true, "result": []any{map[string]any{"state": true, "info_hash": "ABC"}}})
			tr.replyJSON(map[string]any{"state": true, "tasks": []any{map[string]any{"info_hash": "abc", "wp_path_id": "3579509764717020839"}}, "page_count": 1})

			message, err := drive.Offline(context.Background(), link, "3579509764717020839")
			if err != nil {
				t.Fatalf("Offline: %v", err)
			}
			if !strings.Contains(message, "列表确认") {
				t.Fatalf("message = %q", message)
			}
			req := tr.requests[len(tr.requests)-2]
			if req.url.String() != "https://clouddownload.115.com/web/" {
				t.Fatalf("url = %q", req.url.String())
			}
			if req.method != http.MethodPost {
				t.Fatalf("method = %s, want POST", req.method)
			}
			form, err := url.ParseQuery(req.body)
			if err != nil {
				t.Fatalf("parse form: %v", err)
			}
			want := url.Values{
				"ac":         {"add_task_urls"},
				"wp_path_id": {"3579509764717020839"},
				"url[0]":     {strings.ReplaceAll(link, " ", "%20")},
			}
			if !reflect.DeepEqual(form, want) {
				t.Fatalf("form = %#v, want %#v", form, want)
			}
		})
	}
}

func TestDriveOfflineRejected(t *testing.T) {
	cases := []struct {
		name  string
		reply driveTestReply
		want  string
	}{
		{"errno-zero-top", driveTestReply{hasJSON: true, jsonValue: map[string]any{"state": false, "errno": 0, "errcode": 10004, "result": []any{map[string]any{"state": false}}}}, "10004"},
		{"quota-words", driveTestReply{hasJSON: true, jsonValue: map[string]any{"state": true, "result": []any{map[string]any{"state": false, "error_msg": "次数不足 do-not-expose"}}}}, "配额"},
		{"login", driveTestReply{hasJSON: true, jsonValue: map[string]any{"state": false, "errno": 99}}, "登录"},
		{"verify", driveTestReply{hasJSON: true, jsonValue: map[string]any{"state": false, "errno": 911}}, "验证"},
		{"not-json", driveTestReply{text: "decode fail!"}, "格式"},
		{"status", driveTestReply{status: 403}, "403"},
		{"timeout", driveTestReply{err: driveTestTimeoutError{}}, "超时"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			drive, tr := newDriveTestHarness(t)
			tr.replyJSON(map[string]any{"state": true, "tasks": []any{}, "page_count": 1})
			tr.replies = append(tr.replies, tc.reply)
			_, err := drive.Offline(context.Background(), "magnet:?xt=urn:btih:"+strings.Repeat("b", 40), "0")
			driveRequireDriveError(t, err, tc.want)
			if strings.Contains(err.Error(), "do-not-expose") {
				t.Fatalf("error leaked upstream text: %q", err.Error())
			}
			if len(tr.requests) != 2 {
				t.Fatalf("requests = %d, want 2", len(tr.requests))
			}
		})
	}
}

func TestDriveExistingOfflineNotSubmitted(t *testing.T) {
	drive, tr := newDriveTestHarness(t)
	link := "ed2k://|file|original.txt|123|" + strings.Repeat("c", 32) + "|/"
	tr.replyJSON(map[string]any{"state": true, "tasks": []any{map[string]any{"url": link}}, "page_count": 1})
	_, err := drive.Offline(context.Background(), strings.ReplaceAll(link, "original", "renamed"), "0")
	driveRequireDriveError(t, err, "未重复提交")
	if len(tr.requests) != 1 {
		t.Fatalf("requests = %d, want 1", len(tr.requests))
	}
	if strings.Contains(tr.requests[0].body, "add_task") {
		t.Fatalf("submitted despite duplicate: %q", tr.requests[0].body)
	}
}

func TestDriveReceiptWithoutConfirmationDoesNotRetry(t *testing.T) {
	drive, tr := newDriveTestHarness(t)
	tr.replyJSON(map[string]any{"state": true, "tasks": []any{}, "page_count": 1})
	tr.replyJSON(map[string]any{"state": true, "result": []any{map[string]any{"info_hash": "def"}}})
	tr.replyErr(driveTestTimeoutError{})

	message, err := drive.Offline(context.Background(), "magnet:?xt=urn:btih:"+strings.Repeat("b", 40), "0")
	if err != nil {
		t.Fatalf("Offline: %v", err)
	}
	if !strings.Contains(message, "暂未") {
		t.Fatalf("message = %q", message)
	}
	submits := 0
	for _, req := range tr.requests {
		if strings.Contains(req.body, "add_task_urls") {
			submits++
		}
	}
	if submits != 1 {
		t.Fatalf("add_task_urls requests = %d, want 1", submits)
	}
}

func TestDriveReceiptMismatch(t *testing.T) {
	drive, tr := newDriveTestHarness(t)
	tr.replyJSON(map[string]any{"state": true, "tasks": []any{}, "page_count": 1})
	tr.replyJSON(map[string]any{"state": true, "result": []any{map[string]any{"info_hash": "def"}}})
	tr.replyJSON(map[string]any{"state": true, "tasks": []any{map[string]any{"info_hash": "def", "wp_path_id": "123"}}, "page_count": 1})

	_, err := drive.Offline(context.Background(), "magnet:?xt=urn:btih:"+strings.Repeat("b", 40), "456")
	driveRequireDriveError(t, err, "返回目录")
}

func TestDriveDuplicateOnLaterPage(t *testing.T) {
	drive, tr := newDriveTestHarness(t)
	link := "magnet:?xt=urn:btih:" + strings.Repeat("d", 40)
	tr.replyJSON(map[string]any{"state": true, "tasks": []any{}, "page_count": 2})
	tr.replyJSON(map[string]any{"state": true, "tasks": []any{map[string]any{"url": link, "info_hash": strings.Repeat("d", 40)}}, "page_count": 2})

	_, err := drive.Offline(context.Background(), link, "0")
	driveRequireDriveError(t, err, "未重复提交")
	if len(tr.requests) != 2 {
		t.Fatalf("requests = %d, want 2", len(tr.requests))
	}
}

func TestDriveListTooLargeFailsClosed(t *testing.T) {
	drive, tr := newDriveTestHarness(t)
	tr.replyJSON(map[string]any{"state": true, "tasks": []any{}, "page_count": 11})
	_, err := drive.Offline(context.Background(), "magnet:?xt=urn:btih:"+strings.Repeat("d", 40), "0")
	driveRequireDriveError(t, err, "无法安全排重")
	if len(tr.requests) != 1 {
		t.Fatalf("requests = %d, want 1", len(tr.requests))
	}
}

func TestDriveInvalidLinkCode(t *testing.T) {
	drive, tr := newDriveTestHarness(t)
	tr.replyJSON(map[string]any{"state": true, "tasks": []any{}, "page_count": 1})
	tr.replyJSON(map[string]any{"state": false, "errno": 0, "errcode": 10004, "result": []any{map[string]any{"state": false}}})
	_, err := drive.Offline(context.Background(), "magnet:?xt=urn:btih:"+strings.Repeat("e", 40), "0")
	driveRequireDriveError(t, err, "10004")
}

func TestDriveRejectionMapping(t *testing.T) {
	cases := []struct {
		obj  map[string]any
		want string
	}{
		{map[string]any{"errno": 99}, "登录已失效，请重新连接 115"},
		{map[string]any{"errno": 911}, "请在 115 官方客户端完成账号验证"},
		{map[string]any{"errno": 1001}, "请求参数有误"},
		{map[string]any{"errno": 10004}, "链接无效或不受支持，请检查完整链接"},
		{map[string]any{"errno": 10014}, "目标目录不存在，请重新选择目录"},
		{map[string]any{"errno": 0, "result": []any{map[string]any{"errcode": "10014"}}}, "目标目录不存在，请重新选择目录"},
		{map[string]any{"error_msg": "文件已存在"}, "任务已存在，请查看离线列表"},
		{map[string]any{"msg": "今日额度不足"}, "离线配额不足或已达上限"},
		{map[string]any{"message": "网盘空间不足"}, "网盘空间不足"},
		{map[string]any{"error": "需要验证"}, "请在 115 官方客户端完成账号验证"},
		{map[string]any{"error": "请登录"}, "请重新连接 115"},
		{map[string]any{"error": "会员专属"}, "请检查账号离线权限"},
		{map[string]any{"error": "未知原因"}, "未受理，请检查离线列表"},
	}
	for _, tc := range cases {
		if got := driveRejection(tc.obj); !strings.Contains(got, tc.want) {
			t.Fatalf("driveRejection(%v) = %q, want %q", tc.obj, got, tc.want)
		}
	}
	got := driveRejection(map[string]any{"errno": 10004})
	if got != "115 离线：链接无效或不受支持，请检查完整链接（错误码 10004）" {
		t.Fatalf("driveRejection = %q", got)
	}
}

func TestDriveValidation(t *testing.T) {
	drive, tr := newDriveTestHarness(t)
	_, err := drive.Offline(context.Background(), "https://example.org", "0")
	driveRequireDriveError(t, err, "")
	_, err = drive.Save(context.Background(), "abc", "abcd", "not-a-folder")
	driveRequireDriveError(t, err, "")
	if len(tr.requests) != 0 {
		t.Fatalf("validation made %d requests, want 0", len(tr.requests))
	}
}

// ---------------------------------------------------------------------------
// Extra coverage for the exported Folders API and remaining validations.
// ---------------------------------------------------------------------------

func TestDriveFoldersPage(t *testing.T) {
	drive, tr := newDriveTestHarness(t)
	tr.replyJSON(map[string]any{
		"state":  true,
		"count":  "150",
		"offset": 0,
		"cid":    "42",
		"path": []any{
			map[string]any{"cid": "0", "name": "unused-root-name"},
			map[string]any{"cid": "42", "n": "我的文件夹"},
		},
		"data": []any{
			map[string]any{"cid": "100", "n": "子目录"},
			map[string]any{"cid": "101", "name": "另一目录", "fid": "0"},
			map[string]any{"cid": "102", "n": "文件.txt", "fid": "555"},
		},
	})
	page, err := drive.Folders(context.Background(), "42", 0)
	if err != nil {
		t.Fatalf("Folders: %v", err)
	}
	if page.CID != "42" {
		t.Fatalf("CID = %q", page.CID)
	}
	wantPath := []FolderItem{{ID: "0", Name: "根目录"}, {ID: "42", Name: "我的文件夹"}}
	if !reflect.DeepEqual(page.Path, wantPath) {
		t.Fatalf("Path = %#v, want %#v", page.Path, wantPath)
	}
	wantItems := []FolderItem{{ID: "100", Name: "子目录"}, {ID: "101", Name: "另一目录"}}
	if !reflect.DeepEqual(page.Items, wantItems) {
		t.Fatalf("Items = %#v, want %#v", page.Items, wantItems)
	}
	if page.Next == nil || *page.Next != 3 {
		t.Fatalf("Next = %v, want 3", page.Next)
	}

	q := tr.requests[0].url.Query()
	if q.Get("cid") != "42" || q.Get("offset") != "0" || q.Get("limit") != "100" || q.Get("format") != "json" || q.Get("show_dir") != "1" {
		t.Fatalf("folders query = %v", q)
	}

	raw, err := json.Marshal(page)
	if err != nil {
		t.Fatalf("marshal page: %v", err)
	}
	for _, field := range []string{`"cid"`, `"path"`, `"items"`, `"next"`} {
		if !strings.Contains(string(raw), field) {
			t.Fatalf("FolderPage JSON missing %s: %s", field, raw)
		}
	}
}

func TestDriveFoldersNextNullAndValidation(t *testing.T) {
	drive, tr := newDriveTestHarness(t)
	tr.replyJSON(map[string]any{
		"state": true, "count": "1", "offset": 0, "cid": "42",
		"path": []any{map[string]any{"cid": "42", "n": "我的文件夹"}},
		"data": []any{map[string]any{"cid": "100", "n": "子目录"}},
	})
	page, err := drive.Folders(context.Background(), "42", 0)
	if err != nil {
		t.Fatalf("Folders: %v", err)
	}
	if page.Next != nil {
		t.Fatalf("Next = %v, want nil", *page.Next)
	}
	raw, _ := json.Marshal(page)
	if !strings.Contains(string(raw), `"next":null`) {
		t.Fatalf("next should marshal as null: %s", raw)
	}

	// Invalid cid and invalid offset never reach the network.
	_, err = drive.Folders(context.Background(), "bad", 0)
	driveRequireDriveError(t, err, "115 目录或文件 ID 无效")
	_, err = drive.Folders(context.Background(), "42", -1)
	driveRequireDriveError(t, err, "115 目录分页位置无效")

	// A response for another directory is rejected.
	tr.replyJSON(map[string]any{
		"state": true, "count": "0", "offset": 0, "cid": "99",
		"path": []any{map[string]any{"cid": "42", "n": "我的文件夹"}}, "data": []any{},
	})
	_, err = drive.Folders(context.Background(), "42", 0)
	driveRequireDriveError(t, err, "115 返回了其他目录，请重新选择")
}
