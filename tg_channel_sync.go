package main

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/gotd/td/telegram"
	qdialogs "github.com/gotd/td/telegram/query/dialogs"
	"github.com/gotd/td/telegram/updates"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"
)

const (
	channelSyncLoading   = "syncing"
	channelSyncRetrying  = "retrying"
	channelSyncReady     = "ready"
	dialogRequestTimeout = 30 * time.Second
	channelRetryInitial  = 5 * time.Second
	channelRetryMax      = time.Minute
)

type channelSyncProgress func(status, message string)

func waitChannelRetry(ctx context.Context, delay time.Duration) error {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func telegramSessionLost(err error) bool {
	return telegram.IsAuthLost(err) || tgerr.IsCode(err, 401)
}

func channelRetryDelay(err error, backoff time.Duration) (time.Duration, string) {
	if wait, ok := tgerr.AsFloodWait(err); ok {
		return max(backoff, wait+time.Second), "Telegram 暂时限流"
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return backoff, "网络请求超时"
	}
	return backoff, "暂时无法连接 Telegram"
}

// Retry a failed page, not the whole list. This keeps the iterator's offset
// and avoids repeating successful requests during a Telegram rate limit.
type retryingDialogQuery struct {
	query    qdialogs.Query
	progress channelSyncProgress
	wait     func(context.Context, time.Duration) error
}

func (q retryingDialogQuery) Query(ctx context.Context, req qdialogs.Request) (tg.MessagesDialogsClass, error) {
	backoff := channelRetryInitial
	for ctx.Err() == nil {
		pageCtx, cancel := context.WithTimeout(ctx, dialogRequestTimeout)
		page, err := q.query.Query(pageCtx, req)
		cancel()
		if err == nil || telegramSessionLost(err) {
			return page, err
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		delay, reason := channelRetryDelay(err, backoff)
		q.progress(channelSyncRetrying, fmt.Sprintf("%s，%d 秒后重试频道同步，无需重新登录", reason, int64(delay.Seconds())))
		if err := q.wait(ctx, delay); err != nil {
			return nil, err
		}
		q.progress(channelSyncLoading, "正在同步频道和群组")
		backoff = min(2*backoff, channelRetryMax)
	}
	return nil, ctx.Err()
}

func (l *Login) setChannelSync(client *TGClientImpl, state, message string, dialogs []DialogInfo) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.client == client && l.state.Phase == "ready" {
		l.state.ChannelSync, l.state.ChannelMessage = state, message
		if dialogs != nil {
			l.state.Dialogs = dialogs
		}
	}
}

// finishAuthorization is shared by fresh phone/QR logins and stored
// sessions. Save the confirmed authorization before any channel RPCs.
func (l *Login) finishAuthorization(ctx context.Context, wrap *TGClientImpl, archive savedLogin) error {
	if archive.session == "" {
		return &flowError{msg: "Telegram 已授权，但无法保存会话，请重新登录"}
	}
	l.mu.Lock()
	running := ctx.Err() == nil && l.client == wrap && l.state.Phase != "idle"
	l.mu.Unlock()
	if !running {
		return context.Canceled
	}
	// Save the session before any channel RPC, and without holding l.mu:
	// the service-side callback does its own locking and SQLite I/O.
	if l.onSession != nil {
		saveCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		err := l.onSession(saveCtx, archive.record())
		cancel()
		if err != nil {
			return &flowError{msg: "Telegram 已授权，但会话保存失败，请检查加密存储"}
		}
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if ctx.Err() != nil || l.client != wrap || l.state.Phase == "idle" || l.logoutRequested {
		return context.Canceled
	}
	l.archive = &archive
	l.state = LoginState{Phase: "ready", Message: "已登录", Account: archive.account, Dialogs: []DialogInfo{},
		ChannelSync: channelSyncLoading, ChannelMessage: "正在同步频道和群组"}
	return nil
}

func (l *Login) runChannelSync(ctx context.Context, wrap *TGClientImpl, manager *updates.Manager, user *tg.User) error {
	progress := func(status, message string) { l.setChannelSync(wrap, status, message, nil) }
	query := retryingDialogQuery{query: qdialogs.NewQueryBuilder(wrap.api).GetDialogs(), progress: progress, wait: waitChannelRetry}
	dialogs, err := wrap.collectDialogs(ctx, query)
	if err != nil {
		return err
	}
	wrap.rs.AdoptDialogs(dialogs)
	infos := make([]DialogInfo, 0, len(dialogs))
	for _, d := range dialogs {
		if (d.IsChannel || d.IsGroup) && !d.Unavailable && !d.Left && !d.Deactivated && !d.Deleted && !d.Kicked {
			infos = append(infos, DialogInfo{ID: fmt.Sprint(d.ID), Name: d.Name})
		}
	}
	progress(channelSyncLoading, "频道和群组已同步，正在初始化监听")
	backoff := channelRetryInitial
	for ctx.Err() == nil {
		for _, d := range dialogs {
			if d.IsChannel && !d.Left && d.Pts > 0 && d.AccessHash != 0 {
				_ = manager.TrackChannel(ctx, -d.ID-1000000000000, d.AccessHash, d.Pts)
			}
		}
		err := manager.Run(ctx, wrap.api, user.ID, updates.AuthOptions{
			IsBot: user.Bot,
			OnStart: func(ctx context.Context) {
				if ctx.Err() == nil {
					backoff = channelRetryInitial
					l.setChannelSync(wrap, channelSyncReady, "", infos)
				}
			},
		})
		if ctx.Err() != nil || telegramSessionLost(err) {
			return err
		}
		delay, _ := channelRetryDelay(err, backoff)
		progress(channelSyncRetrying, fmt.Sprintf("暂时无法启动频道监听，%d 秒后重试，无需重新登录", int64(delay.Seconds())))
		// Manager.Run must finish before Reset touches its checkpoints.
		// Reset leaves the storage intact and lets the next Run resume.
		manager.Reset()
		if err := waitChannelRetry(ctx, delay); err != nil {
			return err
		}
		backoff = min(2*backoff, channelRetryMax)
	}
	return ctx.Err()
}
