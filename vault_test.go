package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"

	_ "modernc.org/sqlite"
)

type vaultTestRow struct {
	Name       string
	Nonce      []byte
	Ciphertext []byte
}

func vaultTestDB(t *testing.T, path string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { db.Close() })
	return db
}

func vaultTestKey(t *testing.T, path string) {
	t.Helper()
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, key, 0o600); err != nil {
		t.Fatal(err)
	}
}

func vaultTestRows(t *testing.T, db *sql.DB) []vaultTestRow {
	t.Helper()
	rows, err := db.Query(`SELECT name,nonce,ciphertext FROM vault ORDER BY name`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []vaultTestRow
	for rows.Next() {
		var r vaultTestRow
		if err := rows.Scan(&r.Name, &r.Nonce, &r.Ciphertext); err != nil {
			t.Fatal(err)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func vaultTestWantError(t *testing.T, err error, want string) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected VaultError %q, got nil", want)
	}
	var ve *VaultError
	if !errors.As(err, &ve) {
		t.Fatalf("error is %T, not *VaultError: %v", err, err)
	}
	if err.Error() != want {
		t.Fatalf("error = %q, want %q", err.Error(), want)
	}
}

func TestVaultDisabled(t *testing.T) {
	db := vaultTestDB(t, filepath.Join(t.TempDir(), "records.db"))
	v, err := NewVault(db, "")
	if err != nil || v.Enabled() {
		t.Fatalf("NewVault(disabled) = %v, %v", v, err)
	}
	sample := map[string]any{"credential": "marker"}
	if err := v.Set(context.Background(), "test", sample); err != nil {
		t.Fatal(err)
	}
	if err := v.Delete("test"); err != nil {
		t.Fatal(err)
	}
	if got, err := v.Get("test"); got != nil || err != nil {
		t.Fatalf("Get = %v, %v", got, err)
	}
	var count int
	if err := db.QueryRow(`SELECT count(*) FROM sqlite_master`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("disabled vault created %d schema objects", count)
	}
}

func TestVaultFreshNonceAndRestart(t *testing.T) {
	root := t.TempDir()
	dbPath := filepath.Join(root, "records.db")
	keyPath := filepath.Join(root, "sample.key")
	vaultTestKey(t, keyPath)
	db := vaultTestDB(t, dbPath)
	if _, err := db.Exec(`PRAGMA journal_mode=WAL`); err != nil {
		t.Fatal(err)
	}
	v, err := NewVault(db, keyPath)
	if err != nil || !v.Enabled() {
		t.Fatalf("NewVault = %v, %v", v, err)
	}
	marker := strings.Repeat("a1", 32)
	sample := map[string]any{"credential": marker, "nested": []any{"内容", float64(5), false}}
	name := "测试\x00/🦋"
	if err := v.Set(context.Background(), name, sample); err != nil {
		t.Fatal(err)
	}
	first := vaultTestRows(t, db)[0]
	if err := v.Set(context.Background(), name, sample); err != nil {
		t.Fatal(err)
	}
	second := vaultTestRows(t, db)[0]
	if len(first.Nonce) != 12 {
		t.Fatalf("nonce length = %d", len(first.Nonce))
	}
	if bytes.Equal(first.Nonce, second.Nonce) || bytes.Equal(first.Ciphertext, second.Ciphertext) {
		t.Fatal("second set reused nonce or ciphertext")
	}
	if _, err := db.Exec(`PRAGMA wal_checkpoint(FULL)`); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		data, err := os.ReadFile(filepath.Join(root, entry.Name()))
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(data, []byte(marker)) {
			t.Fatalf("plaintext marker leaked in %s", entry.Name())
		}
	}
	other := vaultTestDB(t, dbPath)
	reopened, err := NewVault(other, keyPath)
	if err != nil {
		t.Fatal(err)
	}
	got, err := reopened.Get(name)
	if err != nil || !reflect.DeepEqual(got, sample) {
		t.Fatalf("reopened Get = %#v, %v", got, err)
	}
	if err := reopened.Delete(name); err != nil {
		t.Fatal(err)
	}
	if got, err := v.Get(name); got != nil || err != nil {
		t.Fatalf("after delete Get = %v, %v", got, err)
	}
}

func TestVaultInvalidKeyFiles(t *testing.T) {
	root := t.TempDir()
	db := vaultTestDB(t, filepath.Join(root, "records.db"))
	if _, err := NewVault(db, root); err == nil {
		t.Fatal("directory accepted as key")
	} else {
		vaultTestWantError(t, err, vaultKeyMessage)
	}
	if _, err := NewVault(db, filepath.Join(root, "missing")); err == nil {
		t.Fatal("missing key accepted")
	} else {
		vaultTestWantError(t, err, vaultKeyMessage)
	}
	keyPath := filepath.Join(root, "sample.key")
	for _, size := range []int{0, 31, 33, 64} {
		data := make([]byte, size)
		if _, err := rand.Read(data); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(keyPath, data, 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := NewVault(db, keyPath); err == nil {
			t.Fatalf("key of %d bytes accepted", size)
		} else {
			vaultTestWantError(t, err, vaultKeyMessage)
		}
	}
}

func TestVaultKeyPermissionsAndSymlink(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("NAS POSIX ownership/mode checks")
	}
	root := t.TempDir()
	db := vaultTestDB(t, filepath.Join(root, "records.db"))
	keyPath := filepath.Join(root, "sample.key")
	vaultTestKey(t, keyPath)
	for _, mode := range []os.FileMode{0o644, 0o660, 0o700} {
		if err := os.Chmod(keyPath, mode); err != nil {
			t.Fatal(err)
		}
		if _, err := NewVault(db, keyPath); err == nil {
			t.Fatalf("mode %o accepted", mode)
		}
	}
	if err := os.Chmod(keyPath, 0o400); err != nil {
		t.Fatal(err)
	}
	if _, err := NewVault(db, keyPath); err != nil {
		t.Fatalf("mode 0400 rejected: %v", err)
	}
	link := filepath.Join(root, "link")
	if err := os.Symlink(keyPath, link); err != nil {
		t.Fatal(err)
	}
	if _, err := NewVault(db, link); err == nil {
		t.Fatal("symlink accepted as key")
	}
}

func TestVaultWrongKeyNeverOverwrites(t *testing.T) {
	root := t.TempDir()
	db := vaultTestDB(t, filepath.Join(root, "records.db"))
	keyPath := filepath.Join(root, "sample.key")
	vaultTestKey(t, keyPath)
	v, err := NewVault(db, keyPath)
	if err != nil {
		t.Fatal(err)
	}
	vaultTestKey(t, keyPath) // replace key with a different one
	other, err := NewVault(db, keyPath)
	if err != nil {
		t.Fatal(err)
	}
	marker := strings.Repeat("b2", 32)
	sample := map[string]any{"credential": marker, "nested": []any{"内容", float64(5), false}}
	if err := v.Set(context.Background(), "one", sample); err != nil {
		t.Fatal(err)
	}
	before := vaultTestRows(t, db)
	if _, err := NewVault(db, keyPath); err == nil {
		t.Fatal("vault with wrong key accepted")
	} else {
		vaultTestWantError(t, err, vaultCheckMessage)
	}
	actions := []func() error{
		func() error { _, err := other.Get("one"); return err },
		func() error { return other.Set(context.Background(), "one", map[string]any{}) },
		func() error { return other.Set(context.Background(), "two", map[string]any{}) },
		func() error { return other.Delete("one") },
	}
	for i, action := range actions {
		err := action()
		if err == nil {
			t.Fatalf("action %d succeeded with wrong key", i)
		}
		if strings.Contains(err.Error(), marker) {
			t.Fatalf("error leaked marker: %v", err)
		}
		if got := vaultTestRows(t, db); !reflect.DeepEqual(got, before) {
			t.Fatalf("action %d changed rows", i)
		}
	}
	got, err := v.Get("one")
	if err != nil || !reflect.DeepEqual(got, sample) {
		t.Fatalf("original vault lost data: %#v, %v", got, err)
	}
}

func TestVaultSwapAndTamper(t *testing.T) {
	root := t.TempDir()
	db := vaultTestDB(t, filepath.Join(root, "records.db"))
	keyPath := filepath.Join(root, "sample.key")
	vaultTestKey(t, keyPath)
	v, err := NewVault(db, keyPath)
	if err != nil {
		t.Fatal(err)
	}
	sample := map[string]any{"credential": "marker", "nested": []any{"内容", float64(5), false}}
	if err := v.Set(context.Background(), "one", sample); err != nil {
		t.Fatal(err)
	}
	if err := v.Set(context.Background(), "two", map[string]any{"other": float64(2)}); err != nil {
		t.Fatal(err)
	}
	for _, pair := range [][2]string{{"one", "temp"}, {"two", "one"}, {"temp", "two"}} {
		if _, err := db.Exec(`UPDATE vault SET name=? WHERE name=?`, pair[1], pair[0]); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"one", "two"} {
		if _, err := v.Get(name); err == nil {
			t.Fatalf("swapped record %q accepted", name)
		} else {
			vaultTestWantError(t, err, vaultReadMessage)
		}
	}
	if _, err := db.Exec(`UPDATE vault SET ciphertext=randomblob(32)`); err != nil {
		t.Fatal(err)
	}
	damaged := vaultTestRows(t, db)
	if err := v.Set(context.Background(), "one", sample); err == nil {
		t.Fatal("set succeeded over tampered vault")
	} else {
		vaultTestWantError(t, err, vaultSaveMessage)
	}
	if got := vaultTestRows(t, db); !reflect.DeepEqual(got, damaged) {
		t.Fatal("failed set changed damaged rows")
	}
	if _, err := NewVault(db, keyPath); err == nil {
		t.Fatal("tampered vault constructed")
	} else {
		vaultTestWantError(t, err, vaultCheckMessage)
	}
}

func TestVaultSerializationFailureKeepsRecordAndCallerTransaction(t *testing.T) {
	root := t.TempDir()
	db := vaultTestDB(t, filepath.Join(root, "records.db"))
	keyPath := filepath.Join(root, "sample.key")
	vaultTestKey(t, keyPath)
	v, err := NewVault(db, keyPath)
	if err != nil {
		t.Fatal(err)
	}
	sample := map[string]any{"credential": "marker", "nested": []any{"内容", float64(5), false}}
	if err := v.Set(context.Background(), "one", sample); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`BEGIN`); err != nil {
		t.Fatal(err)
	}
	if err := v.Set(context.Background(), "two", map[string]any{}); err != nil {
		t.Fatal(err)
	}
	if err := v.Set(context.Background(), "one", map[string]any{"bad": func() {}}); err == nil {
		t.Fatal("unserializable value accepted")
	} else {
		vaultTestWantError(t, err, vaultSaveMessage)
	}
	if got, err := v.Get("one"); err != nil || !reflect.DeepEqual(got, sample) {
		t.Fatalf("Get after failed set = %#v, %v", got, err)
	}
	if err := v.Delete("one"); err != nil {
		t.Fatal(err)
	}
	if got, err := v.Get("one"); got != nil || err != nil {
		t.Fatalf("Get after delete = %v, %v", got, err)
	}
	if _, err := db.Exec(`ROLLBACK`); err != nil {
		t.Fatal(err)
	}
	if got, err := v.Get("two"); got != nil || err != nil {
		t.Fatalf("two survived rollback: %v, %v", got, err)
	}
	if got, err := v.Get("one"); err != nil || !reflect.DeepEqual(got, sample) {
		t.Fatalf("one not restored by rollback: %#v, %v", got, err)
	}
}

// TestVaultPythonCompatibility uses a ciphertext produced by vault.py's
// AESGCM with the same key, nonce and AAD layout.
func TestVaultPythonCompatibility(t *testing.T) {
	root := t.TempDir()
	keyPath := filepath.Join(root, "sample.key")
	key := make([]byte, 32)
	for i := range key {
		key[i] = byte(i)
	}
	if err := os.WriteFile(keyPath, key, 0o600); err != nil {
		t.Fatal(err)
	}
	db := vaultTestDB(t, filepath.Join(root, "records.db"))
	if _, err := NewVault(db, keyPath); err != nil {
		t.Fatal(err)
	}
	name := "测试\x00/🦋"
	nonce := make([]byte, 12)
	for i := range nonce {
		nonce[i] = byte(i)
	}
	ciphertext, err := hexDecode("3c20b569a081a775f928f6e793d35a85347e6f9b5d93f7fc1a4bc7eb781a74d7653294a78d24941d910ac6cfa4b2045e8f3513e807ab06f133ce71db95cc3f47bdf35ff579d9")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO vault(name,nonce,ciphertext) VALUES(?,?,?)`, name, nonce, ciphertext); err != nil {
		t.Fatal(err)
	}
	got, err := vGet(db, keyPath, name)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]any{"credential": "跨语言", "nested": []any{"内容", float64(5), false}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("python ciphertext decrypt = %#v", got)
	}
}

func hexDecode(s string) ([]byte, error) {
	out := make([]byte, len(s)/2)
	for i := 0; i < len(out); i++ {
		var b byte
		for j := 0; j < 2; j++ {
			c := s[i*2+j]
			switch {
			case c >= '0' && c <= '9':
				b = b<<4 | (c - '0')
			case c >= 'a' && c <= 'f':
				b = b<<4 | (c - 'a' + 10)
			default:
				return nil, errors.New("bad hex")
			}
		}
		out[i] = b
	}
	return out, nil
}

func vGet(db *sql.DB, keyPath, name string) (map[string]any, error) {
	v, err := NewVault(db, keyPath)
	if err != nil {
		return nil, err
	}
	return v.Get(name)
}

// TestVaultSetInTxSharesCallerTransaction covers the production deadlock:
// with SetMaxOpenConns(1), a caller transaction holds the only pooled
// connection, so writing the vault through a second connection blocks forever.
// SetInTx must run on the transaction's own connection.
func TestVaultSetInTxSharesCallerTransaction(t *testing.T) {
	root := t.TempDir()
	db := vaultTestDB(t, filepath.Join(root, "records.db"))
	keyPath := filepath.Join(root, "sample.key")
	vaultTestKey(t, keyPath)
	v, err := NewVault(db, keyPath)
	if err != nil {
		t.Fatal(err)
	}
	sample := map[string]any{"enabled": true, "account": "77"}

	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if err := v.SetInTx(context.Background(), tx, "listener", sample); err != nil {
		_ = tx.Rollback()
		t.Fatalf("SetInTx = %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	got, err := v.Get("listener")
	if err != nil || !reflect.DeepEqual(got, sample) {
		t.Fatalf("committed Get = %#v, %v", got, err)
	}

	// A rollback must undo the vault write together with the caller's data.
	tx2, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if err := v.SetInTx(context.Background(), tx2, "listener", map[string]any{"enabled": false, "account": "77"}); err != nil {
		_ = tx2.Rollback()
		t.Fatalf("SetInTx(2) = %v", err)
	}
	if err := tx2.Rollback(); err != nil {
		t.Fatal(err)
	}
	got, err = v.Get("listener")
	if err != nil || !reflect.DeepEqual(got, sample) {
		t.Fatalf("rolled back Get = %#v, %v (want original)", got, err)
	}
}
