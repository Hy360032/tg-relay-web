"""Integration: authenticated Web API → listener → existing 115 queue, without network."""
import asyncio
import hashlib
import os
import secrets
import tempfile
import unittest
from pathlib import Path
from types import SimpleNamespace
from unittest.mock import AsyncMock, patch

from starlette.testclient import TestClient
from telethon.tl.types import Message, PeerChannel

import server
from test_server import DummyDrive


class OfflineLogin:
    def __init__(self, proxy, on_messages):
        self.phase = 'idle'
        self.on_messages = on_messages
        self.client = SimpleNamespace(get_dialogs=AsyncMock())
        self.client.get_dialogs.return_value = [SimpleNamespace(id=-1000000000123, name='测试频道',
            entity=SimpleNamespace(id=123, username='testchannel', left=False), is_channel=True, is_group=False)]

    def state(self):
        ready = self.phase == 'ready'
        return dict(phase=self.phase, account='测试账号' if ready else '', message='', qr='',
                    dialogs=[dict(id='-1000000000123', name='测试频道')] if ready else [])

    async def start(self, api_id, api_hash):
        self.phase = 'password'

    async def password(self, value):
        self.phase = 'ready'

    async def close(self):
        self.phase = 'idle'


class MonitorIntegration(unittest.TestCase):
    def setUp(self):
        self.db = Path(self.enterContext(tempfile.TemporaryDirectory())) / 'tasks.db'
        self.auth = ('admin', secrets.token_hex(18))
        self.enterContext(patch.dict(os.environ, DATABASE=str(self.db),
                                     ADMIN_SHA256=hashlib.sha256(self.auth[1].encode()).hexdigest()))
        self.enterContext(patch.multiple(server, Login=OfflineLogin, Drive=DummyDrive))
        self.rule = dict(name='测试', source='-1000000000123', target='', enabled=True,
                         include='电影', exclude='预告', prefix='', spoiler=False)

    def session(self):
        c = TestClient(server.app, headers={'X-Relay':'1'})
        c.auth = self.auth
        return c

    def test_reject_bad_config(self):
        with self.session() as c:
            for row in [dict(self.rule, target='-1001234567890'), dict(self.rule, include='['), None]:
                self.assertEqual(c.post('/api/tg-rules', json=dict(enabled=False,rules=[row])).status_code, 400)
            self.assertEqual(c.post('/api/tg-rules', json=dict(enabled=True,rules=[self.rule])).status_code, 400)
            self.assertEqual(c.get('/api/monitor').json()['rules'], [])
            self.assertEqual(c.get('/api/monitor', auth=None).status_code, 401)

    def test_own_bot_target_and_source_guard(self):
        from telethon.tl.types import InputPeerUser
        from bot import Bot, TEST_MESSAGE
        with self.session() as c:
            svc = server.app.state.service
            svc.tg.phase = 'ready'
            svc.tg.client.get_input_entity = AsyncMock(return_value=InputPeerUser(77,123))
            svc.tg.client.send_message = AsyncMock()
            rule = dict(self.rule, direct=False)
            def save(row):
                return c.post('/api/tg-rules',json={'enabled':True,'rules':[row]})
            self.assertEqual(save(rule).status_code,400)
            svc.bot,svc.bot_id,svc.owner = 'test_bot','77','wrong'
            self.assertEqual(save(rule).status_code,400)
            svc.owner = svc.tg.state()['account']
            self.assertIn('-100',save(dict(rule,source='123')).json()['detail'])
            self.assertEqual(save(rule).status_code,200)
            self.assertEqual(c.post('/api/tg-test',json={'row':rule}).status_code,200)
            svc.tg.client.get_input_entity.assert_awaited_once_with(77)
            self.assertEqual(svc.tg.client.send_message.await_args.args[1],TEST_MESSAGE)
            bot = Bot('mock',7)
            bot._call = AsyncMock()
            submit = AsyncMock()
            c.portal.call(bot._handle,None,{'text':TEST_MESSAGE,'chat':{'type':'private','id':7},'from':{'id':7}},submit)
            self.assertIn('已收到测试消息',bot._call.await_args.kwargs['text'])
            submit.assert_not_awaited()

    def test_login_save_and_route(self):
        DummyDrive.calls.clear()
        fake_hash, second = secrets.token_hex(16), secrets.token_hex(10)
        with self.session() as c:
            def post(path, **payload):
                r = c.post('/api/'+path, json=payload)
                self.assertEqual(r.status_code, 200, r.text)
            post('tg-start', api_id='123456', api_hash=fake_hash)
            self.assertEqual(c.get('/api/monitor').json()['phase'], 'password')
            post('tg-password', password=second)
            post('drive', cookie='dummy-cookie')
            post('tg-rules', enabled=True, rules=[self.rule])
            post('tg-test', row=self.rule)
            self.assertFalse(DummyDrive.calls)
            svc = server.app.state.service
            async def incoming():
                for num, text in [(1,'电影预告'), (2,'电影'), (2,'电影')]:
                    m = Message(id=num,peer_id=PeerChannel(123),out=False,
                                message=text+' https://115.com/s/demo123?password=abcd')
                    await svc.tg.on_messages(svc.tg.client,[m])
                await asyncio.wait_for(svc.queue.join(), 2)
            c.portal.call(incoming)
            state = c.get('/api/state').json()
            self.assertEqual(DummyDrive.calls,[('demo123','abcd','0')],state)
            self.assertTrue(all(t['source']=='channel' for t in state['tasks']))
            post('tg-stop')
            self.assertFalse(c.get('/api/monitor').json()['enabled'])
        with self.session() as c:
            result = c.get('/api/monitor').json()
            self.assertEqual(result['rules'][0]['source'], self.rule['source'])
            self.assertFalse(result['enabled'])
            self.assertEqual(result['phase'], 'idle')
        for value in (fake_hash,second,'demo123','dummy-cookie'):
            self.assertNotIn(value.encode(), self.db.read_bytes())
