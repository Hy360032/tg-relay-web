package main

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gotd/td/session"
	"github.com/gotd/td/telegram"
	"github.com/gotd/td/telegram/auth"
	"github.com/gotd/td/telegram/auth/qrlogin"
	"github.com/gotd/td/telegram/dcs"
	"github.com/gotd/td/telegram/updates"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"
	"github.com/skip2/go-qrcode"
)

func isPasswordAuthNeeded(err error) bool {
	return errors.Is(err, auth.ErrPasswordAuthNeeded) || tgerr.Is(err, "SESSION_PASSWORD_NEEDED")
}

func isPasswordInvalid(err error) bool {
	return errors.Is(err, auth.ErrPasswordInvalid) || tgerr.Is(err, "PASSWORD_HASH_INVALID")
}

type LoginError struct{ Msg string }

func (e *LoginError) Error() string { return e.Msg }

type DialogInfo struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type LoginState struct {
	Phase   string       `json:"phase"`
	Message string       `json:"message"`
	Account string       `json:"account"`
	QR      string       `json:"qr"`
	Dialogs []DialogInfo `json:"dialogs"`
}

type loginSessionStore struct {
	mu   sync.Mutex
	data []byte
}

func (s *loginSessionStore) LoadSession(ctx context.Context) ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.data) == 0 {
		return nil, session.ErrNotFound
	}
	return append([]byte{}, s.data...), nil
}

func (s *loginSessionStore) StoreSession(ctx context.Context, data []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.data = append([]byte{}, data...)
	return nil
}

var phoneRe = regexp.MustCompile(`^\+[1-9][0-9]{5,14}$`)
var apiIDRe = regexp.MustCompile(`^[1-9][0-9]{0,9}$`)
var apiHashRe = regexp.MustCompile(`^[a-fA-F0-9]{32}$`)
var accountIDRe = regexp.MustCompile(`^[1-9][0-9]{0,18}$`)
var codeRe = regexp.MustCompile(`^[0-9]{4,10}$`)

type parsedProxy struct {
	scheme string
	addr   string
	user   string
	pass   string
}

func parseTGProxy(raw string) (*parsedProxy, error) {
	if raw == "" {
		return nil, nil
	}
	invalid := &LoginError{Msg: "请检查 Telegram 代理地址，仅支持 HTTP 或 SOCKS5 并需指定端口"}
	if len(raw) > 2048 {
		return nil, invalid
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "socks5") || u.Hostname() == "" || (u.Path != "" && u.Path != "/") || u.ForceQuery || u.RawQuery != "" || strings.Contains(raw, "#") {
		return nil, invalid
	}
	port, err := strconv.ParseUint(u.Port(), 10, 16)
	if err != nil || port == 0 {
		return nil, invalid
	}
	user, pass := "", ""
	if u.User != nil {
		user = u.User.Username()
		pass, _ = u.User.Password()
		if user == "" || (u.Scheme == "socks5" && (len(user) > 255 || len(pass) > 255)) {
			return nil, invalid
		}
	}
	return &parsedProxy{scheme: u.Scheme, addr: net.JoinHostPort(u.Hostname(), u.Port()), user: user, pass: pass}, nil
}

type Login struct {
	proxy      string
	onMessages func(*TGClientImpl, []*TGMessage)
	onSession  func(map[string]any) error

	mu              sync.Mutex
	state           LoginState
	client          *TGClientImpl
	cancel          context.CancelFunc
	done            chan struct{}
	answerCh        chan string
	resultCh        chan bool
	logoutRequested bool
	restoring       bool
	archive         *savedLogin // Last usable session, also when the vault is disabled.
}

func NewLogin(proxy string, onMessages func(*TGClientImpl, []*TGMessage)) *Login {
	return &Login{proxy: proxy, onMessages: onMessages, state: LoginState{Phase: "idle", Message: "未登录", Dialogs: []DialogInfo{}}}
}

func (l *Login) State() LoginState {
	l.mu.Lock()
	defer l.mu.Unlock()
	st := l.state
	st.Dialogs = append([]DialogInfo{}, l.state.Dialogs...)
	return st
}

func (l *Login) setState(phase, message string) {
	l.mu.Lock()
	l.state.Phase, l.state.Message = phase, message
	l.state.Account, l.state.QR, l.state.Dialogs = "", "", []DialogInfo{}
	l.mu.Unlock()
}

func (l *Login) setError(message string) {
	l.mu.Lock()
	l.state = LoginState{Phase: "error", Message: message, Account: "", QR: "", Dialogs: []DialogInfo{}}
	l.mu.Unlock()
}

func (l *Login) Client() *TGClientImpl {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.client
}

func (l *Login) taskRunningLocked() bool {
	if l.done == nil {
		return false
	}
	select {
	case <-l.done:
		return false
	default:
		return true
	}
}

func normalizePhone(p string) string {
	return strings.Map(func(r rune) rune {
		if r == ' ' || r == '(' || r == ')' || r == '-' {
			return -1
		}
		return r
	}, p)
}

func validAPI(apiID, apiHash string) bool {
	if !apiIDRe.MatchString(apiID) {
		return false
	}
	n, err := strconv.Atoi(apiID)
	return err == nil && n < 1<<31 && apiHashRe.MatchString(apiHash)
}

// Start begins a fresh login (phone or QR).
func (l *Login) Start(apiID, apiHash string, phone *string) error {
	if !validAPI(apiID, apiHash) {
		return &LoginError{Msg: "请检查 API ID 和 32 位 API Hash"}
	}
	var ph string
	hasPhone := phone != nil
	if hasPhone {
		ph = normalizePhone(*phone)
		if !phoneRe.MatchString(ph) {
			return &LoginError{Msg: "请输入带 + 和国际区号的手机号"}
		}
	}
	l.mu.Lock()
	if _, err := parseTGProxy(l.proxy); err != nil {
		l.mu.Unlock()
		return err
	}
	if l.taskRunningLocked() {
		l.mu.Unlock()
		return &LoginError{Msg: "请先断开当前 Telegram 账号再重新登录"}
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	l.cancel, l.done = cancel, done
	l.logoutRequested = false
	l.restoring = false
	l.state = LoginState{Phase: "connecting", Message: "正在连接 Telegram", Dialogs: []DialogInfo{}}
	l.mu.Unlock()
	go l.runFlow(ctx, done, apiID, apiHash, ph, hasPhone, nil)
	return nil
}

type savedLogin struct {
	apiID, apiHash, account, session string
}

// Restore begins restoring a saved Telegram session.
func (l *Login) Restore(data map[string]any) error {
	account, ok := data["account"].(string)
	if !ok || !accountIDRe.MatchString(account) {
		return &LoginError{Msg: "Telegram 存档无效，请重新登录"}
	}
	sess, ok := data["session"].(string)
	if !ok || len(sess) < 1 || len(sess) > 512 {
		return &LoginError{Msg: "Telegram 存档无效，请重新登录"}
	}
	apiID, _ := data["api_id"].(string)
	apiHash, _ := data["api_hash"].(string)
	if !validAPI(apiID, apiHash) {
		return &LoginError{Msg: "请检查 API ID 和 32 位 API Hash"}
	}
	if _, err := session.TelethonSession(sess); err != nil {
		return &LoginError{Msg: "Telegram 存档无效，请重新登录"}
	}
	l.mu.Lock()
	if _, err := parseTGProxy(l.proxy); err != nil {
		l.mu.Unlock()
		return err
	}
	if l.taskRunningLocked() {
		l.mu.Unlock()
		return &LoginError{Msg: "请先断开当前 Telegram 账号再重新登录"}
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	l.cancel, l.done = cancel, done
	l.logoutRequested = false
	l.restoring = true
	l.state = LoginState{Phase: "connecting", Message: "正在恢复 Telegram 会话", Dialogs: []DialogInfo{}}
	l.mu.Unlock()
	go l.runFlow(ctx, done, apiID, apiHash, "", false, &savedLogin{apiID: apiID, apiHash: apiHash, account: account, session: sess})
	return nil
}

func (l *Login) setProxy(raw string) {
	l.mu.Lock()
	l.proxy = raw
	l.mu.Unlock()
}

func (l *Login) archivedSession() map[string]any {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.archive == nil {
		return nil
	}
	return l.archive.record()
}

func (s savedLogin) record() map[string]any {
	return map[string]any{"api_id": s.apiID, "api_hash": s.apiHash, "account": s.account, "session": s.session}
}

// Called under the service's Telegram settings lock. Wait for the old
// transport and update manager to finish before a replacement reads their state.
func (l *Login) pauseForProxy() error {
	l.mu.Lock()
	if !l.taskRunningLocked() {
		l.mu.Unlock()
		return nil
	}
	if !l.restoring && (l.state.Phase != "ready" || l.archive == nil) {
		l.mu.Unlock()
		return errProxyBusy
	}
	l.logoutRequested = false
	l.state = LoginState{Phase: "idle", Message: "未登录", Dialogs: []DialogInfo{}}
	cancel, done := l.cancel, l.done
	l.mu.Unlock()
	cancel()
	timer := time.NewTimer(8 * time.Second)
	defer timer.Stop()
	select {
	case <-done:
		return nil
	case <-timer.C:
		return errProxyBusy
	}
}

func (l *Login) Code(value string) error {
	if !codeRe.MatchString(value) {
		return &LoginError{Msg: "请输入 Telegram 发来的数字验证码"}
	}
	return l.answer("code", value)
}

func (l *Login) Password(value string) error {
	if value == "" || len([]rune(value)) > 1024 {
		return &LoginError{Msg: "请输入两步验证密码"}
	}
	return l.answer("password", value)
}

func (l *Login) answer(kind, value string) error {
	l.mu.Lock()
	if l.state.Phase != kind || l.answerCh == nil || l.resultCh == nil {
		l.mu.Unlock()
		return &LoginError{Msg: "当前登录步骤已变化，请刷新后重试"}
	}
	ch, res, done := l.answerCh, l.resultCh, l.done
	l.mu.Unlock()
	select {
	case ch <- value:
	case <-done:
		return &LoginError{Msg: "本次登录已结束"}
	}
	select {
	case ok := <-res:
		if ok {
			return nil
		}
		l.mu.Lock()
		msg := l.state.Message
		l.mu.Unlock()
		return &LoginError{Msg: msg}
	case <-done:
		return &LoginError{Msg: "本次登录已结束"}
	}
}

func (l *Login) ask(ctx context.Context, kind, hint string) (string, bool) {
	ch := make(chan string, 1)
	res := make(chan bool, 1)
	l.mu.Lock()
	l.answerCh, l.resultCh = ch, res
	l.state.Phase, l.state.Message = kind, hint
	l.state.Account, l.state.QR = "", ""
	l.state.Dialogs = []DialogInfo{}
	l.mu.Unlock()
	select {
	case v := <-ch:
		return v, true
	case <-ctx.Done():
		return "", false
	}
}

func (l *Login) reply(ok bool) {
	l.mu.Lock()
	ch := l.resultCh
	l.mu.Unlock()
	if ch != nil {
		select {
		case ch <- ok:
		default:
		}
	}
}

// ---- flow ----

type flowError struct{ msg string }

func (e *flowError) Error() string { return e.msg }

func (l *Login) runFlow(ctx context.Context, done chan struct{}, apiID, apiHash, phone string, hasPhone bool, saved *savedLogin) {
	defer close(done)
	store := &loginSessionStore{}
	if saved != nil {
		data, err := session.TelethonSession(saved.session)
		if err != nil {
			l.setError("Telegram 存档无效，请重新登录")
			return
		}
		b, _ := json.Marshal(struct {
			Version int
			Data    *session.Data
		}{1, data})
		_ = store.StoreSession(context.Background(), b)
	}
	disp := tg.NewUpdateDispatcher()
	updatesFile := getenv("RELAY_UPDATES_FILE", "")
	if updatesFile == "" {
		updatesFile = filepath.Join(filepath.Dir(getenv("DATABASE", "tasks.db")), "updates.json")
	}
	updateStorage := updates.NewFileStorage(updatesFile)
	updateManager := updates.New(updates.Config{
		Handler:          disp,
		Storage:          updateStorage,
		AccessHasher:     updateStorage,
		UserAccessHasher: updateStorage,
	})
	opts := telegram.Options{SessionStorage: store, UpdateHandler: updateManager}
	l.mu.Lock()
	rawProxy := l.proxy
	l.mu.Unlock()
	pp, proxyErr := parseTGProxy(rawProxy)
	if proxyErr != nil {
		l.setError(proxyErr.Error())
		return
	}
	if pp != nil {
		dial, e := proxyDialFunc(pp)
		if e != nil {
			l.setError("请检查 Telegram 代理地址，仅支持 HTTP 或 SOCKS5 并需指定端口")
			return
		}
		opts.Resolver = dcs.Plain(dcs.PlainOptions{Dial: dial})
	}
	appID, _ := strconv.Atoi(apiID)
	client := telegram.NewClient(appID, apiHash, opts)
	wrap := newTGClientImpl(client)
	l.mu.Lock()
	l.client = wrap
	l.mu.Unlock()
	var selfID atomic.Int64
	disp.OnNewMessage(func(c context.Context, e tg.Entities, u *tg.UpdateNewMessage) error {
		if m, ok := u.Message.(*tg.Message); ok {
			l.incoming(wrap, m, selfID.Load())
		}
		return nil
	})
	disp.OnNewChannelMessage(func(c context.Context, e tg.Entities, u *tg.UpdateNewChannelMessage) error {
		if m, ok := u.Message.(*tg.Message); ok {
			l.incoming(wrap, m, selfID.Load())
		}
		return nil
	})
	stopRequested := false
	err := client.Run(ctx, func(cc context.Context) error {
		var user *tg.User
		var err error
		if saved != nil {
			user, err = client.Self(cc)
			if err != nil {
				return &flowError{msg: loginErrorText(err)}
			}
			if user == nil {
				return &flowError{msg: "Telegram 会话已失效，请重新登录"}
			}
			if strconv.FormatInt(user.ID, 10) != saved.account || user.Bot {
				return &flowError{msg: "Telegram 账号与存档不匹配，已停止恢复，请重新登录"}
			}
		} else if hasPhone {
			authCtx, cancel := context.WithTimeout(cc, 180*time.Second)
			defer cancel()
			sent, err := client.Auth().SendCode(authCtx, phone, auth.SendCodeOptions{})
			if err != nil {
				return &flowError{msg: loginErrorText(err)}
			}
			var hash string
			hint := "请检查已登录设备上的 Telegram 消息或手机短信"
			switch s := sent.(type) {
			case *tg.AuthSentCode:
				hash = s.PhoneCodeHash
				switch s.Type.(type) {
				case *tg.AuthSentCodeTypeApp:
					hint = "请在已登录设备的 Telegram 消息中查看验证码"
				case *tg.AuthSentCodeTypeSMS:
					hint = "请查看手机短信中的验证码"
				case *tg.AuthSentCodeTypeCall:
					hint = "请接听 Telegram 电话获取验证码"
				case *tg.AuthSentCodeTypeEmailCode:
					hint = "请查看 Telegram 发往登录邮箱的验证码"
				}
			case *tg.AuthSentCodeSuccess:
				// already authorized
				user, _ = client.Self(cc)
			default:
				return &flowError{msg: "Telegram 连接异常，请检查网络、代理和 API 设置"}
			}
			if user == nil {
				for {
					code, ok := l.ask(authCtx, "code", hint)
					if !ok {
						return &flowError{msg: "Telegram 登录或读取频道超时，请重新登录"}
					}
					l.setState("connecting", "正在验证登录码")
					a, e := client.Auth().SignIn(authCtx, phone, code, hash)
					if e != nil {
						if tgerr.Is(e, "PHONE_CODE_INVALID") {
							hint = "验证码不正确，请重新输入最新收到的验证码"
							l.reply(false)
							continue
						}
						if isPasswordAuthNeeded(e) {
							l.reply(true)
							user, e = l.twoFactor(authCtx, client)
							if e != nil {
								return e
							}
							break
						}
						l.reply(false)
						return &flowError{msg: loginErrorText(e)}
					}
					l.reply(true)
					if a != nil && a.User != nil {
						if uu, ok := a.User.(*tg.User); ok {
							user = uu
						}
					}
					break
				}
			}
		} else {
			loggedIn := qrlogin.OnLoginToken(disp)
			authCtx, cancel := context.WithTimeout(cc, 180*time.Second)
			defer cancel()
			a, e := client.QR().Auth(authCtx, loggedIn, func(c context.Context, token qrlogin.Token) error {
				png, e := qrcode.Encode(token.URL(), qrcode.Medium, 256)
				if e != nil {
					return e
				}
				l.mu.Lock()
				l.state.Phase, l.state.Message = "qr", "请在 Telegram「设置 → 设备」中扫码登录"
				l.state.QR = "data:image/png;base64," + base64.StdEncoding.EncodeToString(png)
				l.state.Account = ""
				l.state.Dialogs = []DialogInfo{}
				l.mu.Unlock()
				return nil
			})
			if e != nil {
				if isPasswordAuthNeeded(e) {
					user, e = l.twoFactor(authCtx, client)
					if e != nil {
						return e
					}
				} else {
					return &flowError{msg: loginErrorText(e)}
				}
			} else if a != nil && a.User != nil {
				if uu, ok := a.User.(*tg.User); ok {
					user = uu
				}
			}
			if user == nil {
				user, e = client.Self(cc)
				if e != nil {
					return &flowError{msg: loginErrorText(e)}
				}
			}
		}
		if user == nil {
			user, err = client.Self(cc)
			if err != nil || user == nil {
				return &flowError{msg: "Telegram 会话已失效，请重新登录"}
			}
		}
		selfID.Store(user.ID)
		l.setState("connecting", "登录成功，正在读取频道和群组")
		dctx, dcancel := context.WithTimeout(cc, 90*time.Second)
		dialogs, dErr := wrap.GetDialogs(dctx)
		dcancel()
		if dErr != nil {
			return &flowError{msg: "Telegram 登录或读取频道超时，请重新登录"}
		}
		wrap.rs.AdoptDialogs(dialogs)
		for _, d := range dialogs {
			if d.IsChannel && d.Pts > 0 {
				channelID := -d.ID - 1000000000000
				_ = updateManager.TrackChannel(cc, channelID, d.AccessHash, d.Pts)
			}
		}
		infos := make([]DialogInfo, 0)
		for _, d := range dialogs {
			if d.IsChannel || d.IsGroup {
				infos = append(infos, DialogInfo{ID: strconv.FormatInt(d.ID, 10), Name: d.Name})
			}
		}
		if cc.Err() != nil {
			return cc.Err()
		}
		archive := savedLogin{apiID: apiID, apiHash: apiHash, account: strconv.FormatInt(user.ID, 10)}
		if sd, e := (&session.Loader{Storage: store}).Load(cc); e == nil {
			archive.session = encodeTelethonString(sd)
		}
		if archive.session == "" && saved != nil {
			archive.session = saved.session
		}
		if l.onSession != nil {
			if archive.session == "" || l.onSession(archive.record()) != nil {
				return &flowError{msg: "Telegram 会话保存失败，请检查持久化设置后重试"}
			}
		}
		l.mu.Lock()
		if archive.session != "" && !l.logoutRequested {
			l.archive = &archive
		}
		if l.state.Phase != "idle" && cc.Err() == nil {
			l.state = LoginState{Phase: "ready", Message: "已登录", Account: archive.account, Dialogs: infos}
		}
		l.mu.Unlock()
		mgrCtx, mgrCancel := context.WithCancel(cc)
		mgrDone := make(chan error, 1)
		go func() {
			mgrDone <- updateManager.Run(mgrCtx, client.API(), user.ID, updates.AuthOptions{IsBot: user.Bot})
		}()
		var managerErr error
		select {
		case <-cc.Done():
			mgrCancel()
			<-mgrDone
		case <-client.Done():
			mgrCancel()
			<-mgrDone
		case managerErr = <-mgrDone:
		}
		mgrCancel()
		l.mu.Lock()
		doLogout := l.logoutRequested
		l.mu.Unlock()
		if doLogout {
			lctx, lcancel := context.WithTimeout(context.Background(), 8*time.Second)
			_, _ = client.LogOut(lctx)
			lcancel()
		}
		if managerErr != nil && !errors.Is(managerErr, context.Canceled) && cc.Err() == nil {
			return &flowError{msg: loginErrorText(managerErr)}
		}
		return &flowError{msg: "Telegram 连接已断开，请重新登录"}
	})
	l.mu.Lock()
	stopRequested = l.logoutRequested
	phase := l.state.Phase
	if l.client == wrap {
		l.client = nil
		l.answerCh, l.resultCh = nil, nil
	}
	l.mu.Unlock()
	_ = stopRequested
	if stopRequested {
		// The caller asked to stop: try to revoke at Telegram from a live connection context.
	}
	if phase != "idle" {
		if err != nil {
			var fe *flowError
			if errors.As(err, &fe) {
				if fe.msg == "Telegram 连接已断开，请重新登录" && stopRequested {
					// stopping; state already idle
				} else {
					l.setError(fe.msg)
				}
			} else {
				l.setError(loginErrorText(err))
			}
		}
	}
	// A replacement flow may already own l.client: never clear it here.
}

func (l *Login) twoFactor(ctx context.Context, client *telegram.Client) (*tg.User, error) {
	message := "请继续输入 Telegram 两步验证密码"
	for {
		value, ok := l.ask(ctx, "password", message)
		if !ok {
			return nil, &flowError{msg: "Telegram 登录或读取频道超时，请重新登录"}
		}
		l.setState("connecting", "正在验证密码")
		a, err := client.Auth().Password(ctx, value)
		if err != nil {
			if isPasswordInvalid(err) {
				message = "两步验证密码不正确，请重试"
				l.reply(false)
				continue
			}
			l.reply(false)
			return nil, &flowError{msg: loginErrorText(err)}
		}
		l.reply(true)
		if a != nil && a.User != nil {
			if u, ok := a.User.(*tg.User); ok {
				return u, nil
			}
		}
		if u, e := client.Self(ctx); e == nil && u != nil {
			return u, nil
		}
		return nil, &flowError{msg: "Telegram 连接异常，请检查网络、代理和 API 设置"}
	}
}

func loginErrorText(err error) string {
	if err == nil {
		return "Telegram 连接异常，请检查网络、代理和 API 设置"
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "Telegram 登录或读取频道超时，请重新登录"
	}
	if d, ok := tgerr.AsFloodWait(err); ok {
		return fmt.Sprintf("Telegram 限流，请等待 %d 秒后再试", int(d.Seconds()))
	}
	pairs := [][2]string{
		{"PHONE_NUMBER_INVALID", "手机号无效，请检查国际区号和号码"},
		{"PHONE_NUMBER_BANNED", "该手机号已被 Telegram 限制登录"},
		{"PHONE_NUMBER_UNOCCUPIED", "该号码尚未注册 Telegram，请先在官方客户端注册"},
		{"PHONE_NUMBER_FLOOD", "Telegram 暂时无法发送验证码，请稍后重试或使用扫码登录"},
		{"SEND_CODE_UNAVAILABLE", "Telegram 暂时无法发送验证码，请稍后重试或使用扫码登录"},
		{"PHONE_CODE_EXPIRED", "验证码已过期，请重新获取验证码"},
		{"PHONE_CODE_HASH_EMPTY", "验证码已过期，请重新获取验证码"},
		{"API_ID_INVALID", "Telegram API ID 或 API Hash 无效"},
		{"UNAUTHORIZED", "Telegram 会话已失效，请重新登录"},
		{"AUTH_KEY_DUPLICATED", "Telegram 会话已失效，请重新登录"},
		{"AUTH_KEY_UNREGISTERED", "Telegram 会话已失效，请重新登录"},
		{"AUTH_KEY_INVALID", "Telegram 会话已失效，请重新登录"},
		{"AUTH_KEY_NOT_FOUND", "Telegram 暂时无法验证会话，请稍后重试或重新登录"},
	}
	for _, p := range pairs {
		if tgerr.Is(err, p[0]) {
			return p[1]
		}
	}
	return "Telegram 连接异常，请检查网络、代理和 API 设置"
}

func encodeTelethonString(d *session.Data) string {
	host, ps, err := net.SplitHostPort(d.Addr)
	if err != nil {
		return ""
	}
	portN, err := strconv.Atoi(ps)
	if err != nil || portN <= 0 || portN > 65535 {
		return ""
	}
	ip := net.ParseIP(host)
	if ip == nil || len(d.AuthKey) != 256 || d.DC <= 0 || d.DC > 255 {
		return ""
	}
	ipb := ip.To4()
	if ipb == nil {
		ipb = ip.To16()
	}
	if len(ipb) != 4 && len(ipb) != 16 {
		return ""
	}
	buf := make([]byte, 0, 1+len(ipb)+2+256)
	buf = append(buf, byte(d.DC))
	buf = append(buf, ipb...)
	var p [2]byte
	binary.BigEndian.PutUint16(p[:], uint16(portN))
	buf = append(buf, p[:]...)
	buf = append(buf, d.AuthKey...)
	return "1" + base64.URLEncoding.EncodeToString(buf)
}

func (l *Login) incoming(wrap *TGClientImpl, m *tg.Message, selfID int64) {
	l.mu.Lock()
	if l.client != wrap || l.state.Phase != "ready" {
		l.mu.Unlock()
		return
	}
	l.mu.Unlock()
	if m.Out {
		return
	}
	mm := tgMessageFromGotd(m)
	if mm.SenderID == selfID {
		return
	}
	if m.GroupedID == 0 {
		l.deliver(wrap, []*TGMessage{mm})
		return
	}
	// Album: collect messages sharing grouped_id briefly.
	albumMu.Lock()
	key := fmt.Sprintf("%d:%d", mm.ChatID, m.GroupedID)
	albumBuf[key] = append(albumBuf[key], mm)
	if albumBuf[key] != nil && len(albumBuf[key]) == 1 {
		time.AfterFunc(600*time.Millisecond, func() {
			albumMu.Lock()
			msgs := albumBuf[key]
			delete(albumBuf, key)
			albumMu.Unlock()
			if len(msgs) > 0 {
				l.deliver(wrap, msgs)
			}
		})
	}
	albumMu.Unlock()
}

var albumMu sync.Mutex
var albumBuf = map[string][]*TGMessage{}

func (l *Login) deliver(wrap *TGClientImpl, msgs []*TGMessage) {
	l.mu.Lock()
	if l.client != wrap || l.state.Phase != "ready" {
		l.mu.Unlock()
		return
	}
	l.mu.Unlock()
	for _, m := range msgs {
		if m.Out {
			return
		}
	}
	if l.onMessages != nil {
		func() {
			defer func() {
				if recover() != nil {
					l.mu.Lock()
					if l.client == wrap && l.state.Phase == "ready" {
						l.state.Message = "已登录，最近一条消息处理失败，请检查转发设置"
					}
					l.mu.Unlock()
				}
			}()
			l.onMessages(wrap, msgs)
		}()
	}
}

func (l *Login) Close() error { return l.stop(true) }
func (l *Login) Shutdown()    { _ = l.stop(false) }

func (l *Login) stop(logout bool) error {
	l.mu.Lock()
	l.logoutRequested = logout
	if logout {
		l.archive = nil
	}
	done := l.done
	cancel := l.cancel
	client := l.client
	if l.state.Phase != "idle" {
		l.state = LoginState{Phase: "idle", Message: "未登录", Dialogs: []DialogInfo{}}
	}
	l.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if done != nil {
		select {
		case <-done:
		case <-time.After(8 * time.Second):
		}
	}
	if client != nil {
		ctx, c := context.WithTimeout(context.Background(), 8*time.Second)
		if logout {
			_, _ = client.cl.LogOut(ctx)
		}
		c()
	}
	return nil
}
