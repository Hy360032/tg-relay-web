package main

import (
	"container/list"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"golang.org/x/crypto/scrypt"
)

const SessionCookie = "relay_session"
const SessionSeconds = 12 * 60 * 60
const FailLimit = 8
const FailWindow = 60 * time.Second

const (
	adminUsernameMessage = "用户名需为 1 至 64 个字符，不能含空白或冒号"
	adminPasswordMessage = "请填写密码"
	adminEncodingMessage = "密码编码无效"
	adminConfigMessage   = "请先设置 ADMIN_PASSWORD 或现有 ADMIN_SHA256，再启动云递"
	adminUnchangedError  = "请填写要修改的用户名或新密码"
)

// RateLimited is returned when a peer has made too many failed attempts.
type RateLimited struct{}

func (RateLimited) Error() string { return "尝试次数过多，请稍后再试" }

type Account struct {
	Username string
	Verifier string
}

func ValidateUsername(value string) error {
	if !utf8.ValidString(value) {
		return errors.New(adminUsernameMessage)
	}
	n := utf8.RuneCountInString(value)
	if n < 1 || n > 64 {
		return errors.New(adminUsernameMessage)
	}
	for _, r := range value {
		if r == ':' || unicode.IsSpace(r) || !strconv.IsPrint(r) {
			return errors.New(adminUsernameMessage)
		}
	}
	return nil
}

func ValidatePassword(value string) error {
	if value == "" {
		return errors.New(adminPasswordMessage)
	}
	if !utf8.ValidString(value) {
		return errors.New(adminEncodingMessage)
	}
	return nil
}

// adminDerive matches hashlib.scrypt(n=2**15, r=8, p=3, dklen=32).hex().
func adminDerive(password string, salt []byte) (string, error) {
	derived, err := scrypt.Key([]byte(password), salt, 1<<15, 8, 3, 32)
	if err != nil {
		return "", err
	}
	return hex.EncodeToString(derived), nil
}

func adminNewVerifier(password string) (string, error) {
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	derived, err := adminDerive(password, salt)
	if err != nil {
		return "", err
	}
	return "scrypt:" + hex.EncodeToString(salt) + ":" + derived, nil
}

func adminPasswordMatches(account *Account, username, password string) bool {
	if ValidateUsername(username) != nil || ValidatePassword(password) != nil {
		return false
	}
	method, rest, ok := strings.Cut(account.Verifier, ":")
	if !ok {
		return false
	}
	var found string
	if method == "sha256" {
		sum := sha256.Sum256([]byte(password))
		found = hex.EncodeToString(sum[:])
	} else {
		saltHex, body, ok := strings.Cut(rest, ":")
		if !ok {
			return false
		}
		salt, err := hex.DecodeString(saltHex)
		if err != nil {
			return false
		}
		found, err = adminDerive(password, salt)
		if err != nil {
			return false
		}
		rest = body
	}
	samePassword := subtle.ConstantTimeCompare([]byte(found), []byte(rest)) == 1
	return subtle.ConstantTimeCompare([]byte(username), []byte(account.Username)) == 1 && samePassword
}

func adminEnsureTable(db *sql.DB) error {
	_, err := db.Exec(`CREATE TABLE IF NOT EXISTS admin_account (
        id INTEGER PRIMARY KEY CHECK(id=1), username TEXT NOT NULL, verifier TEXT NOT NULL
    )`)
	return err
}

func adminLoadAccount(ctx context.Context, db *sql.DB) (*Account, error) {
	var account Account
	err := db.QueryRowContext(ctx, `SELECT username, verifier FROM admin_account WHERE id=1`).
		Scan(&account.Username, &account.Verifier)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &account, nil
}

type adminSessionRecord struct {
	key     string
	until   time.Time
	account Account
}

type adminFailureRecord struct {
	peer  string
	first time.Time
	count int
}

type AdminAuth struct {
	db *sql.DB
	mu sync.Mutex

	sessions     map[string]*list.Element
	sessionOrder *list.List
	failures     map[string]*list.Element
	failureOrder *list.List
}

func NewAdminAuth(db *sql.DB) (*AdminAuth, error) {
	if err := adminEnsureTable(db); err != nil {
		return nil, err
	}
	saved, err := adminLoadAccount(context.Background(), db)
	if err != nil {
		return nil, err
	}
	if saved == nil {
		username := os.Getenv("ADMIN_USERNAME")
		if username == "" {
			username = "admin"
		}
		if err := ValidateUsername(username); err != nil {
			return nil, err
		}
		password := os.Getenv("ADMIN_PASSWORD")
		digest := os.Getenv("ADMIN_SHA256")
		var verifier string
		if password != "" {
			if err := ValidatePassword(password); err != nil {
				return nil, err
			}
			verifier, err = adminNewVerifier(password)
			if err != nil {
				return nil, err
			}
		} else if adminIsHexDigest(digest) {
			verifier = "sha256:" + digest
		} else {
			return nil, errors.New(adminConfigMessage)
		}
		if _, err := db.Exec(`INSERT OR IGNORE INTO admin_account VALUES(1,?,?)`, username, verifier); err != nil {
			return nil, err
		}
	}
	return &AdminAuth{
		db:           db,
		sessions:     make(map[string]*list.Element),
		sessionOrder: list.New(),
		failures:     make(map[string]*list.Element),
		failureOrder: list.New(),
	}, nil
}

func adminIsHexDigest(value string) bool {
	if len(value) != 64 {
		return false
	}
	for i := 0; i < len(value); i++ {
		c := value[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

func (a *AdminAuth) adminReplace(ctx context.Context, old, new *Account) (bool, error) {
	res, err := a.db.ExecContext(ctx, `UPDATE admin_account SET username=?, verifier=?
                                    WHERE id=1 AND username=? AND verifier=?`,
		new.Username, new.Verifier, old.Username, old.Verifier)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	return n == 1, nil
}

// adminAttempt is admin_auth._verify: failure accounting per peer and the
// actual credential comparison. It must be called with a.mu held.
func (a *AdminAuth) adminAttempt(account *Account, username, password, peer string) (bool, error) {
	now := time.Now()
	var rec *adminFailureRecord
	elem := a.failures[peer]
	if elem != nil {
		rec = elem.Value.(*adminFailureRecord)
		if now.Sub(rec.first) >= FailWindow {
			rec.first = now
			rec.count = 0
		}
	} else {
		rec = &adminFailureRecord{peer: peer, first: now}
	}
	if rec.count >= FailLimit {
		return false, &RateLimited{}
	}
	if account != nil && adminPasswordMatches(account, username, password) {
		if elem != nil {
			delete(a.failures, peer)
			a.failureOrder.Remove(elem)
		}
		return true, nil
	}
	rec.count++
	if elem == nil {
		elem = a.failureOrder.PushBack(rec)
		a.failures[peer] = elem
	} else {
		a.failureOrder.MoveToBack(elem)
	}
	if a.failureOrder.Len() > 1024 {
		front := a.failureOrder.Front()
		old := front.Value.(*adminFailureRecord)
		delete(a.failures, old.peer)
		a.failureOrder.Remove(front)
	}
	return false, nil
}

func (a *AdminAuth) Verify(ctx context.Context, username, password, peer string) (*Account, error) {
	a.mu.Lock()
	defer a.mu.Unlock()

	account, err := adminLoadAccount(ctx, a.db)
	if err != nil {
		return nil, err
	}
	ok, err := a.adminAttempt(account, username, password, peer)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, nil
	}
	if strings.HasPrefix(account.Verifier, "sha256:") {
		verifier, err := adminNewVerifier(password)
		if err != nil {
			return nil, err
		}
		converted := &Account{Username: account.Username, Verifier: verifier}
		replaced, err := a.adminReplace(ctx, account, converted)
		if err != nil {
			return nil, err
		}
		if replaced {
			return converted, nil
		}
		return nil, nil
	}
	current, err := adminLoadAccount(ctx, a.db)
	if err != nil {
		return nil, err
	}
	if current != nil && *current == *account {
		return account, nil
	}
	return nil, nil
}

func (a *AdminAuth) Change(ctx context.Context, account *Account, username, currentPassword, newPassword, peer string) (*Account, error) {
	if err := ValidateUsername(username); err != nil {
		return nil, err
	}
	if newPassword != "" {
		if err := ValidatePassword(newPassword); err != nil {
			return nil, err
		}
	}
	if newPassword == "" && account != nil && username == account.Username {
		return nil, errors.New(adminUnchangedError)
	}

	a.mu.Lock()
	defer a.mu.Unlock()

	current, err := adminLoadAccount(ctx, a.db)
	if err != nil {
		return nil, err
	}
	if account == nil || current == nil || *current != *account {
		return nil, nil
	}
	ok, err := a.adminAttempt(account, account.Username, currentPassword, peer)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, nil
	}
	password := newPassword
	if password == "" {
		password = currentPassword
	}
	verifier, err := adminNewVerifier(password)
	if err != nil {
		return nil, err
	}
	changed := &Account{Username: username, Verifier: verifier}
	replaced, err := a.adminReplace(ctx, account, changed)
	if err != nil {
		return nil, err
	}
	if !replaced {
		return nil, nil
	}
	a.sessions = make(map[string]*list.Element)
	a.sessionOrder = list.New()
	return changed, nil
}

func adminSessionKey(token string) (string, bool) {
	if len(token) != 43 {
		return "", false
	}
	for i := 0; i < len(token); i++ {
		c := token[i]
		if !((c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '-' || c == '_') {
			return "", false
		}
	}
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:]), true
}

// SessionID returns the stable, sha256-derived session id for a valid token
// (empty string for an invalid token). It exists mainly for tests.
func (a *AdminAuth) SessionID(token string) string {
	key, ok := adminSessionKey(token)
	if !ok {
		return ""
	}
	return key
}

func (a *AdminAuth) Open(account *Account) string {
	a.mu.Lock()
	defer a.mu.Unlock()

	now := time.Now()
	for elem := a.sessionOrder.Front(); elem != nil; {
		next := elem.Next()
		rec := elem.Value.(*adminSessionRecord)
		keep := rec.until.After(now) && account != nil && rec.account == *account
		if !keep {
			delete(a.sessions, rec.key)
			a.sessionOrder.Remove(elem)
		}
		elem = next
	}
	if a.sessionOrder.Len() >= 64 {
		front := a.sessionOrder.Front()
		rec := front.Value.(*adminSessionRecord)
		delete(a.sessions, rec.key)
		a.sessionOrder.Remove(front)
	}
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return ""
	}
	token := base64.RawURLEncoding.EncodeToString(raw)
	key := a.SessionID(token)
	rec := &adminSessionRecord{key: key, until: now.Add(time.Duration(SessionSeconds) * time.Second), account: *account}
	a.sessions[key] = a.sessionOrder.PushBack(rec)
	return token
}

func (a *AdminAuth) Read(token string) *Account {
	a.mu.Lock()
	defer a.mu.Unlock()

	key, ok := adminSessionKey(token)
	if !ok {
		return nil
	}
	elem := a.sessions[key]
	if elem == nil {
		return nil
	}
	rec := elem.Value.(*adminSessionRecord)
	if rec.until.After(time.Now()) {
		current, err := adminLoadAccount(context.Background(), a.db)
		if err == nil && current != nil && *current == rec.account {
			account := rec.account
			return &account
		}
	}
	delete(a.sessions, key)
	a.sessionOrder.Remove(elem)
	return nil
}

func (a *AdminAuth) Close(token string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	key, ok := adminSessionKey(token)
	if !ok {
		return
	}
	if elem := a.sessions[key]; elem != nil {
		delete(a.sessions, key)
		a.sessionOrder.Remove(elem)
	}
}

// ResetAccount is the console recovery path: it changes only the admin account.
func ResetAccount(db *sql.DB, username, password string) error {
	if err := ValidateUsername(username); err != nil {
		return err
	}
	if err := ValidatePassword(password); err != nil {
		return err
	}
	if err := adminEnsureTable(db); err != nil {
		return err
	}
	verifier, err := adminNewVerifier(password)
	if err != nil {
		return err
	}
	_, err = db.Exec(`INSERT INTO admin_account VALUES(1,?,?)
                  ON CONFLICT(id) DO UPDATE SET username=excluded.username, verifier=excluded.verifier`,
		username, verifier)
	return err
}

func SavedUsername(db *sql.DB) string {
	if err := adminEnsureTable(db); err != nil {
		return "admin"
	}
	account, err := adminLoadAccount(context.Background(), db)
	if err != nil || account == nil {
		return "admin"
	}
	return account.Username
}
