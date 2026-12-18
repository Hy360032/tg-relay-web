package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

func testPasswordHash(pw string) string {
	h := sha256.Sum256([]byte(pw))
	return hex.EncodeToString(h[:])
}

type testServer struct {
	ts   *httptest.Server
	svc  *Service
	auth *AdminAuth
	app  *App
	cli  *http.Client
}

func newTestServer(t *testing.T) *testServer {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("DATABASE", filepath.Join(dir, "tasks.db"))
	t.Setenv("ADMIN_USERNAME", "admin")
	t.Setenv("ADMIN_PASSWORD", "")
	t.Setenv("ADMIN_SHA256", testPasswordHash("test-pass"))
	t.Setenv("ADMIN_COOKIE_SECURE", "0")
	t.Setenv("RELAY_KEY_FILE", "")
	t.Setenv("TG_PROXY", "")
	svc, err := NewService(filepath.Join(dir, "tasks.db"))
	if err != nil {
		t.Fatal(err)
	}
	auth, err := NewAdminAuth(svc.db)
	if err != nil {
		svc.Close()
		t.Fatal(err)
	}
	app := NewApp(svc, auth)
	ts := httptest.NewServer(app)
	jar, _ := cookiejar.New(nil)
	c := &testServer{ts: ts, svc: svc, auth: auth, app: app, cli: &http.Client{Jar: jar}}
	t.Cleanup(func() { ts.Close(); svc.Close() })
	return c
}

func (s *testServer) post(t *testing.T, path string, payload any) (*http.Response, map[string]any) {
	t.Helper()
	b, _ := json.Marshal(payload)
	req, _ := http.NewRequest("POST", s.ts.URL+"/api/"+path, bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Relay", "1")
	resp, err := s.cli.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	var out map[string]any
	_ = json.Unmarshal(body, &out)
	return resp, out
}

func (s *testServer) get(t *testing.T, path string) (*http.Response, []byte) {
	t.Helper()
	resp, err := s.cli.Get(s.ts.URL + path)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	return resp, body
}

func (s *testServer) mustLogin(t *testing.T) {
	t.Helper()
	resp, out := s.post(t, "login", map[string]string{"username": "admin", "password": "test-pass"})
	if resp.StatusCode != 200 {
		t.Fatalf("login: %d %v", resp.StatusCode, out)
	}
}

func TestWebAccessAndLogin(t *testing.T) {
	s := newTestServer(t)
	resp, err := http.Get(s.ts.URL + "/healthz")
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("healthz: %v %v", resp, err)
	}
	resp.Body.Close()
	for _, p := range []string{"/api/state", "/static/app.js", "/static/index.html"} {
		r, _ := http.Get(s.ts.URL + p)
		if r.StatusCode != 401 {
			t.Fatalf("%s expected 401 got %d", p, r.StatusCode)
		}
		r.Body.Close()
	}
	// Missing X-Relay: 403.
	b, _ := json.Marshal(map[string]string{"username": "admin", "password": "test-pass"})
	req, _ := http.NewRequest("POST", s.ts.URL+"/api/login", bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	resp, _ = http.DefaultClient.Do(req)
	if resp.StatusCode != 403 {
		t.Fatalf("login without header: %d", resp.StatusCode)
	}
	resp.Body.Close()
	// Public login page.
	r, body := s.get(t, "/")
	if r.StatusCode != 200 || !strings.Contains(string(body), "login-form") || strings.Contains(string(body), `id="submit"`) {
		t.Fatalf("login page unexpected")
	}
	s.mustLogin(t)
	r, body = s.get(t, "/")
	if r.StatusCode != 200 || !strings.Contains(string(body), `id="submit"`) {
		t.Fatalf("index page not served after login")
	}
	resp2, body2 := s.get(t, "/api/state")
	var state map[string]any
	_ = json.Unmarshal(body2, &state)
	if resp2.StatusCode != 200 || state["version"] != "1.0.4" || state["admin_username"] != "admin" {
		t.Fatalf("state: %d %s", resp2.StatusCode, body2)
	}
	if _, ok := state["tasks"].([]any); !ok {
		t.Fatalf("tasks not array: %v", state["tasks"])
	}
}

func TestRoutingAndSubmitLifecycle(t *testing.T) {
	s := newTestServer(t)
	s.mustLogin(t)
	r, _ := s.get(t, "/api/routing")
	if r.StatusCode != 200 {
		t.Fatal("routing get")
	}
	payload := map[string]any{
		"share":  map[string]any{"folder": "1", "rules": []any{map[string]any{"keyword": "电影", "folder": "11"}}},
		"ed2k":   map[string]any{"folder": "2", "rules": []any{}},
		"magnet": map[string]any{"folder": "3", "rules": []any{}},
	}
	resp, out := s.post(t, "routing", payload)
	if resp.StatusCode != 200 {
		t.Fatalf("routing: %d %v", resp.StatusCode, out)
	}
	// bad routing
	bad := map[string]any{"share": map[string]any{"folder": "x", "rules": []any{}}, "ed2k": map[string]any{"folder": "2", "rules": []any{}}, "magnet": map[string]any{"folder": "3", "rules": []any{}}}
	if resp, _ := s.post(t, "routing", bad); resp.StatusCode != 400 {
		t.Fatalf("bad routing: %d", resp.StatusCode)
	}
	// no drive -> submit error
	if resp, _ := s.post(t, "submit", map[string]any{"text": "https://115.com/s/demo?password=abcd"}); resp.StatusCode != 400 {
		t.Fatalf("submit without drive: %d", resp.StatusCode)
	}
	// Inject a drive & fake transport path through the same test is covered elsewhere; here confirm state persists.
	_, b := s.get(t, "/api/routing")
	var got map[string]any
	_ = json.Unmarshal(b, &got)
	if got["share"].(map[string]any)["folder"] != "1" {
		t.Fatalf("routing not saved: %v", got)
	}
}

func TestCheckRoutesAndDestinationVectors(t *testing.T) {
	routes, err := CheckRoutes(map[string]any{
		"share":  map[string]any{"folder": "1", "rules": []any{map[string]any{"keyword": "电影", "folder": "11"}, map[string]any{"keyword": "剧集", "folder": "12"}}},
		"ed2k":   map[string]any{"folder": "2", "rules": []any{map[string]any{"keyword": "-C-", "folder": "21"}}},
		"magnet": map[string]any{"folder": "3", "rules": []any{map[string]any{"keyword": "4K", "folder": "33"}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	text := "剧集 电影 https://115.com/s/abcde?password=ZZ12"
	links := Parse(text)
	if len(links) != 1 || Destination(links[0], routes) != "11" {
		t.Fatalf("destination: %+v %v", links, links[0])
	}
}
