"""Local administrator credentials and browser sessions."""
import asyncio
import getpass
import hashlib
import hmac
import os
import re
import secrets
import sqlite3
import sys
import time
from collections import OrderedDict
from contextlib import closing
from dataclasses import dataclass, field

COOKIE = 'relay_session'
SESSION_SECONDS = 12 * 60 * 60
FAIL_LIMIT = 8
FAIL_WINDOW = 60


class RateLimited(Exception):
    pass


@dataclass(frozen=True)
class Account:
    username: str
    verifier: str = field(repr=False)


def validate_username(value):
    if (not isinstance(value, str) or not 1 <= len(value) <= 64
            or not value.isprintable() or ':' in value or any(ch.isspace() for ch in value)):
        raise ValueError('用户名需为 1 至 64 个字符，不能含空白或冒号')
    return value


def validate_password(value):
    if not isinstance(value, str) or not 12 <= len(value) <= 256 or not value.isprintable():
        raise ValueError('新密码需为 12 至 256 个可见字符')
    return value


def _derive(password, salt):
    return hashlib.scrypt(password.encode(), salt=salt, n=2**15, r=8, p=3,
                          maxmem=64 * 1024 * 1024, dklen=32).hex()


def _verifier(password):
    salt = secrets.token_bytes(16)
    return f'scrypt:{salt.hex()}:{_derive(password, salt)}'


def _matches(account, username, password):
    if (not isinstance(username, str) or not isinstance(password, str)
            or len(username) > 64 or not 1 <= len(password) <= 256
            or not username.isprintable() or not password.isprintable()):
        return False
    method, body = account.verifier.split(':', 1)
    if method == 'sha256':
        found = hashlib.sha256(password.encode()).hexdigest()
    else:
        salt, body = body.split(':', 1)
        found = _derive(password, bytes.fromhex(salt))
    same_password = hmac.compare_digest(found, body)
    return hmac.compare_digest(username.encode(), account.username.encode()) and same_password


def _ensure_table(db):
    db.execute('''CREATE TABLE IF NOT EXISTS admin_account (
        id INTEGER PRIMARY KEY CHECK(id=1), username TEXT NOT NULL, verifier TEXT NOT NULL
    )''')


def _account(db):
    row = db.execute('SELECT username, verifier FROM admin_account WHERE id=1').fetchone()
    return Account(*row) if row else None


class AdminAuth:
    def __init__(self, db):
        self.db = db
        self.sessions = {}
        self.failures = OrderedDict()
        self.lock = asyncio.Lock()
        _ensure_table(db)
        saved = _account(db)
        if saved is None:
            username = validate_username(os.environ.get('ADMIN_USERNAME', '') or 'admin')
            password = os.environ.get('ADMIN_PASSWORD', '')
            digest = os.environ.get('ADMIN_SHA256', '')
            if password:
                verifier = _verifier(validate_password(password))
            elif re.fullmatch('[a-f0-9]{64}', digest):
                verifier = 'sha256:' + digest
            else:
                raise RuntimeError('请先设置 ADMIN_PASSWORD 或现有 ADMIN_SHA256，再启动云递')
            db.execute('INSERT OR IGNORE INTO admin_account VALUES(1,?,?)', (username, verifier))

    def _replace(self, old, new):
        cursor = self.db.execute('''UPDATE admin_account SET username=?, verifier=?
                                    WHERE id=1 AND username=? AND verifier=?''',
                                 (new.username, new.verifier, old.username, old.verifier))
        return cursor.rowcount == 1

    async def verify(self, username, password, peer):
        async with self.lock:
            account = _account(self.db)
            if not await self._verify(account, username, password, peer):
                return None
            if account.verifier.startswith('sha256:'):
                converted = Account(account.username, await asyncio.to_thread(_verifier, password))
                return converted if self._replace(account, converted) else None
            return account if account == _account(self.db) else None

    async def _verify(self, account, username, password, peer):
        now = time.monotonic()
        first, count = self.failures.get(peer, (now, 0))
        if now - first >= FAIL_WINDOW:
            first, count = now, 0
        if count >= FAIL_LIMIT:
            raise RateLimited
        if account and await asyncio.to_thread(_matches, account, username, password):
            self.failures.pop(peer, None)
            return True
        self.failures[peer] = (first, count + 1)
        self.failures.move_to_end(peer)
        if len(self.failures) > 1024:
            self.failures.popitem(last=False)
        return False

    async def change(self, account, username, current_password, new_password, peer):
        validate_username(username)
        if new_password != '':
            validate_password(new_password)
        if not new_password and username == account.username:
            raise ValueError('请填写要修改的用户名或新密码')
        async with self.lock:
            if account != _account(self.db) or not await self._verify(
                    account, account.username, current_password, peer):
                return None
            password = new_password or current_password
            changed = Account(username, await asyncio.to_thread(_verifier, password))
            if not self._replace(account, changed):
                return None
            self.sessions.clear()
            return changed

    def open(self, account):
        now = time.monotonic()
        self.sessions = {key: record for key, record in self.sessions.items()
                         if record[0] > now and record[1] == account}
        if len(self.sessions) >= 64:
            del self.sessions[next(iter(self.sessions))]
        token = secrets.token_urlsafe(32)
        self.sessions[self._session_id(token)] = (now + SESSION_SECONDS, account)
        return token

    def read(self, token):
        key = self._session_id(token)
        record = self.sessions.get(key)
        if record:
            until, account = record
            if until > time.monotonic() and account == _account(self.db):
                return account
            self.sessions.pop(key, None)
        return None

    def close(self, token):
        self.sessions.pop(self._session_id(token), None)

    @staticmethod
    def _session_id(token):
        if isinstance(token, str) and re.fullmatch(r'[A-Za-z0-9_-]{43}', token):
            return hashlib.sha256(token.encode('ascii')).digest()
        return None


def reset_account(db, username, password):
    """Recovery from the container console, without changing vault or routing data."""
    validate_username(username)
    validate_password(password)
    _ensure_table(db)
    db.execute('''INSERT INTO admin_account VALUES(1,?,?)
                  ON CONFLICT(id) DO UPDATE SET username=excluded.username, verifier=excluded.verifier''',
               (username, _verifier(password)))


def saved_username(db):
    _ensure_table(db)
    account = _account(db)
    return account.username if account else 'admin'


def _main():
    if sys.argv[1:] != ['reset']:
        raise SystemExit('用法：python -m admin_auth reset')
    with closing(sqlite3.connect(os.getenv('DATABASE', 'tasks.db'), isolation_level=None)) as db:
        default_name = saved_username(db)
        if sys.stdin.isatty():
            username = input(f'用户名（回车保留 {default_name}）：').strip() or default_name
            password = getpass.getpass('新密码（至少 12 位）：')
            if password != getpass.getpass('再次输入新密码：'):
                raise SystemExit('两次输入的密码不一致')
        else:
            # Non-interactive recovery receives the password on stdin only.
            username = default_name
            password = sys.stdin.readline(258).removesuffix('\n')
        try:
            reset_account(db, username, password)
        except ValueError as exc:
            raise SystemExit(str(exc)) from None
    print('管理员账号已更新，请在浏览器重新登录。')


if __name__ == '__main__':
    _main()
