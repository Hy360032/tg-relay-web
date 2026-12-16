"""115 web client. Never persist cookies, follow redirects or echo upstream text.

Contracts: ChenyangGao/p115client (user_info3, share_snap, share_receive,
_clouddownload_web_request).
"""
import re
from urllib.parse import parse_qsl

import httpx

OFFLINE_WEB = 'https://clouddownload.115.com/web/'


class DriveError(Exception):
    """Only constant, user-facing messages are allowed here."""


def _id(value, *, root=False):
    value = str(value)
    if (root and value == '0') or re.fullmatch(r'[1-9][0-9]{0,19}', value):
        return value
    raise DriveError('115 目录或文件 ID 无效')


def _ok(obj):
    return isinstance(obj, dict) and obj.get('state') in (True, '1', 'true')


def _rejection(obj):
    # 115 can put errno=0 at the top and the real error inside result[0].
    rows = obj.get('result')
    records = [obj]
    if isinstance(rows,list) and rows and isinstance(rows[0],dict):
        records.insert(0,rows[0])
    code = next((str(r[k]) for r in records for k in ('errcode','errno','code')
                 if re.fullmatch(r'-?[1-9][0-9]{0,9}',str(r.get(k)))), '')
    reasons = {'99':'登录已失效，请重新连接 115','911':'请在 115 官方客户端完成账号验证',
               '1001':'请求参数有误','10004':'链接无效或不受支持，请检查完整链接',
               '10014':'目标目录不存在，请重新选择目录'}
    reason = reasons.get(code)
    if not reason:
        text = ' '.join(str(r.get(k,'')) for r in records for k in ('error_msg','error','msg','message'))
        for pattern,label in [('重复|已存在|已经添加','任务已存在，请查看离线列表'),
                              ('配额|次数|额度|上限','离线配额不足或已达上限'),('空间不足','网盘空间不足'),
                              ('验证|风控','请在 115 官方客户端完成账号验证'),('登录','请重新连接 115'),
                              ('会员|权限','请检查账号离线权限')]:
            if re.search(pattern,text):
                reason = label
                break
    return '115 离线：' + (reason or '未受理，请检查离线列表') + (f'（错误码 {code}）' if code else '')


def _resource(url):
    if not isinstance(url,str):
        return None
    if url.lower().startswith('ed2k://|file|'):
        fields = url.split('|')
        if len(fields)>=6 and re.fullmatch('[a-fA-F0-9]{32}',fields[4]):
            return ('ed2k',fields[3],fields[4].lower())
    if url.lower().startswith('magnet:?'):
        for key,value in parse_qsl(url[8:]):
            if key.lower()=='xt' and value.lower().startswith(('urn:btih:','urn:btmh:')):
                return ('magnet',value.lower())
    return None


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
        except httpx.HTTPStatusError as exc:
            raise DriveError(f'115 请求返回 HTTP {exc.response.status_code}，请先核对网盘状态') from None
        except httpx.TimeoutException:
            raise DriveError('115 请求超时，请先确认网盘状态再重试') from None
        except (ValueError, RecursionError):
            raise DriveError('115 返回非预期格式，无法确认结果，请先查看网盘记录') from None
        except (httpx.HTTPError, OSError):
            raise DriveError('115 网络连接失败，请先检查网络和网盘记录') from None
        if url == OFFLINE_WEB and isinstance(obj,dict) and not _ok(obj):
            raise DriveError(_rejection(obj))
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

    async def folders(self, cid: str, offset: int = 0) -> dict:
        """List a single 115 Web directory page. Keep large IDs as decimal strings."""
        cid = _id(cid, root=True)
        if type(offset) is not int or not 0 <= offset <= 2**31 - 1:
            raise DriveError('115 目录分页位置无效')
        result = await self._request(
            'https://webapi.115.com/files', '115 无法读取目录，请检查登录状态和目录权限',
            params={'aid': 1, 'cid': cid, 'cur': 1, 'strict_cid': 1, 'nf': 1, 'show_dir': 1,
                    'count_folders': 1, 'fc_mix': 0, 'o': 'file_name', 'asc': 1,
                    'offset': offset, 'limit': 100, 'format': 'json'},
        )
        entries = result.get('data')
        ancestors = result.get('path', [])
        count = str(result.get('count', ''))
        if (not isinstance(entries, list) or not isinstance(ancestors, list)
                or not re.fullmatch(r'[0-9]{1,12}', count)
                or str(result.get('offset', offset)) != str(offset)):
            raise DriveError('115 目录列表或分页信息异常，请刷新重试')
        if str(result.get('cid', cid)) != cid:
            raise DriveError('115 返回了其他目录，请重新选择')

        def folder(row):
            name = row.get('n') or row.get('name')
            if not isinstance(name, str) or not name or any(0xD800 <= ord(c) <= 0xDFFF for c in name):
                raise DriveError('115 目录名称异常')
            return {'id': _id(row.get('cid')), 'name': name}

        path = [{'id': '0', 'name': '根目录'}]
        for row in ancestors:
            if not isinstance(row, dict):
                raise DriveError('115 目录路径异常')
            if str(row.get('cid')) != '0':
                path.append(folder(row))
        if path[-1]['id'] != cid:
            raise DriveError('115 目录路径不匹配，请重新选择')
        items = []
        for row in entries:
            if not isinstance(row, dict):
                raise DriveError('115 目录条目异常')
            # File rows also have cid, but it identifies their parent, not a directory.
            if row.get('fid') not in (None, '', 0, '0'):
                continue
            items.append(folder(row))
        end = offset + len(entries)
        return {'cid': cid, 'path': path, 'items': items,
                'next': end if entries and end < int(count) else None}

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
        async def lookup(info_hash=''):
            resource = _resource(url)
            listing = None
            for page in range(1,11):
                current = await self._request(OFFLINE_WEB,'115 离线列表响应异常',
                    data={'ac':'task_lists','page':str(page),'page_size':'100'})
                tasks = current.get('tasks')
                pages = current.get('page_count')
                if (not isinstance(tasks,list) or not isinstance(pages,int) or pages < 1
                        or current.get('state') is not True):
                    raise DriveError('115 离线列表格式异常，请先在网盘核对')
                if listing is None:
                    listing = current
                    if pages>10:
                        raise DriveError('115 离线任务较多，无法安全排重；请先检查网盘任务列表')
                for task in tasks:
                    if not isinstance(task,dict):
                        continue
                    if ((info_hash and str(task.get('info_hash','')).lower()==info_hash.lower())
                            or (resource and _resource(task.get('url'))==resource)
                            or (not info_hash and task.get('url')==url)):
                        return task
                if page>=pages:
                    return None
            return None

        # Never repeat a write when the response is ambiguous.
        if await lookup() is not None:
            raise DriveError('115 最近任务已有相同资源，未重复提交，请核对原任务目录')
        result = await self._request(OFFLINE_WEB,'115 离线提交响应异常',
                                     data={'ac':'add_task_urls','wp_path_id':folder,'url[0]':url})
        rows = result.get('result')
        item = rows[0] if isinstance(rows,list) and len(rows)==1 and isinstance(rows[0],dict) else {}
        if 'state' in item and not _ok(item):
            raise DriveError(_rejection(result))
        receipt = item.get('info_hash') or result.get('info_hash')
        if not isinstance(receipt,str):
            receipt = ''
        try:
            task = await lookup(receipt)
        except DriveError:
            task = None
        if task is not None:
            if folder!='0' and task.get('wp_path_id') not in (None,'') and str(task['wp_path_id'])!=folder:
                raise DriveError('115 已有任务，但返回目录与指定目录不同，请勿重复提交')
            return '115 已提交离线任务，已在任务列表确认'
        if receipt:
            return '115 已受理，暂未在列表确认，请勿重复提交'
        raise DriveError('115 未返回可核实的任务，请先检查离线列表，勿重复提交')
