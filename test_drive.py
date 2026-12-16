import json
import unittest
from unittest.mock import patch
from urllib.parse import parse_qs

import httpx
from drive import Drive, DriveError


class DriveTests(unittest.IsolatedAsyncioTestCase):
    def setUp(self):
        self.drive = Drive('UID=sample; SEID=do-not-expose')
        self.requests = []
        self.responses = []

        def dispatch(req):
            self.requests.append(req)
            result = self.responses.pop(0)
            if isinstance(result, Exception):
                raise result
            if isinstance(result, httpx.Response):
                return result
            return httpx.Response(200, json=result)

        original = httpx.AsyncClient
        mock = patch('drive.httpx.AsyncClient', side_effect=lambda **opts:
                     original(transport=httpx.MockTransport(dispatch), **opts))
        mock.start()
        self.addCleanup(mock.stop)

    def test_cookie(self):
        for bad in ('', 'x=y\r\nX: y', 'bad'):
            with self.assertRaises(DriveError):
                Drive(bad)

    async def test_account(self):
        self.responses.append({'state': True, 'data': {'user_id': 123}})
        self.assertEqual(await self.drive.account(), '123')
        self.assertEqual(self.requests[0].url.params['ac'], 'nav')

    async def test_receive(self):
        self.responses.extend([{'state': True, 'data': {'count': '2', 'list': [row]}}
                               for row in [{'fid': '15', 'cid': '0'}, {'cid': '24'}]])
        self.responses.append({'state': True})
        self.assertIn('2 项', await self.drive.save('sample', '123a', '4'))
        self.assertEqual(self.requests[1].url.params['offset'], '1')
        request = self.requests[-1]
        self.assertEqual(request.method, 'POST')
        self.assertEqual(request.url.path, '/share/receive')
        self.assertEqual(parse_qs(request.content.decode()), {
            'cid': ['4'], 'file_id': ['15,24'], 'share_code': ['sample'], 'receive_code': ['123a']})

    async def test_no_partial_save(self):
        self.responses.extend([{'state': True, 'data': {'count': 2, 'list': [{'fid': 1}]}}] * 2)
        with self.assertRaises(DriveError):
            await self.drive.save('sample', '', '0')
        self.assertTrue(all(req.method == 'GET' for req in self.requests))

    async def test_safe_failure(self):
        self.responses.extend([httpx.Response(302, headers={'Location': 'https://example.org'}),
                               httpx.ReadTimeout('do-not-expose'), {'state': False, 'error': 'do-not-expose'},
                               httpx.Response(200, text='do-not-expose'), {'state': True, 'data': {}}])
        for _ in range(5):
            with self.assertRaises(DriveError) as exc:
                await self.drive.save('sample', '123a', '0')
            self.assertNotRegex(str(exc.exception), 'do-not-expose|sample|123a|http')
        self.assertTrue(all(r.url.host == 'webapi.115.com' for r in self.requests))

    async def test_offline(self):
        for link in ('magnet:?xt=urn:btih:' + 'a'*40, 'ed2k://|file|a b.txt|1|' + 'b'*32 + '|/'):
            self.responses.extend([{'state': True, 'data': {'uid': '5'}}, {'state': True, 'data': 'mock'}])
            with patch('drive.rsa_encrypt', return_value=b'encoded') as enc, patch(
                    'drive.rsa_decrypt', return_value=b'{"result":[{"info_hash":"ok"}]}') as dec:
                self.assertIn('已提交', await self.drive.offline(link, '100'))
                payload = json.loads(enc.call_args.args[0])
                self.assertEqual(payload['wp_path_id'], '100')
                self.assertEqual(payload['url[0]'], link.replace(' ', '%20'))
                self.assertEqual(payload['uid'], '5')
                self.assertEqual(enc.call_args.args[1], dec.call_args.args[1])
                self.assertEqual(self.requests[-1].content, b'data=encoded')

    async def test_offline_rejected(self):
        self.responses.extend([{'state': True, 'data': {'uid': 5}}, {'state': True, 'data': 'mock'}])
        with patch('drive.rsa_decrypt', return_value=b'{"result":[{"state":false}]}'):
            with self.assertRaises(DriveError):
                await self.drive.offline('magnet:?xt=urn:btih:' + 'b'*40, '0')

    async def test_validation(self):
        with self.assertRaises(DriveError):
            await self.drive.offline('https://example.org', '0')
        with self.assertRaises(DriveError):
            await self.drive.save('abc', 'abcd', 'not-a-folder')
        self.assertFalse(self.requests)
