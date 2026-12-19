package main

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	qdialogs "github.com/gotd/td/telegram/query/dialogs"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"
)

func TestFinishAuthorizationSavesBeforeChannelSync(t *testing.T) {
	l := NewLogin("", nil)
	wrap := &TGClientImpl{}
	l.mu.Lock()
	l.client = wrap
	l.state = LoginState{Phase: "connecting", Message: "正在连接"}
	l.mu.Unlock()

	var saved map[string]any
	l.onSession = func(_ context.Context, data map[string]any) error {
		saved = data
		return nil
	}
	archive := savedLogin{apiID: "12345", apiHash: strings.Repeat("a", 32), account: "77", session: "1session"}
	if err := l.finishAuthorization(context.Background(), wrap, archive); err != nil {
		t.Fatalf("finishAuthorization = %v", err)
	}
	if saved == nil || saved["account"] != "77" || saved["session"] != "1session" {
		t.Fatalf("onSession not called with the archive: %#v", saved)
	}
	st := l.State()
	if st.Phase != "ready" || st.ChannelSync != channelSyncLoading || l.archive == nil {
		t.Fatalf("authorization did not reach ready/syncing with archive: %+v", st)
	}
}

func TestFinishAuthorizationFailureKeepsSessionUnset(t *testing.T) {
	l := NewLogin("", nil)
	wrap := &TGClientImpl{}
	l.mu.Lock()
	l.client = wrap
	l.state = LoginState{Phase: "connecting", Message: "正在连接"}
	l.mu.Unlock()
	l.onSession = func(_ context.Context, data map[string]any) error {
		return errors.New("vault failed")
	}
	archive := savedLogin{apiID: "12345", apiHash: strings.Repeat("a", 32), account: "77", session: "1session"}
	err := l.finishAuthorization(context.Background(), wrap, archive)
	var fe *flowError
	if !errors.As(err, &fe) {
		t.Fatalf("expected flowError, got %v", err)
	}
	if l.archive != nil || l.State().Phase != "connecting" {
		t.Fatalf("failed authorization must not set archive or ready state")
	}
}

func TestFinishAuthorizationNotCalledAfterCancel(t *testing.T) {
	l := NewLogin("", nil)
	wrap := &TGClientImpl{}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	l.mu.Lock()
	l.client = wrap
	l.state = LoginState{Phase: "connecting", Message: "正在连接"}
	l.mu.Unlock()
	called := false
	l.onSession = func(_ context.Context, data map[string]any) error { called = true; return nil }
	archive := savedLogin{apiID: "12345", apiHash: strings.Repeat("a", 32), account: "77", session: "1session"}
	if err := l.finishAuthorization(ctx, wrap, archive); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
	if called {
		t.Fatal("onSession must not run after cancel")
	}
}

func TestChannelSyncFailureKeepsSessionAndReady(t *testing.T) {
	l := NewLogin("", nil)
	wrap := &TGClientImpl{}
	l.mu.Lock()
	l.client = wrap
	l.state = LoginState{Phase: "connecting", Message: "正在连接"}
	l.mu.Unlock()
	l.onSession = func(_ context.Context, data map[string]any) error { return nil }
	archive := savedLogin{apiID: "12345", apiHash: strings.Repeat("a", 32), account: "77", session: "1session"}
	if err := l.finishAuthorization(context.Background(), wrap, archive); err != nil {
		t.Fatal(err)
	}
	l.setChannelSync(wrap, channelSyncRetrying, "网络请求超时，5 秒后重试", nil)
	st := l.State()
	if st.Phase != "ready" || st.ChannelSync != channelSyncRetrying {
		t.Fatalf("sync failure must keep login ready and mark retrying: %+v", st)
	}
	if l.archive == nil || l.archive.account != "77" {
		t.Fatal("sync failure must not clear the saved session")
	}
}

func TestTelegramSessionLostDetection(t *testing.T) {
	if !telegramSessionLost(tgerr.New(401, "SESSION_REVOKED")) {
		t.Error("401 SESSION_REVOKED must count as session lost")
	}
	if !telegramSessionLost(tgerr.New(401, "AUTH_KEY_UNREGISTERED")) {
		t.Error("401 AUTH_KEY_UNREGISTERED must count as session lost")
	}
	if telegramSessionLost(errors.New("connection reset")) {
		t.Error("plain network error must not count as session lost")
	}
}

func TestRetryingDialogQueryKeepsTryingAndReportsRetrying(t *testing.T) {
	attempts := 0
	failures := 2
	base := qdialogs.QueryFunc(func(ctx context.Context, req qdialogs.Request) (tg.MessagesDialogsClass, error) {
		attempts++
		if attempts <= failures {
			return nil, errors.New("timeout")
		}
		return &tg.MessagesDialogs{}, nil
	})
	var statuses []string
	query := retryingDialogQuery{
		query:    base,
		progress: func(status, message string) { statuses = append(statuses, status) },
		wait:     func(context.Context, time.Duration) error { return nil },
	}
	page, err := query.Query(context.Background(), qdialogs.Request{})
	if err != nil {
		t.Fatalf("Query = %v after %d attempts", err, attempts)
	}
	if page == nil {
		t.Fatal("Query returned nil page")
	}
	if attempts != failures+1 {
		t.Fatalf("attempts = %d, want %d", attempts, failures+1)
	}
	retrying := 0
	for _, s := range statuses {
		if s == channelSyncRetrying {
			retrying++
		}
	}
	if retrying != failures {
		t.Fatalf("progress = %v, want %d retrying reports", statuses, failures)
	}
}

func TestRetryingDialogQueryStopsOnSessionLost(t *testing.T) {
	attempts := 0
	base := qdialogs.QueryFunc(func(ctx context.Context, req qdialogs.Request) (tg.MessagesDialogsClass, error) {
		attempts++
		return nil, tgerr.New(401, "SESSION_REVOKED")
	})
	query := retryingDialogQuery{
		query:    base,
		progress: func(status, message string) {},
		wait:     func(context.Context, time.Duration) error { return nil },
	}
	_, err := query.Query(context.Background(), qdialogs.Request{})
	if !telegramSessionLost(err) {
		t.Fatalf("expected session lost to propagate, got %v", err)
	}
	if attempts != 1 {
		t.Fatalf("attempts = %d, want 1 (no retry on auth loss)", attempts)
	}
}

func TestRetryingDialogQueryHonorsContext(t *testing.T) {
	base := qdialogs.QueryFunc(func(ctx context.Context, req qdialogs.Request) (tg.MessagesDialogsClass, error) {
		return nil, errors.New("timeout")
	})
	ctx, cancel := context.WithCancel(context.Background())
	query := retryingDialogQuery{
		query:    base,
		progress: func(status, message string) {},
		wait: func(ctx context.Context, d time.Duration) error {
			cancel()
			return nil
		},
	}
	_, err := query.Query(ctx, qdialogs.Request{})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context cancellation, got %v", err)
	}
}
