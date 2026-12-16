"""115 web client. Never persist cookies, follow redirects or echo upstream text.

Contracts: ChenyangGao/p115client (user_info3, share_snap, share_receive);
SheltonZhu/115driver pkg/driver/{api,offline}.go (AddOfflineTaskURIs).
"""
import json
import re
import secrets
import time

import httpx
from p115cipher import rsa_decrypt, rsa_encrypt


class DriveError(Exception):
    """Only constant, user-facing messages are allowed here."""


def _id(value, *, root=False):
    value = str(value)
    if (root and value == '0') or re.fullmatch(r'[1-9][0-9]{0,19}', value):
        return value
    raise DriveError('115 目录或文件 ID 无效')


def _ok(obj):
    return isinstance(obj, dict) and obj.get('state') in (True, '1', 'true')


class Drive:
    def __init__(self, cookie: str):
        if not isinstance(cookie, str) or not re.fullmatch(r'[ -~]+', cookie) or '=' not in cookie:
            raise DriveError('请配置有效的 115 登录信息')
        self._cookie = cookie.strip()

    async def _request(self, url, message, *, params=None, data=None):
        headers = {'Cookie': self._cookie, 'Referer': 'https://115.com/', 'Accept': 'application/json'}
        try:
            async with httpx.AsyncClient(headers=headers, timeout=30, follow_redirects=False,
                                         trust_env=False) as client:
                response = await client.request('POST' if data is not None else 'GET', url,
                                                params=params, data=data)
                response.raise_for_status()
                obj = response.json()
        except httpx.TimeoutException:
            raise DriveError('115 请求超时，请先确认网盘状态再重试') from None
        except (httpx.HTTPError, ValueError, RecursionError, OSError):
            raise DriveError('115 连接失败或响应异常，请检查网络和登录状态') from None
        if not _ok(obj):
            raise DriveError(message)
        return obj

    async def account(self) -> str:
        result = await self._request('https://my.115.com/', '115 登录已失效，请重新登录',
                                     params={'ct': 'ajax', 'ac': 'nav'})
        data = result.get('data')
        if isinstance(data, dict):
            uid = str(data.get('user_id') or data.get('uid') or '')
            if re.fullmatch(r'[1-9][0-9]{0,19}', uid):
                return uid
        raise DriveError('未能确认 115 账号 ID，请检查登录状态')

    async def save(self, code: str, password: str, folder: str) -> str:
        folder = _id(folder, root=True)
        if not isinstance(code, str) or not re.fullmatch('[a-zA-Z0-9_-]{1,128}', code):
            raise DriveError('115 分享码格式不正确')
        if not isinstance(password, str) or not re.fullmatch('[a-zA-Z0-9]{0,32}', password):
            raise DriveError('115 提取码格式不正确')
        share = {'share_code': code, 'receive_code': password}
        ids = {}
        # Read all top-level entries before writing. Do not silently save partial shares.
        while True:
            result = await self._request('https://webapi.115.com/share/snap',
                                         '115 无法读取分享，请检查有效期和提取码',
                                         params={**share, 'cid': 0, 'offset': len(ids), 'limit': 100})
            data = result.get('data')
            if not isinstance(data, dict) or not isinstance(data.get('list'), list):
                raise DriveError('115 分享列表异常')
            entries = data['list']
            count = str(data.get('count', ''))
            if not re.fullmatch('[0-9]{1,12}', count):
                raise DriveError('115 未返回有效的分享数量')
            if int(count) > 1000:
                raise DriveError('分享顶层超过 1000 项，请拆分后转存')
            for item in entries:
                if not isinstance(item, dict):
                    raise DriveError('115 分享条目格式异常')
                ident = _id(item.get('fid') or item.get('cid'))
                if ident in ids:
                    raise DriveError('115 分享列表重复，请稍后重试')
                ids[ident] = None
            if len(ids) == int(count):
                break
            if not entries or len(ids) > int(count):
                raise DriveError('115 分享列表不完整，未转存')
        if not ids:
            raise DriveError('115 分享为空')
        await self._request('https://webapi.115.com/share/receive',
                            '115 转存失败，请检查登录状态、目录和剩余空间',
                            data={**share, 'file_id': ','.join(ids), 'cid': folder})
        return f'115 已受理转存，共 {len(ids)} 项'

    async def offline(self, url: str, folder: str) -> str:
        folder = _id(folder, root=True)
        if not isinstance(url, str) or len(url) > 16384 or not re.fullmatch(
                r'(?:magnet:\?[^\s]+|ed2k://\|file\|[^|\r\n]+\|[0-9]+\|[0-9a-f]{32}\|(?:[^|\r\n]+\|)*/)', url, re.I):
            raise DriveError('请提供有效的磁力或 ed2k 文件链接')
        if url.lower().startswith('ed2k:'):
            url = url.replace(' ', '%20')
        uid = await self.account()
        payload = {'ac': 'add_task_urls', 'wp_path_id': folder, 'app_ver': '36.0.1',
                   'uid': uid, 'url[0]': url}
        key = secrets.token_bytes(16)
        try:
            encrypted = rsa_encrypt(json.dumps(payload).encode(), key).decode('ascii')
            result = await self._request('https://lixian.115.com/lixianssp/',
                                         '115 未接受离线任务，请检查账号权限和配额',
                                         params={'ac': 'add_task_urls', 't': int(time.time())},
                                         data={'data': encrypted})
            body = json.loads(rsa_decrypt(result['data'].encode('ascii'), key))
        except DriveError:
            raise
        except Exception:
            raise DriveError('115 离线任务结果无法确认，请先查看网盘任务列表') from None
        tasks = body.get('result') if isinstance(body, dict) else None
        if (not isinstance(tasks, list) or len(tasks) != 1 or not isinstance(tasks[0], dict)
                or not tasks[0].get('info_hash') or any('state' in obj and not _ok(obj)
                                                       for obj in (body, tasks[0]))):
            raise DriveError('115 未确认离线任务，请检查链接、配额或重复任务')
        return '115 已提交离线任务'
