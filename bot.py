"""Private, single-owner Telegram inbox for 115 shares and offline tasks."""

import asyncio
import logging
import json
import re
from html.parser import HTMLParser
from contextvars import ContextVar
from dataclasses import dataclass, field
from urllib.parse import parse_qsl, unquote, urlsplit

import httpx

TEST_MESSAGE = '云递 · 这是一条转发目标测试消息。'


@dataclass(frozen=True)
class Link:
    kind: str
    value: str = field(repr=False)
    password: str = field(default='', repr=False)
    line: str = field(default='', repr=False, compare=False)
    caption: str = field(default='', repr=False, compare=False)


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
    text = text.replace('\r\n','\n').replace('\r','\n')
    text = re.sub('[\u200b\u2060\ufeff]', '', text)
    text = re.sub(r'(?i)\bed2k%3a%2f%2f[^\s<>]+|\bmagnet%3a%3f[^\s<>]+',lambda m: unquote(m[0]),text)
    if '%7c' in text.lower():
        text = '\n'.join(re.sub('(?i)%7c','|',line) if 'ed2k://' in line.lower() else line
                         for line in text.split('\n'))
        text = re.sub(r'(?i)\|%2f', '|/', text)
    text = re.sub(r'(?i)ed2k://\s*\|\s*file\s*\|\s*([^|\r\n]+?)\s*\|\s*([0-9]+)\s*\|\s*([a-f0-9]{32})\s*\|\s*/',r'ed2k://|file|\1|\2|\3|/',text)
    matches = list(_LINK.finditer(text))
    if not matches:
        return []
    # A link's own filename belongs only to that link. Lines without links
    # carry the shared description, not another download's URL or access code.
    lines = text.split('\n')
    locations = []
    cursor = number = 0
    for match in matches:
        number += text.count('\n', cursor, match.start())
        locations.append(number)
        cursor = match.start()
    linked = set(locations)
    caption = '\n'.join(_PASSWORD.sub('', s) for n,s in enumerate(lines) if n not in linked).casefold()
    clean = {n: _PASSWORD.sub('', _LINK.sub(' ', lines[n])).casefold() for n in linked}
    for i, match in enumerate(matches):
        kind = match.lastgroup
        value = match[kind]
        title = ''
        password = ''
        if kind == 'share':
            stop = matches[i+1].start() if i+1 < len(matches) else len(text)
            tail = text[match.end():min(stop, match.end()+200)]
            code = _PASSWORD.search(re.split(r'https?://', tail, maxsplit=1, flags=re.I)[0])
            if code:
                password = code[1]
        elif kind == 'magnet':
            value = value.rstrip('.,;!)]}')
            params = parse_qsl(value[8:])
            if not any(k.lower() == 'xt' and re.match(r'urn:(?:btih|btmh):[a-z0-9]+$', v, re.I)
                       for k, v in params):
                continue
            title = ' '.join(v for k,v in params if k.lower() == 'dn')
        elif kind == 'ed2k':
            title = unquote(value.split('|', 3)[2])
        key = (kind, value)
        if key not in found or (password and not found[key].password):
            found[key] = Link(kind, value, password, clean[locations[i]] + '\n' + title.casefold(), caption)
    return list(found.values())


_PAGE = re.compile(r'(?<![\w.@/=-])(?:https?://)?(?:telegra\.ph|te\.legra\.ph|graph\.org|t\.me/iv\?)[^\s<>"\'，。；！、【】（）《》]*', re.I | re.ASCII)
_HOSTS = {'telegra.ph', 'te.legra.ph', 'graph.org'}


def _pages(text):
    for match in _PAGE.finditer(text):
        raw = match[0].rstrip('.,;!)]}')
        try:
            url = urlsplit(raw if raw.lower().startswith(('http://','https://')) else 'https://' + raw)
            if url.netloc.lower() == 't.me' and url.path == '/iv':
                url = urlsplit(dict(parse_qsl(url.query)).get('url', ''))
            if url.scheme not in ('http','https') or url.netloc.lower() not in _HOSTS:
                continue
            slug = unquote(url.path.strip('/'))
            if re.fullmatch(r'[\w-]{1,256}', slug):
                yield slug
        except ValueError:
            continue


def _article_text(page):
    # Preserve inline formatting boundaries: an ED2K filename and hash may be
    # split between several nodes. Only read text and anchor destinations.
    parts = [str(page.get('title') or ''), '\n']
    def walk(node, depth=0):
        if depth > 48:
            raise ValueError
        if isinstance(node, str):
            parts.append(node)
        elif isinstance(node, dict):
            tag = node.get('tag')
            if tag in ('script','style','iframe','img','video'):
                return
            block = tag in ('p','br','li','pre','h3','h4','blockquote','figcaption','div')
            if block:
                parts.append('\n')
            if tag == 'a':
                href = (node.get('attrs') or {}).get('href')
                if isinstance(href,str):
                    parts.extend((' ',href,' '))
            for child in node.get('children') or []:
                walk(child,depth+1)
            if block:
                parts.append('\n')
    for node in page['content']:
        walk(node)
    return ''.join(parts)


class _ArticleHTML(HTMLParser):
    """Read only Telegraph's article body, never navigation, scripts or media."""
    def __init__(self):
        super().__init__()
        self.inside = self.skip = False
        self.parts = []

    def handle_starttag(self, tag, attrs):
        if tag == 'article':
            self.inside = True
        if not self.inside or self.skip:
            return
        if tag in ('script','style','iframe','video'):
            self.skip = tag
        elif tag in ('br','p','li','h1','h3','h4','pre','div','blockquote','figcaption'):
            self.parts.append('\n')
        elif tag == 'a' and dict(attrs).get('href'):
            self.parts.extend((' ',dict(attrs)['href'],' '))

    def handle_endtag(self, tag):
        if tag == 'article':
            self.inside = False
        if tag == self.skip:
            self.skip = False

    def handle_data(self, data):
        if self.inside and not self.skip:
            self.parts.append(data)


async def _read(client, url):
    async with client.stream('GET',url) as response:
        response.raise_for_status()
        payload = bytearray()
        async for chunk in response.aiter_bytes():
            if len(payload)+len(chunk) > 512*1024:
                raise ValueError
            payload.extend(chunk)
        return payload


async def _fetch_page(client, slug):
    # Only fixed Telegraph origins. No redirects or embedded media.
    async with asyncio.timeout(15):
        try:
            data = json.loads(await _read(client,'https://api.telegra.ph/getPage/'+slug+'?return_content=true'))
            if data.get('ok') is not True or not isinstance(data['result']['content'],list):
                raise ValueError
            return _article_text(data['result'])
        except (httpx.HTTPError, ValueError, KeyError, TypeError, AttributeError, RecursionError):
            parser = _ArticleHTML()
            parser.feed((await _read(client,'https://telegra.ph/'+slug)).decode('utf-8'))
            parser.close()
            if not parser.parts:
                raise ValueError
            return ''.join(parser.parts)


def _identity(link):
    if link.kind == 'ed2k':
        fields = link.value.split('|')
        return ('ed2k',fields[3],fields[4].lower())
    if link.kind == 'magnet':
        for key,value in parse_qsl(link.value[8:]):
            if key.lower() == 'xt' and value.lower().startswith(('urn:btih:', 'urn:btmh:')):
                return ('magnet',value.lower())
    return (link.kind,link.value)


async def resolve_links(text, proxy=''):
    """Return recognized links and a safe, optional partial-failure notice."""
    text = re.sub('[\u200b\u2060\ufeff]', '', text)
    found = {}
    for link in parse(text):
        found.setdefault(_identity(link),link)
    direct = list(found.values())
    if len(direct)>30:
        return [], '识别到超过 30 条链接，未提交，请拆分发送。'
    pages = list(dict.fromkeys(_pages(text)))
    if not pages:
        return direct, ''
    if len(pages) > 5:
        return direct, '一次最多解析 5 篇 Telegraph 文章，请分批发送；本次仅处理消息直链。'
    outer = '\n'.join(_PAGE.sub('',line) for line in text.splitlines() if not _LINK.search(line)).casefold()
    failed = empty = 0
    try:
        async with httpx.AsyncClient(proxy=proxy or None,follow_redirects=False,trust_env=False,timeout=8) as client:
            results = await asyncio.gather(*(_fetch_page(client,slug) for slug in pages),return_exceptions=True)
            # Follow at most one additional layer, only for a relay
            # page with a single unambiguous Telegraph destination.
            seen = set(pages)
            nested = {}
            for i, article in enumerate(results):
                if isinstance(article,str) and not _LINK.search(article):
                    paths = set(_pages(article))
                    if len(paths)==1 and not seen.intersection(paths) and len(seen)<5:
                        nested[i] = paths.pop()
                        seen.add(nested[i])
            extra = await asyncio.gather(*(_fetch_page(client,p) for p in nested.values()),return_exceptions=True)
            for i, child in zip(nested,extra):
                results[i] = child if isinstance(child,BaseException) else results[i]+'\n'+child
    except Exception:
        return direct, 'Telegraph 连接失败，请检查 Telegram 代理。'
    for article in results:
        if isinstance(article,BaseException):
            failed += 1
            continue
        try:
            links = parse(article)
        except (ValueError, UnicodeError):
            failed += 1
            continue
        if not links:
            empty += 1
        for link in links:
            key = _identity(link)
            if key not in found or (link.password and not found[key].password):
                found[key] = Link(link.kind,link.value,link.password,link.line,link.caption+'\n'+outer)
            if len(found)>30:
                return direct, '文章合计超过 30 条链接，本次只处理消息中的直链，请拆分发送。'
    warnings = []
    if failed:
        warnings.append(f'{failed} 篇 Telegraph 文章读取失败，请检查页面或代理。')
    if empty:
        warnings.append(f'{empty} 篇 Telegraph 文章未找到 115、磁力或 ED2K 直链。')
    return list(found.values()), ' '.join(warnings)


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
    # Telegram can include URL buttons separately from the forwarded caption.
    # Read only explicit URLs; do not press callback buttons or follow redirects.
    keyboard = (message.get('reply_markup') or {}).get('inline_keyboard') or []
    for row in keyboard:
        for button in row:
            url = button.get('url')
            if isinstance(url, str) and url:
                parts.append(url)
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
        self.bot_id = ''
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
                if type(me.get('id')) is int and me['id'] > 0:
                    self.bot_id = str(me['id'])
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
        links, warning = await resolve_links(_message_text(msg), self._proxy)
        for link in links:
            try:
                # The submit callback returns a user-safe receipt, not raw API data.
                replies.append(str(await submit(link))[:500])
            except Exception:
                replies.append('任务提交失败，请检查网盘配置')
        if warning:
            replies.append(warning)
        if replies:
            text = '\n'.join(replies)
        elif msg.get('text') == TEST_MESSAGE:
            text = '云递 Bot 已收到测试消息。此测试只验证私聊投递，不会转存或补发频道历史。'
        elif (msg.get('reply_markup') or {}).get('inline_keyboard'):
            text = '消息和按钮里没有识别到支持的直链。如果按钮打开的是中转页，请复制最终的 115、磁力或 ED2K 链接发送。'
        elif msg.get('forward_origin') or msg.get('forward_from_chat'):
            text = '转发内容中没有识别到直链，原帖按钮可能未随消息传来。请复制原帖的链接地址单独发送。'
        else:
            text = '请发送 115 分享链接（含提取码）、磁力或 ed2k 链接。'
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
