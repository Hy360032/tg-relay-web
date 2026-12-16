import asyncio
import copy
import hashlib
import os
import secrets
import sqlite3
import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch

from starlette.testclient import TestClient
from test_server import DummyDrive
from server import app, check_routes, destination, parse


def group(folder, *rows):
    return dict(folder=folder, rules=[dict(keyword=k,folder=v) for k,v in rows])


ROUTES = dict(share=group('1', ('电影','11'), ('剧集','12')),
              ed2k=group('2', ('-C-','21'), ('-中文.','22')),
              magnet=group('3', ('电影','31'), ('-中文.','32'), ('4K','33')))
MAGNET = 'magnet:?xt=urn:btih:'+'a'*40
ED2K = 'ed2k://|file|{}|123|'+'b'*32+'|/'
SHARE = 'https://115.com/s/abcde?password=ZZ12'


class Matching(unittest.TestCase):
    def test_order_and_default(self):
        for text, expected in [('剧集 电影 '+SHARE,'11'), ('无匹配 '+SHARE,'1'),
                               (ED2K.format('ABC-c-123'),'21'), (ED2K.format('ABC-中文X'),'2'),
                               (MAGNET+'&dn=Movie-%E4%B8%AD%E6%96%87.mkv','32'),
                               (MAGNET+'&tr=https://example.org/4k','3')]:
            self.assertEqual(destination(parse(text)[0], ROUTES),expected)

    def test_batch_context(self):
        text = '电影\n剧集 '+SHARE+'\n'+ED2K.format('title-C-a')+'\n'+MAGNET+'&dn=name.4K\n'+MAGNET.replace('a'*40,'c'*40)
        self.assertEqual([destination(link,ROUTES) for link in parse(text)],['12','21','33','31'])

    def test_invalid(self):
        for invalid in [group('3',('Test','1'),('test','2')),group(''),group('3',(' ','0')),group('3',('x','-2')),group(3)]:
            with self.assertRaises(ValueError):
                check_routes(dict(ROUTES,share=invalid))


class RouteIntegration(unittest.TestCase):
    def setUp(self):
        self.path = Path(self.enterContext(tempfile.TemporaryDirectory()))/'db'
        self.auth = ('admin', secrets.token_hex(16))
        self.enterContext(patch.dict(os.environ, DATABASE=str(self.path), ADMIN_SHA256=hashlib.sha256(self.auth[1].encode()).hexdigest()))
        self.enterContext(patch('server.Drive',DummyDrive))
        DummyDrive.calls.clear()

    def session(self):
        client = TestClient(app, headers={'X-Relay':'1'})
        client.auth = self.auth
        return client

    def test_upgrade_atomic_save(self):
        db = sqlite3.connect(self.path)
        db.executescript("CREATE TABLE config(id INTEGER PRIMARY KEY,folder TEXT); INSERT INTO config VALUES(1,'9876543210123456789');")
        db.close()
        with self.session() as c:
            self.assertEqual({g['folder'] for g in c.get('/api/routing').json().values()}, {'9876543210123456789'})
            self.assertEqual(c.post('/api/routing',json=ROUTES).status_code,200)
            invalid = copy.deepcopy(ROUTES)
            invalid['share']['folder']='0'
            invalid['ed2k']['rules'][1]['folder']=''
            self.assertEqual(c.post('/api/routing',json=invalid).status_code,400)
            self.assertEqual(c.post('/api/folder',json={'folder':'0'}).status_code,409)
        with self.session() as c:
            self.assertEqual(c.get('/api/routing').json(),ROUTES)

    def test_telegraph_web_channel_and_routing(self):
        url='https://telegra.ph/Example-12-16'
        with self.session() as c, patch('bot._fetch_page',side_effect=[ED2K.format('test-C-1'),MAGNET]):
            c.post('/api/drive',json={'cookie':'dummy'})
            c.post('/api/routing',json=ROUTES)
            self.assertEqual(c.post('/api/submit',json={'text':url}).status_code,200)
            svc=app.state.service
            async def receive():
                await svc.submit_channel('4K\n'+url)
                await asyncio.wait_for(svc.queue.join(),2)
            c.portal.call(receive)
            self.assertEqual([call[-1] for call in DummyDrive.calls],['21','33'])
        self.assertNotIn(b'Example-12-16',self.path.read_bytes())

    def test_browse_and_dispatch(self):
        with self.session() as c:
            self.assertEqual(c.post('/api/folders',json={}).status_code,400)
            c.post('/api/drive',json={'cookie':'dummy'})
            self.assertEqual(c.post('/api/folders',json={'cid':'0','offset':1}).json()['items'][0]['id'],'9876543210123456789')
            self.assertEqual(c.post('/api/folders',json={'offset':-1}).status_code,400)
            c.post('/api/routing',json=ROUTES)
            svc=app.state.service
            self.assertEqual(c.post('/api/submit',json={'text':'电影 '+SHARE}).status_code,200)
            async def send():
                await svc.submit_bot(parse(ED2K.format('test-c-1'))[0])
                await svc.submit_channel('4K\n'+MAGNET)
                svc.save_routes({k:group('0') for k in ROUTES})
                await asyncio.wait_for(svc.queue.join(),2)
            c.portal.call(send)
            self.assertEqual([call[-1] for call in DummyDrive.calls],['11','21','33'])
        for secret in [b'abcde',b'ZZ12',b'test-c-1',b'magnet:']:
            self.assertNotIn(secret,self.path.read_bytes())
