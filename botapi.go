package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"
)

const testMessage = "云递 · 这是一条转发目标测试消息。"
const telegramOrigin = "https://api.telegram.org"

var botTokenRe = regexp.MustCompile(`^[A-Za-z0-9_:-]+$`)
var botUsernameRe = regexp.MustCompile(`^[A-Za-z0-9_]+$`)

type botAPIError struct {
	message string
	wait    time.Duration
}

func (e *botAPIError) Error() string { return e.message }

func newBotAPIError(code int) *botAPIError {
	msg := "Bot 请求失败，请检查网络或配置"
	switch code {
	case 401:
		msg = "Bot 令牌无效"
	case 409:
		msg = "Bot 轮询冲突，请检查其他实例或 Webhook"
	case 429:
		msg = "Bot 请求频率受限"
	}
	return &botAPIError{message: msg, wait: 5 * time.Second}
}

type Bot struct {
	owner int64
	botID string
	token string
	proxy string
}

func NewBot(token string, owner int64, proxy string) (*Bot, error) {
	if owner <= 0 || !botTokenRe.MatchString(token) {
		return nil, errors.New("Bot 令牌或用户 ID 格式错误")
	}
	return &Bot{owner: owner, token: token, proxy: proxy}, nil
}

func botNumber(v any) (int64, bool) {
	switch x := v.(type) {
	case json.Number:
		n, err := x.Int64()
		return n, err == nil
	case float64:
		return int64(x), true
	case int64:
		return x, true
	case int:
		return int64(x), true
	}
	return 0, false
}

func (b *Bot) call(ctx context.Context, client *http.Client, method string, params map[string]any) (any, error) {
	if params == nil {
		params = map[string]any{}
	}
	body, _ := json.Marshal(params)
	url := telegramOrigin + "/bot" + b.token + "/" + method
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return nil, newBotAPIError(0)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return nil, newBotAPIError(0)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, newBotAPIError(0)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var obj map[string]any
	if err := dec.Decode(&obj); err != nil {
		return nil, newBotAPIError(0)
	}
	ok, _ := obj["ok"].(bool)
	if resp.StatusCode/100 != 2 || !ok {
		code := resp.StatusCode
		if n, ok := botNumber(obj["error_code"]); ok {
			code = int(n)
		}
		e := newBotAPIError(code)
		if p, ok := obj["parameters"].(map[string]any); ok {
			if n, ok := botNumber(p["retry_after"]); ok && n > 1 {
				e.wait = time.Duration(n) * time.Second
			}
		}
		return nil, e
	}
	return obj["result"], nil
}

func (b *Bot) Check(ctx context.Context) (string, error) {
	client, err := newProxyHTTPClient(b.proxy, 45*time.Second)
	if err != nil {
		return "", newBotAPIError(0)
	}
	result, err := b.call(ctx, client, "getMe", nil)
	if err != nil {
		return "", err
	}
	me, ok := result.(map[string]any)
	if !ok {
		return "", newBotAPIError(0)
	}
	username, _ := me["username"].(string)
	if !botUsernameRe.MatchString(username) {
		return "", newBotAPIError(0)
	}
	if id, ok := botNumber(me["id"]); ok && id > 0 {
		b.botID = fmt.Sprintf("%d", id)
	}
	return username, nil
}

func (b *Bot) handle(ctx context.Context, client *http.Client, msg map[string]any, submit func(Link) string) {
	chat, _ := msg["chat"].(map[string]any)
	ctype, _ := chat["type"].(string)
	cid, _ := botNumber(chat["id"])
	from, _ := msg["from"].(map[string]any)
	fid, _ := botNumber(from["id"])
	if ctype != "private" || cid != b.owner || fid != b.owner {
		return
	}
	replies := []string{}
	links, warning := ResolveLinks(BotMessageText(msg), b.proxy)
	for _, link := range links {
		r := submit(link)
		rr := []rune(r)
		if len(rr) > 500 {
			rr = rr[:500]
		}
		replies = append(replies, string(rr))
	}
	if warning != "" {
		replies = append(replies, warning)
	}
	var text string
	if len(replies) > 0 {
		text = strings.Join(replies, "\n")
	} else if t, _ := msg["text"].(string); t == testMessage {
		text = "云递 Bot 已收到测试消息。此测试只验证私聊投递，不会转存或补发频道历史。"
	} else if hasInlineKeyboard(msg) {
		text = "消息和按钮里没有识别到支持的直链。如果按钮打开的是中转页，请复制最终的 115、磁力或 ED2K 链接发送。"
	} else if _, ok := msg["forward_origin"]; ok {
		text = "转发内容中没有识别到直链，原帖按钮可能未随消息传来。请复制原帖的链接地址单独发送。"
	} else if _, ok := msg["forward_from_chat"]; ok {
		text = "转发内容中没有识别到直链，原帖按钮可能未随消息传来。请复制原帖的链接地址单独发送。"
	} else {
		text = "请发送 115 分享链接（含提取码）、磁力或 ed2k 链接。"
	}
	runes := []rune(text)
	for i := 0; i < len(runes); i += 2000 {
		j := i + 2000
		if j > len(runes) {
			j = len(runes)
		}
		_, _ = b.call(ctx, client, "sendMessage", map[string]any{
			"chat_id": b.owner, "text": string(runes[i:j]),
			"link_preview_options": map[string]any{"is_disabled": true},
		})
	}
}

func hasInlineKeyboard(msg map[string]any) bool {
	rm, ok := msg["reply_markup"].(map[string]any)
	if !ok {
		return false
	}
	kb, ok := rm["inline_keyboard"].([]any)
	return ok && len(kb) > 0
}

func sleepCtx(ctx context.Context, d time.Duration) {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-t.C:
	}
}

// Run long-polls getUpdates until ctx is cancelled. Status messages mirror bot.py.
func (b *Bot) Run(ctx context.Context, submit func(Link) string, status func(string)) {
	offset := int64(0)
	for {
		if ctx.Err() != nil {
			return
		}
		client, err := newProxyHTTPClient(b.proxy, 45*time.Second)
		if err != nil {
			status("Bot 暂时不可用，请检查网络或配置")
			sleepCtx(ctx, 5*time.Second)
			continue
		}
		status("Bot 正在连接")
		broken := false
		for !broken {
			if ctx.Err() != nil {
				return
			}
			result, err := b.call(ctx, client, "getUpdates", map[string]any{
				"offset": offset, "timeout": 30, "allowed_updates": []string{"message"},
			})
			if err != nil {
				if ctx.Err() != nil {
					return
				}
				var ae *botAPIError
				if errors.As(err, &ae) {
					status(ae.message)
					sleepCtx(ctx, ae.wait)
				} else {
					status("Bot 暂时不可用，请检查网络或配置")
					sleepCtx(ctx, 5*time.Second)
				}
				broken = true
				break
			}
			status("Bot 正在监听")
			updates, _ := result.([]any)
			for _, raw := range updates {
				update, ok := raw.(map[string]any)
				if !ok {
					continue
				}
				uid, _ := botNumber(update["update_id"])
				if uid < offset {
					continue
				}
				offset = uid + 1
				if msg, ok := update["message"].(map[string]any); ok {
					b.handle(ctx, client, msg, submit)
				}
			}
		}
	}
}
