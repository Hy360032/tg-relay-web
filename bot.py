"""Private, single-owner Telegram inbox for 115 shares and offline tasks."""

import asyncio
import logging
import re
from contextvars import ContextVar
from dataclasses import dataclass, field
from urllib.parse import parse_qsl

import httpx


@dataclass(frozen=True)
class Link:
    kind: str
    value: str = field(repr=False)
    password: str = field(default='', repr=False)


_LINK = re.compile(
    r'(?<![a-z0-9.@_/-])(?:'
    r'(?:https?://)?(?:[a-z0-9-]+\.)*(?:115|115cdn|anxia|115wangpan)\.com/s/'
    r'(?P<share>[a-z0-9_-]+)(?![a-z0-9_/-])'
    r'|(?P<magnet>magnet:\?[^\s<>"\'，。；！、【】（）《》]+)'
    r'|(?P<ed2k>ed2k://\|file\|[^|\r\n]+\|\d+\|[a-f0-9]{32}\|(?:[^\r\n|]+\|)*/))',
    re.I | re.ASCII,
)
_PASSWORD = re.compile(
    r'(?:[?&#](?:password|pwd|passcode|receive_code)=|'
    r'(?:提取码|访问码|接收码|密码|提取碼|密碼|password|pwd)\s*[:：=]?\s*)'
    r'([a-zA-Z0-9]{4})(?![a-zA-Z0-9])', re.I,
)


def parse(text: str) -> list[Link]:
    """Keep message order. Only look for a password up to the next link."""
    found = {}
    matches = list(_LINK.finditer(text))
    for i, match in enumerate(matches):
        kind = match.lastgroup
        value = match[kind]
        password = ''
        if kind == 'share':
            stop = matches[i+1].start() if i+1 < len(matches) else len(text)
            tail = text[match.end():min(stop, match.end()+200)]
            code = _PASSWORD.search(re.split(r'https?://', tail, maxsplit=1, flags=re.I)[0])
            if code:
                password = code[1]
        elif kind == 'magnet':
            value = value.rstrip('.,;!)]}')
            if not any(k.lower() == 'xt' and re.match(r'urn:(?:btih|btmh):[a-z0-9]+$', v, re.I)
                       for k, v in parse_qsl(value[8:])):
                continue
        key = (kind, value)
        if key not in found or (password and not found[key].password):
            found[key] = Link(kind, value, password)
    return list(found.values())


def _message_text(message):
    # Telegram offsets count UTF-16 code units, not Python characters. Inject
    # hidden URLs next to their labels so each password stays with its share.
    parts = []
    for name, entities in [('text', 'entities'), ('caption', 'caption_entities')]:
        data = message.get(name, '').encode('utf-16-le')
        inserts = []
        for entity in message.get(entities, []):
            if entity.get('type') != 'text_link' or not entity.get('url'):
                continue
            pos = 2 * entity['offset']
            if 0 <= pos <= len(data):
                inserts.append((pos, (' ' + entity['url'] + ' ').encode('utf-16-le')))
        for pos, url in sorted(inserts, reverse=True):
            data = data[:pos] + url + data[pos:]
        parts.append(data.decode('utf-16-le', errors='replace'))
    return '\n'.join(parts)


# HTTPX logs the full request URL (including the Bot token) at INFO. Silence
# only this task's transport records, not other clients in the web service.
_in_request = ContextVar('telegram_bot_request', default=False)


def _other_requests(record):
    return not _in_request.get()


for _name in ('httpx', 'httpcore.connection', 'httpcore.http11', 'httpcore.http2',
              'httpcore.proxy', 'httpcore.socks', 'httpcore.http_proxy', 'httpcore.socks_proxy'):
    logging.getLogger(_name).addFilter(_other_requests)


class _ApiError(RuntimeError):
    def __init__(self, code=0, wait=5):
        super().__init__({401: 'Bot 令牌无效', 409: 'Bot 轮询冲突，请检查其他实例或 Webhook',
                          429: 'Bot 请求频率受限'}.get(code, 'Bot 请求失败，请检查网络或配置'))
        self.wait = wait


class Bot:
    def __init__(self, token: str, owner: int, proxy: str = ''):
        if (type(owner) is not int or owner <= 0 or not isinstance(token, str)
                or not re.fullmatch(r'[A-Za-z0-9_:-]+', token)):
            raise ValueError('Bot 令牌或用户 ID 格式错误')
        self.owner = owner
        self._token = token
        self._proxy = proxy

    def _client(self):
        return httpx.AsyncClient(proxy=self._proxy or None, trust_env=False,
                                 timeout=httpx.Timeout(45, connect=10))

    async def _call(self, client, method, **params):
        scope = _in_request.set(True)
        try:
            resp = await client.post(f'https://api.telegram.org/bot{self._token}/{method}', json=params)
            body = resp.json()
            if not resp.is_success or body.get('ok') is not True:
                delay = int(body.get('parameters', {}).get('retry_after', 5))
                raise _ApiError(body.get('error_code', resp.status_code), max(1, delay))
            return body['result']
        except _ApiError:
            raise
        except Exception:
            raise _ApiError() from None
        finally:
            _in_request.reset(scope)

    async def check(self) -> str:
        try:
            async with self._client() as client:
                me = await self._call(client, 'getMe')
                if not re.fullmatch(r'[A-Za-z0-9_]+', me['username']):
                    raise _ApiError()
                return me['username']
        except _ApiError:
            raise
        except Exception:
            raise _ApiError() from None

    async def _handle(self, client, msg, submit):
        chat = msg.get('chat', {})
        if (chat.get('type') != 'private' or chat.get('id') != self.owner
                or msg.get('from', {}).get('id') != self.owner):
            return
        replies = []
        for link in parse(_message_text(msg)):
            try:
                # The submit callback returns a user-safe receipt, not raw API data.
                replies.append(str(await submit(link))[:500])
            except Exception:
                replies.append('任务提交失败，请检查网盘配置')
        text = '\n'.join(replies) or '请发送 115 分享链接（含提取码）、磁力或 ed2k 链接。'
        for i in range(0, len(text), 2000):
            await self._call(client, 'sendMessage', chat_id=self.owner, text=text[i:i+2000],
                             link_preview_options={'is_disabled': True})

    async def run(self, submit, status):
        offset = 0
        while True:
            try:
                async with self._client() as client:
                    status('Bot 正在连接')
                    while True:
                        updates = await self._call(client, 'getUpdates', offset=offset,
                                                   timeout=30, allowed_updates=['message'])
                        status('Bot 正在监听')
                        for update in updates:
                            if update['update_id'] < offset:
                                continue
                            offset = update['update_id'] + 1
                            if 'message' in update:
                                await self._handle(client, update['message'], submit)
            except _ApiError as exc:
                status(str(exc))
                await asyncio.sleep(exc.wait)
            except Exception:
                status('Bot 暂时不可用，请检查网络或配置')
                await asyncio.sleep(5)
