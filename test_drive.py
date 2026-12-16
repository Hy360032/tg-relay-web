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
            self.responses.extend([{'state':True,'tasks':[],'page_count':1}, {'state':True,'result':[{'state':True,'info_hash':'ABC'}]},
                                   {'state':True,'tasks':[{'info_hash':'abc','wp_path_id':'3579509764717020839'}],'page_count':1}])
            self.assertIn('列表确认',await self.drive.offline(link,'3579509764717020839'))
            req = self.requests[-2]
            self.assertEqual(str(req.url),'https://clouddownload.115.com/web/')
            self.assertEqual(req.method,'POST')
            self.assertEqual(parse_qs(req.content.decode()),{'ac':['add_task_urls'],
                'wp_path_id':['3579509764717020839'],'url[0]':[link.replace(' ','%20')]})

    async def test_offline_rejected(self):
        for result,expected in [({'state':False,'errno':0,'errcode':10004,'result':[{'state':False}]},'10004'),
                ({'state':True,'result':[{'state':False,'error_msg':'次数不足 do-not-expose'}]},'配额'),
                ({'state':False,'errno':99},'登录'),({'state':False,'errno':911},'验证'),
                (httpx.Response(200,text='decode fail!'),'格式'),(httpx.Response(403),'403'),
                (httpx.ReadTimeout('do-not-expose'),'超时')]:
            self.responses.extend([{'state':True,'tasks':[],'page_count':1},result])
            count = len(self.requests)
            with self.assertRaisesRegex(DriveError,expected) as err:
                await self.drive.offline('magnet:?xt=urn:btih:'+'b'*40,'0')
            self.assertNotIn('do-not-expose',str(err.exception))
            self.assertEqual(len(self.requests),count+2)

    async def test_existing_offline_not_submitted(self):
        url='ed2k://|file|original.txt|123|'+'c'*32+'|/'
        self.responses.append({'state':True,'tasks':[{'url':url}],'page_count':1})
        with self.assertRaisesRegex(DriveError,'未重复提交'):
            await self.drive.offline(url.replace('original','renamed'),'0')
        self.assertEqual(len(self.requests),1)
        self.assertNotIn(b'add_task', self.requests[0].content)

    async def test_receipt_without_confirmation_does_not_retry(self):
        self.responses.extend([{'state':True,'tasks':[],'page_count':1},{'state':True,'result':[{'info_hash':'def'}]},
                               httpx.ReadTimeout('hidden')])
        self.assertIn('暂未',await self.drive.offline('magnet:?xt=urn:btih:'+'b'*40,'0'))
        self.assertEqual(sum(b'add_task_urls' in r.content for r in self.requests),1)

    async def test_receipt_mismatch(self):
        self.responses.extend([{'state':True,'tasks':[],'page_count':1},{'state':True,'result':[{'info_hash':'def'}]},
                               {'state':True,'tasks':[{'info_hash':'def','wp_path_id':'123'}],'page_count':1}])
        with self.assertRaisesRegex(DriveError,'返回目录'):
            await self.drive.offline('magnet:?xt=urn:btih:'+'b'*40,'456')

    async def test_duplicate_on_later_page(self):
        url='magnet:?xt=urn:btih:'+'d'*40
        self.responses.extend([{'state':True,'tasks':[],'page_count':2},
                               {'state':True,'tasks':[{'url':url,'info_hash':'d'*40}],'page_count':2}])
        with self.assertRaisesRegex(DriveError,'未重复提交'):
            await self.drive.offline(url,'0')
        self.assertEqual(len(self.requests),2)

    async def test_list_too_large_fails_closed(self):
        self.responses.append({'state':True,'tasks':[],'page_count':11})
        with self.assertRaisesRegex(DriveError,'无法安全排重'):
            await self.drive.offline('magnet:?xt=urn:btih:'+'d'*40,'0')
        self.assertEqual(len(self.requests),1)

    async def test_invalid_link_code(self):
        self.responses.extend([{'state':True,'tasks':[],'page_count':1},
                               {'state':False,'errno':0,'errcode':10004,'result':[{'state':False}]}])
        with self.assertRaisesRegex(DriveError,'10004'):
            await self.drive.offline('magnet:?xt=urn:btih:'+'e'*40,'0')

    async def test_validation(self):
        with self.assertRaises(DriveError):
            await self.drive.offline('https://example.org', '0')
        with self.assertRaises(DriveError):
            await self.drive.save('abc', 'abcd', 'not-a-folder')
        self.assertFalse(self.requests)
