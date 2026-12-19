package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

type appCtxKey struct{}

type App struct {
	svc          *Service
	auth         *AdminAuth
	secureCookie bool
	staticDir    string
	mux          *http.ServeMux
}

func NewApp(svc *Service, auth *AdminAuth) *App {
	a := &App{svc: svc, auth: auth}
	a.secureCookie = strings.ToLower(os.Getenv("ADMIN_COOKIE_SECURE")) == "1" || strings.ToLower(os.Getenv("ADMIN_COOKIE_SECURE")) == "true"
	if d := os.Getenv("STATIC_DIR"); d != "" {
		a.staticDir = d
	} else if wd, err := os.Getwd(); err == nil {
		a.staticDir = filepath.Join(wd, "static")
	}
	return a
}

func (a *App) fail(w http.ResponseWriter, status int, detail string) {
	writeJSON(w, status, map[string]string{"detail": detail})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	b, err := json.Marshal(v)
	if err != nil {
		b = []byte(`{"detail":"服务异常"}`)
		status = 500
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(b)
}

func (a *App) setSecurityHeaders(w http.ResponseWriter) {
	h := w.Header()
	h.Set("Cache-Control", "no-store")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Security-Policy", "default-src 'self'; img-src 'self' data:; frame-ancestors 'none'; base-uri 'none'; form-action 'self'")
}

func (a *App) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	a.setSecurityHeaders(w)
	path := r.URL.Path
	if path == "/healthz" && (r.Method == http.MethodGet || r.Method == http.MethodHead) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		if a.svc.Healthy() {
			w.WriteHeader(200)
			if r.Method != http.MethodHead {
				_, _ = io.WriteString(w, "ok")
			}
		} else {
			w.WriteHeader(503)
			if r.Method != http.MethodHead {
				_, _ = io.WriteString(w, "failed")
			}
		}
		return
	}
	cookie, _ := r.Cookie(SessionCookie)
	token := ""
	if cookie != nil {
		token = cookie.Value
	}
	account := a.auth.Read(token)
	publicView := (r.Method == http.MethodGet || r.Method == http.MethodHead) &&
		(path == "/" || path == "/static/login.css" || path == "/static/login.js")
	publicLogin := r.Method == http.MethodPost && path == "/api/login"
	if account == nil && !(publicView || publicLogin) {
		a.fail(w, 401, "请先登录云递")
		return
	}
	if account != nil {
		r = r.WithContext(context.WithValue(r.Context(), appCtxKey{}, account))
	}
	switch {
	case path == "/":
		a.home(w, r)
	case strings.HasPrefix(path, "/static/"):
		a.static(w, r)
	case strings.HasPrefix(path, "/api/"):
		action := strings.TrimPrefix(path, "/api/")
		if strings.Contains(action, "/") || action == "" {
			a.fail(w, 404, "接口不存在")
			return
		}
		a.api(w, r, action)
	default:
		http.NotFound(w, r)
	}
}

func (a *App) home(w http.ResponseWriter, r *http.Request) {
	name := "login.html"
	if v, ok := r.Context().Value(appCtxKey{}).(*Account); ok && v != nil {
		name = "index.html"
	}
	b, err := os.ReadFile(filepath.Join(a.staticDir, name))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write(b)
}

func (a *App) static(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimPrefix(r.URL.Path, "/static/")
	// StaticFiles in Starlette rejects traversal; do the same here.
	if name == "" || strings.Contains(name, "..") || strings.ContainsAny(name, `\`) {
		http.NotFound(w, r)
		return
	}
	full := filepath.Join(a.staticDir, filepath.FromSlash(name))
	b, err := os.ReadFile(full)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	ext := strings.ToLower(filepath.Ext(name))
	switch ext {
	case ".js":
		w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
	case ".css":
		w.Header().Set("Content-Type", "text/css; charset=utf-8")
	case ".html":
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
	case ".svg":
		w.Header().Set("Content-Type", "image/svg+xml")
	case ".png":
		w.Header().Set("Content-Type", "image/png")
	default:
		if ct := mime.TypeByExtension(ext); ct != "" {
			w.Header().Set("Content-Type", ct)
		}
	}
	_, _ = w.Write(b)
}

type jsonFormError struct {
	status int
	detail string
}

func (e *jsonFormError) Error() string { return e.detail }

// readJSONForm mirrors server.json_form: X-Relay: 1 plus application/json.
func readJSONForm(r *http.Request, limit int) (map[string]any, *jsonFormError) {
	ct := r.Header.Get("Content-Type")
	if i := strings.IndexByte(ct, ';'); i >= 0 {
		ct = ct[:i]
	}
	ct = strings.ToLower(strings.TrimSpace(ct))
	if r.Header.Get("X-Relay") != "1" || ct != "application/json" {
		return nil, &jsonFormError{403, "请求格式错误"}
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, int64(limit)+1))
	if err != nil {
		return nil, &jsonFormError{400, "无法读取请求"}
	}
	if len(body) > limit {
		return nil, &jsonFormError{413, "请求内容过大"}
	}
	dec := json.NewDecoder(strings.NewReader(string(body)))
	dec.UseNumber()
	var data any
	if err := dec.Decode(&data); err != nil {
		return nil, &jsonFormError{400, "无法读取请求"}
	}
	m, ok := data.(map[string]any)
	if !ok {
		return nil, &jsonFormError{400, "参数错误"}
	}
	return m, nil
}

func (a *App) api(w http.ResponseWriter, r *http.Request, action string) {
	if action == "login" || action == "logout" || action == "admin" {
		a.adminAPI(w, r, action)
		return
	}
	if r.Method == http.MethodGet {
		switch action {
		case "routing":
			a.svc.mu.RLock()
			routes := a.svc.routes
			a.svc.mu.RUnlock()
			writeJSON(w, 200, routes)
		case "monitor":
			writeJSON(w, 200, a.svc.Monitor())
		case "proxy":
			writeJSON(w, 200, a.svc.proxyState())
		case "state":
			state := a.svc.State()
			if acct, ok := r.Context().Value(appCtxKey{}).(*Account); ok && acct != nil {
				state["admin_username"] = acct.Username
			}
			writeJSON(w, 200, state)
		default:
			a.fail(w, 404, "接口不存在")
		}
		return
	}
	data, invalid := readJSONForm(r, 65536)
	if invalid != nil {
		a.fail(w, invalid.status, invalid.detail)
		return
	}
	if strings.HasPrefix(action, "tg-") {
		a.telegram(w, r, action, data)
		return
	}
	if action == "proxy" {
		a.saveProxy(w, data)
		return
	}
	if action == "proxy-probe" {
		raw, isString := data["url"].(string)
		if len(data) != 1 || !isString {
			a.fail(w, 400, "代理检测参数错误")
			return
		}
		writeJSON(w, 200, probeProxy(raw))
		return
	}
	if action == "routing" {
		routes, err := CheckRoutes(data)
		if err != nil {
			a.fail(w, 400, err.Error())
			return
		}
		if err := a.svc.saveRoutes(routes); err != nil {
			a.fail(w, 500, "保存失败")
			return
		}
		writeJSON(w, 200, map[string]string{"message": "保存目录与分流规则已更新"})
		return
	}
	if action == "folders" {
		cid, _ := data["cid"].(string)
		if cid == "" {
			if _, exists := data["cid"]; !exists {
				cid = "0"
			}
		}
		offset := 0
		if v, ok := data["offset"]; ok {
			n, ok2 := jsonInt(v)
			if !ok2 {
				a.fail(w, 400, "目录 ID 或分页参数无效")
				return
			}
			offset = n
		}
		if !folderRe.MatchString(cid) || offset < 0 || offset > 10000000 {
			a.fail(w, 400, "目录 ID 或分页参数无效")
			return
		}
		drive := a.svc.driveValue()
		if drive == nil {
			a.fail(w, 400, "请先连接 115 网盘")
			return
		}
		page, err := drive.Folders(r.Context(), cid, offset)
		if err != nil {
			if _, ok := err.(*DriveError); ok {
				a.fail(w, 400, err.Error())
			} else {
				a.fail(w, 502, "读取目录失败，请稍后重试")
			}
			return
		}
		if a.svc.driveValue() != drive {
			a.fail(w, 409, "115 账号已切换，请重新选择目录")
			return
		}
		writeJSON(w, 200, page)
		return
	}
	for _, v := range data {
		switch v.(type) {
		case string, json.Number, float64, bool:
		default:
			a.fail(w, 400, "参数错误")
			return
		}
	}
	if action == "submit" {
		a.submit(w, r, data)
		return
	}
	a.svc.settingsLock.Lock()
	defer a.svc.settingsLock.Unlock()
	msg := ""
	switch action {
	case "drive":
		cookie := getStr(data, "cookie")
		client, err := NewDrive(cookie)
		if err != nil {
			a.fail(w, 400, safeErr(err))
			return
		}
		account, err := client.Account(r.Context())
		if err != nil {
			if _, ok := err.(*DriveError); ok {
				a.fail(w, 400, err.Error())
			} else {
				a.fail(w, 400, "115 验证失败，请检查网络和 Cookie")
			}
			return
		}
		if err := a.svc.remember(r.Context(), "drive", map[string]any{"cookie": cookie, "account": account}); err != nil {
			a.fail(w, 503, "加密存储不可用，请检查密钥和数据卷，未确认保存")
			return
		}
		a.svc.mu.Lock()
		a.svc.drive, a.svc.account = client, account
		a.svc.mu.Unlock()
		msg = "已连接 115"
	case "bot":
		owner := getStr(data, "owner")
		if !regexpLoginID(owner) {
			a.fail(w, 400, "请填写个人 Telegram 数字 ID")
			return
		}
		ownerN, _ := strconv.ParseInt(owner, 10, 64)
		token := getStr(data, "token")
		bot, err := NewBot(token, ownerN, a.svc.telegramProxy())
		if err != nil {
			a.fail(w, 400, "机器人验证失败，请检查 Token、网络代理和 Webhook 设置")
			return
		}
		name, err := bot.Check(r.Context())
		if err != nil {
			a.fail(w, 400, "机器人验证失败，请检查 Token、网络代理和 Webhook 设置")
			return
		}
		if err := a.svc.remember(r.Context(), "bot", map[string]any{"token": token, "owner": owner, "id": bot.botID}); err != nil {
			a.fail(w, 503, "加密存储不可用，请检查密钥和数据卷，未确认保存")
			return
		}
		a.svc.stopBot()
		a.svc.botConfig = &botCredentials{token, owner, bot.botID}
		a.svc.mu.Lock()
		a.svc.bot, a.svc.owner, a.svc.status, a.svc.botID = name, owner, "正在连接", bot.botID
		a.svc.mu.Unlock()
		a.svc.startListener(bot)
		msg = "机器人已连接"
	case "folder":
		folder := getStr(data, "folder")
		if !folderRe.MatchString(folder) {
			a.fail(w, 400, "请填写数字目录 ID，根目录为 0")
			return
		}
		a.svc.mu.RLock()
		distinct := map[string]bool{}
		for _, g := range []RouteGroup{a.svc.routes.Share, a.svc.routes.ED2K, a.svc.routes.Magnet} {
			distinct[g.Folder] = true
		}
		a.svc.mu.RUnlock()
		if len(distinct) > 1 {
			a.fail(w, 409, "已设置不同的默认目录，请刷新后分别编辑")
			return
		}
		a.svc.mu.RLock()
		cur := a.svc.routes
		a.svc.mu.RUnlock()
		next := Routes{Share: RouteGroup{Folder: folder, Rules: cur.Share.Rules}, ED2K: RouteGroup{Folder: folder, Rules: cur.ED2K.Rules}, Magnet: RouteGroup{Folder: folder, Rules: cur.Magnet.Rules}}
		if err := a.svc.saveRoutes(next); err != nil {
			a.fail(w, 500, "保存失败")
			return
		}
		msg = "保存目录已更新"
	case "disconnect":
		service := getStr(data, "service")
		if service == "bot" {
			if err := a.svc.forget("bot"); err != nil {
				a.fail(w, 503, "未能删除 Bot 存档，请检查加密存储")
				return
			}
			a.svc.botConfig = nil
			a.svc.stopBot()
		} else if service == "drive" {
			_ = a.svc.forget("drive")
			a.svc.mu.Lock()
			a.svc.drive, a.svc.account = nil, ""
			a.svc.mu.Unlock()
		} else {
			a.fail(w, 400, "服务不存在")
			return
		}
		msg = "已断开连接"
	default:
		a.fail(w, 404, "接口不存在")
		return
	}
	writeJSON(w, 200, map[string]string{"message": msg})
}

func safeErr(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

func getStr(data map[string]any, key string) string {
	v, ok := data[key]
	if !ok || v == nil {
		return ""
	}
	switch x := v.(type) {
	case string:
		return strings.TrimSpace(x)
	case json.Number:
		return x.String()
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	case bool:
		if x {
			return "True"
		}
		return "False"
	}
	return ""
}

func jsonInt(v any) (int, bool) {
	switch x := v.(type) {
	case json.Number:
		n, err := strconv.Atoi(x.String())
		return n, err == nil
	case float64:
		return int(x), true
	case int:
		return x, true
	}
	return 0, false
}

func regexpLoginID(s string) bool {
	if s == "" || s[0] < '1' || s[0] > '9' || len(s) > 19 {
		return false
	}
	for _, c := range s {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

func (a *App) submit(w http.ResponseWriter, r *http.Request, data map[string]any) {
	drive := a.svc.driveValue()
	if drive == nil {
		a.fail(w, 400, "请先连接 115")
		return
	}
	links, warning := ResolveLinks(getStr(data, "text"), a.svc.telegramProxy())
	if a.svc.driveValue() != drive {
		a.fail(w, 409, "解析期间 115 连接已变更，请重新提交")
		return
	}
	if len(links) == 0 {
		if warning != "" {
			a.fail(w, 400, warning)
		} else {
			a.fail(w, 400, "未识别到 115 分享、磁力链、ED2K 或 Telegraph 链接")
		}
		return
	}
	if len(links) > 30 {
		a.fail(w, 400, "一次最多提交 30 条链接")
		return
	}
	if len(a.svc.queue)+len(links) > cap(a.svc.queue) {
		a.fail(w, 429, "队列繁忙，请稍后重试")
		return
	}
	for _, link := range links {
		a.svc.enqueue(link, "web")
	}
	writeJSON(w, 200, map[string]string{"message": "已加入队列，共 " + strconv.Itoa(len(links)) + " 条。" + warning})
}

// ----- admin auth endpoints -----

func peerHost(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err == nil {
		return host
	}
	return r.RemoteAddr
}

func (a *App) signedIn(w http.ResponseWriter, r *http.Request, account *Account, message string) {
	a.auth.Close(cookieToken(r))
	token := a.auth.Open(account)
	secure := a.secureCookie || r.TLS != nil
	securePart := ""
	if secure {
		securePart = "; Secure"
	}
	w.Header().Add("Set-Cookie", fmt.Sprintf("%s=%s; HttpOnly; Max-Age=%d; Path=/; SameSite=strict%s", SessionCookie, token, SessionSeconds, securePart))
	writeJSON(w, 200, map[string]string{"message": message, "username": account.Username})
}

func cookieToken(r *http.Request) string {
	c, err := r.Cookie(SessionCookie)
	if err != nil {
		return ""
	}
	return c.Value
}

func (a *App) adminAPI(w http.ResponseWriter, r *http.Request, action string) {
	ctx := r.Context()
	acct, _ := ctx.Value(appCtxKey{}).(*Account)
	if r.Method == http.MethodGet {
		if action == "admin" {
			writeJSON(w, 200, map[string]string{"username": acct.Username})
			return
		}
		a.fail(w, 404, "接口不存在")
		return
	}
	data, invalid := readJSONForm(r, 8192)
	if invalid != nil {
		a.fail(w, invalid.status, invalid.detail)
		return
	}
	peer := peerHost(r)
	switch action {
	case "login":
		account, err := a.auth.Verify(ctx, getStr(data, "username"), getStr(data, "password"), peer)
		if err != nil {
			if isRateLimited(err) {
				w.Header().Set("Retry-After", "60")
				a.fail(w, 429, "尝试次数过多，请稍后再试")
				return
			}
			a.fail(w, 400, "登录失败")
			return
		}
		if account == nil {
			a.fail(w, 401, "用户名或密码不正确")
			return
		}
		a.signedIn(w, r, account, "登录成功")
		return
	case "logout":
		a.auth.Close(cookieToken(r))
		secure := a.secureCookie || r.TLS != nil
		securePart := ""
		if secure {
			securePart = "; Secure"
		}
		w.Header().Add("Set-Cookie", fmt.Sprintf("%s=; expires=Thu, 01 Jan 1970 00:00:00 GMT; Max-Age=0; Path=/; HttpOnly; SameSite=strict%s", SessionCookie, securePart))
		writeJSON(w, 200, map[string]string{"message": "已退出登录"})
		return
	}
	changed, err := a.auth.Change(ctx, acct, getStr(data, "username"), getStr(data, "current_password"), getStr(data, "new_password"), peer)
	if err != nil {
		if isRateLimited(err) {
			w.Header().Set("Retry-After", "60")
			a.fail(w, 429, "尝试次数过多，请稍后再试")
			return
		}
		a.fail(w, 400, err.Error())
		return
	}
	if changed == nil {
		a.fail(w, 403, "当前密码不正确或账号已更新")
		return
	}
	a.signedIn(w, r, changed, "管理员账号已更新")
}

func isRateLimited(err error) bool {
	var rl *RateLimited
	return errors.As(err, &rl)
}
