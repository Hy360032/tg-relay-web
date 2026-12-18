package main

import (
	"bufio"
	"context"
	"encoding/base64"
	"fmt"
	"net"
	"net/http"
	"time"

	xproxy "golang.org/x/net/proxy"

	"github.com/gotd/td/telegram/dcs"
)

type bufferedConn struct {
	net.Conn
	r *bufio.Reader
}

func (c *bufferedConn) Read(p []byte) (int, error) { return c.r.Read(p) }

// proxyDialFunc returns a dcs.DialFunc that reaches Telegram through the
// configured HTTP or SOCKS5 proxy (TG_PROXY).
func proxyDialFunc(p *parsedProxy) (dcs.DialFunc, error) {
	if p == nil {
		return nil, nil
	}
	if p.scheme == "socks5" {
		var auth *xproxy.Auth
		if p.user != "" {
			auth = &xproxy.Auth{User: p.user, Password: p.pass}
		}
		d, err := xproxy.SOCKS5("tcp", p.addr, auth, xproxy.Direct)
		if err != nil {
			return nil, err
		}
		if cd, ok := d.(interface {
			DialContext(ctx context.Context, network, addr string) (net.Conn, error)
		}); ok {
			return cd.DialContext, nil
		}
		return func(ctx context.Context, network, addr string) (net.Conn, error) {
			return d.Dial(network, addr)
		}, nil
	}
	if p.scheme == "http" {
		return func(ctx context.Context, network, addr string) (net.Conn, error) {
			d := &net.Dialer{Timeout: 15 * time.Second}
			conn, err := d.DialContext(ctx, "tcp", p.addr)
			if err != nil {
				return nil, err
			}
			req := fmt.Sprintf("CONNECT %s HTTP/1.1\r\nHost: %s\r\n", addr, addr)
			if p.user != "" {
				cred := base64.StdEncoding.EncodeToString([]byte(p.user + ":" + p.pass))
				req += "Proxy-Authorization: Basic " + cred + "\r\n"
			}
			req += "\r\n"
			if _, err := conn.Write([]byte(req)); err != nil {
				conn.Close()
				return nil, err
			}
			br := bufio.NewReader(conn)
			resp, err := http.ReadResponse(br, &http.Request{Method: http.MethodConnect})
			if err != nil {
				conn.Close()
				return nil, err
			}
			if resp.StatusCode != 200 {
				conn.Close()
				return nil, fmt.Errorf("proxy CONNECT failed: %s", resp.Status)
			}
			return &bufferedConn{Conn: conn, r: br}, nil
		}, nil
	}
	return nil, fmt.Errorf("unsupported proxy scheme")
}
