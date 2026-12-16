import asyncio
import unittest
from types import SimpleNamespace as NS
from unittest.mock import AsyncMock, patch

from telethon import Button, types

import tgrules as rules


def rule(**kwargs):
    return dict({'source': '-100123', 'name': '测试'}, **kwargs)


def msg(text='一条消息', **kwargs):
    return NS(**dict(dict(id=1, chat_id=-100123, out=False, raw_text=text,
                         grouped_id=None, entities=[], reply_markup=None, photo=None), **kwargs))


class Validation(unittest.TestCase):
    def test_normalize(self):
        self.assertEqual(rules.validate([]), [])
        for source in ['@TEST_1', 'https://t.me/TeSt_1/', 't.me/test_1']:
            clean, = rules.validate([{'source': source}])
            self.assertEqual(clean, dict(name='规则 1', source='@test_1', target='',
                                         include='', exclude='', enabled=True, prefix='', spoiler=False, direct=True))
        for source in ['54', '-55', '-100123']:
            self.assertEqual(rules.validate([rule(source=source)])[0]['source'], source)

    def test_invalid(self):
        for value in [None, 1, rule(), [None], [rule()]*101, [rule(enabled=1)], [rule(spoiler='false')],
                      [rule(source='https://t.me/c/123/5')], [rule(source='0')], [rule(unknown='x')],
                      [rule(target='-10')], [rule(target='@alice')], [rule(target=2)], [rule(target='0')],
                      [rule(source='2', target='2')], [rule(source='9', target='5'), rule(source='5', target='9')],
                      [rule(include='(secret')], [rule(exclude='[')], [rule(prefix='a\nb')], [rule(prefix='/save')]]:
            with self.subTest(value=value), self.assertRaises(rules.RuleError) as error:
                rules.validate(value)
            self.assertNotIn('secret', str(error.exception))


class Dispatch(unittest.IsolatedAsyncioTestCase):
    def setUp(self):
        self.channel = NS(username='SourceOne')
        self.client = NS(get_dialogs=AsyncMock(return_value=[NS(id=-100123,entity=self.channel),
                                                              NS(id=7,entity=NS(username='BotName'))]),
                         get_input_entity=AsyncMock(side_effect=lambda n: types.InputPeerUser(n, 55)),
                         send_message=AsyncMock(), send_file=AsyncMock())
        self.submit = AsyncMock(return_value=1)
        self.reports = []

    async def run_route(self, messages, rows):
        await rules.dispatch(self.client, messages, rows, self.submit,
                             lambda ok, message: self.reports.append((ok, message)))

    async def test_no_source_or_outgoing_or_disabled(self):
        await self.run_route([msg(out=True)], [rule()])
        await self.run_route([msg()], [rule(enabled=False)])
        await self.run_route([msg(chat_id=-5)], [rule(source='-5')])
        await self.run_route([msg()], [rule(source='@other')])
        self.submit.assert_not_awaited()
        self.assertEqual(self.reports, [])

    async def test_default_bot_routes_button_without_local_fallback(self):
        markup = types.ReplyInlineMarkup([types.KeyboardButtonRow([
            Button.url('链接地址', 'https://115.com/s/demo?password=ZZ12')])])
        reports = []
        row = rule(direct=False)
        await rules.dispatch(self.client,[msg('标题',reply_markup=markup)],[row],self.submit,
                             lambda ok,m: reports.append(ok),'7')
        peer,text = self.client.send_message.await_args.args
        self.assertEqual(peer.user_id,7)
        self.assertIn('https://115.com/s/demo?password=ZZ12',text)
        await rules.dispatch(self.client,[msg(id=2)],[row],self.submit,lambda ok,m: reports.append(ok))
        self.assertEqual(reports,[True,False])
        self.submit.assert_not_awaited()

    async def test_hidden_and_buttons(self):
        url = 'https://115.com/s/secret'
        keyboard = types.ReplyInlineMarkup([types.KeyboardButtonRow([
            Button.url('下载', 'https://example.org/extra'),
            Button.url('另一个', 'https://115.com/s/extra')])])
        m = msg('🧡入口 提取码：abcd', entities=[types.MessageEntityTextUrl(2,2,url)], reply_markup=keyboard)
        rows = [rule(source='t.me/SourceOne', include='115\\.com'), rule(), rule(target='33', prefix='/save')]
        await asyncio.gather(*(self.run_route([m], rows) for _ in range(2)))
        self.client.get_dialogs.assert_awaited_once()
        self.submit.assert_awaited_once()
        text = self.submit.await_args.args[0]
        self.assertIn('🧡 '+url+' 入口 提取码：abcd', text)
        self.assertIn('https://115.com/s/extra',text)
        self.assertEqual(self.client.send_message.await_args.args[1], '/save '+text)
        self.assertEqual(len(self.reports), 2)
        self.assertNotIn('secret', str(self.reports))

    async def test_filters_and_zero(self):
        self.submit.return_value = 0
        await self.run_route([msg('4K 预告')], [rule(include='4k', exclude='预告'),rule(include='1080p')])
        self.submit.assert_not_awaited()
        await self.run_route([msg('4K')], [rule(include='4k')])
        self.submit.assert_awaited_once_with('4K')
        self.assertEqual(self.reports, [])

    async def test_album(self):
        photo = types.Photo(13,42,b'abc',None,[],1)
        album = [msg('第二段',id=5,grouped_id=30),msg('',id=2,grouped_id=30),
                 msg('🧡首条',id=3,grouped_id=30,photo=photo)]
        rows = [rule(target='9', spoiler=True)]
        await self.run_route(album, rows)
        await self.run_route(album[2:], rows)
        self.client.send_file.assert_awaited_once()
        args = self.client.send_file.await_args
        self.assertTrue(args.args[1].spoiler)
        self.assertEqual(args.kwargs['caption'],'🧡首条')
        self.assertEqual(args.kwargs['formatting_entities'][0].length,4)
        self.client.send_message.assert_not_awaited()

    async def test_no_caption_album_and_video(self):
        await self.run_route([msg('',grouped_id=12,photo=object())],[rule(target='9')])
        await self.run_route([msg('说明',id=3,video=object())],[rule(target='9')])
        self.client.send_file.assert_not_awaited()
        self.assertEqual(self.client.send_message.await_args.args[1],'说明')

    async def test_private_source_and_alias_loop(self):
        await self.run_route([msg(chat_id=7)], [rule(source='@BotName', target='7')])
        self.assertFalse(self.reports[-1][0])
        self.client.send_message.assert_not_awaited()
        await self.run_route([msg(chat_id=7)], [rule(source='7', target='88')])
        self.client.send_message.assert_awaited_once()

    async def test_protected(self):
        await self.run_route([msg(noforwards=True)], [rule(target='9')])
        self.client.send_message.assert_not_awaited()
        self.assertFalse(self.reports[-1][0])

    async def test_safe_error_and_target_isolation(self):
        self.client.send_message.side_effect = RuntimeError('secret')
        await self.run_route([msg('secret')], [rule(target='7'),rule()])
        self.assertEqual([ok for ok, _ in self.reports],[False,True])
        self.assertNotIn('secret',str(self.reports))

    async def test_timeout(self):
        class Pattern:
            def search(self, text, *, timeout):
                if 0 < timeout < 1:
                    raise TimeoutError('secret')
        with patch.object(rules,'_pattern',return_value=Pattern()):
            await self.run_route([msg()], [rule(include='x')])
        self.submit.assert_not_awaited()
        self.assertIn('超时', self.reports[0][1])

    async def test_test_target(self):
        self.assertIn('未提交',await rules.test_target(None, rule()))
        self.assertIn('已发送',await rules.test_target(self.client,rule(target='6')))
        self.assertIn('测试',self.client.send_message.await_args.args[1])
        self.client.get_input_entity.side_effect = lambda n: types.InputPeerChat(n)
        with self.assertRaises(rules.RuleError):
            await rules.test_target(self.client,rule(target='6'))
        self.client.send_message.assert_awaited_once()
