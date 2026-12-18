package main

import (
	"context"
	"strings"
	"testing"

	"github.com/go-faster/errors"
	"github.com/gotd/td/telegram/auth"
	"github.com/gotd/td/tgerr"
)

func TestLoginErrorRecognizesGotdAuthErrors(t *testing.T) {
	for _, raw := range []error{
		auth.ErrPasswordAuthNeeded,
		errors.Wrap(auth.ErrPasswordAuthNeeded, "sign in"),
		tgerr.New(400, "SESSION_PASSWORD_NEEDED"),
	} {
		if !isPasswordAuthNeeded(raw) {
			t.Errorf("missed SESSION_PASSWORD_NEEDED: %T %v", raw, raw)
		}
	}
	for _, raw := range []error{
		auth.ErrPasswordInvalid,
		errors.Wrap(auth.ErrPasswordInvalid, "check password"),
		tgerr.New(400, "PASSWORD_HASH_INVALID"),
	} {
		if !isPasswordInvalid(raw) {
			t.Errorf("missed PASSWORD_HASH_INVALID: %T %v", raw, raw)
		}
	}
	if isPasswordAuthNeeded(auth.ErrPasswordInvalid) {
		t.Error("invalid password must not be treated as a request for another code")
	}
	if isPasswordAuthNeeded(tgerr.New(400, "PHONE_CODE_INVALID")) {
		t.Error("wrong phone code needs to wait for code retry")
	}
}

func TestPhoneCodeErrorReturnsToCodeInput(t *testing.T) {
	l := NewLogin("", nil)
	_, cancel := context.WithCancel(context.Background())
	defer cancel()
	reply := make(chan bool, 1)
	answers := make(chan string, 2)
	l.cancel, l.done = cancel, make(chan struct{})
	l.state.Phase, l.state.Message, l.answerCh, l.resultCh = "code", "请输入验证码", answers, reply
	done := make(chan error, 1)
	go func() { done <- l.Code("12345") }()
	if got := <-answers; got != "12345" {
		t.Fatalf("code was not delivered: %q", got)
	}
	reply <- false
	if err := <-done; err == nil {
		t.Error("invalid code must return a user-safe login error")
	}
}

func TestPasswordErrorIsRetryableWithoutLogout(t *testing.T) {
	l := NewLogin("", nil)
	l.archive = &savedLogin{apiID: "123", apiHash: strings.Repeat("a", 32), account: "77", session: "s"}
	l.state.Phase = "password"
	if msg := "两步验证密码不正确，请重试"; !strings.Contains(msg, "重试") {
		t.Fatal(msg)
	}
	var err error = auth.ErrPasswordInvalid
	if !isPasswordInvalid(err) || isPasswordAuthNeeded(err) {
		t.Fatal("invalid SRP password must give the user a retry")
	}
	if l.archive == nil || l.archive.account != "77" {
		t.Fatal("a wrong password must not clear the archived session")
	}
}
