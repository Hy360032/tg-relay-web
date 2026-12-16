"""Small encrypted JSON records in the application's existing SQLite connection.

Record names are public identifiers, never credentials. The key must be provisioned
separately; this module never creates, replaces or repairs it.
"""
import json
import os
import sqlite3
import stat

from cryptography.hazmat.primitives.ciphers.aead import AESGCM


class VaultError(Exception):
    """Fixed user-facing error only; never expose a key, payload or driver error."""


def _load_key(path):
    try:
        flags = os.O_RDONLY | getattr(os, 'O_BINARY', 0) | getattr(os, 'O_NOFOLLOW', 0)
        if not stat.S_ISREG(os.lstat(path).st_mode):
            raise ValueError
        fd = os.open(path, flags | getattr(os, 'O_NONBLOCK', 0))
        try:
            info = os.fstat(fd)
            if not stat.S_ISREG(info.st_mode) or info.st_size != 32:
                raise ValueError
            # POSIX ownership and mode bits apply to the NAS container. On
            # Windows os.stat does not expose ACLs; use a private ACL there.
            if os.name == 'posix' and (info.st_uid != os.geteuid() or
                                       stat.S_IMODE(info.st_mode) not in (0o400, 0o600)):
                raise ValueError
            key = os.read(fd, 33)
            if len(key) != 32:
                raise ValueError
            return AESGCM(key)
        finally:
            os.close(fd)
    except Exception:
        raise VaultError('凭据密钥不可用，请检查密钥文件、长度和权限') from None


def _aad(name):
    return b'cloud-relay:vault:v1\x00' + name.encode('utf-8')


class Vault:
    def __init__(self, db: sqlite3.Connection, key_path: str):
        self._db = db
        self.enabled = bool(key_path)
        if not self.enabled:
            return
        self._cipher = _load_key(key_path)
        try:
            db.execute('''CREATE TABLE IF NOT EXISTS vault(
                name TEXT PRIMARY KEY NOT NULL,
                nonce BLOB NOT NULL UNIQUE CHECK(length(nonce)=12),
                ciphertext BLOB NOT NULL CHECK(length(ciphertext)>=16))''')
            self._verify()
        except Exception:
            raise VaultError('凭据库校验失败，请核对原密钥和数据库') from None

    def _open(self, name, nonce, ciphertext):
        data = json.loads(self._cipher.decrypt(nonce, ciphertext, _aad(name)))
        if not isinstance(data, dict):
            raise ValueError
        return data

    def _verify(self):
        for row in self._db.execute('SELECT name,nonce,ciphertext FROM vault'):
            self._open(*row)

    def get(self, name: str) -> dict | None:
        if not self.enabled:
            return None
        try:
            row = self._db.execute('SELECT nonce,ciphertext FROM vault WHERE name=?', (name,)).fetchone()
            return None if row is None else self._open(name, *row)
        except Exception:
            raise VaultError('凭据读取失败，请核对原密钥和数据库') from None

    def _write(self, sql, args):
        # SAVEPOINT works both in autocommit and inside a caller's transaction.
        # Check the same database snapshot we are about to change. A different
        # process may have populated or damaged records since construction.
        db = self._db
        db.execute('SAVEPOINT vault_write')
        try:
            self._verify()
            db.execute(sql, args)
            db.execute('RELEASE vault_write')
        except Exception:
            db.execute('ROLLBACK TO vault_write')
            db.execute('RELEASE vault_write')
            raise

    def set(self, name: str, data: dict):
        if not self.enabled:
            return
        try:
            if not isinstance(data, dict):
                raise TypeError
            nonce = os.urandom(12)
            payload = json.dumps(data, ensure_ascii=False, allow_nan=False, separators=(',', ':')).encode('utf-8')
            sealed = self._cipher.encrypt(nonce, payload, _aad(name))
            self._write('''INSERT INTO vault(name,nonce,ciphertext) VALUES(?,?,?)
                           ON CONFLICT(name) DO UPDATE SET nonce=excluded.nonce,
                           ciphertext=excluded.ciphertext''', (name, nonce, sealed))
        except Exception:
            raise VaultError('凭据保存失败，请检查数据、密钥和凭据库') from None

    def delete(self, name: str):
        if not self.enabled:
            return
        try:
            self._write('DELETE FROM vault WHERE name=?', (name,))
        except Exception:
            raise VaultError('凭据删除失败，请核对原密钥和数据库') from None
