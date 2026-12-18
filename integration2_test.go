package main

import (
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func mockResponse(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}
}

func TestSubmitWithMockDriveAndQueue(t *testing.T) {
	s := newTestServer(t)
	s.mustLogin(t)
	old := driveHTTPClientFactory
	defer func() { driveHTTPClientFactory = old }()
	var calls []string
	var mu sync.Mutex
	driveHTTPClientFactory = func() *http.Client {
		return &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			mu.Lock()
			calls = append(calls, req.Host+req.URL.Path)
			mu.Unlock()
			if req.Host == "my.115.com" {
				return mockResponse(200, `{"state":true,"data":{"user_id":123}}`), nil
			}
			if req.URL.Path == "/share/snap" {
				return mockResponse(200, `{"state":true,"data":{"count":"1","list":[{"fid":"15"}]}}`), nil
			}
			if req.URL.Path == "/share/receive" {
				return mockResponse(200, `{"state":true}`), nil
			}
			return mockResponse(404, `{}`), nil
		})}
	}
	resp, out := s.post(t, "drive", map[string]any{"cookie": "UID=1; SEID=x"})
	if resp.StatusCode != 200 {
		t.Fatalf("drive: %d %v", resp.StatusCode, out)
	}
	payload := map[string]any{
		"share":  map[string]any{"folder": "55", "rules": []any{}},
		"ed2k":   map[string]any{"folder": "55", "rules": []any{}},
		"magnet": map[string]any{"folder": "55", "rules": []any{}},
	}
	if resp, out := s.post(t, "routing", payload); resp.StatusCode != 200 {
		t.Fatalf("routing: %d %v", resp.StatusCode, out)
	}
	resp, out = s.post(t, "submit", map[string]any{"text": "https://115.com/s/demo123?password=abcd"})
	if resp.StatusCode != 200 {
		t.Fatalf("submit: %d %v", resp.StatusCode, out)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		_, b := s.get(t, "/api/state")
		if strings.Contains(string(b), `"state":"success"`) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("task not completed: %s", b)
		}
		time.Sleep(20 * time.Millisecond)
	}
	_, b := s.get(t, "/api/state")
	sb := string(b)
	if !strings.Contains(sb, `"message":"115 已受理转存，共 1 项 · 目录 55"`) {
		t.Fatalf("unexpected task message: %s", sb)
	}
	mu.Lock()
	cs := append([]string{}, calls...)
	mu.Unlock()
	joined := strings.Join(cs, ",")
	if !strings.Contains(joined, "my.115.com/") || !strings.Contains(joined, "webapi.115.com/share/snap") || !strings.Contains(joined, "webapi.115.com/share/receive") {
		t.Fatalf("call list: %v", cs)
	}
}
