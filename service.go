package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

const AppVersion = "1.0.4"

var appCommit = ""

var kindNames = []string{"share", "ed2k", "magnet"}

type RouteRule struct {
	Keyword string `json:"keyword"`
	Folder  string `json:"folder"`
}

type RouteGroup struct {
	Folder string      `json:"folder"`
	Rules  []RouteRule `json:"rules"`
}

type Routes struct {
	Share  RouteGroup `json:"share"`
	ED2K   RouteGroup `json:"ed2k"`
	Magnet RouteGroup `json:"magnet"`
}

var folderRe = regexp.MustCompile(`^(0|[1-9][0-9]{0,19})$`)
var idRe = regexp.MustCompile(`^[0-9]+$`)

func validFolder(v any) (string, bool) {
	s, ok := v.(string)
	if !ok || !folderRe.MatchString(s) {
		return "", false
	}
	return s, true
}

// CheckRoutes validates the payload submitted by the routing editor.
func CheckRoutes(payload any) (Routes, error) {
	m, ok := payload.(map[string]any)
	if !ok || len(m) != 3 {
		return Routes{}, errors.New("请完整提交三类保存目录")
	}
	for _, k := range kindNames {
		if _, ok := m[k]; !ok {
			return Routes{}, errors.New("请完整提交三类保存目录")
		}
	}
	var out Routes
	groups := map[string]*RouteGroup{"share": &out.Share, "ed2k": &out.ED2K, "magnet": &out.Magnet}
	for _, kind := range kindNames {
		group, ok := m[kind].(map[string]any)
		if !ok {
			return Routes{}, errors.New("请完整提交三类保存目录")
		}
		folder, ok := validFolder(group["folder"])
		if !ok {
			return Routes{}, errors.New("默认目录 ID 应为数字，根目录填 0")
		}
		rows, ok := group["rules"].([]any)
		if !ok || len(rows) > 100 {
			return Routes{}, errors.New("每类最多 100 条规则")
		}
		rules := make([]RouteRule, 0, len(rows))
		seen := map[string]bool{}
		for _, raw := range rows {
			row, ok := raw.(map[string]any)
			if !ok {
				return Routes{}, errors.New("请填写有效的分流目录 ID")
			}
			f, ok := validFolder(row["folder"])
			if !ok {
				return Routes{}, errors.New("请填写有效的分流目录 ID")
			}
			kw, ok := row["keyword"].(string)
			if !ok {
				return Routes{}, errors.New("关键词需为 1 至 100 个可见字符")
			}
			trimmed := strings.TrimSpace(kw)
			if n := len([]rune(trimmed)); n < 1 || n > 100 || !isPrintableString(trimmed) {
				return Routes{}, errors.New("关键词需为 1 至 100 个可见字符")
			}
			key := strings.ToLower(trimmed)
			if seen[key] {
				return Routes{}, errors.New("同一类的关键词不能重复")
			}
			seen[key] = true
			rules = append(rules, RouteRule{Keyword: trimmed, Folder: f})
		}
		groups[kind].Folder = folder
		groups[kind].Rules = rules
	}
	return out, nil
}

func isPrintableString(s string) bool {
	for _, r := range s {
		if r == ' ' {
			continue
		}
		if r < 0x20 || r == 0x7f {
			return false
		}
		if !isPrintableRune(r) {
			return false
		}
	}
	return true
}

// Destination picks the first matching keyword rule for a link.
func Destination(link Link, routes Routes) string {
	var group RouteGroup
	switch link.Kind {
	case "share":
		group = routes.Share
	case "ed2k":
		group = routes.ED2K
	default:
		group = routes.Magnet
	}
	for _, text := range []string{link.Line, link.Caption} {
		if text != "" {
			low := strings.ToLower(text)
			for _, rule := range group.Rules {
				if strings.Contains(low, strings.ToLower(rule.Keyword)) {
					return rule.Folder
				}
			}
		}
	}
	return group.Folder
}

type Task struct {
	ID      int64  `json:"id"`
	Time    string `json:"time"`
	Kind    string `json:"kind"`
	Source  string `json:"source"`
	State   string `json:"state"`
	Message string `json:"message"`
}

type job struct {
	id     int64
	link   Link
	drive  *Drive
	folder string
	done   chan string
}

type Service struct {
	db    *sql.DB
	vault *Vault

	mu            sync.RWMutex
	saved         map[string]bool
	recovery      map[string]string
	folder        string
	routes        Routes
	drive         *Drive
	account       string
	bot           string
	owner         string
	status        string
	botID         string
	listenerStop  context.CancelFunc
	listenerDone  chan struct{}
	tg            *Login
	rules         []Rule
	enabled       bool
	monitorStatus string

	settingsLock  sync.Mutex
	tgLock        sync.Mutex
	proxy         proxyConfig     // guarded by mu
	proxyDefault  string          // fixed at startup
	proxyRevision uint64          // guarded by settingsLock
	botConfig     *botCredentials // guarded by settingsLock after startup

	queue      chan *job
	workerStop chan struct{}
	workerDone chan struct{}
	closed     bool
}

func openDatabase(path string) (*sql.DB, error) {
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if _, err := db.Exec("PRAGMA busy_timeout=5000"); err != nil {
		db.Close()
		return nil, err
	}
	return db, nil
}

func NewService(database string) (*Service, error) {
	db, err := openDatabase(database)
	if err != nil {
		return nil, err
	}
	keyFile := getenv("RELAY_KEY_FILE", "")
	vault, err := NewVault(db, keyFile)
	if err != nil {
		db.Close()
		return nil, err
	}
	s := &Service{db: db, vault: vault, saved: map[string]bool{}, recovery: map[string]string{}}
	script := []string{
		`CREATE TABLE IF NOT EXISTS config(id INTEGER PRIMARY KEY, folder TEXT)`,
		`INSERT OR IGNORE INTO config VALUES(1,'0')`,
		`CREATE TABLE IF NOT EXISTS routing(id INTEGER PRIMARY KEY, config TEXT NOT NULL)`,
		`CREATE TABLE IF NOT EXISTS monitor(id INTEGER PRIMARY KEY, rules TEXT NOT NULL)`,
		`INSERT OR IGNORE INTO monitor VALUES(1,'[]')`,
		`CREATE TABLE IF NOT EXISTS history(id INTEGER PRIMARY KEY AUTOINCREMENT,
			time TEXT DEFAULT CURRENT_TIMESTAMP, kind TEXT, source TEXT, state TEXT, message TEXT)`,
		`UPDATE history SET state='failed', message='服务重启，结果未知，请先核对网盘' WHERE state='pending'`,
	}
	for _, stmt := range script {
		if _, err := db.Exec(stmt); err != nil {
			db.Close()
			return nil, err
		}
	}
	if err := db.QueryRow(`SELECT folder FROM config WHERE id=1`).Scan(&s.folder); err != nil {
		db.Close()
		return nil, err
	}
	var raw string
	err = db.QueryRow(`SELECT config FROM routing WHERE id=1`).Scan(&raw)
	if err == nil {
		var payload any
		if e := json.Unmarshal([]byte(raw), &payload); e != nil {
			db.Close()
			return nil, e
		}
		routes, e := CheckRoutes(payload)
		if e != nil {
			db.Close()
			return nil, e
		}
		s.routes = routes
	} else if errors.Is(err, sql.ErrNoRows) {
		s.routes = Routes{
			Share:  RouteGroup{Folder: s.folder, Rules: []RouteRule{}},
			ED2K:   RouteGroup{Folder: s.folder, Rules: []RouteRule{}},
			Magnet: RouteGroup{Folder: s.folder, Rules: []RouteRule{}},
		}
	} else {
		db.Close()
		return nil, err
	}
	var rulesRaw string
	if err := db.QueryRow(`SELECT rules FROM monitor WHERE id=1`).Scan(&rulesRaw); err != nil {
		db.Close()
		return nil, err
	}
	var rulesAny any
	if e := json.Unmarshal([]byte(rulesRaw), &rulesAny); e != nil {
		db.Close()
		return nil, e
	}
	rules, err := ValidateRules(rulesAny)
	if err != nil {
		db.Close()
		return nil, err
	}
	s.rules = rules
	s.proxyDefault = getenv("TG_PROXY", "")
	s.proxy, err = loadProxy(vault)
	if err != nil {
		db.Close()
		return nil, err
	}
	s.tg = NewLogin(s.telegramProxy(), s.onMessages)
	if vault.Enabled() {
		s.tg.onSession = s.saveSession
	}
	s.queue = make(chan *job, 100)
	s.workerStop = make(chan struct{})
	s.workerDone = make(chan struct{})
	go s.process()
	return s, nil
}

func (s *Service) remember(ctx context.Context, name string, data map[string]any) error {
	if !s.vault.Enabled() {
		return nil
	}
	if err := s.vault.Set(ctx, name, data); err != nil {
		return err
	}
	s.mu.Lock()
	s.saved[name] = true
	delete(s.recovery, name)
	s.mu.Unlock()
	return nil
}

func (s *Service) forget(name string) error {
	if err := s.vault.Delete(name); err != nil {
		return err
	}
	s.mu.Lock()
	delete(s.saved, name)
	delete(s.recovery, name)
	s.mu.Unlock()
	return nil
}

func (s *Service) saveSession(ctx context.Context, data map[string]any) error {
	if err := s.remember(ctx, "telegram", data); err != nil {
		return err
	}
	wanted, _ := s.vault.Get("listener")
	account, _ := data["account"].(string)
	enabled := false
	if wanted != nil {
		wantEnabled, _ := wanted["enabled"].(bool)
		wantAccount, _ := wanted["account"].(string)
		anyEnabled := false
		s.mu.RLock()
		for _, r := range s.rules {
			if r.Enabled {
				anyEnabled = true
				break
			}
		}
		s.mu.RUnlock()
		enabled = wantEnabled && wantAccount == account && anyEnabled
	}
	s.mu.Lock()
	s.enabled = enabled
	if enabled {
		s.monitorStatus = "已恢复频道监听"
	}
	s.mu.Unlock()
	return nil
}

func (s *Service) Restore(ctx context.Context) {
	if !s.vault.Enabled() {
		return
	}
	if item, err := s.vault.Get("drive"); err == nil && item != nil {
		cookie, _ := item["cookie"].(string)
		accountWant, _ := item["account"].(string)
		s.mu.Lock()
		s.saved["drive"] = true
		s.mu.Unlock()
		ctx2, cancel := context.WithTimeout(ctx, 15*time.Second)
		drive, err := NewDrive(cookie)
		ready := false
		if err == nil {
			account, err := drive.Account(ctx2)
			if err == nil && account == accountWant {
				s.mu.Lock()
				s.drive, s.account = drive, account
				s.mu.Unlock()
				ready = true
			}
		}
		cancel()
		if !ready {
			s.mu.Lock()
			s.recovery["drive"] = "自动连接失败，请检查网络或重新连接"
			s.mu.Unlock()
		}
	}
	if item, err := s.vault.Get("bot"); err == nil && item != nil {
		token, _ := item["token"].(string)
		owner, _ := item["owner"].(string)
		id, _ := item["id"].(string)
		s.settingsLock.Lock()
		s.botConfig = &botCredentials{token, owner, id}
		s.mu.Lock()
		s.saved["bot"] = true
		s.mu.Unlock()
		s.restoreBot(ctx, *s.botConfig)
		s.settingsLock.Unlock()
	}
	item, err := s.vault.Get("telegram")
	if err == nil && item != nil {
		s.mu.Lock()
		s.saved["telegram"] = true
		s.mu.Unlock()
		s.restoreTelegram(item)
	}
}

type MonitorState struct {
	Phase          string       `json:"phase"`
	Message        string       `json:"message"`
	Account        string       `json:"account"`
	QR             string       `json:"qr"`
	Dialogs        []DialogInfo `json:"dialogs"`
	ChannelSync    string       `json:"channel_sync,omitempty"`
	ChannelMessage string       `json:"channel_message,omitempty"`
	Enabled        bool         `json:"enabled"`
	Rules          []Rule       `json:"rules"`
	Status         string       `json:"status"`
	Persistent     bool         `json:"persistent"`
	Saved          bool         `json:"saved"`
	Bot            string       `json:"bot"`
	Owner          string       `json:"owner"`
}

func (s *Service) Monitor() MonitorState {
	info := s.tg.State()
	s.mu.RLock()
	en := s.enabled && info.Phase == "ready"
	rules := append([]Rule{}, s.rules...)
	status := s.monitorStatus
	bot := s.bot
	owner := s.owner
	persistent := s.vault.Enabled()
	saved := s.saved["telegram"]
	s.mu.RUnlock()
	if rules == nil {
		rules = []Rule{}
	}
	return MonitorState{Phase: info.Phase, Message: info.Message, Account: info.Account, QR: info.QR, Dialogs: info.Dialogs,
		ChannelSync: info.ChannelSync, ChannelMessage: info.ChannelMessage,
		Enabled: en, Rules: rules, Status: status, Persistent: persistent, Saved: saved, Bot: bot, Owner: owner}
}

func (s *Service) ownBot() string {
	s.mu.RLock()
	bot, owner, botID := s.bot, s.owner, s.botID
	s.mu.RUnlock()
	if bot != "" && owner != "" && owner == s.tg.State().Account {
		return botID
	}
	return ""
}

func (s *Service) resolveRules(rules []Rule) ([]Rule, error) {
	out := make([]Rule, 0, len(rules))
	for _, row := range rules {
		if row.Enabled && !row.Direct && row.Target == "" {
			target := s.ownBot()
			if target == "" {
				return nil, &RuleError{Msg: "请先连接自己的 Bot，并确认 Bot 配置的用户 ID 与个人账号一致"}
			}
			row.Target = target
		}
		out = append(out, row)
	}
	return ValidateRules(out)
}

func (s *Service) report(ok bool, message string) {
	s.mu.Lock()
	s.monitorStatus = message
	s.mu.Unlock()
	res, err := s.db.Exec(`INSERT INTO history(kind,source,state,message) VALUES('forward','channel',?,?)`,
		map[bool]string{true: "success", false: "failed"}[ok], message)
	if err == nil {
		if id, e := res.LastInsertId(); e == nil {
			_, _ = s.db.Exec(`DELETE FROM history WHERE id <= ? AND state != 'pending'`, id-500)
		}
	}
}

func (s *Service) SubmitChannel(ctx context.Context, text string) (int, error) {
	s.mu.RLock()
	drive := s.drive
	s.mu.RUnlock()
	links, warning := ResolveLinks(text, s.telegramProxy())
	s.mu.RLock()
	still := s.drive == drive
	s.mu.RUnlock()
	if !still {
		return 0, &RuleError{Msg: "解析期间 115 连接已变更，请重新提交"}
	}
	if warning != "" {
		s.report(false, warning)
		if len(links) == 0 {
			return 0, nil
		}
	}
	if len(links) == 0 {
		s.mu.Lock()
		s.monitorStatus = "收到匹配消息，但没有找到 115、磁力或 ED2K 直链"
		s.mu.Unlock()
		return 0, nil
	}
	s.mu.RLock()
	hasDrive := s.drive != nil
	s.mu.RUnlock()
	if !hasDrive {
		return 0, &RuleError{Msg: "频道消息含链接，请先连接 115 网盘"}
	}
	if len(links) > 30 || len(s.queue)+len(links) > cap(s.queue) {
		return 0, &RuleError{Msg: "频道链接过多或队列繁忙，未提交"}
	}
	for _, link := range links {
		s.enqueue(link, "channel")
	}
	s.mu.Lock()
	s.monitorStatus = fmt.Sprintf("已从频道加入 %d 条链接", len(links))
	s.mu.Unlock()
	return len(links), nil
}

func (s *Service) onMessages(client *TGClientImpl, messages []*TGMessage) {
	if len(messages) == 0 || client != s.tg.Client() {
		return
	}
	s.mu.RLock()
	enabled := s.enabled
	rules := append([]Rule{}, s.rules...)
	s.mu.RUnlock()
	if !enabled {
		return
	}
	submit := func(text string) (int, error) { return s.SubmitChannel(context.Background(), text) }
	report := func(ok bool, message string) { s.report(ok, message) }
	DispatchRules(context.Background(), client, messages, rules, submit, report, s.ownBot())
}

func (s *Service) State() map[string]any {
	rows, err := s.db.Query(`SELECT id,replace(time,' ','T')||'Z',kind,source,state,message FROM history ORDER BY id DESC LIMIT 100`)
	tasks := make([]Task, 0)
	if err == nil {
		defer rows.Close()
		for rows.Next() {
			var t Task
			if e := rows.Scan(&t.ID, &t.Time, &t.Kind, &t.Source, &t.State, &t.Message); e == nil {
				tasks = append(tasks, t)
			}
		}
	}
	s.mu.RLock()
	saved := make([]string, 0, len(s.saved))
	for k := range s.saved {
		saved = append(saved, k)
	}
	sort.Strings(saved)
	recovery := map[string]string{}
	for k, v := range s.recovery {
		recovery[k] = v
	}
	payload := map[string]any{
		"drive": s.account, "bot": s.bot, "status": s.status, "owner": s.owner,
		"persistent": s.vault.Enabled(), "saved": saved, "recovery": recovery,
		"folder": s.folder, "version": AppVersion, "commit": appCommit, "tasks": tasks,
	}
	s.mu.RUnlock()
	payload["proxy"] = s.proxyState()
	return payload
}

func (s *Service) saveRoutes(routes Routes) error {
	b, _ := json.Marshal(routes)
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	if _, err := tx.Exec(`INSERT OR REPLACE INTO routing VALUES(1,?)`, string(b)); err != nil {
		_ = tx.Rollback()
		return err
	}
	if _, err := tx.Exec(`UPDATE config SET folder=? WHERE id=1`, routes.Share.Folder); err != nil {
		_ = tx.Rollback()
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	s.mu.Lock()
	s.folder, s.routes = routes.Share.Folder, routes
	s.mu.Unlock()
	return nil
}

func (s *Service) enqueue(link Link, source string) chan string {
	s.mu.RLock()
	folder := Destination(link, s.routes)
	drive := s.drive
	s.mu.RUnlock()
	res, err := s.db.Exec(`INSERT INTO history(kind,source,state,message) VALUES(?,?,'pending','等待处理')`, link.Kind, source)
	id := int64(0)
	if err == nil {
		id, _ = res.LastInsertId()
	}
	ch := make(chan string, 1)
	s.queue <- &job{id: id, link: link, drive: drive, folder: folder, done: ch}
	return ch
}

func (s *Service) SubmitBot(ctx context.Context, link Link) string {
	s.mu.RLock()
	drive := s.drive
	s.mu.RUnlock()
	if drive == nil {
		return "请先在后台连接 115，再重新发送"
	}
	if len(s.queue) >= cap(s.queue) {
		return "队列已满，请稍后再试"
	}
	ch := s.enqueue(link, "bot")
	select {
	case v := <-ch:
		return v
	case <-ctx.Done():
		return "任务提交失败，请检查网盘配置"
	}
}

func (s *Service) process() {
	defer close(s.workerDone)
	for {
		select {
		case <-s.workerStop:
			return
		case j := <-s.queue:
			result := ""
			state := "success"
			if j.drive != s.getDrive() {
				result = "115 连接已变更，请重新提交"
				state = "failed"
			} else if j.link.Kind == "share" {
				r, err := j.drive.Save(context.Background(), j.link.Value, j.link.Password, j.folder)
				if err != nil {
					result = err.Error()
					state = "failed"
				} else {
					result = r
				}
			} else {
				r, err := j.drive.Offline(context.Background(), j.link.Value, j.folder)
				if err != nil {
					result = err.Error()
					state = "failed"
				} else {
					result = r
				}
			}
			result = fmt.Sprintf("%s · 目录 %s", result, j.folder)
			_, _ = s.db.Exec(`UPDATE history SET state=?,message=? WHERE id=?`, state, result, j.id)
			_, _ = s.db.Exec(`DELETE FROM history WHERE id <= ? AND state != 'pending'`, j.id-500)
			j.done <- result
		}
	}
}

func (s *Service) getDrive() *Drive {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.drive
}

func (s *Service) startListener(bot *Bot) {
	s.mu.Lock()
	if s.listenerStop != nil {
		s.listenerStop()
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	s.listenerStop, s.listenerDone = cancel, done
	s.mu.Unlock()
	go func() {
		defer close(done)
		defer func() {
			// only clear if this listener is still the current one
			s.mu.Lock()
			if s.listenerDone == done {
				s.bot = ""
			}
			s.mu.Unlock()
		}()
		bot.Run(ctx, func(link Link) string { return s.SubmitBot(ctx, link) }, func(text string) {
			s.mu.Lock()
			s.status = text
			s.mu.Unlock()
		})
		if ctx.Err() == nil {
			s.mu.Lock()
			s.status = "监听异常，请重新连接"
			s.mu.Unlock()
		}
	}()
}

func (s *Service) stopBot() {
	s.mu.Lock()
	cancel, done := s.listenerStop, s.listenerDone
	s.listenerStop, s.listenerDone = nil, nil
	s.bot, s.owner, s.status, s.botID = "", "", "", ""
	s.mu.Unlock()
	if cancel != nil {
		cancel()
		<-done
	}
}

func (s *Service) Close() {
	s.settingsLock.Lock()
	defer s.settingsLock.Unlock()
	s.tgLock.Lock()
	defer s.tgLock.Unlock()
	if s.closed {
		return
	}
	s.closed = true
	s.mu.Lock()
	s.enabled = false
	s.mu.Unlock()
	if s.vault.Enabled() {
		s.tg.Shutdown()
	} else {
		s.tg.Close()
	}
	s.stopBot()
	close(s.workerStop)
	<-s.workerDone
	s.db.Close()
}

func (s *Service) accountValue() string { s.mu.RLock(); defer s.mu.RUnlock(); return s.account }
func (s *Service) driveValue() *Drive   { s.mu.RLock(); defer s.mu.RUnlock(); return s.drive }

// Healthy reports whether the background worker is still running.
func (s *Service) Healthy() bool {
	select {
	case <-s.workerDone:
		return false
	default:
		return true
	}
}

// quietLog exists to make optional diagnostics explicit without leaking data.
func quietLog(format string, args ...any) { _ = log.Output(2, fmt.Sprintf(format, args...)) }

func getenv(key, def string) string {
	v := os.Getenv(key)
	if v == "" {
		return def
	}
	return v
}
