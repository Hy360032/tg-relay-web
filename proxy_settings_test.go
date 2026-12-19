package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gotd/td/session"
)

func proxyRequest(t *testing.T, app *App, method, path, body string, auth *http.Cookie) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	if body != "" {
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-Relay", "1")
	}
	if auth != nil {
		r.AddCookie(auth)
	}
	w := httptest.NewRecorder()
	app.ServeHTTP(w, r)
	return w
}

func TestProxySettingsPersistAndRedactCredentials(t *testing.T) {
	const deployment = "http://default-user:default-secret@127.0.0.1:7890"
	const custom = "socks5://proxy-user:proxy-secret@[::1]:1080"
	dir := t.TempDir()
	path := filepath.Join(dir, "app.db")
	key := filepath.Join(dir, "vault.key")
	if err := os.WriteFile(key, make([]byte, 32), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("RELAY_KEY_FILE", key)
	t.Setenv("TG_PROXY", deployment)
	t.Setenv("ADMIN_USERNAME", "admin")
	t.Setenv("ADMIN_PASSWORD", "sample")
	t.Setenv("ADMIN_SHA256", "")
	svc, err := NewService(path)
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()
	auth, err := NewAdminAuth(svc.db)
	if err != nil {
		t.Fatal(err)
	}
	app := NewApp(svc, auth)
	if w := proxyRequest(t, app, http.MethodGet, "/api/proxy", "", nil); w.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated proxy settings: HTTP %d", w.Code)
	}
	if w := proxyRequest(t, app, http.MethodPost, "/api/proxy", `{"mode":"direct"}`, nil); w.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated proxy edit: HTTP %d", w.Code)
	}
	login := proxyRequest(t, app, http.MethodPost, "/api/login", `{"username":"admin","password":"sample"}`, nil)
	if login.Code != http.StatusOK || len(login.Result().Cookies()) == 0 {
		t.Fatalf("local login failed: HTTP %d", login.Code)
	}
	cookie := login.Result().Cookies()[0]
	readMode := func(method, body, wantMode, wantAddress string) {
		t.Helper()
		w := proxyRequest(t, app, method, "/api/proxy", body, cookie)
		var state ProxyState
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &state) != nil || state.Mode != wantMode || state.Address != wantAddress || !state.Valid || !state.Persistent {
			t.Fatalf("proxy snapshot did not match mode %q: HTTP %d", wantMode, w.Code)
		}
		for _, secret := range []string{"default-user", "default-secret", "proxy-user", "proxy-secret"} {
			if strings.Contains(w.Body.String(), secret) {
				t.Fatal("proxy snapshot exposed credentials")
			}
		}
	}
	readMode(http.MethodGet, "", "default", "http://127.0.0.1:7890")
	if w := proxyRequest(t, app, http.MethodPost, "/api/proxy", `{"mode":"custom","url":"ftp://someone:sample-secret@proxy.test:21"}`, cookie); w.Code != http.StatusBadRequest || strings.Contains(w.Body.String(), "sample-secret") {
		t.Fatal("invalid proxy should be rejected without echoing the URL")
	}
	readMode(http.MethodGet, "", "default", "http://127.0.0.1:7890")
	readMode(http.MethodPost, `{"mode":"custom","url":"`+custom+`"}`, "custom", "socks5://[::1]:1080")
	var encrypted []byte
	if err := svc.db.QueryRow(`SELECT ciphertext FROM vault WHERE name=?`, proxyRecord).Scan(&encrypted); err != nil || bytes.Contains(encrypted, []byte("proxy-secret")) {
		t.Fatal("proxy override must be stored as an encrypted record")
	}
	if w := proxyRequest(t, app, http.MethodGet, "/api/state", "", cookie); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "socks5://[::1]:1080") || strings.Contains(w.Body.String(), "proxy-secret") {
		t.Fatal("application state must include only the safe proxy address")
	}
	assertReload := func(want string) {
		t.Helper()
		reopened, err := NewService(path)
		if err != nil {
			t.Fatal(err)
		}
		defer reopened.Close()
		if reopened.telegramProxy() != want || reopened.tg.proxy != want {
			t.Fatal("effective proxy was not restored after reopening the database")
		}
	}
	assertReload(custom)
	readMode(http.MethodPost, `{"mode":"direct"}`, "direct", "")
	assertReload("")
	readMode(http.MethodPost, `{"mode":"default"}`, "default", "http://127.0.0.1:7890")
	assertReload(deployment)
}

func TestProxySettingsWithoutVaultAreTemporary(t *testing.T) {
	t.Setenv("RELAY_KEY_FILE", "")
	t.Setenv("TG_PROXY", "http://127.0.0.1:7890")
	path := filepath.Join(t.TempDir(), "app.db")
	svc, err := NewService(path)
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()
	state, err := svc.applyProxy(proxyConfig{mode: "direct"})
	if err != nil || state.Persistent || svc.telegramProxy() != "" || svc.tg.proxy != "" {
		t.Fatal("direct mode should apply in memory without a vault")
	}
	reopened, err := NewService(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if reopened.proxyState().Mode != "default" || reopened.telegramProxy() != "http://127.0.0.1:7890" {
		t.Fatal("deployment proxy should be used after restart without a vault")
	}
}

func TestProxySwitchReconnectsWithoutLosingSavedSession(t *testing.T) {
	// Both proxies hold CONNECT without forwarding a byte to Telegram.
	stall := func() (string, <-chan struct{}, <-chan struct{}) {
		t.Helper()
		entered, disconnected := make(chan struct{}, 1), make(chan struct{}, 1)
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodConnect {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			conn, _, err := w.(http.Hijacker).Hijack()
			if err != nil {
				return
			}
			defer conn.Close()
			_ = conn.SetReadDeadline(time.Now().Add(15 * time.Second))
			select {
			case entered <- struct{}{}:
			default:
			}
			_, _ = io.Copy(io.Discard, conn)
			select {
			case disconnected <- struct{}{}:
			default:
			}
		}))
		t.Cleanup(server.Close)
		return server.URL, entered, disconnected
	}
	await := func(events <-chan struct{}, message string) {
		t.Helper()
		select {
		case <-events:
		case <-time.After(5 * time.Second):
			t.Fatal(message)
		}
	}
	previous, oldDial, oldClosed := stall()
	replacement, newDial, _ := stall()
	dir := t.TempDir()
	key := filepath.Join(dir, "vault.key")
	if err := os.WriteFile(key, make([]byte, 32), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DATABASE", filepath.Join(dir, "tasks.db"))
	t.Setenv("RELAY_UPDATES_FILE", filepath.Join(dir, "updates.json"))
	t.Setenv("TG_PROXY", previous)
	t.Setenv("RELAY_KEY_FILE", key)
	svc, err := NewService(filepath.Join(dir, "tasks.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()
	authKey := bytes.Repeat([]byte{1}, 256)
	saved := savedLogin{apiID: "123", apiHash: strings.Repeat("a", 32), account: "456",
		session: encodeTelethonString(&session.Data{DC: 2, Addr: "192.0.2.1:443", AuthKey: authKey})}
	if err := svc.remember(context.Background(), "telegram", saved.record()); err != nil {
		t.Fatal(err)
	}
	svc.Restore(context.Background())
	await(oldDial, "the old proxy was not used to restore the session")
	if _, err := svc.applyProxy(proxyConfig{mode: "custom", url: replacement}); err != nil {
		t.Fatalf("switch during session restore: %v", err)
	}
	await(oldClosed, "the old proxy connection was not canceled")
	await(newDial, "the restored session did not use the new proxy")
	archive, err := svc.vault.Get("telegram")
	if err != nil || archive["session"] != saved.session || !svc.Monitor().Saved {
		t.Fatal("switching proxies must keep the archived session")
	}
}

func TestHTTPConnectStopsWaitingOnCancellation(t *testing.T) {
	started := make(chan struct{}, 1)
	closed := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		conn, _, err := w.(http.Hijacker).Hijack()
		if err != nil {
			return
		}
		defer conn.Close()
		defer close(closed)
		_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
		started <- struct{}{}
		_, _ = io.Copy(io.Discard, conn)
	}))
	defer server.Close()
	p, err := parseTGProxy(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	dial, err := proxyDialFunc(p)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	result := make(chan error, 1)
	go func() {
		conn, err := dial(ctx, "tcp", net.JoinHostPort("example.test", "443"))
		if conn != nil {
			_ = conn.Close()
		}
		result <- err
	}()
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("mock proxy was not reached")
	}
	cancel()
	select {
	case err := <-result:
		if err == nil {
			t.Fatal("CONNECT should fail after cancellation")
		}
	case <-time.After(time.Second):
		t.Fatal("stalled CONNECT did not honor cancellation")
	}
	<-closed
}
