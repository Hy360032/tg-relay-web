import asyncio
import hashlib
import os
from pathlib import Path
import secrets
import tempfile
import unittest
from unittest.mock import patch

from starlette.testclient import TestClient
from server import app
from test_monitor import OfflineLogin
from test_server import DummyDrive


class SavedLogin(OfflineLogin):
    async def start(self, api_id, api_hash):
        self.record = dict(api_id=api_id, api_hash=api_hash, session=secrets.token_hex(32), account='123456')
        self.phase = 'password'

    async def password(self, value):
        self.on_session(self.record)
        self.phase = 'ready'

    async def restore(self, data):
        self.record = data
        self.on_session(data)
        self.phase = 'ready'

    def state(self):
        data = super().state()
        if self.phase == 'ready':
            data['account'] = self.record['account']
        return data

    async def shutdown(self):
        self.phase = 'idle'


class SavedBot:
    bot_id = '999'

    def __init__(self, token, owner, proxy):
        self.owner = owner

    async def check(self):
        return 'test_bot'

    async def run(self, submit, status):
        await asyncio.Event().wait()


class Persistence(unittest.TestCase):
    def setUp(self):
        folder = Path(self.enterContext(tempfile.TemporaryDirectory()))
        key = folder/'relay.key'
        key.write_bytes(secrets.token_bytes(32))
        key.chmod(0o600)
        self.db = folder/'config.db'
        self.auth = ('admin',secrets.token_hex(20))
        self.enterContext(patch.dict(os.environ, DATABASE=str(self.db), RELAY_KEY_FILE=str(key),
                                     ADMIN_SHA256=hashlib.sha256(self.auth[1].encode()).hexdigest()))
        self.enterContext(patch.multiple('server',Drive=DummyDrive,Bot=SavedBot,Login=SavedLogin))

    def open(self):
        c = TestClient(app,headers={'X-Relay':'1'})
        c.auth = self.auth
        return c

    def test_restore_and_explicit_disconnect(self):
        cookie,token,api_hash,password = [secrets.token_hex(16) for _ in range(4)]
        with self.open() as c:
            for path,data in [('drive',dict(cookie=cookie)),('bot',dict(token=token,owner='123456')),
                              ('tg-start',dict(api_id='123456',api_hash=api_hash)),('tg-password',dict(password=password)),
                              ('tg-rules',dict(enabled=True,rules=[dict(source='-1000000000123',direct=False)]))]:
                self.assertEqual(c.post('/api/'+path,json=data).status_code,200)
            session=app.state.service.tg.record['session']
        with self.open() as c:
            state=c.get('/api/state').json()
            tg=c.get('/api/monitor').json()
            self.assertTrue(state['persistent'] and state['drive'] and state['bot'])
            self.assertTrue(tg['saved'] and tg['enabled'] and tg['phase']=='ready')
            self.assertEqual(app.state.service.tg.record['session'],session)
            for marker in [cookie,token,api_hash,password,session]:
                self.assertNotIn(marker.encode(),self.db.read_bytes())
                self.assertNotIn(marker,str((state,tg)))
            for service in ['drive','bot']:
                self.assertEqual(c.post('/api/disconnect',json={'service':service}).status_code,200)
            self.assertEqual(c.post('/api/tg-stop',json={}).status_code,200)
        with self.open() as c:
            self.assertFalse(c.get('/api/state').json()['saved'])
            tg=c.get('/api/monitor').json()
            self.assertFalse(tg['enabled'] or tg['saved'])
            self.assertEqual(len(tg['rules']),1)

    def test_outage_does_not_delete(self):
        with self.open() as c:
            self.assertEqual(c.post('/api/drive',json={'cookie':secrets.token_hex(18)}).status_code,200)
        with patch.object(DummyDrive,'account',side_effect=TimeoutError),self.open() as c:
            state=c.get('/api/state').json()
            self.assertIn('drive',state['saved'])
            self.assertIn('drive',state['recovery'])
            self.assertFalse(state['drive'])
        with self.open() as c:
            self.assertTrue(c.get('/api/state').json()['drive'])
