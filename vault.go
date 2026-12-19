package main

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"os"
	"reflect"
	"runtime"
	"unicode/utf8"
)

const (
	vaultKeyMessage      = "凭据密钥不可用，请检查密钥文件、长度和权限"
	vaultCheckMessage    = "凭据库校验失败，请核对原密钥和数据库"
	vaultReadMessage     = "凭据读取失败，请核对原密钥和数据库"
	vaultSaveMessage     = "凭据保存失败，请检查数据、密钥和凭据库"
	vaultDeleteMessage   = "凭据删除失败，请核对原密钥和数据库"
	vaultAADPrefixString = "cloud-relay:vault:v1\x00"
	vaultSchema          = `CREATE TABLE IF NOT EXISTS vault(
    name TEXT PRIMARY KEY NOT NULL,
    nonce BLOB NOT NULL UNIQUE CHECK(length(nonce)=12),
    ciphertext BLOB NOT NULL CHECK(length(ciphertext)>=16))`
)

// VaultError carries only a fixed user-facing message. It must never expose a
// key, payload or driver error.
type VaultError struct {
	Message string
}

func (e *VaultError) Error() string { return e.Message }

func newVaultError(message string) error { return &VaultError{Message: message} }

var (
	errVaultKeyInvalid = errors.New("vault key invalid")
	errVaultRecord     = errors.New("vault record invalid")
)

// Vault is a small encrypted JSON record store in the application's existing
// SQLite connection.
type Vault struct {
	db      *sql.DB
	aead    cipher.AEAD
	enabled bool
}

func (v *Vault) Enabled() bool { return v.enabled }

// NewVault opens the vault. An empty keyPath leaves it disabled without
// creating any table or touching the key file.
func NewVault(db *sql.DB, keyPath string) (*Vault, error) {
	v := &Vault{db: db}
	if keyPath == "" {
		return v, nil
	}
	aead, err := vaultLoadKey(keyPath)
	if err != nil {
		return nil, newVaultError(vaultKeyMessage)
	}
	v.aead = aead
	v.enabled = true
	if _, err := db.Exec(vaultSchema); err != nil {
		return nil, newVaultError(vaultCheckMessage)
	}
	if err := v.verifyRows(context.Background(), db); err != nil {
		return nil, newVaultError(vaultCheckMessage)
	}
	return v, nil
}

// vaultLoadKey mirrors vault.py's _load_key: lstat first to refuse symlinks and
// non-regular files, then fstat/read on the opened descriptor. POSIX ownership
// and permission checks are skipped on Windows, where ACLs take their place.
func vaultLoadKey(path string) (cipher.AEAD, error) {
	before, err := os.Lstat(path)
	if err != nil || before.Mode()&os.ModeSymlink != 0 || !before.Mode().IsRegular() {
		return nil, errVaultKeyInvalid
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, errVaultKeyInvalid
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() != 32 {
		return nil, errVaultKeyInvalid
	}
	if !os.SameFile(before, info) {
		return nil, errVaultKeyInvalid
	}
	if runtime.GOOS != "windows" {
		perm := info.Mode().Perm()
		if perm != 0o400 && perm != 0o600 {
			return nil, errVaultKeyInvalid
		}
		uid, ok := vaultFileUID(info)
		if !ok || uid != uint32(os.Geteuid()) {
			return nil, errVaultKeyInvalid
		}
	}
	key, err := io.ReadAll(io.LimitReader(f, 33))
	if err != nil || len(key) != 32 {
		return nil, errVaultKeyInvalid
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, errVaultKeyInvalid
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, errVaultKeyInvalid
	}
	return gcm, nil
}

// vaultFileUID reads the Uid field from the platform's FileInfo.Sys() value
// without depending on a unix-only concrete type.
func vaultFileUID(info os.FileInfo) (uint32, bool) {
	rv := reflect.ValueOf(info.Sys())
	if rv.Kind() == reflect.Pointer {
		if rv.IsNil() {
			return 0, false
		}
		rv = rv.Elem()
	}
	if rv.Kind() != reflect.Struct {
		return 0, false
	}
	field := rv.FieldByName("Uid")
	if !field.IsValid() {
		return 0, false
	}
	switch field.Kind() {
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return uint32(field.Uint()), true
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		n := field.Int()
		if n < 0 {
			return 0, false
		}
		return uint32(n), true
	}
	return 0, false
}

func vaultAAD(name string) []byte {
	aad := make([]byte, 0, len(vaultAADPrefixString)+len(name))
	aad = append(aad, vaultAADPrefixString...)
	aad = append(aad, name...)
	return aad
}

// decryptRecord opens one vault row and requires the plaintext to be a JSON
// object (a map), just like the Python implementation.
func (v *Vault) decryptRecord(name string, nonce, ciphertext []byte) (map[string]any, error) {
	if v.aead == nil || len(nonce) != 12 {
		return nil, errVaultRecord
	}
	plain, err := v.aead.Open(nil, nonce, ciphertext, vaultAAD(name))
	if err != nil {
		return nil, errVaultRecord
	}
	if !utf8.Valid(plain) {
		return nil, errVaultRecord
	}
	var value any
	if err := json.Unmarshal(plain, &value); err != nil {
		return nil, errVaultRecord
	}
	data, ok := value.(map[string]any)
	if !ok || data == nil {
		return nil, errVaultRecord
	}
	return data, nil
}

type vaultExecer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

// verifyRows proves every stored row decrypts under the loaded key.
func (v *Vault) verifyRows(ctx context.Context, q vaultExecer) error {
	rows, err := q.QueryContext(ctx, `SELECT name,nonce,ciphertext FROM vault`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var name string
		var nonce, ciphertext []byte
		if err := rows.Scan(&name, &nonce, &ciphertext); err != nil {
			return err
		}
		if _, err := v.decryptRecord(name, nonce, ciphertext); err != nil {
			return err
		}
	}
	return rows.Err()
}

func (v *Vault) Get(name string) (map[string]any, error) {
	if !v.enabled {
		return nil, nil
	}
	var nonce, ciphertext []byte
	err := v.db.QueryRow(`SELECT nonce,ciphertext FROM vault WHERE name=?`, name).Scan(&nonce, &ciphertext)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, newVaultError(vaultReadMessage)
	}
	data, err := v.decryptRecord(name, nonce, ciphertext)
	if err != nil {
		return nil, newVaultError(vaultReadMessage)
	}
	return data, nil
}

// writeRecord runs the write on the given connection or transaction inside
// SAVEPOINT vault_write: the same snapshot it is about to change is fully
// verified first. Any failure rolls the savepoint back without touching the
// caller's transaction.
func (v *Vault) writeRecord(ctx context.Context, db vaultExecer, query string, args ...any) error {
	if _, err := db.ExecContext(ctx, "SAVEPOINT vault_write"); err != nil {
		return err
	}
	released := false
	defer func() {
		if !released {
			_, _ = db.ExecContext(context.Background(), "ROLLBACK TO vault_write")
			_, _ = db.ExecContext(context.Background(), "RELEASE vault_write")
		}
	}()

	if err := v.verifyRows(ctx, db); err != nil {
		return err
	}
	if _, err := db.ExecContext(ctx, query, args...); err != nil {
		return err
	}
	if _, err := db.ExecContext(ctx, "RELEASE vault_write"); err != nil {
		return err
	}
	released = true
	return nil
}

func vaultJSON(data map[string]any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(data); err != nil {
		return nil, err
	}
	out := buf.Bytes()
	if len(out) > 0 && out[len(out)-1] == '\n' {
		out = out[:len(out)-1]
	}
	return out, nil
}

func (v *Vault) seal(name string, data map[string]any) (nonce, sealed []byte, err error) {
	if data == nil {
		return nil, nil, newVaultError(vaultSaveMessage)
	}
	payload, err := vaultJSON(data)
	if err != nil {
		return nil, nil, newVaultError(vaultSaveMessage)
	}
	nonce = make([]byte, 12)
	if _, err := rand.Read(nonce); err != nil {
		return nil, nil, newVaultError(vaultSaveMessage)
	}
	sealed = v.aead.Seal(nil, nonce, payload, vaultAAD(name))
	return nonce, sealed, nil
}

const vaultUpsert = `INSERT INTO vault(name,nonce,ciphertext) VALUES(?,?,?)
                    ON CONFLICT(name) DO UPDATE SET nonce=excluded.nonce,
                    ciphertext=excluded.ciphertext`

func (v *Vault) Set(ctx context.Context, name string, data map[string]any) error {
	if !v.enabled {
		return nil
	}
	nonce, sealed, err := v.seal(name, data)
	if err != nil {
		return err
	}
	conn, err := v.db.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	if err := v.writeRecord(ctx, conn, vaultUpsert, name, nonce, sealed); err != nil {
		return newVaultError(vaultSaveMessage)
	}
	return nil
}

// SetInTx writes the record on the caller's transaction connection, so it
// never grabs a second pooled connection. With SetMaxOpenConns(1), calling
// Set from inside a transaction would otherwise deadlock forever.
func (v *Vault) SetInTx(ctx context.Context, tx *sql.Tx, name string, data map[string]any) error {
	if !v.enabled {
		return nil
	}
	nonce, sealed, err := v.seal(name, data)
	if err != nil {
		return err
	}
	if err := v.writeRecord(ctx, tx, vaultUpsert, name, nonce, sealed); err != nil {
		return newVaultError(vaultSaveMessage)
	}
	return nil
}

func (v *Vault) Delete(name string) error {
	if !v.enabled {
		return nil
	}
	conn, err := v.db.Conn(context.Background())
	if err != nil {
		return err
	}
	defer conn.Close()
	if err := v.writeRecord(context.Background(), conn, `DELETE FROM vault WHERE name=?`, name); err != nil {
		return newVaultError(vaultDeleteMessage)
	}
	return nil
}
