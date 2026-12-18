package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestProxyProbeOverHTTPProxy(t *testing.T) {
	var hits atomic.Int32
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/bot0/getMe" || r.URL.RawQuery != "" {
			t.Errorf("unexpected probe remote target: %s", r.URL.String())
		}
		hits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":false,"error_code":401}`))
	}))
	defer origin.Close()
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.String() != origin.URL+"/bot0/getMe" {
			http.Error(w, "not expected", 502)
			return
		}
		req := r.Clone(r.Context())
		req.RequestURI = ""
		resp, err := http.DefaultTransport.RoundTrip(req)
		if err != nil {
			http.Error(w, "origin fail", 502)
			return
		}
		defer resp.Body.Close()
		w.WriteHeader(resp.StatusCode)
		_, _ = io.Copy(w, resp.Body)
	}))
	defer proxy.Close()
	target := proxy.URL
	result := probeProxyAt(target, origin.URL, time.Second)
	if !result.OK || hits.Load() != 1 || result.Latency == nil || *result.Latency < 0 {
		t.Fatalf("unexpected result: %+v hits %d", result, hits.Load())
	}
}

func TestProxyProbeErrorsAndDeadline(t *testing.T) {
	for _, caseInput := range []struct{ input, want string }{
		{"", "填写代理地址"},
		{"http://user:{{PASSWORD_wznhmkbd}}@proxy.example:1080/x", "仅支持"},
		{"socks5://user:{{PASSWORD_hrvvywlz}}@proxy.example", "仅支持"},
	} {
		got := probeProxy(caseInput.input)
		if got.OK || !strings.Contains(got.Message, caseInput.want) || strings.Contains(got.Message, "{{PASSWORD_") {
			t.Fatalf("unexpected failed probe: %+v", got)
		}
	}
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	defer listener.Close()
	start := time.Now()
	result := probeProxyWithTimeout(listener.URL, 120*time.Millisecond)
	if result.OK || !strings.Contains(result.Message, "超时") || time.Since(start) > time.Second {
		t.Fatalf("unbounded timeout result: %+v elapsed %v", result, time.Since(start))
	}
}

func TestProxyProbeEndpointRequiresAuth(t *testing.T) {
	s := newTestServer(t)
	app := s.app
	w := proxyRequest(t, app, http.MethodPost, "/api/proxy-probe", `{"url":"http://127.0.0.1:7890"}`, nil)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated probe: %d", w.Code)
	}
}
