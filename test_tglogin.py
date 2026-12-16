import asyncio
import base64
import unittest
from types import SimpleNamespace as Obj
from unittest.mock import AsyncMock, Mock, patch

from telethon import errors, events
from telethon.crypto import AuthKey
from telethon.sessions import MemorySession, StringSession

from tglogin import Login, LoginError


class LoginTests(unittest.IsolatedAsyncioTestCase):
    async def asyncSetUp(self):
        self.scan = asyncio.Event()
        self.user = Obj(id=77)
        self.qr = Obj(url='tg://login?token=local-example', wait=AsyncMock(side_effect=self.wait),
                      recreate=AsyncMock())
        self.client = Obj(connect=AsyncMock(), qr_login=AsyncMock(return_value=self.qr),
                          get_dialogs=AsyncMock(return_value=[
                              Obj(id=-10012, name='频道', is_channel=True, is_group=False),
                              Obj(id=-33, name='群组', is_channel=False, is_group=True),
                              Obj(id=555, name='私聊', is_channel=False, is_group=False)]),
                          sign_in=AsyncMock(), add_event_handler=Mock(),
                          disconnected=asyncio.get_running_loop().create_future(),
                          is_connected=Mock(return_value=True), is_user_authorized=AsyncMock(return_value=False),
                          log_out=AsyncMock(return_value=True), disconnect=AsyncMock())
        self.factory = self.enterContext(patch('tglogin.TelegramClient', return_value=self.client))
        self.receive = AsyncMock()
        self.login = Login('http://127.0.0.1:7890', self.receive)
        self.addAsyncCleanup(self.login.close)

    async def wait(self):
        await self.scan.wait()
        return self.user

    async def until(self, phase):
        async with asyncio.timeout(2):
            while self.login.state()['phase'] != phase:
                await asyncio.sleep(0.001)
        return self.login.state()

    async def start(self):
        await self.login.start('123456', 'a'*32)

    async def begin_phone(self):
        self.client.send_code_request = AsyncMock(return_value=Obj(type=Obj(),phone_code_hash='mock-hash'))
        await self.login.start('123456','a'*32,phone='+1 202-555-0142')
        state = await self.until('code')
        self.client.send_code_request.assert_awaited_once_with('+12025550142')
        self.assertNotIn('5550142',repr(state))
        self.assertNotIn('mock-hash',repr(state))
        self.client.qr_login.assert_not_awaited()

    async def test_phone_without_password(self):
        self.client.sign_in.return_value = self.user
        await self.begin_phone()
        with self.assertRaises(LoginError):
            await self.login.password('wrong-step')
        await self.login.code('01234')
        await self.until('ready')
        self.client.sign_in.assert_awaited_once_with(phone='+12025550142',code='01234',phone_code_hash='mock-hash')

    async def test_phone_retry_and_password(self):
        self.client.sign_in.side_effect = [errors.PhoneCodeInvalidError(None),errors.SessionPasswordNeededError(None),self.user]
        await self.begin_phone()
        with self.assertRaisesRegex(LoginError,'不正确'):
            await self.login.code('12345')
        await self.login.code('23456')
        await self.until('password')
        with self.assertRaises(LoginError):
            await self.login.code('23456')
        await self.login.password('test-only')
        await self.until('ready')
        self.client.send_code_request.assert_awaited_once()

    async def test_expired_phone_code(self):
        self.client.sign_in.side_effect = errors.PhoneCodeExpiredError(None)
        await self.begin_phone()
        with self.assertRaisesRegex(LoginError,'过期'):
            await self.login.code('12345')
        await self.until('error')

    async def test_phone_format_and_cancel(self):
        with self.assertRaises(LoginError):
            await self.login.start('123456','a'*32,phone='123')
        self.factory.assert_not_called()
        await self.begin_phone()
        await self.login.close()
        self.assertEqual(self.login.state()['phase'],'idle')
        self.client.disconnect.assert_awaited_once()

    async def test_start_and_close(self):
        await self.start()
        self.assertIsInstance(self.factory.call_args.args[0], MemorySession)
        self.assertEqual(self.factory.call_args.kwargs['proxy'][:3], ('http', '127.0.0.1', 7890))
        self.assertTrue(self.factory.call_args.kwargs['base_logger'].disabled)
        state = await self.until('qr')
        self.assertNotIn('local-example', repr(state))
        self.assertTrue(state['qr'].startswith('data:image/png;base64,'))
        self.assertTrue(base64.b64decode(state['qr'].split(',')[1]).startswith(b'\x89PNG'))
        with self.assertRaises(LoginError):
            await self.start()
        self.scan.set()
        ready = await self.until('ready')
        self.assertEqual(ready['account'], '77')
        self.assertFalse(ready['qr'])
        self.assertEqual(ready['dialogs'], [{'id':'-10012','name':'频道'}, {'id':'-33','name':'群组'}])
        ready['dialogs'].clear()
        self.assertEqual(len(self.login.state()['dialogs']), 2)
        with self.assertRaises(LoginError):
            await self.start()
        await self.login.close()
        self.client.log_out.assert_awaited_once()
        self.client.disconnect.assert_awaited_once()
        self.assertEqual(self.login.state()['phase'], 'idle')
        self.assertIsNone(self.login.client)
        self.assertFalse(self.login.state()['dialogs'])

    async def test_messages(self):
        await self.start()
        self.scan.set()
        await self.until('ready')
        handlers = {type(b): f for (f, b), _ in self.client.add_event_handler.call_args_list}
        single, album = handlers[events.NewMessage], handlers[events.Album]
        msg = Obj(grouped_id=None, out=False, sender_id=13)
        group = [Obj(grouped_id=2, out=False, sender_id=13) for _ in range(2)]
        own = Obj(grouped_id=None, out=True, sender_id=99)
        await single(Obj(message=own))
        await single(Obj(message=Obj(grouped_id=None, out=False, sender_id=77)))
        await album(Obj(messages=[own]))
        await single(Obj(message=group[0]))
        self.receive.assert_not_awaited()
        await single(Obj(message=msg))
        self.receive.assert_awaited_once_with(self.client, [msg])
        await album(Obj(messages=group))
        self.receive.assert_awaited_with(self.client, group)
        await self.login.close()
        await single(Obj(message=msg))
        self.assertEqual(self.receive.await_count, 2)

    async def test_refresh_and_password_retry(self):
        self.qr.wait.side_effect = [TimeoutError(), errors.SessionPasswordNeededError(None)]
        self.client.sign_in.side_effect = [errors.PasswordHashInvalidError(None), self.user]
        await self.start()
        state = await self.until('password')
        self.assertFalse(state['qr'])
        self.qr.recreate.assert_awaited_once()
        with self.assertRaisesRegex(LoginError, '不正确'):
            await self.login.password('wrong')
        self.assertEqual(self.login.state()['phase'], 'password')
        await self.login.password('second')
        await self.until('ready')
        with self.assertRaises(LoginError):
            await self.login.password('third')

    async def test_close_during_password(self):
        self.qr.wait.side_effect = errors.SessionPasswordNeededError(None)
        self.client.sign_in.side_effect = self.sign_in_pending
        await self.start()
        await self.until('password')
        waiter = asyncio.create_task(self.login.password('do-not-leak'))
        await self.until('connecting')
        await self.login.close()
        with self.assertRaises(LoginError):
            await waiter
        self.assertFalse(self.login.state()['qr'])
        self.assertIsNone(self.login.client)

    async def sign_in_pending(self, **kwargs):
        await asyncio.Event().wait()

    async def test_qr_timeout(self):
        with patch('tglogin._LOGIN_SECONDS', 0.05):
            await self.start()
            state = await self.until('error')
            self.assertIn('超时', state['message'])
            self.assertFalse(state['qr'])
            self.client.disconnect.assert_awaited_once()

    async def test_invalid_proxy_and_credentials(self):
        with self.assertRaises(LoginError):
            await self.login.start('abc', 'invalid')
        with self.assertRaises(LoginError):
            await Login('file:///test', self.receive).start('123', 'b'*32)
        self.factory.assert_not_called()
        self.login = Login('socks5://localhost:8080', self.receive)
        await self.start()
        self.assertEqual(self.factory.call_args.kwargs['proxy'][:3], ('socks5','localhost',8080))
        await self.login.close()
        self.client.disconnect.assert_awaited_once()

    async def test_errors_and_failed_logout(self):
        self.client.get_dialogs.side_effect = RuntimeError('do-not-leak')
        self.client.log_out.side_effect = RuntimeError('do-not-leak')
        await self.start()
        self.scan.set()
        state = await self.until('error')
        self.assertNotIn('do-not-leak', repr(state))
        self.assertIn('注销未确认', state['message'])
        self.client.disconnect.assert_awaited_once()
        self.assertIsNone(self.login.client)

    async def test_unexpected_disconnect(self):
        await self.start()
        self.scan.set()
        await self.until('ready')
        self.client.disconnected.set_result(None)
        self.assertFalse((await self.until('error'))['account'])

    def prepare_archive(self):
        session = StringSession()
        session.set_dc(2, '192.0.2.1', 443)
        session.auth_key = AuthKey(bytes(range(256)))
        self.client.session = session
        self.client.get_me = AsyncMock(return_value=self.user)
        self.login.on_session = Mock()
        return dict(api_id='123456', api_hash='a'*32, session=session.save(), account='77')

    async def test_persistent_phone_only_exports_session(self):
        data = self.prepare_archive()
        self.client.sign_in.side_effect = [errors.SessionPasswordNeededError(None), self.user]
        await self.begin_phone()
        self.assertIsInstance(self.factory.call_args.args[0], StringSession)
        await self.login.code('01234')
        await self.until('password')
        self.login.on_session.assert_not_called()
        await self.login.password('test-only')
        state = await self.until('ready')
        self.login.on_session.assert_called_once_with(data)
        for value in (data['session'],data['api_hash'],'5550142','01234','test-only'):
            self.assertNotIn(value,repr(state))
        await self.login.shutdown()
        self.client.log_out.assert_not_awaited()
        self.client.disconnect.assert_awaited_once()

    async def test_restore_callback_precedes_ready(self):
        data = self.prepare_archive()
        phases = []
        self.login.on_session.side_effect = lambda _: phases.append(self.login.state()['phase'])
        await self.login.restore(data)
        ready = await self.until('ready')
        self.assertEqual(phases, ['connecting'])
        self.assertEqual(ready['account'], data['account'])
        self.assertEqual(len(ready['dialogs']), 2)
        self.assertEqual(self.factory.call_args.args[0].save(),data['session'])
        self.login.on_session.assert_called_once_with(data)
        self.client.qr_login.assert_not_awaited()
        self.client.sign_in.assert_not_awaited()
        self.assertEqual(self.client.add_event_handler.call_count,2)
        await self.login.close()
        self.client.log_out.assert_awaited_once()

    async def test_restore_rejects_malformed_before_connect(self):
        data = self.prepare_archive()
        for bad in [None, {}, dict(data,session='bad'),dict(data,account='')]:
            with self.assertRaises(LoginError):
                await self.login.restore(bad)
        self.factory.assert_not_called()

    async def test_restore_rejects_different_account(self):
        data = self.prepare_archive()
        await self.login.restore(dict(data,account='999'))
        self.assertIn('不匹配',(await self.until('error'))['message'])
        self.login.on_session.assert_not_called()
        self.client.add_event_handler.assert_not_called()
        self.client.log_out.assert_not_awaited()
        self.client.disconnect.assert_awaited_once()

    async def test_restore_invalid_session(self):
        data = self.prepare_archive()
        self.client.get_me.side_effect = errors.SessionRevokedError(None)
        await self.login.restore(data)
        self.assertIn('失效',(await self.until('error'))['message'])
        self.login.on_session.assert_not_called()
        self.client.log_out.assert_not_awaited()

    async def test_restore_network_failure_after_identity(self):
        data = self.prepare_archive()
        self.client.get_dialogs.side_effect = ConnectionError('do-not-leak')
        await self.login.restore(data)
        self.assertNotIn('do-not-leak',repr(await self.until('error')))
        self.login.on_session.assert_not_called()
        self.client.log_out.assert_not_awaited()
        self.client.disconnect.assert_awaited_once()

    async def test_failed_new_save_revokes_only_new_session(self):
        self.prepare_archive()
        self.login.on_session.side_effect = ValueError('do-not-leak')
        await self.start()
        self.scan.set()
        state = await self.until('error')
        self.assertIn('保存失败',state['message'])
        self.assertNotIn('do-not-leak',repr(state))
        self.client.log_out.assert_awaited_once()

    async def test_failed_restore_save_preserves_session(self):
        data = self.prepare_archive()
        self.login.on_session.side_effect = ValueError('do-not-leak')
        await self.login.restore(data)
        self.assertIn('保存失败',(await self.until('error'))['message'])
        self.client.log_out.assert_not_awaited()
        self.client.disconnect.assert_awaited_once()

    async def test_memory_only_shutdown_revokes(self):
        await self.start()
        self.scan.set()
        await self.until('ready')
        await self.login.shutdown()
        self.client.log_out.assert_awaited_once()
