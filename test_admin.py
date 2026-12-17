import hashlib
import os
import secrets
import sqlite3
import subprocess
import sys
import tempfile
import time
import unittest
from contextlib import closing
from pathlib import Path
from unittest.mock import patch

from starlette.testclient import TestClient

from admin_auth import COOKIE, FAIL_LIMIT, reset_account
from server import app
from test_server import log_in


class AdminIntegration(unittest.TestCase):
    def setUp(self):
        tmp = Path(self.enterContext(tempfile.TemporaryDirectory()))
        self.db = tmp / 'tasks.db'
        self.credential = ('初始管理', secrets.token_hex(16))
        self.enterContext(patch.dict(os.environ, {
            'DATABASE': str(self.db), 'RELAY_KEY_FILE': '', 'ADMIN_SHA256': '',
            'ADMIN_USERNAME': self.credential[0], 'ADMIN_PASSWORD': self.credential[1],
            'ADMIN_COOKIE_SECURE': '0',
        }))

    def test_public_login_and_protected_content(self):
        with TestClient(app, base_url='https://testserver') as client:
            page = client.get('/')
            self.assertIn('id="login-form"', page.text)
            self.assertNotIn('id="submit"', page.text)
            for path in ('/api/state', '/api/admin', '/static/index.html', '/static/app.js'):
                denied = client.get(path)
                self.assertEqual(denied.status_code, 401)
                self.assertNotIn('www-authenticate', denied.headers)
            for path in ('/static/login.css', '/static/login.js'):
                self.assertEqual(client.get(path).status_code, 200)
            payload = dict(zip(('username', 'password'), self.credential))
            self.assertEqual(client.post('/api/login', json=payload).status_code, 403)
            form = client.post('/api/login', headers={'X-Relay': '1'}, data=payload)
            self.assertEqual(form.status_code, 403)
            result = log_in(client, self.credential)
            for item in ('HttpOnly', 'Secure', 'SameSite=strict'):
                self.assertIn(item, result.headers['set-cookie'])
            self.assertEqual(result.headers['cache-control'], 'no-store')
            self.assertNotIn(self.credential[1], result.text)
            self.assertEqual(client.get('/api/admin').json(), {'username': self.credential[0]})
            self.assertIn('id="submit"', client.get('/').text)
        self.assertNotIn(self.credential[1].encode(), self.db.read_bytes())

    def test_settings_rotate_sessions_and_persist(self):
        changed = ('manager', secrets.token_hex(16))
        with TestClient(app) as client:
            log_in(client, self.credential)
            old_token = client.cookies[COOKIE]
            log_in(client, self.credential)
            # A new login rotates the cookie presented in the request.
            self.assertIsNone(app.state.auth.read(old_token))
            second_token = client.cookies[COOKIE]
            client.cookies.clear()
            log_in(client, self.credential)
            update = {'username': changed[0], 'current_password': 'incorrect', 'new_password': changed[1]}
            headers = {'X-Relay': '1'}
            self.assertEqual(client.post('/api/admin', json=update, headers=headers).status_code, 403)
            self.assertEqual(client.get('/api/admin').json()['username'], self.credential[0])
            update['current_password'] = self.credential[1]
            self.assertEqual(client.post('/api/admin', json=update, headers=headers).status_code, 200)
            self.assertEqual(client.get('/api/admin').json()['username'], changed[0])
            self.assertIsNone(app.state.auth.read(second_token))
            current_token = client.cookies[COOKIE]
            result = client.post('/api/logout', json={}, headers=headers)
            self.assertEqual(result.status_code, 200)
            self.assertIsNone(app.state.auth.read(current_token))
            self.assertIn('id="login-form"', client.get('/').text)
        with patch.dict(os.environ, ADMIN_USERNAME='changed-from-compose', ADMIN_PASSWORD=''), TestClient(app) as client:
            log_in(client, changed)
            response = client.post('/api/admin', headers={'X-Relay': '1'}, json={
                'username': 'manager-renamed', 'current_password': changed[1], 'new_password': '',
            })
            self.assertEqual(response.status_code, 200)
            self.assertEqual(client.get('/api/admin').json()['username'], 'manager-renamed')

    def test_legacy_digest_and_console_recovery(self):
        password = secrets.token_hex(16)
        with patch.dict(os.environ, ADMIN_USERNAME='', ADMIN_PASSWORD='',
                        ADMIN_SHA256=hashlib.sha256(password.encode()).hexdigest()), TestClient(app) as client:
            log_in(client, ('admin', password))
            with closing(sqlite3.connect(self.db, isolation_level=None)) as db:
                verifier, = db.execute('SELECT verifier FROM admin_account').fetchone()
                self.assertTrue(verifier.startswith('scrypt:'))
                db.execute("UPDATE config SET folder='98765' WHERE id=1")
                replacement = secrets.token_hex(16)
                reset_account(db, 'recovered', replacement)
                self.assertEqual(db.execute('SELECT folder FROM config').fetchone(), ('98765',))
            self.assertEqual(client.get('/api/admin').status_code, 401)
            log_in(client, ('recovered', replacement))

    def test_password_has_no_length_or_composition_rule(self):
        with patch.dict(os.environ, ADMIN_PASSWORD='x'), TestClient(app) as client:
            log_in(client, (self.credential[0], 'x'))
            changed = ' ' + '云🚀' * 140 + '\t '
            self.assertEqual(client.post('/api/admin', headers={'X-Relay': '1'}, json={
                'username': self.credential[0], 'current_password': 'x', 'new_password': changed,
            }).status_code, 200)
            client.cookies.clear()
            log_in(client, (self.credential[0], changed))

    def test_console_reads_full_password_and_refuses_empty(self):
        with TestClient(app) as client:
            log_in(client, self.credential)
            for value, valid in [('', False), ('短', True), ('!' * 300 + ' ', True)]:
                result = subprocess.run([sys.executable, '-B', '-m', 'admin_auth', 'reset'],
                    input=value + '\n', encoding='utf-8', capture_output=True,
                    env=dict(os.environ, PYTHONUTF8='1'), timeout=12)
                self.assertEqual(result.returncode == 0, valid)
                if valid:
                    self.assertEqual(client.get('/api/admin').status_code, 401)
                    log_in(client, (self.credential[0], value))
                else:
                    self.assertEqual(client.get('/api/admin').status_code, 200)

    def test_rate_limit_and_session_expiry(self):
        with TestClient(app) as client:
            log_in(client, self.credential)
            auth = app.state.auth
            key = auth._session_id(client.cookies[COOKIE])
            auth.sessions[key] = (time.monotonic() - 1, auth.sessions[key][1])
            self.assertEqual(client.get('/api/state').status_code, 401)
            payload = {'username': self.credential[0], 'password': 'invalid'}
            for _ in range(FAIL_LIMIT):
                self.assertEqual(client.post('/api/login', json=payload, headers={'X-Relay': '1'}).status_code, 401)
            self.assertEqual(client.post('/api/login', json=payload, headers={'X-Relay': '1'}).status_code, 429)
