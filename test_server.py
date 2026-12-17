import asyncio
import hashlib
import os
import secrets
import tempfile
import time
import unittest
from contextlib import contextmanager
from pathlib import Path
from unittest.mock import patch

from starlette.testclient import TestClient

import server


def log_in(client, credentials):
    username, password = credentials
    response = client.post('/api/login', headers={'X-Relay': '1'},
                           json={'username': username, 'password': password})
    assert response.status_code == 200, response.status_code
    return response


@contextmanager
def logged_client(app, credentials):
    with TestClient(app, headers={'X-Relay': '1'}) as client:
        log_in(client, credentials)
        yield client


class DummyDrive:
    calls = []

    def __init__(self, cookie):
        if not cookie:
            raise server.DriveError('缺少 CK')

    async def account(self):
        return '测试用户'

    async def folders(self, cid, offset=0):
        root = dict(id='0', name='根目录')
        movie = dict(id='1234567890123456789', name='电影')
        tv = dict(id='9876543210123456789', name='剧集')
        if cid == '0':
            return dict(cid=cid, path=[root], items=[tv if offset else movie], next=None if offset else 1)
        return dict(cid=cid, path=[root, movie if cid==movie['id'] else tv], items=[], next=None)

    async def save(self, code, password, folder):
        self.calls.append((code, password, folder))
        return '已转存'

    async def offline(self, url, folder):
        self.calls.append((url, folder))
        if url.startswith('ed2k'):
            raise server.DriveError('115 拒绝任务')
        return '已提交离线任务'


class DummyBot:
    def __init__(self, token, owner, proxy):
        assert owner == 123456

    async def check(self):
        return 'demo_bot'

    async def run(self, submit, status):
        status('正在监听')
        await submit(server.parse('https://115.com/s/frombot?password=ABCD')[0])
        await asyncio.Event().wait()


class WebTests(unittest.TestCase):
    def setUp(self):
        tmp = self.enterContext(tempfile.TemporaryDirectory())
        self.path = Path(tmp) / 'tasks.db'
        self.auth = ('admin', secrets.token_hex(16))
        self.enterContext(patch.dict(os.environ, DATABASE=str(self.path), ADMIN_SHA256=hashlib.sha256(self.auth[1].encode()).hexdigest()))
        self.enterContext(patch.multiple(server, Drive=DummyDrive, Bot=DummyBot))
        DummyDrive.calls.clear()

    def test_access(self):
        with TestClient(server.app) as c:
            self.assertEqual(c.get('/healthz').status_code, 200)
            for path in ['/api/state', '/static/app.js', '/static/index.html']:
                self.assertEqual(c.get(path).status_code, 401)
            log_in(c, self.auth)
            self.assertEqual(c.post('/api/folder', json={'folder':'1'}).status_code, 403)
            c.headers['X-Relay'] = '1'
            for path, data in [('folder',{'folder':'../'}), ('drive',{'cookie':''}),
                               ('bot',{'owner':'abc'}), ('submit',{'text':'test'})]:
                self.assertEqual(c.post('/api/'+path, json=data).status_code, 400)

    def test_round_trip(self):
        with logged_client(server.app, self.auth) as c:
            def send(path, **data):
                response = c.post('/api/'+path, json=data)
                self.assertEqual(response.status_code, 200, response.text)

            send('drive', cookie='dummy-cookie')
            send('folder', folder='1234567890123456789')
            send('bot', owner='123456', token='dummy-token')
            send('submit', text='https://115.com/s/demo123 提取码: dF89\nmagnet:?xt=urn:btih:' + 'a'*40 +
                 '\ned2k://|file|test.bin|54321|'+'f'*32+'|/')
            for _ in range(100):
                state = c.get('/api/state').json()
                if len(state['tasks']) == 4 and all(t['state'] != 'pending' for t in state['tasks']):
                    break
                time.sleep(.01)
            self.assertCountEqual([t['state'] for t in state['tasks']], ['success']*3 + ['failed'])
            self.assertIn(('frombot','ABCD',state['folder']), DummyDrive.calls)
            self.assertIn(('demo123','dF89',state['folder']), DummyDrive.calls)
            self.assertTrue(all(call[-1] == '1234567890123456789' for call in DummyDrive.calls))
            send('disconnect', service='bot')
            send('disconnect', service='drive')
        with logged_client(server.app, self.auth) as c:
            state = c.get('/api/state').json()
            self.assertFalse(state['drive'] or state['bot'])
            self.assertEqual(len(state['tasks']), 4)
            self.assertEqual(state['folder'], '1234567890123456789')
        for marker in [b'dummy-token', b'dummy-cookie', b'frombot', b'dF89', b'magnet:', b'test.bin']:
            self.assertNotIn(marker, self.path.read_bytes())
