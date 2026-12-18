package main

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	_ "modernc.org/sqlite"
)

func adminTestDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "tasks.db"))
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { db.Close() })
	return db
}

func adminTestClearEnv(t *testing.T) {
	t.Helper()
	t.Setenv("ADMIN_USERNAME", "")
	t.Setenv("ADMIN_PASSWORD", "")
	t.Setenv("ADMIN_SHA256", "")
}

func adminTestNew(t *testing.T, db *sql.DB, username, password, digest string) *AdminAuth {
	t.Helper()
	t.Setenv("ADMIN_USERNAME", username)
	t.Setenv("ADMIN_PASSWORD", password)
	t.Setenv("ADMIN_SHA256", digest)
	auth, err := NewAdminAuth(db)
	if err != nil {
		t.Fatal(err)
	}
	return auth
}

func adminTestStored(t *testing.T, db *sql.DB) *Account {
	t.Helper()
	account, err := adminLoadAccount(context.Background(), db)
	if err != nil || account == nil {
		t.Fatalf("stored account = %v, %v", account, err)
	}
	return account
}

func TestAdminValidateUsernameAndPassword(t *testing.T) {
	validNames := []string{"admin", "初始管理", strings.Repeat("a", 64), "a-_中"}
	for _, name := range validNames {
		if err := ValidateUsername(name); err != nil {
			t.Errorf("ValidateUsername(%q) = %v", name, err)
		}
	}
	invalidNames := []string{"", strings.Repeat("a", 65), "a:b", "a b", "a\tb", "a\nb", "a\x01b",
		string([]byte{0xff})}
	for _, name := range invalidNames {
		err := ValidateUsername(name)
		if err == nil || err.Error() != adminUsernameMessage {
			t.Errorf("ValidateUsername(%q) = %v", name, err)
		}
	}
	if err := ValidatePassword("x"); err != nil {
		t.Error(err)
	}
	if err := ValidatePassword(" " + strings.Repeat("云🚀", 140) + "\t "); err != nil {
		t.Error(err)
	}
	if err := ValidatePassword(""); err == nil || err.Error() != adminPasswordMessage {
		t.Errorf("empty password: %v", err)
	}
	if err := ValidatePassword(string([]byte{0xff, 0xfe})); err == nil || err.Error() != adminEncodingMessage {
		t.Errorf("invalid encoding: %v", err)
	}
}

func TestAdminNewConfig(t *testing.T) {
	adminTestClearEnv(t)
	db := adminTestDB(t)
	if _, err := NewAdminAuth(db); err == nil || err.Error() != adminConfigMessage {
		t.Fatalf("NewAdminAuth without credentials = %v", err)
	}
	if _, err := NewAdminAuth(db); err == nil || err.Error() != adminConfigMessage {
		t.Fatalf("NewAdminAuth without credentials = %v", err)
	}
	for _, digest := range []string{"", "abc", strings.Repeat("A", 64), strings.Repeat("g", 64)} {
		t.Setenv("ADMIN_SHA256", digest)
		if _, err := NewAdminAuth(db); err == nil || err.Error() != adminConfigMessage {
			t.Fatalf("digest %q accepted: %v", digest, err)
		}
	}
	t.Setenv("ADMIN_SHA256", "")
	t.Setenv("ADMIN_PASSWORD", "pw")
	t.Setenv("ADMIN_USERNAME", "bad name")
	if _, err := NewAdminAuth(db); err == nil || err.Error() != adminUsernameMessage {
		t.Fatalf("invalid ADMIN_USERNAME: %v", err)
	}
	t.Setenv("ADMIN_USERNAME", "")
	auth := adminTestNew(t, db, "", "pw", "")
	if SavedUsername(db) != "admin" {
		t.Fatalf("default username = %q", SavedUsername(db))
	}
	if account := adminTestStored(t, db); !strings.HasPrefix(account.Verifier, "scrypt:") {
		t.Fatalf("verifier = %q", account.Verifier)
	}
	_ = auth
}

func TestAdminScryptRoundTrip(t *testing.T) {
	db := adminTestDB(t)
	adminTestClearEnv(t)
	t.Setenv("ADMIN_USERNAME", "初始管理")
	t.Setenv("ADMIN_PASSWORD", "secret")
	auth, err := NewAdminAuth(db)
	if err != nil {
		t.Fatal(err)
	}
	account := adminTestStored(t, db)
	if !strings.HasPrefix(account.Verifier, "scrypt:") {
		t.Fatalf("verifier = %q", account.Verifier)
	}
	parts := strings.Split(account.Verifier, ":")
	if len(parts) != 3 || len(parts[1]) != 32 || len(parts[2]) != 64 {
		t.Fatalf("verifier format = %q", account.Verifier)
	}
	got, err := auth.Verify(context.Background(), "初始管理", "secret", "peer")
	if err != nil || got == nil || got.Username != "初始管理" {
		t.Fatalf("Verify = %v, %v", got, err)
	}
	if got2, err := auth.Verify(context.Background(), "初始管理", "wrong", "peer"); got2 != nil || err != nil {
		t.Fatalf("wrong password = %v, %v", got2, err)
	}
	if got3, err := auth.Verify(context.Background(), "other", "secret", "peer"); got3 != nil || err != nil {
		t.Fatalf("wrong username = %v, %v", got3, err)
	}
	derived, err := adminDerive("secret", bytesRange(16))
	if err != nil {
		t.Fatal(err)
	}
	if derived != "7498c7db8138357ea7ce95704f7b636aae1f8a854f76f3325ba6c67f963ad1ec" {
		t.Fatalf("scrypt vector = %s", derived)
	}
}

func bytesRange(n int) []byte {
	out := make([]byte, n)
	for i := range out {
		out[i] = byte(i)
	}
	return out
}

func TestAdminSha256Upgrade(t *testing.T) {
	db := adminTestDB(t)
	adminTestClearEnv(t)
	password := "legacy-password"
	sum := sha256.Sum256([]byte(password))
	digest := hex.EncodeToString(sum[:])
	t.Setenv("ADMIN_USERNAME", "admin")
	t.Setenv("ADMIN_SHA256", digest)
	auth, err := NewAdminAuth(db)
	if err != nil {
		t.Fatal(err)
	}
	if account := adminTestStored(t, db); account.Verifier != "sha256:"+digest {
		t.Fatalf("initial verifier = %q", account.Verifier)
	}
	got, err := auth.Verify(context.Background(), "admin", password, "peer")
	if err != nil || got == nil {
		t.Fatalf("legacy Verify = %v, %v", got, err)
	}
	if !strings.HasPrefix(got.Verifier, "scrypt:") {
		t.Fatalf("returned verifier = %q", got.Verifier)
	}
	stored := adminTestStored(t, db)
	if stored.Verifier != got.Verifier || !strings.HasPrefix(stored.Verifier, "scrypt:") {
		t.Fatalf("stored verifier after upgrade = %q", stored.Verifier)
	}
	if got2, err := auth.Verify(context.Background(), "admin", password, "peer"); err != nil || got2 == nil {
		t.Fatalf("Verify after upgrade = %v, %v", got2, err)
	}
	if got3, err := auth.Verify(context.Background(), "admin", "bad", "peer"); got3 != nil || err != nil {
		t.Fatalf("wrong after upgrade = %v, %v", got3, err)
	}
}

func TestAdminChangeClearsSessions(t *testing.T) {
	db := adminTestDB(t)
	auth := adminTestNew(t, db, "admin", "secret", "")
	account, err := auth.Verify(context.Background(), "admin", "secret", "peer")
	if err != nil || account == nil {
		t.Fatal(err)
	}
	token := auth.Open(account)
	if len(token) != 43 {
		t.Fatalf("token length = %d", len(token))
	}
	if got := auth.Read(token); got == nil || *got != *account {
		t.Fatal("session not readable")
	}
	if err := ValidateUsername("bad:name"); err == nil {
		t.Fatal("invalid username accepted")
	}
	if _, err := auth.Change(context.Background(), account, "admin", "secret", "", "peer"); err == nil || err.Error() != adminUnchangedError {
		t.Fatalf("no-op change = %v", err)
	}
	if _, err := auth.Change(context.Background(), account, "bad:name", "secret", "newsecret", "peer"); err == nil || err.Error() != adminUsernameMessage {
		t.Fatalf("invalid change username = %v", err)
	}
	if got, err := auth.Change(context.Background(), account, "manager", "wrong", "newsecret", "peer"); got != nil || err != nil {
		t.Fatalf("wrong current password = %v, %v", got, err)
	}
	changed, err := auth.Change(context.Background(), account, "manager", "secret", "newsecret", "peer")
	if err != nil || changed == nil || changed.Username != "manager" {
		t.Fatalf("Change = %v, %v", changed, err)
	}
	if auth.Read(token) != nil {
		t.Fatal("old session survived change")
	}
	if got, err := auth.Verify(context.Background(), "admin", "secret", "peer"); got != nil || err != nil {
		t.Fatalf("old credentials still work: %v, %v", got, err)
	}
	if got, err := auth.Verify(context.Background(), "manager", "newsecret", "peer"); err != nil || got == nil {
		t.Fatalf("new credentials do not work: %v, %v", got, err)
	}
}

func TestAdminRateLimit(t *testing.T) {
	db := adminTestDB(t)
	auth := adminTestNew(t, db, "admin", "secret", "")
	ctx := context.Background()
	for i := 0; i < FailLimit; i++ {
		got, err := auth.Verify(ctx, "admin", "wrong", "1.2.3.4")
		if got != nil || err != nil {
			t.Fatalf("attempt %d = %v, %v", i, got, err)
		}
	}
	if got, err := auth.Verify(ctx, "admin", "secret", "1.2.3.4"); got != nil {
		t.Fatalf("correct password after limit = %v", got)
	} else {
		var limited *RateLimited
		if !errors.As(err, &limited) {
			t.Fatalf("error after limit = %T %v", err, err)
		}
	}
	if got, err := auth.Verify(ctx, "admin", "secret", "5.6.7.8"); err != nil || got == nil {
		t.Fatalf("other peer blocked: %v, %v", got, err)
	}
	// A success clears the peer's failure count.
	for i := 0; i < FailLimit-1; i++ {
		_, _ = auth.Verify(ctx, "admin", "wrong", "9.9.9.9")
	}
	if got, err := auth.Verify(ctx, "admin", "secret", "9.9.9.9"); err != nil || got == nil {
		t.Fatalf("success before limit = %v, %v", got, err)
	}
	for i := 0; i < FailLimit; i++ {
		if _, err := auth.Verify(ctx, "admin", "wrong", "9.9.9.9"); err != nil {
			t.Fatalf("count not cleared: %v", err)
		}
	}
}

func TestAdminSessionLifecycle(t *testing.T) {
	db := adminTestDB(t)
	auth := adminTestNew(t, db, "admin", "secret", "")
	account, _ := auth.Verify(context.Background(), "admin", "secret", "peer")
	token := auth.Open(account)
	if len(token) != 43 || strings.ContainsAny(token, "+/=") {
		t.Fatalf("bad token %q", token)
	}
	if auth.SessionID(token) == "" || auth.SessionID(token) != auth.SessionID(token) || len(auth.SessionID(token)) != 64 {
		t.Fatal("SessionID")
	}
	if auth.SessionID("short") != "" {
		t.Fatal("invalid token has session id")
	}
	if got := auth.Read(token); got == nil || *got != *account {
		t.Fatal("Read")
	}
	auth.Close(token)
	if auth.Read(token) != nil {
		t.Fatal("Read after Close")
	}
	first := auth.Open(account)
	for i := 0; i < 63; i++ {
		auth.Open(account)
	}
	if auth.Read(first) == nil {
		t.Fatal("64th session evicted too early")
	}
	auth.Open(account)
	if auth.Read(first) != nil {
		t.Fatal("oldest session not evicted")
	}
	// Expire the remaining session by editing its record (same-package test).
	elem := auth.sessionOrder.Front()
	elem.Value.(*adminSessionRecord).until = time.Now().Add(-time.Second)
	if auth.Read(elem.Value.(*adminSessionRecord).key) != nil {
		t.Fatal("expired session still valid")
	}
}

func TestAdminResetAccountAndSavedUsername(t *testing.T) {
	db := adminTestDB(t)
	adminTestClearEnv(t)
	if got := SavedUsername(db); got != "admin" {
		t.Fatalf("SavedUsername empty = %q", got)
	}
	auth := adminTestNew(t, db, "admin", "secret", "")
	if got := SavedUsername(db); got != "admin" {
		t.Fatalf("SavedUsername = %q", got)
	}
	if err := ResetAccount(db, "bad:name", "pw"); err == nil || err.Error() != adminUsernameMessage {
		t.Fatalf("ResetAccount invalid username = %v", err)
	}
	if err := ResetAccount(db, "recovered", ""); err == nil || err.Error() != adminPasswordMessage {
		t.Fatalf("ResetAccount empty password = %v", err)
	}
	if err := ResetAccount(db, "recovered", "new password"); err != nil {
		t.Fatal(err)
	}
	if got := SavedUsername(db); got != "recovered" {
		t.Fatalf("SavedUsername after reset = %q", got)
	}
	if got, err := auth.Verify(context.Background(), "recovered", "new password", "peer"); err != nil || got == nil {
		t.Fatalf("Verify after reset = %v, %v", got, err)
	}
	if got, err := auth.Verify(context.Background(), "admin", "secret", "peer"); got != nil || err != nil {
		t.Fatalf("old credentials work after reset: %v, %v", got, err)
	}
}

func TestAdminExistingAccountIgnoresEnv(t *testing.T) {
	db := adminTestDB(t)
	auth := adminTestNew(t, db, "admin", "secret", "")
	_ = auth
	t.Setenv("ADMIN_PASSWORD", "different")
	t.Setenv("ADMIN_USERNAME", "different")
	auth2, err := NewAdminAuth(db)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := auth2.Verify(context.Background(), "admin", "secret", "peer"); err != nil || got == nil {
		t.Fatalf("existing account changed: %v, %v", got, err)
	}
}
