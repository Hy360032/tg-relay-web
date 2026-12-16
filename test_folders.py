import unittest
from unittest.mock import patch

import httpx

from drive import Drive, DriveError


class FolderTests(unittest.IsolatedAsyncioTestCase):
    def setUp(self):
        self.drive = Drive('UID=synthetic')
        self.requests = []
        self.body = {'state': True, 'data': [], 'count': 0}

        def respond(request):
            self.requests.append(request)
            return httpx.Response(200, json=self.body)

        client = httpx.AsyncClient
        self.enterContext(patch('drive.httpx.AsyncClient', side_effect=lambda **kwargs:
                                client(transport=httpx.MockTransport(respond), **kwargs)))

    async def test_root_and_query(self):
        self.assertEqual(await self.drive.folders('0'), {
            'cid': '0', 'path': [{'id': '0', 'name': '根目录'}], 'items': [], 'next': None})
        request, = self.requests
        self.assertEqual(request.method, 'GET')
        self.assertEqual(str(request.url).split('?')[0], 'https://webapi.115.com/files')
        for key, value in dict(cid='0', offset='0', nf='1', show_dir='1', cur='1', limit='100').items():
            self.assertEqual(request.url.params[key], value)

    async def test_paginated_directories_only(self):
        cid = '9876543210987654321'
        self.body.update(cid=int(cid), count='103', offset='100',
                         path=[{'cid': 0}, {'cid': '2', 'name': '媒体'}, {'cid': int(cid), 'name': '剧集'}],
                         data=[{'fid': '4', 'cid': cid, 'n': '片名.mkv'},
                               {'cid': int(cid)+1, 'n': '子目录', 'pid': cid, 'other': 'ignored'}])
        result = await self.drive.folders(cid, 100)
        self.assertEqual(result, {'cid': cid, 'path': [{'id': '0', 'name': '根目录'},
            {'id': '2', 'name': '媒体'}, {'id': cid, 'name': '剧集'}],
            'items': [{'id': str(int(cid)+1), 'name': '子目录'}], 'next': 102})
        self.assertEqual(self.requests[0].url.params['cid'], cid)
        self.assertEqual(self.requests[0].url.params['offset'], '100')
        self.body.update(offset=102, data=[{'cid': 10, 'n': '最后一项'}])
        self.assertIsNone((await self.drive.folders(cid, 102))['next'])

    async def test_invalid_input_no_request(self):
        for cid, offset in [('../bad', 0), ('0', True), ('0', -1), ('1', '5'), ('0', 2**31)]:
            with self.assertRaises(DriveError):
                await self.drive.folders(cid, offset)
        self.assertFalse(self.requests)

    async def test_redacted_invalid_response(self):
        for changes in [{'state': False, 'error': 'private'}, {'cid': 0}, {'path': [{'cid': 0}]},
                        {'path': [None]}, {'count': 'private'}, {'data': [{}]}, {'offset': 200}]:
            self.body.update(state=True, cid='1', data=[], count=0, offset=0, path=[{'cid':1, 'name':'private'}])
            self.body.update(changes)
            with self.assertRaises(DriveError) as err:
                await self.drive.folders('1')
            self.assertNotRegex(str(err.exception), 'private|synthetic')
