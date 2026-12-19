package main

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"
)

const proxyRecord = "telegram_proxy"

type proxyConfig struct {
	mode string
	url  string
}

func (c proxyConfig) effective(deployment string) string {
	switch c.mode {
	case "custom":
		return c.url
	case "direct":
		return ""
	default:
		return deployment
	}
}

type ProxyState struct {
	Mode       string `json:"mode"`
	Address    string `json:"address"`
	Valid      bool   `json:"valid"`
	Persistent bool   `json:"persistent"`
	Message    string `json:"message,omitempty"`
}

func (s *Service) proxyState() ProxyState {
	s.mu.RLock()
	c := s.proxy
	s.mu.RUnlock()
	return s.describeProxy(c)
}

func (s *Service) describeProxy(c proxyConfig) ProxyState {
	p, err := parseTGProxy(c.effective(s.proxyDefault))
	state := ProxyState{Mode: c.mode, Valid: err == nil, Persistent: s.vault.Enabled()}
	if p != nil {
		// Never include URL user info in a response or in history.
		state.Address = p.scheme + "://" + p.addr
	}
	if err != nil {
		state.Message = err.Error()
	}
	return state
}

func (s *Service) telegramProxy() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.proxy.effective(s.proxyDefault)
}

func loadProxy(v *Vault) (proxyConfig, error) {
	data, err := v.Get(proxyRecord)
	if err != nil || data == nil {
		return proxyConfig{mode: "default"}, err
	}
	mode, _ := data["mode"].(string)
	if mode == "direct" {
		return proxyConfig{mode: mode}, nil
	}
	raw, _ := data["url"].(string)
	if mode != "custom" || raw == "" {
		// Keep the editor available, but don't silently connect directly.
		raw = "invalid"
	}
	return proxyConfig{mode: "custom", url: raw}, nil
}

type botCredentials struct {
	token, owner, id string
}

func (s *Service) restoreBot(ctx context.Context, creds botCredentials) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	owner, err := strconv.ParseInt(creds.owner, 10, 64)
	if err == nil {
		bot, e := NewBot(creds.token, owner, s.telegramProxy())
		if e == nil {
			name, e := bot.Check(ctx)
			if e == nil && ctx.Err() == nil && bot.botID == creds.id {
				s.mu.Lock()
				s.bot, s.owner, s.botID = name, creds.owner, creds.id
				s.status = "正在连接"
				delete(s.recovery, "bot")
				s.mu.Unlock()
				s.startListener(bot)
				return
			}
		}
	}
	s.mu.Lock()
	s.recovery["bot"] = "自动连接失败，请检查 Telegram 代理或重新连接"
	s.mu.Unlock()
}

func (s *Service) restoreTelegram(item map[string]any) {
	if item == nil {
		return
	}
	if err := s.tg.Restore(item); err != nil {
		s.tg.setError(err.Error()) // Login.Restore returns fixed messages.
		s.mu.Lock()
		s.monitorStatus = "会话恢复失败，请检查代理设置或重新登录"
		s.mu.Unlock()
	}
}

var errProxyBusy = errors.New("Telegram 正在登录或结束连接，请稍后再试")

func (s *Service) applyProxy(c proxyConfig) (ProxyState, error) {
	// Serialize configuration with Bot edits and personal login actions.
	s.settingsLock.Lock()
	defer s.settingsLock.Unlock()
	s.tgLock.Lock()
	defer s.tgLock.Unlock()
	if s.closed {
		return ProxyState{}, errProxyBusy
	}
	item, err := s.vault.Get("telegram")
	if err != nil {
		return ProxyState{}, err
	}
	if err := s.tg.pauseForProxy(); err != nil {
		return ProxyState{}, err
	}
	if latest := s.tg.archivedSession(); latest != nil {
		item = latest
	}
	if c.mode == "default" {
		err = s.vault.Delete(proxyRecord)
	} else if s.vault.Enabled() {
		data := map[string]any{"mode": c.mode}
		if c.mode == "custom" {
			data["url"] = c.url
		}
		err = s.vault.Set(context.Background(), proxyRecord, data)
	}
	if err != nil {
		s.restoreTelegram(item)
		return ProxyState{}, err
	}
	s.mu.Lock()
	s.proxy = c
	s.proxyRevision++
	revision, bot := s.proxyRevision, s.botConfig
	s.mu.Unlock()
	s.tg.setProxy(c.effective(s.proxyDefault))
	s.restoreTelegram(item)
	if bot != nil {
		// Bot verification is a network call; don't hold up the save response.
		go func() {
			s.settingsLock.Lock()
			defer s.settingsLock.Unlock()
			if s.closed || s.proxyRevision != revision || s.botConfig != bot {
				return
			}
			s.stopBot()
			s.restoreBot(context.Background(), *bot)
		}()
	}
	state := s.describeProxy(c)
	state.Message = "代理设置已保存"
	if !state.Persistent {
		state.Message = "代理设置已应用，仅本次运行有效"
	}
	if bot != nil || item != nil {
		state.Message += "；将用该设置重连 Telegram"
	}
	return state, nil
}

func (a *App) saveProxy(w http.ResponseWriter, data map[string]any) {
	mode, _ := data["mode"].(string)
	c := proxyConfig{mode: mode}
	switch mode {
	case "custom":
		raw, _ := data["url"].(string)
		c.url = strings.TrimSpace(raw)
		if c.url == "" {
			a.fail(w, http.StatusBadRequest, "请填写代理地址")
			return
		}
	case "default", "direct":
	default:
		a.fail(w, http.StatusBadRequest, "请选择部署默认、自定义代理或直连")
		return
	}
	if _, err := parseTGProxy(c.effective(a.svc.proxyDefault)); err != nil {
		detail := err.Error()
		if mode == "default" {
			detail = "部署默认代理格式无效，请检查 TG_PROXY，或改用自定义代理或直连"
		}
		a.fail(w, http.StatusBadRequest, detail)
		return
	}
	state, err := a.svc.applyProxy(c)
	switch {
	case errors.Is(err, errProxyBusy):
		a.fail(w, http.StatusConflict, errProxyBusy.Error())
	case err != nil:
		a.fail(w, http.StatusServiceUnavailable, "未能保存代理设置，请检查加密存储")
	default:
		writeJSON(w, http.StatusOK, state)
	}
}
