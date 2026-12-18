package main

import (
	"context"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

const probeTimeout = 6 * time.Second

type ProxyProbe struct {
	OK      bool   `json:"ok"`
	Latency *int64 `json:"latency_ms,omitempty"`
	Message string `json:"message"`
	Address string `json:"address,omitempty"`
}

// probeProxy uses the same proxy client as Telegraph and Bot requests.
// It asks Telegram for a harmless method and measures up to its response body.
// The result does not prove that an account can log in, and a probe never
// applies or saves a candidate configuration.
func probeProxy(raw string) ProxyProbe {
	return probeProxyAt(raw, telegramOrigin, probeTimeout)
}

func probeProxyWithTimeout(raw string, timeout time.Duration) ProxyProbe {
	return probeProxyAt(raw, telegramOrigin, timeout)
}

func probeProxyAt(raw, origin string, timeout time.Duration) ProxyProbe {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ProxyProbe{Message: "请先填写代理地址再检测"}
	}
	p, err := parseTGProxy(raw)
	if err != nil {
		return ProxyProbe{Message: err.Error()}
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	client, err := newProxyHTTPClient(raw, timeout)
	if err != nil {
		return ProxyProbe{Message: "请检查代理地址与认证信息"}
	}
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	defer client.CloseIdleConnections()
	start := time.Now()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, origin+"/bot0/getMe", nil)
	if err != nil {
		return ProxyProbe{Message: "无法检测该代理"}
	}
	resp, err := client.Do(req)
	if err != nil {
		return probeFail(err, ctx)
	}
	_, readErr := io.Copy(io.Discard, io.LimitReader(resp.Body, 4<<10))
	resp.Body.Close()
	if readErr != nil {
		return probeFail(readErr, ctx)
	}
	if ctx.Err() != nil {
		return ProxyProbe{Message: "连接超时，请检查代理地址、端口或网络"}
	}
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return ProxyProbe{Message: "代理响应异常，请检查代理配置"}
	}
	if resp.StatusCode != http.StatusUnauthorized && (resp.StatusCode < 200 || resp.StatusCode >= 500) {
		return ProxyProbe{Message: "代理已连接，但未能访问 Telegram（HTTP " + strconv.Itoa(resp.StatusCode) + "）"}
	}
	if resp.StatusCode == http.StatusTooManyRequests {
		return ProxyProbe{Message: "连接正常，但 Telegram 暂时限流"}
	}
	ms := time.Since(start).Milliseconds()
	return ProxyProbe{OK: true, Latency: &ms, Address: p.scheme + "://" + p.addr, Message: "连接正常"}
}

func probeFail(err error, ctx context.Context) ProxyProbe {
	if ctx.Err() != nil {
		return ProxyProbe{Message: "连接超时，请检查代理地址、端口或网络"}
	}
	if strings.Contains(strings.ToLower(err.Error()), "deadline exceeded") {
		return ProxyProbe{Message: "连接超时，请检查代理地址、端口或网络"}
	}
	return ProxyProbe{Message: "检测失败，请检查代理地址、端口、认证或网络"}
}
