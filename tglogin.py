"""Telegram login with in-memory sessions and an optional encrypted-store hook."""
import asyncio
import base64
import io
import logging
import re
from contextlib import suppress
from urllib.parse import unquote, urlsplit

import segno
from telethon import TelegramClient, errors, events
from telethon.sessions import MemorySession, StringSession


class LoginError(Exception):
    """Only fixed, user-facing error messages, never Telegram exception text."""


class _PrivateLogger(logging.Logger):
    # Telethon may include login token responses or message contents in traces.
    def getChild(self, suffix):
        return self


_quiet = _PrivateLogger('private-telegram-session')
_quiet.disabled = True
_LOGIN_SECONDS = 180


def _proxy(value):
    if not value:
        return None
    try:
        parsed = urlsplit(value)
        if (parsed.scheme in ('http', 'socks5') and parsed.hostname and parsed.port
                and parsed.path in ('', '/') and not parsed.query and not parsed.fragment):
            return (parsed.scheme, parsed.hostname, parsed.port, True,
                    unquote(parsed.username) if parsed.username else None,
                    unquote(parsed.password) if parsed.password else None)
    except (TypeError, ValueError):
        pass
    raise LoginError('请检查 Telegram 代理地址，仅支持 HTTP 或 SOCKS5 并需指定端口')


def _png(url):
    buffer = io.BytesIO()
    segno.make_qr(url, error='m').save(buffer, kind='png', scale=7, border=4)
    return 'data:image/png;base64,' + base64.b64encode(buffer.getvalue()).decode('ascii')


class Login:
    def __init__(self, proxy: str, on_messages):
        self._proxy_url = proxy
        self._on_messages = on_messages
        self.on_session = None
        self._logout_requested = False
        self.client = None
        self._task = None
        self._input = None
        self._gate = asyncio.Lock()
        self._set('idle', '未登录')

    def _set(self, phase, message, *, account='', qr='', dialogs=None):
        self._state = dict(phase=phase, message=message, account=account,
                           qr=qr, dialogs=dialogs or [])

    def state(self):
        return {**self._state, 'dialogs': [d.copy() for d in self._state['dialogs']]}

    async def start(self, api_id: str, api_hash: str, *, phone=None):
        await self._start(api_id, api_hash, phone=phone)

    async def restore(self, data: dict):
        """Schedule a restore. Caller retains the encrypted record on any failure."""
        if (not isinstance(data, dict) or not isinstance(data.get('account'), str)
                or not re.fullmatch('[1-9][0-9]{0,18}', data['account'])
                or not isinstance(data.get('session'), str) or not 1 <= len(data['session']) <= 512):
            raise LoginError('Telegram 存档无效，请重新登录')
        await self._start(data.get('api_id'), data.get('api_hash'), saved=data)

    async def _start(self, api_id, api_hash, *, phone=None, saved=None):
        async with self._gate:
            if self._task and not self._task.done():
                raise LoginError('请先断开当前 Telegram 账号再重新登录')
            if (not isinstance(api_id, str) or not re.fullmatch('[1-9][0-9]{0,9}', api_id)
                    or int(api_id) >= 2**31 or not isinstance(api_hash, str)
                    or not re.fullmatch('[a-fA-F0-9]{32}', api_hash)):
                raise LoginError('请检查 API ID 和 32 位 API Hash')
            if phone is not None:
                phone = re.sub(r'[ ()-]', '', phone) if isinstance(phone, str) else ''
                if not re.fullmatch(r'\+[1-9][0-9]{5,14}', phone):
                    raise LoginError('请输入带 + 和国际区号的手机号')
            proxy = _proxy(self._proxy_url)
            try:
                if saved is not None:
                    session = StringSession(saved['session'])
                    if not session.auth_key or not session.dc_id or not session.port:
                        raise ValueError
                else:
                    session = StringSession() if self.on_session is not None else MemorySession()
            except Exception:
                raise LoginError('Telegram 存档无效，请重新登录') from None
            try:
                client = TelegramClient(session, int(api_id), api_hash,
                                        proxy=proxy, base_logger=_quiet, timeout=10,
                                        connection_retries=3, request_retries=2,
                                        flood_sleep_threshold=0)
            except Exception:
                raise LoginError('无法初始化 Telegram，请检查 API 和代理设置') from None
            self.client = client
            self._logout_requested = False
            expected = saved['account'] if saved is not None else None
            self._set('connecting', '正在恢复 Telegram 会话' if expected else '正在连接 Telegram')
            self._task = asyncio.create_task(self._run(client, phone, expected, api_id, api_hash))

    async def password(self, value: str):
        if not isinstance(value, str) or not value or len(value) > 1024:
            raise LoginError('请输入两步验证密码')
        await self._answer('password', value)

    async def code(self, value):
        if not isinstance(value, str) or not re.fullmatch('[0-9]{4,10}', value):
            raise LoginError('请输入 Telegram 发来的数字验证码')
        await self._answer('code', value)

    async def _answer(self, phase, value):
        async with self._gate:
            if self._state['phase'] != phase or not self._input or self._input.done():
                raise LoginError('当前登录步骤已变化，请刷新后重试')
            task = self._task
            reply = asyncio.get_running_loop().create_future()
            self._input.set_result((value, reply))
        # Do not hold the gate while verifying: close() must be able to cancel.
        await asyncio.wait([task, reply], return_when=asyncio.FIRST_COMPLETED)
        if not reply.done() or not reply.result():
            raise LoginError(self._state['message'] if task is self._task else '本次登录已结束')

    async def _phone_login(self, client, phone):
        self._set('connecting', '正在请求验证码')
        sent = await client.send_code_request(phone)
        channel = type(sent.type).__name__
        hint = {'SentCodeTypeApp':'请在已登录设备的 Telegram 消息中查看验证码',
                'SentCodeTypeSms':'请查看手机短信中的验证码',
                'SentCodeTypeCall':'请接听 Telegram 电话获取验证码',
                'SentCodeTypeEmailCode':'请查看 Telegram 发往登录邮箱的验证码'}.get(channel,
                '请检查已登录设备上的 Telegram 消息或手机短信')
        while True:
            self._set('code', hint)
            self._input = asyncio.get_running_loop().create_future()
            try:
                code, reply = await self._input
            finally:
                self._input = None
            self._set('connecting', '正在验证登录码')
            try:
                user = await client.sign_in(phone=phone, code=code, phone_code_hash=sent.phone_code_hash)
            except errors.PhoneCodeInvalidError:
                hint = '验证码不正确，请重新输入最新收到的验证码'
                reply.set_result(False)
                continue
            except errors.SessionPasswordNeededError:
                user = None
            finally:
                del code
            reply.set_result(True)
            if user is None:
                return await self._two_factor(client)
            return user

    async def _two_factor(self, client):
        message = '请继续输入 Telegram 两步验证密码'
        while True:
            self._set('password', message)
            self._input = asyncio.get_running_loop().create_future()
            try:
                value, reply = await self._input
            finally:
                self._input = None
            self._set('connecting', '正在验证密码')
            try:
                user = await client.sign_in(password=value)
            except errors.PasswordHashInvalidError:
                message = '两步验证密码不正确，请重试'
                reply.set_result(False)
            else:
                reply.set_result(True)
                return user
            finally:
                del value

    async def _scan(self, client):
        qr = await client.qr_login()
        while True:
            self._set('qr', '请在 Telegram「设置 → 设备」中扫码登录', qr=_png(qr.url))
            try:
                return await qr.wait()
            except (TimeoutError, errors.AuthTokenExpiredError):
                self._set('connecting', '二维码已过期，正在刷新')
                await qr.recreate()
            except errors.SessionPasswordNeededError:
                return await self._two_factor(client)

    def _listen(self, client, my_id):
        async def deliver(messages):
            if self.client is not client or self._state['phase'] != 'ready':
                return
            if not messages or any(m.out or m.sender_id == my_id for m in messages):
                return
            try:
                await self._on_messages(client, messages)
            except Exception:
                if self.client is client and self._state['phase'] == 'ready':
                    self._state['message'] = '已登录，最近一条消息处理失败，请检查转发设置'

        async def single(event):
            if event.message.grouped_id is None:
                await deliver([event.message])

        async def album(event):
            await deliver(event.messages)

        client.add_event_handler(single, events.NewMessage())
        client.add_event_handler(album, events.Album())

    async def _run(self, client, phone, expected, api_id, api_hash):
        message = 'Telegram 连接已断开，请重新登录'
        authorized = False
        persistent = expected is not None
        try:
            async with asyncio.timeout(35):
                await client.connect()
            async with asyncio.timeout(_LOGIN_SECONDS):
                if expected is not None:
                    user = await client.get_me()
                    if user is None:
                        message = 'Telegram 会话已失效，请重新登录'
                        return
                    if str(user.id) != expected or getattr(user, 'bot', False):
                        message = 'Telegram 账号与存档不匹配，已停止恢复，请重新登录'
                        return
                else:
                    user = await self._scan(client) if phone is None else await self._phone_login(client, phone)
            del phone
            authorized = True
            self._set('connecting', '登录成功，正在读取频道和群组')
            async with asyncio.timeout(90):
                dialogs = [{'id': str(d.id), 'name': d.name or str(d.id)}
                           for d in await client.get_dialogs() if d.is_channel or d.is_group]
            self._listen(client, user.id)
            if self.on_session is not None:
                try:
                    serialized = StringSession.save(client.session)
                    if not serialized:
                        raise ValueError
                    self.on_session(dict(api_id=api_id, api_hash=api_hash,
                                         session=serialized, account=str(user.id)))
                    del serialized
                    persistent = True
                except Exception:
                    message = 'Telegram 会话保存失败，请检查持久化设置后重试'
                    return
            self._set('ready', '已登录', account=str(user.id), dialogs=dialogs)
            await client.disconnected
        except asyncio.CancelledError:
            if self._state['phase'] == 'idle':
                return
        except TimeoutError:
            message = 'Telegram 登录或读取频道超时，请重新登录'
        except errors.FloodWaitError as exc:
            message = f'Telegram 限流，请等待 {exc.seconds} 秒后再试'
        except errors.PhoneNumberInvalidError:
            message = '手机号无效，请检查国际区号和号码'
        except errors.PhoneNumberBannedError:
            message = '该手机号已被 Telegram 限制登录'
        except errors.PhoneNumberUnoccupiedError:
            message = '该号码尚未注册 Telegram，请先在官方客户端注册'
        except (errors.PhoneNumberFloodError, errors.SendCodeUnavailableError):
            message = 'Telegram 暂时无法发送验证码，请稍后重试或使用扫码登录'
        except (errors.PhoneCodeExpiredError, errors.PhoneCodeHashEmptyError):
            message = '验证码已过期，请重新获取验证码'
        except errors.ApiIdInvalidError:
            message = 'Telegram API ID 或 API Hash 无效'
        except (errors.UnauthorizedError, errors.AuthKeyDuplicatedError):
            message = 'Telegram 会话已失效，请重新登录'
        except errors.AuthKeyNotFound:
            message = 'Telegram 暂时无法验证会话，请稍后重试或重新登录'
        except Exception:
            message = 'Telegram 连接异常，请检查网络、代理和 API 设置'
        finally:
            self.client = None
            self._input = None
            if self._state['phase'] != 'idle':
                self._set('error', message)
            # A failed restore must not revoke an existing session, even if the
            # connection succeeded but the account check or dialog load failed.
            if persistent and not (self._logout_requested and authorized):
                await self._disconnect(client)
            else:
                await self._release(client, authorized)

    async def _disconnect(self, client):
        with suppress(Exception):
            async with asyncio.timeout(5):
                await client.disconnect()

    async def _release(self, client, authorized):
        logged_out = False
        try:
            if client.is_connected():
                async with asyncio.timeout(8):
                    authorized = authorized or await client.is_user_authorized()
                    if authorized:
                        logged_out = await client.log_out()
        except Exception:
            pass
        finally:
            # Successful Telethon log_out already disconnects and drops its session.
            if not logged_out or client.is_connected():
                await self._disconnect(client)
        if authorized and not logged_out:
            self._state['message'] += '；远端注销未确认，请在 Telegram 设备列表检查'

    async def close(self):
        await self._stop(logout=True)

    async def shutdown(self):
        await self._stop(logout=False)

    async def _stop(self, *, logout):
        async with self._gate:
            self._logout_requested = logout
            task = self._task
            cleaning = self.client is None
            self._set('idle', '未登录')
            if task and not task.done():
                if not cleaning:
                    task.cancel()
                with suppress(asyncio.CancelledError):
                    await task
            if self.client is not None:  # Cancelled before _run had its first turn.
                await self._disconnect(self.client)
                self.client = None
            self._task = None
