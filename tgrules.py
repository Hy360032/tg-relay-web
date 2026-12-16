"""Telegram personal-account routes. No message text or URL in reports or caches."""

import asyncio
from collections import OrderedDict
from functools import lru_cache
import re
import time

import regex
from telethon import types, utils
from bot import TEST_MESSAGE


class RuleError(ValueError):
    """A fixed, safe validation or delivery error for the management UI."""


_DEFAULTS = dict(name='', enabled=True, source='', target='', include='', exclude='', prefix='', spoiler=False, direct=False)
_USERNAME = re.compile(r'(?:@|(?:https?://)?t\.me/)([a-z][a-z0-9_]{0,31})/?', re.I | re.ASCII)
_MAX_ID = (1 << 63) - 1


@lru_cache(maxsize=256)
def _pattern(value):
    return regex.compile(value, regex.IGNORECASE)


def _normalize(row, index):
    if not isinstance(row, dict) or row.keys() - _DEFAULTS.keys():
        raise RuleError('规则格式或字段错误')
    rule = _DEFAULTS | row
    for field, default in _DEFAULTS.items():
        value = rule[field]
        if type(value) is not type(default):
            raise RuleError('字段类型不正确，频道和私聊 ID 请用字符串')
        if isinstance(value, str):
            if len(value) > 512 or any(ord(ch) < 32 or 0xD800 <= ord(ch) <= 0xDFFF for ch in value):
                raise RuleError('字段过长或含有无效字符')
            rule[field] = value.strip()
    rule['name'] = rule['name'] or f'规则 {index}'
    if len(rule['name']) > 80 or len(rule['prefix']) > 128:
        raise RuleError('名称最多 80 字，命令头最多 128 字')
    source = rule['source']
    name = _USERNAME.fullmatch(source)
    if name:
        rule['source'] = '@' + name[1].lower()
    elif not re.fullmatch(r'-?[1-9][0-9]{0,18}', source) or abs(int(source)) > _MAX_ID:
        raise RuleError('来源请填会话数字 ID、@用户名或 t.me/用户名')
    target = rule['target']
    # Before the direct checkbox existed, blank always meant the local drive.
    if 'direct' not in row:
        rule['direct'] = not target
    if rule['direct'] and target:
        raise RuleError('直接交给 115 时请清空私聊目标')
    if rule['prefix'] and not target:
        raise RuleError('使用命令头必须填写目标私聊 ID')
    if target and (not re.fullmatch(r'[1-9][0-9]{0,18}', target) or int(target) > _MAX_ID):
        raise RuleError('目标仅允许正数私聊 ID，留空发给自己的 Bot')
    if source == target:
        raise RuleError('来源和转发目标不能相同')
    for key, label in [('include', '白名单'), ('exclude', '黑名单')]:
        if rule[key]:
            try:
                _pattern(rule[key])
            except Exception:
                raise RuleError(f'{label}正则表达式无效') from None
    return rule


def validate(rows):
    if not isinstance(rows, list) or len(rows) > 100:
        raise RuleError('转发规则应为列表，最多 100 条')
    result = []
    for index, row in enumerate(rows, 1):
        try:
            result.append(_normalize(row, index))
        except RuleError as exc:
            raise RuleError(f'规则 {index}：{exc}') from None
    _check_cycles(result, {})
    return result


def _check_cycles(rows, aliases):
    graph = {}
    for row in rows:
        if row['enabled'] and row['target']:
            key = aliases.get(row['source'], row['source'])
            graph.setdefault(key, set()).add(row['target'])
    visited, active = set(), set()

    def visit(source):
        if source in active:
            raise RuleError('转发规则存在回环，请检查来源与目标')
        if source not in visited:
            active.add(source)
            for target in graph.get(source, ()):
                visit(target)
            active.remove(source)
            visited.add(source)

    for source in graph:
        visit(source)


class _State:
    def __init__(self):
        self.lock = asyncio.Lock()
        self.expiry = 0
        self.dialogs = {}
        self.aliases = {}
        self.seen = OrderedDict()

    async def refresh(self, client):
        async with self.lock:
            if time.monotonic() < self.expiry:
                return
            aliases, dialogs = {}, {}
            for dialog in await client.get_dialogs():
                entity = dialog.entity
                if _unavailable(entity):
                    continue
                dialogs[dialog.id] = entity
                names = [getattr(entity, 'username', None)]
                names.extend(a.username for a in getattr(entity, 'usernames', None) or () if a.active)
                for name in names:
                    if name:
                        aliases['@' + name.lower()] = str(dialog.id)
            self.aliases, self.dialogs = aliases, dialogs
            self.expiry = time.monotonic() + 60

    def claim(self, key):
        # Claim before awaiting network I/O: NewMessage/Album can arrive concurrently.
        if key in self.seen:
            return False
        self.seen[key] = None
        if len(self.seen) > 4096:
            self.seen.popitem(last=False)
        return True


def _unavailable(entity):
    return (isinstance(entity, (types.ChannelForbidden, types.ChatForbidden)) or
            any(getattr(entity, attr, False) for attr in ('left', 'deactivated', 'deleted', 'kicked')))


def _text(message):
    return (getattr(message, 'raw_text', None) or getattr(message, 'message', '') or '').strip()


def _expanded(message):
    # Insert hidden links at their UTF-16 offsets, so adjacent passwords stay paired.
    original = getattr(message, 'raw_text', None) or getattr(message, 'message', '') or ''
    data = original.encode('utf-16-le')
    hidden = []
    for entity in getattr(message, 'entities', None) or ():
        if isinstance(entity, types.MessageEntityTextUrl):
            position = max(0, min(entity.offset * 2, len(data)))
            hidden.append((position, entity.url))
    for position, url in sorted(hidden, reverse=True):
        data = data[:position] + (' ' + url + ' ').encode('utf-16-le') + data[position:]
    text = data.decode('utf-16-le', 'replace').strip()
    markup = getattr(message, 'reply_markup', None)
    links = []
    for line in getattr(markup, 'rows', None) or ():
        for button in line.buttons:
            # Telethon 1.46 carries the URL inside KeyboardInlineButton.type.
            url = getattr(button, 'url', None) or getattr(getattr(button, 'type', None), 'url', None)
            if url and url not in links:
                links.append(url)
    return '\n'.join([text, *links]).strip()


def _accept(row, text):
    try:
        return all(bool(_pattern(row[field]).search(text, timeout=0.025)) == expected
                   for field, expected in [('exclude', False), ('include', True)] if row[field])
    except TimeoutError:
        raise RuleError('正则匹配超时，已跳过该规则') from None
    except Exception:
        raise RuleError('正则匹配异常，已跳过该规则') from None


async def _peer(client, target):
    peer = await client.get_input_entity(int(target))
    if not isinstance(peer, (types.InputPeerUser, types.InputPeerSelf, types.InputPeerUserFromMessage)):
        raise RuleError('目标不是可用的私聊')
    return peer


def _spoiler(text, enabled):
    return [types.MessageEntitySpoiler(0, len(text.encode('utf-16-le')) // 2)] if enabled and text else []


async def _deliver(client, row, message, text):
    prefix = row['prefix']
    if prefix:
        if not text:
            return False
        text = f'{prefix} {text}'
    # Telethon also exposes web preview thumbnails via Message.photo.
    photo = getattr(message, 'photo', None) if not prefix and not isinstance(
        getattr(message, 'media', None), types.MessageMediaWebPage) else None
    spoiler = row['spoiler'] or bool(getattr(getattr(message, 'media', None), 'spoiler', False))
    if not text and not photo:
        return False
    if len(text.encode('utf-16-le')) // 2 > (1024 if photo else 4096):
        raise RuleError('文字超过 Telegram 单条发送限制，未转发')
    peer = await _peer(client, row['target'])
    if photo:
        media = types.InputMediaPhoto(utils.get_input_photo(photo), spoiler=spoiler)
        await client.send_file(peer, media, caption=text, parse_mode=None,
                               formatting_entities=_spoiler(text, spoiler))
    else:
        await client.send_message(peer, text, parse_mode=None, link_preview=False,
                                  formatting_entities=_spoiler(text, spoiler and not prefix))
    return True


async def dispatch(client, messages, rows, submit, report, bot_id=''):
    """Handle one message or one album, using a single captioned item per album."""
    if not messages or not rows:
        return
    messages = sorted(messages, key=lambda m: m.id)
    first = messages[0]
    src = first.chat_id
    if not src or any(m.chat_id != src or m.out or getattr(m, 'action', None) for m in messages):
        return
    try:
        rows = validate(rows)
        for row in rows:
            if not row['direct'] and not row['target'] and bot_id:
                row['target'] = bot_id
        if not any(r['enabled'] and (r['source'] == str(src) or r['source'].startswith('@')) for r in rows):
            return
        state = getattr(client, '_relay_rule_state', None)
        if state is None:
            state = client._relay_rule_state = _State()
        await state.refresh(client)
        entity = state.dialogs.get(src)
        if entity is None or _unavailable(getattr(first, 'chat', None)):
            return
        _check_cycles(rows, state.aliases)
    except RuleError as exc:
        report(False, str(exc))
        return
    except Exception:
        report(False, '无法核对 Telegram 会话，请检查登录状态')
        return
    group = getattr(first, 'grouped_id', None)
    if group or len(messages) > 1:
        message = next((m for m in messages if _text(m)), None)
    else:
        message = first
    protected = getattr(entity, 'noforwards', False) or any(getattr(m, 'noforwards', False) for m in messages)
    if message is None:
        return
    text = _expanded(message)
    for index, row in enumerate(rows, 1):
        if not row['enabled'] or state.aliases.get(row['source'], row['source']) != str(src):
            continue
        label = f'规则 {index}：'
        try:
            if not _accept(row, text):
                continue
            target = row['target']
            if not row['direct'] and not target:
                raise RuleError('请连接自己的 Bot 并确认个人账号 ID 与 Bot 用户 ID 一致')
            key = (src, 'album' if group else 'single', group or first.id, target)
            if not state.claim(key):
                continue
            if protected:
                raise RuleError('来源限制转发，已跳过')
            if target:
                if await _deliver(client, row, message, text):
                    report(True, label + '已转发到私聊')
            elif text:
                count = await submit(text)
                if type(count) is int and count > 0:
                    report(True, label + f'已提交 {count} 条链接')
        except RuleError as exc:
            report(False, label + str(exc))
        except Exception:
            report(False, label + ('私聊转发失败，请检查目标和权限' if row['target'] else '本机 115 提交失败'))


async def test_target(client, row):
    """A local destination never triggers a drive write or Telegram send."""
    rule = validate([row])[0]
    if not rule['target']:
        if not rule['direct']:
            raise RuleError('请先连接自己的 Bot')
        return '本机 115 配置检查通过，未提交任务'
    try:
        peer = await _peer(client, rule['target'])
        await client.send_message(peer, TEST_MESSAGE, parse_mode=None, link_preview=False)
    except Exception:
        raise RuleError('测试发送失败，请检查账号登录、私聊 ID 和发送权限') from None
    return '测试消息已发送到目标私聊'
