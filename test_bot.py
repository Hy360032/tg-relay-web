import asyncio
import json
import unittest
from unittest.mock import AsyncMock, patch

import httpx

from bot import Bot, Link, parse


class ParseTests(unittest.TestCase):
    def test_multi(self):
        text = ('链接：https://115.com/s/Sabc?password=A123#\n'
                'https://115cdn.com/s/b\n提取码：abcd\n'
                'anxia.com/s/c#\nhttps://www.115.com/s/d 访问码:4321\n'
                '115.com/s/Sabc')
        self.assertEqual(parse(text), [Link('share', 'Sabc', 'A123'), Link('share', 'b', 'abcd'),
                                       Link('share', 'c'), Link('share', 'd', '4321')])

    def test_offline(self):
        magnet = 'magnet:?xt=urn:btih:' + 'a'*40 + '&dn=hello%20world'
        ed2k = 'ed2k://|file|测试 1.mkv|123|' + '0'*32 + '|/'
        self.assertEqual(parse(f'{magnet}，{ed2k}\n{magnet}'),
                         [Link('magnet', magnet), Link('ed2k', ed2k)])

    def test_invalid(self):
        self.assertEqual(parse('https://not115.com/s/abc https://bad.test/115.com/s/hi '
                               'magnet:?dn=nothing ed2k://|file|bad|/'), [])

    def test_repr(self):
        self.assertNotIn('unsafe', repr(Link('share', 'unsafe', 'unsafe')))


class BotTests(unittest.IsolatedAsyncioTestCase):
    def setUp(self):
        self.bot = Bot('123:TEST_TOKEN', 7)

    async def test_forwarded_photo_buttons(self):
        msg = {'chat':{'type':'private','id':7}, 'from':{'id':7}, 'caption':'电影 1080P',
               'forward_origin':{'type':'channel'}, 'photo':[{}]}
        url = 'https://115.com/s/demo?password=A123'
        msg['reply_markup'] = {'inline_keyboard':[[{'text':'🔎 链接地址','url':url}],
                                  [{'url':url}, {'callback_data':'only_a_callback'}]]}
        submit = AsyncMock(return_value='已受理')
        with patch.object(self.bot, '_call', new_callable=AsyncMock) as reply:
            await self.bot._handle(None,msg,submit)
            submit.assert_awaited_once_with(Link('share','demo','A123'))
            self.assertIn('电影',submit.await_args.args[0].caption)
            self.assertEqual(reply.await_args.kwargs['text'],'已受理')

    async def test_missing_and_indirect_buttons(self):
        msg = {'chat':{'type':'private','id':7}, 'from':{'id':7}, 'caption':'图片',
               'forward_origin':{'type':'channel'}}
        submit = AsyncMock()
        with patch.object(self.bot, '_call', new_callable=AsyncMock) as reply:
            await self.bot._handle(None,msg,submit)
            self.assertIn('未随消息',reply.await_args.kwargs['text'])
            msg['reply_markup']={'inline_keyboard':[[{'url':'https://example.org/redirect'}]]}
            await self.bot._handle(None,msg,submit)
            self.assertIn('中转页',reply.await_args.kwargs['text'])
            submit.assert_not_awaited()

    async def test_check(self):
        transport = httpx.MockTransport(lambda req: httpx.Response(
            200, json={'ok': True, 'result': {'username': 'relay_bot'}}))
        with patch.object(self.bot, '_client', return_value=httpx.AsyncClient(transport=transport)):
            self.assertEqual(await self.bot.check(), 'relay_bot')

    async def test_no_token_disclosure(self):
        def fail(req):
            raise ValueError(str(req.url))

        for handler in (fail, lambda req: httpx.Response(401, json={'ok': False, 'description': str(req.url)})):
            client = httpx.AsyncClient(transport=httpx.MockTransport(handler))
            with patch.object(self.bot, '_client', return_value=client), self.assertNoLogs('httpx', 'INFO'):
                with self.assertRaises(RuntimeError) as caught:
                    await self.bot.check()
                self.assertNotIn('TEST_TOKEN', str(caught.exception))
                self.assertTrue(client.is_closed)

    async def test_poll_authorization_offsets_replies_cancel(self):
        private = {'chat': {'type': 'private', 'id': 7}, 'from': {'id': 7}}
        msg = dict(private, text='https://115.com/s/test')
        caption = dict(private, caption='😀甲 提取码:1234 乙 密码:5678', caption_entities=[
            {'type': 'text_link', 'offset': 2, 'length': 1, 'url': 'https://115.com/s/a'},
            {'type': 'text_link', 'offset': 13, 'length': 1, 'url': 'https://115.com/s/b'}])
        messages = [dict(msg, chat={'type': 'group', 'id': 7}),
                    dict(msg, chat={'type': 'private', 'id': 8}),
                    {**msg, 'from': {'id': 8}}, msg, caption]
        updates = [{'update_id': i, 'message': m} for i, m in enumerate(messages, 10)]
        offsets, replies, statuses = [], [], []
        waiting = asyncio.Event()

        async def handler(req):
            data = json.loads(req.content)
            if req.url.path.endswith('/getUpdates'):
                offsets.append(data['offset'])
                if len(offsets) == 2:
                    waiting.set()
                    await asyncio.Future()
                return httpx.Response(200, json={'ok': True, 'result': updates})
            replies.append((data['chat_id'], data['text']))
            return httpx.Response(200, json={'ok': True, 'result': {}})

        submit = AsyncMock(side_effect=['收到', ValueError('TEST_TOKEN'), '成功'])
        client = httpx.AsyncClient(transport=httpx.MockTransport(handler))
        with patch.object(self.bot, '_client', return_value=client):
            task = asyncio.create_task(self.bot.run(submit, statuses.append))
            try:
                await asyncio.wait_for(waiting.wait(), 2)
            finally:
                task.cancel()
                with self.assertRaises(asyncio.CancelledError):
                    await task
        self.assertTrue(client.is_closed)
        self.assertEqual(offsets, [0, 15])
        self.assertEqual([call.args[0] for call in submit.await_args_list],
                         [Link('share', 'test'), Link('share', 'a', '1234'), Link('share', 'b', '5678')])
        self.assertEqual(replies, [(7, '收到'), (7, '任务提交失败，请检查网盘配置\n成功')])
        self.assertNotIn('TEST_TOKEN', str(statuses))
