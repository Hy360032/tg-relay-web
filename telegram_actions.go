package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
)

func (a *App) tgFailure(w http.ResponseWriter, err error) {
	var re *RuleError
	var le *LoginError
	var de *DriveError
	var ve *VaultError
	switch {
	case errors.As(err, &re):
		a.fail(w, 400, re.Error())
	case errors.As(err, &le):
		a.fail(w, 400, le.Error())
	case errors.As(err, &de):
		a.fail(w, 400, de.Error())
	case errors.As(err, &ve):
		a.fail(w, 503, "加密存储不可用，请检查密钥和数据卷，未确认保存")
	default:
		a.fail(w, 502, "操作失败，请检查网络、登录状态及配置")
	}
}

func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, c := range s {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

func (a *App) telegram(w http.ResponseWriter, r *http.Request, action string, data map[string]any) {
	svc := a.svc
	svc.tgLock.Lock()
	defer svc.tgLock.Unlock()
	ctx := r.Context()
	message := ""
	switch action {
	case "tg-start":
		phase := svc.tg.State().Phase
		if phase != "idle" && phase != "error" {
			a.fail(w, 400, "请先停止登录或退出当前账号")
			return
		}
		svc.mu.Lock()
		svc.enabled = false
		svc.monitorStatus = ""
		svc.mu.Unlock()
		apiID := getStr(data, "api_id")
		apiHash := getStr(data, "api_hash")
		if phv, exists := data["phone"]; exists {
			phone, ok := phv.(string)
			if !ok {
				a.fail(w, 400, "手机号格式错误")
				return
			}
			if err := svc.tg.Start(apiID, apiHash, &phone); err != nil {
				a.tgFailure(w, err)
				return
			}
			message = "正在向 Telegram 请求验证码"
		} else {
			if err := svc.tg.Start(apiID, apiHash, nil); err != nil {
				a.tgFailure(w, err)
				return
			}
			message = "正在连接 Telegram，请等待二维码"
		}
	case "tg-code":
		v, ok := data["code"].(string)
		if !ok {
			a.fail(w, 400, "请输入 Telegram 发来的数字验证码")
			return
		}
		if err := svc.tg.Code(v); err != nil {
			a.tgFailure(w, err)
			return
		}
		message = "验证码已通过"
	case "tg-password":
		v, ok := data["password"].(string)
		if !ok || v == "" {
			a.fail(w, 400, "请输入两步验证密码")
			return
		}
		if err := svc.tg.Password(v); err != nil {
			a.tgFailure(w, err)
			return
		}
		message = "已提交两步验证"
	case "tg-reconnect":
		st := svc.tg.State()
		if st.Phase != "idle" && st.Phase != "error" {
			a.fail(w, 400, "请先断开当前账号再重连已存会话")
			return
		}
		item, err := svc.vault.Get("telegram")
		if err != nil {
			a.tgFailure(w, err)
			return
		}
		if item == nil {
			item = svc.tg.archivedSession()
		}
		if item == nil {
			a.fail(w, 400, "没有可重连的已存会话，请重新登录")
			return
		}
		svc.mu.Lock()
		svc.enabled = false
		svc.monitorStatus = ""
		svc.mu.Unlock()
		if err := svc.tg.Restore(item); err != nil {
			svc.tg.setError(err.Error())
			svc.mu.Lock()
			svc.monitorStatus = "会话恢复失败，请检查代理设置或重新登录"
			svc.mu.Unlock()
			a.tgFailure(w, err)
			return
		}
		message = "正在重连已存会话"
	case "tg-stop":
		svc.mu.Lock()
		svc.enabled = false
		svc.mu.Unlock()
		if err := svc.forget("listener"); err != nil {
			a.tgFailure(w, err)
			return
		}
		if err := svc.forget("telegram"); err != nil {
			a.tgFailure(w, err)
			return
		}
		_ = svc.tg.Close()
		svc.mu.Lock()
		svc.monitorStatus = ""
		svc.mu.Unlock()
		message = "已停止个人账号监听并断开连接"
	case "tg-rules":
		enabled, ok := data["enabled"].(bool)
		rulesList, ok2 := data["rules"].([]any)
		if !ok || !ok2 {
			a.fail(w, 400, "转发开关或规则格式不正确")
			return
		}
		rules, err := ValidateRules(rulesList)
		if err != nil {
			a.tgFailure(w, err)
			return
		}
		if enabled {
			st := svc.tg.State()
			if st.Phase != "ready" {
				a.fail(w, 400, "请先登录 Telegram 个人账号")
				return
			}
			if st.ChannelSync != channelSyncReady {
				a.fail(w, 400, "频道同步尚未完成，请稍后重试")
				return
			}
			anyOn := false
			for _, row := range rules {
				if row.Enabled {
					anyOn = true
				}
			}
			if !anyOn {
				a.fail(w, 400, "请至少启用一条规则")
				return
			}
			if _, err := svc.resolveRules(rules); err != nil {
				a.tgFailure(w, err)
				return
			}
			dialogs := map[string]bool{}
			for _, d := range st.Dialogs {
				dialogs[d.ID] = true
			}
			for _, row := range rules {
				if row.Enabled && isDigits(row.Source) {
					if n, e := strconv.ParseInt(row.Source, 10, 64); e == nil {
						if dialogs[strconv.FormatInt(-1000000000000-n, 10)] {
							a.fail(w, 400, "来源可能是频道原始 ID，请从已加入的频道列表选择带 -100 的完整 ID")
							return
						}
					}
				}
			}
			for _, row := range rules {
				if row.Enabled && row.Direct && svc.driveValue() == nil {
					a.fail(w, 400, "有规则使用本机转存，请先连接 115 网盘")
					return
				}
			}
		}
		payload, _ := json.Marshal(rules)
		tx, err := svc.db.Begin()
		if err != nil {
			a.tgFailure(w, err)
			return
		}
		if _, err = tx.Exec(`UPDATE monitor SET rules=? WHERE id=1`, string(payload)); err != nil {
			_ = tx.Rollback()
			a.tgFailure(w, err)
			return
		}
		account := svc.tg.State().Account
		if err := svc.vault.SetInTx(ctx, tx, "listener", map[string]any{"enabled": enabled, "account": account}); err != nil {
			_ = tx.Rollback()
			a.tgFailure(w, err)
			return
		}
		if err := tx.Commit(); err != nil {
			a.tgFailure(w, err)
			return
		}
		svc.mu.Lock()
		svc.rules, svc.enabled = rules, enabled
		if enabled {
			message = "配置已保存，正在监听新消息"
		} else {
			message = "配置已保存，监听已关闭"
		}
		svc.monitorStatus = message
		svc.mu.Unlock()
	case "tg-test":
		rules, err := ValidateRules([]any{data["row"]})
		if err != nil {
			a.tgFailure(w, err)
			return
		}
		rule := rules[0]
		if rule.Direct {
			if svc.driveValue() == nil {
				a.fail(w, 400, "请先连接 115 网盘")
				return
			}
			if _, err := svc.driveValue().Account(ctx); err != nil {
				a.tgFailure(w, err)
				return
			}
			message = "115 账号验证通过，未提交实际任务"
		} else {
			if svc.tg.State().Phase != "ready" {
				a.fail(w, 400, "请先登录 Telegram 个人账号")
				return
			}
			rule.Enabled = true
			resolved, err := svc.resolveRules([]Rule{rule})
			if err != nil {
				a.tgFailure(w, err)
				return
			}
			client := svc.tg.Client()
			if client == nil {
				a.fail(w, 400, "请先登录 Telegram 个人账号")
				return
			}
			b, _ := json.Marshal(resolved[0])
			var v any
			_ = json.Unmarshal(b, &v)
			if _, err := TestTarget(context.Background(), client, v); err != nil {
				a.tgFailure(w, err)
				return
			}
			message = "测试消息已发送至目标私聊"
		}
	default:
		a.fail(w, 404, "接口不存在")
		return
	}
	writeJSON(w, 200, map[string]string{"message": message})
}

var _ = strings.TrimSpace
