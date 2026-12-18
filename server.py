"""云递：单进程运行，持久化目录、转发规则和脱敏任务记录。"""
import asyncio
import json
import logging
import os
import re
import sqlite3
from contextlib import asynccontextmanager, suppress
from pathlib import Path

from starlette.applications import Starlette
from starlette.middleware.base import BaseHTTPMiddleware
from starlette.responses import FileResponse, JSONResponse, PlainTextResponse
from starlette.routing import Mount, Route
from starlette.staticfiles import StaticFiles

from admin_auth import AdminAuth, COOKIE, RateLimited, SESSION_SECONDS
from bot import Bot, Link, parse, resolve_links
from drive import Drive, DriveError
from tglogin import Login, LoginError
from vault import Vault, VaultError
from tgrules import RuleError, dispatch, test_target, validate

STATIC = Path(__file__).resolve().parent / 'static'
APP_VERSION = '1.0.0'
APP_COMMIT = os.environ.get('APP_COMMIT', '').strip()[:7]
logging.getLogger('httpx').setLevel(logging.WARNING)
logging.getLogger('httpcore').setLevel(logging.WARNING)
logging.getLogger('telethon').setLevel(logging.CRITICAL)

KINDS = ('share', 'ed2k', 'magnet')


def valid_folder(value):
    return isinstance(value, str) and re.fullmatch(r'0|[1-9][0-9]{0,19}', value)


def check_routes(payload):
    if not isinstance(payload, dict) or set(payload) != set(KINDS):
        raise ValueError('请完整提交三类保存目录')
    result = {}
    for kind in KINDS:
        group = payload[kind]
        if not isinstance(group, dict) or not valid_folder(group.get('folder')):
            raise ValueError('默认目录 ID 应为数字，根目录填 0')
        rows = group.get('rules')
        if not isinstance(rows, list) or len(rows) > 100:
            raise ValueError('每类最多 100 条规则')
        rules, seen = [], set()
        for row in rows:
            if not isinstance(row, dict) or not valid_folder(row.get('folder')):
                raise ValueError('请填写有效的分流目录 ID')
            keyword = row.get('keyword')
            if not isinstance(keyword, str) or not 1 <= len(keyword.strip()) <= 100 or not keyword.strip().isprintable():
                raise ValueError('关键词需为 1 至 100 个可见字符')
            key = keyword.strip().casefold()
            if key in seen:
                raise ValueError('同一类的关键词不能重复')
            seen.add(key)
            rules.append(dict(keyword=keyword.strip(), folder=row['folder']))
        result[kind] = dict(folder=group['folder'], rules=rules)
    return result


def destination(link, routes):
    group = routes[link.kind]
    for text in (link.line, link.caption):
        if text:
            for rule in group['rules']:
                if rule['keyword'].casefold() in text:
                    return rule['folder']
    return group['folder']


class Service:
    def __init__(self, database):
        self.db = sqlite3.connect(database, isolation_level=None)
        try:
            self.vault = Vault(self.db, os.getenv('RELAY_KEY_FILE', ''))
        except Exception:
            self.db.close()
            raise
        self.saved = set()
        self.recovery = {}
        self.db.executescript('''
            CREATE TABLE IF NOT EXISTS config(id INTEGER PRIMARY KEY, folder TEXT);
            INSERT OR IGNORE INTO config VALUES(1,'0');
            CREATE TABLE IF NOT EXISTS routing(id INTEGER PRIMARY KEY, config TEXT NOT NULL);
            CREATE TABLE IF NOT EXISTS monitor(id INTEGER PRIMARY KEY, rules TEXT NOT NULL);
            INSERT OR IGNORE INTO monitor VALUES(1,'[]');
            CREATE TABLE IF NOT EXISTS history(id INTEGER PRIMARY KEY AUTOINCREMENT,
                time TEXT DEFAULT CURRENT_TIMESTAMP, kind TEXT, source TEXT, state TEXT, message TEXT);
            UPDATE history SET state='failed', message='服务重启，结果未知，请先核对网盘' WHERE state='pending';
        ''')
        self.folder = self.db.execute('SELECT folder FROM config WHERE id=1').fetchone()[0]
        saved = self.db.execute('SELECT config FROM routing WHERE id=1').fetchone()
        self.routes = check_routes(json.loads(saved[0])) if saved else {
            kind: dict(folder=self.folder, rules=[]) for kind in KINDS}
        self.drive = None
        self.account = self.bot = self.owner = self.status = self.bot_id = ''
        self.listener = None
        self.settings_lock = asyncio.Lock()
        self.tg_lock = asyncio.Lock()
        self.tg = Login(os.getenv('TG_PROXY', ''), self.on_messages)
        if self.vault.enabled:
            self.tg.on_session = self.save_session
        self.rules = validate(json.loads(self.db.execute('SELECT rules FROM monitor WHERE id=1').fetchone()[0]))
        self.enabled = False
        self.monitor_status = ''
        self.queue = asyncio.Queue(maxsize=100)
        self.worker = asyncio.create_task(self.process())

    def remember(self, name, data):
        if self.vault.enabled:
            self.vault.set(name, data)
            self.saved.add(name)
            self.recovery.pop(name, None)

    def forget(self, name):
        self.vault.delete(name)
        self.saved.discard(name)
        self.recovery.pop(name, None)

    def save_session(self, data):
        self.remember('telegram', data)
        wanted = self.vault.get('listener') or {}
        self.enabled = bool(wanted.get('enabled') and wanted.get('account') == data['account']
                            and any(row['enabled'] for row in self.rules))
        if self.enabled:
            self.monitor_status = '已恢复频道监听'

    async def restore(self):
        if not self.vault.enabled:
            return
        async def connect(name):
            item = self.vault.get(name)
            if not item:
                return
            self.saved.add(name)
            try:
                async with asyncio.timeout(15):
                    if name == 'drive':
                        drive = Drive(item['cookie'])
                        account = await drive.account()
                        if account != item['account']:
                            raise ValueError
                        self.drive, self.account = drive, account
                    else:
                        bot = Bot(item['token'], int(item['owner']), os.getenv('TG_PROXY',''))
                        username = await bot.check()
                        if item['id'] != getattr(bot, 'bot_id', ''):
                            raise ValueError
                        self.bot, self.owner, self.bot_id = username, item['owner'], item['id']
                        self.listener = asyncio.create_task(self.listen(bot))
            except Exception:
                self.recovery[name] = '自动连接失败，请检查网络或重新连接'

        # Establish the drive before allowing a bot to consume pending messages.
        await connect('drive')
        await connect('bot')
        item = self.vault.get('telegram')
        if item:
            self.saved.add('telegram')
            try:
                await self.tg.restore(item)
            except LoginError:
                self.monitor_status = '会话恢复失败，请重新登录'

    def monitor(self):
        info = self.tg.state()
        return dict(info, enabled=self.enabled and info['phase']=='ready', rules=self.rules, status=self.monitor_status,
                    persistent=self.vault.enabled, saved='telegram' in self.saved,
                    bot=self.bot, owner=self.owner)

    def own_bot(self):
        if self.bot and self.owner and self.owner == self.tg.state()['account']:
            return self.bot_id
        return ''

    def resolve(self, rules):
        resolved = []
        for row in rules:
            if row['enabled'] and not row['direct'] and not row['target']:
                target = self.own_bot()
                if not target:
                    raise RuleError('请先连接自己的 Bot，并确认 Bot 配置的用户 ID 与个人账号一致')
                row = dict(row, target=target)
            resolved.append(row)
        return validate(resolved)

    def report(self, ok, message):
        self.monitor_status = message
        key = self.db.execute("INSERT INTO history(kind,source,state,message) VALUES('forward','channel',?,?)",
                              ('success' if ok else 'failed', message)).lastrowid
        self.db.execute("DELETE FROM history WHERE id <= ? AND state != 'pending'", (key - 500,))

    async def submit_channel(self, text):
        drive = self.drive
        links, warning = await resolve_links(text, os.getenv('TG_PROXY',''))
        if drive is not self.drive:
            raise RuleError('解析期间 115 连接已变更，请重新提交')
        if warning:
            self.report(False, warning)
            if not links:
                return 0
        if not links:
            self.monitor_status = '收到匹配消息，但没有找到 115、磁力或 ED2K 直链'
            return 0
        if not self.drive:
            raise RuleError('频道消息含链接，请先连接 115 网盘')
        if len(links) > 30 or self.queue.qsize() + len(links) > self.queue.maxsize:
            raise RuleError('频道链接过多或队列繁忙，未提交')
        for link in links:
            self.enqueue(link, 'channel')
        self.monitor_status = f'已从频道加入 {len(links)} 条链接'
        return len(links)

    async def on_messages(self, client, messages):
        if not messages or not self.enabled or client is not self.tg.client:
            return
        try:
            await dispatch(client, messages, self.rules, self.submit_channel, self.report, self.own_bot())
        except RuleError as exc:
            self.report(False, str(exc))
        except Exception:
            self.report(False, '频道处理异常，请检查权限和转发配置')

    def state(self):
        rows = self.db.execute('''SELECT id,replace(time,' ','T')||'Z',kind,source,state,message
                                  FROM history ORDER BY id DESC LIMIT 100''')
        return dict(drive=self.account, bot=self.bot, status=self.status, owner=self.owner,
                    persistent=self.vault.enabled, saved=sorted(self.saved), recovery=self.recovery,
                    folder=self.folder, version=APP_VERSION, commit=APP_COMMIT,
                    tasks=[dict(zip(('id','time','kind','source','state','message'), r)) for r in rows])

    def save_routes(self, routes):
        share = routes['share']['folder']
        self.db.execute('BEGIN IMMEDIATE')
        try:
            self.db.execute('INSERT OR REPLACE INTO routing VALUES(1,?)', (json.dumps(routes),))
            self.db.execute('UPDATE config SET folder=? WHERE id=1', (share,))
            self.db.commit()
        except Exception:
            self.db.rollback()
            raise
        self.folder, self.routes = share, routes

    def enqueue(self, link, source):
        folder = destination(link, self.routes)
        link = Link(link.kind, link.value, link.password)
        key = self.db.execute("INSERT INTO history(kind,source,state,message) VALUES(?,?,'pending','等待处理')",
                              (link.kind, source)).lastrowid
        future = asyncio.get_running_loop().create_future()
        self.queue.put_nowait((key, link, self.drive, folder, future))
        return future

    async def submit_bot(self, link):
        if not self.drive:
            return '请先在后台连接 115，再重新发送'
        if self.queue.full():
            return '队列已满，请稍后再试'
        return await self.enqueue(link, 'bot')

    async def process(self):
        while True:
            key, link, drive, folder, future = await self.queue.get()
            try:
                if drive is not self.drive:
                    raise DriveError('115 连接已变更，请重新提交')
                if link.kind == 'share':
                    result = await drive.save(link.value, link.password, folder)
                else:
                    result = await drive.offline(link.value, folder)
                state = 'success'
            except DriveError as exc:
                state, result = 'failed', str(exc)
            except Exception:
                state, result = 'failed', '请求异常，请核对网盘后再试'
            result = f'{result} · 目录 {folder}'
            self.db.execute('UPDATE history SET state=?,message=? WHERE id=?', (state, result, key))
            self.db.execute('DELETE FROM history WHERE id <= ? AND state != ?', (key - 500, 'pending'))
            if not future.done():
                future.set_result(result)
            del drive, link
            self.queue.task_done()

    async def stop_bot(self):
        if self.listener:
            self.listener.cancel()
            with suppress(asyncio.CancelledError):
                await self.listener
        self.listener = None
        self.bot = self.owner = self.status = self.bot_id = ''

    async def listen(self, client):
        try:
            await client.run(self.submit_bot, lambda text: setattr(self, 'status', text))
        except Exception:
            self.status = '监听异常，请重新连接'
        finally:
            self.bot = ''

    async def close(self):
        self.enabled = False
        if self.vault.enabled:
            await self.tg.shutdown()
        else:
            await self.tg.close()
        await self.stop_bot()
        self.worker.cancel()
        with suppress(asyncio.CancelledError):
            await self.worker
        self.db.close()


def error(detail, code=400):
    return JSONResponse({'detail': detail}, status_code=code)


async def json_form(request, *, limit=65536):
    media_type = request.headers.get('content-type', '').partition(';')[0].strip().lower()
    if request.headers.get('x-relay') != '1' or media_type != 'application/json':
        return None, error('请求格式错误', 403)
    body = bytearray()
    async for chunk in request.stream():
        if len(body) + len(chunk) > limit:
            return None, error('请求内容过大', 413)
        body.extend(chunk)
    try:
        data = json.loads(body)
    except (ValueError, RecursionError):
        return None, error('无法读取请求')
    if not isinstance(data, dict):
        return None, error('参数错误')
    return data, None


def secure_cookie(request):
    return request.url.scheme == 'https' or request.app.state.secure_cookie


def signed_in(request, account, message):
    auth = request.app.state.auth
    auth.close(request.cookies.get(COOKIE))
    response = JSONResponse({'message': message, 'username': account.username})
    response.set_cookie(COOKIE, auth.open(account), max_age=SESSION_SECONDS,
                        httponly=True, secure=secure_cookie(request), samesite='strict')
    return response


async def admin_api(request, action):
    account = request.state.admin
    if request.method == 'GET':
        if action == 'admin':
            return JSONResponse({'username': account.username})
        return error('接口不存在', 404)

    data, invalid = await json_form(request, limit=8192)
    if invalid is not None:
        return invalid
    auth = request.app.state.auth
    peer = request.client.host if request.client else 'unknown'
    try:
        if action == 'login':
            account = await auth.verify(data.get('username'), data.get('password'), peer)
            if account is None:
                return error('用户名或密码不正确', 401)
            return signed_in(request, account, '登录成功')
        if action == 'logout':
            auth.close(request.cookies.get(COOKIE))
            response = JSONResponse({'message': '已退出登录'})
            response.delete_cookie(COOKIE, httponly=True, secure=secure_cookie(request), samesite='strict')
            return response
        changed = await auth.change(account, data.get('username'), data.get('current_password'),
                                    data.get('new_password', ''), peer)
        if changed is None:
            return error('当前密码不正确或账号已更新', 403)
        return signed_in(request, changed, '管理员账号已更新')
    except RateLimited:
        response = error('尝试次数过多，请稍后再试', 429)
        response.headers['Retry-After'] = '60'
        return response
    except ValueError as exc:
        return error(str(exc))


async def telegram(svc, action, data):
    async with svc.tg_lock:
        try:
            if action == 'tg-start':
                if svc.tg.state()['phase'] not in ('idle', 'error'):
                    return error('请先停止登录或退出当前账号')
                svc.enabled = False
                svc.monitor_status = ''
                credentials = (str(data.get('api_id','')).strip(), str(data.get('api_hash','')).strip())
                if 'phone' in data:
                    if not isinstance(data['phone'], str):
                        return error('手机号格式错误')
                    await svc.tg.start(*credentials, phone=data['phone'])
                    message = '正在向 Telegram 请求验证码'
                else:
                    await svc.tg.start(*credentials)
                    message = '正在连接 Telegram，请等待二维码'
            elif action == 'tg-code':
                await svc.tg.code(data.get('code'))
                message = '验证码已通过'
            elif action == 'tg-password':
                value = data.get('password')
                if not isinstance(value, str) or not value:
                    return error('请输入两步验证密码')
                await svc.tg.password(value)
                message = '已提交两步验证'
            elif action == 'tg-stop':
                svc.enabled = False
                svc.forget('listener')
                svc.forget('telegram')
                await svc.tg.close()
                svc.monitor_status = ''
                message = '已停止个人账号监听并断开连接'
            elif action == 'tg-rules':
                enabled = data.get('enabled')
                if type(enabled) is not bool or not isinstance(data.get('rules'), list):
                    return error('转发开关或规则格式不正确')
                rules = validate(data['rules'])
                if enabled:
                    if svc.tg.state()['phase'] != 'ready':
                        return error('请先登录 Telegram 个人账号')
                    if not any(r['enabled'] for r in rules):
                        return error('请至少启用一条规则')
                    svc.resolve(rules)
                    dialogs = {d['id'] for d in svc.tg.state()['dialogs']}
                    for row in rules:
                        source = row['source']
                        if row['enabled'] and source.isdecimal() and str(-1000000000000-int(source)) in dialogs:
                            return error('来源可能是频道原始 ID，请从已加入的频道列表选择带 -100 的完整 ID')
                    if any(r['enabled'] and r['direct'] for r in rules) and not svc.drive:
                        return error('有规则使用本机转存，请先连接 115 网盘')
                svc.db.execute('BEGIN IMMEDIATE')
                try:
                    svc.db.execute('UPDATE monitor SET rules=? WHERE id=1', (json.dumps(rules),))
                    svc.vault.set('listener', dict(enabled=enabled, account=svc.tg.state()['account']))
                    svc.db.commit()
                except Exception:
                    svc.db.rollback()
                    raise
                svc.rules, svc.enabled = rules, enabled
                message = '配置已保存，正在监听新消息' if enabled else '配置已保存，监听已关闭'
                svc.monitor_status = message
            elif action == 'tg-test':
                row = validate([data.get('row')])[0]
                if row['direct']:
                    if not svc.drive:
                        return error('请先连接 115 网盘')
                    await svc.drive.account()
                    message = '115 账号验证通过，未提交实际任务'
                else:
                    if svc.tg.state()['phase'] != 'ready':
                        return error('请先登录 Telegram 个人账号')
                    row = svc.resolve([dict(row, enabled=True)])[0]
                    await test_target(svc.tg.client, row)
                    message = '测试消息已发送至目标私聊'
            else:
                return error('接口不存在', 404)
        except (RuleError, LoginError, DriveError) as exc:
            return error(str(exc))
        except Exception:
            return error('操作失败，请检查网络、登录状态及配置', 502)
    return JSONResponse({'message': message})


async def api(request):
    svc = request.app.state.service
    action = request.path_params['action']
    if action in ('login', 'logout', 'admin'):
        return await admin_api(request, action)
    if request.method == 'GET':
        if action == 'routing':
            return JSONResponse(svc.routes)
        if action == 'monitor':
            return JSONResponse(svc.monitor())
        return JSONResponse(dict(svc.state(), admin_username=request.state.admin.username)) if action == 'state' else error('接口不存在', 404)
    data, invalid = await json_form(request)
    if invalid is not None:
        return invalid
    if action.startswith('tg-'):
        return await telegram(svc, action, data)
    if action == 'routing':
        try:
            routes = check_routes(data)
        except ValueError as exc:
            return error(str(exc))
        svc.save_routes(routes)
        return JSONResponse({'message':'保存目录与分流规则已更新'})
    if action == 'folders':
        cid, offset = data.get('cid', '0'), data.get('offset', 0)
        if not valid_folder(cid) or type(offset) is not int or not 0 <= offset <= 10000000:
            return error('目录 ID 或分页参数无效')
        drive = svc.drive
        if not drive:
            return error('请先连接 115 网盘')
        try:
            page = await drive.folders(cid, offset)
        except DriveError as exc:
            return error(str(exc))
        except Exception:
            return error('读取目录失败，请稍后重试', 502)
        if drive is not svc.drive:
            return error('115 账号已切换，请重新选择目录', 409)
        return JSONResponse(page)
    if not all(isinstance(v, (str,int)) for v in data.values()):
        return error('参数错误')

    def get(name):
        return str(data.get(name, '')).strip()

    if action == 'submit':
        if not svc.drive:
            return error('请先连接 115')
        drive = svc.drive
        links, warning = await resolve_links(get('text'), os.getenv('TG_PROXY',''))
        if drive is not svc.drive:
            return error('解析期间 115 连接已变更，请重新提交', 409)
        if not links:
            return error(warning or '未识别到 115 分享、磁力链、ED2K 或 Telegraph 链接')
        if len(links) > 30:
            return error('一次最多提交 30 条链接')
        if svc.queue.qsize() + len(links) > svc.queue.maxsize:
            return error('队列繁忙，请稍后重试', 429)
        for link in links:
            svc.enqueue(link, 'web')
        return JSONResponse({'message': (f'已加入队列，共 {len(links)} 条。' + warning)})

    async with svc.settings_lock:
        if action == 'drive':
            try:
                client = Drive(get('cookie'))
                account = await client.account()
            except DriveError as exc:
                return error(str(exc))
            except Exception:
                return error('115 验证失败，请检查网络和 Cookie')
            svc.remember('drive',dict(cookie=get('cookie'),account=account))
            svc.drive, svc.account = client, account
            message = '已连接 115'
        elif action == 'bot':
            owner = get('owner')
            if not re.fullmatch(r'[1-9][0-9]{0,18}', owner):
                return error('请填写个人 Telegram 数字 ID')
            try:
                bot = Bot(get('token'), int(owner), os.getenv('TG_PROXY', ''))
                name = await bot.check()
            except Exception:
                return error('机器人验证失败，请检查 Token、网络代理和 Webhook 设置')
            svc.remember('bot',dict(token=get('token'),owner=owner,id=getattr(bot,'bot_id','')))
            await svc.stop_bot()
            svc.bot, svc.owner, svc.status = name, owner, '正在连接'
            svc.bot_id = getattr(bot, 'bot_id', '')
            svc.listener = asyncio.create_task(svc.listen(bot))
            message = '机器人已连接'
        elif action == 'folder':
            folder = get('folder')
            if not re.fullmatch(r'0|[1-9][0-9]{0,19}', folder):
                return error('请填写数字目录 ID，根目录为 0')
            if len({group['folder'] for group in svc.routes.values()}) > 1:
                return error('已设置不同的默认目录，请刷新后分别编辑', 409)
            svc.save_routes({k:dict(v, folder=folder) for k,v in svc.routes.items()})
            message = '保存目录已更新'
        elif action == 'disconnect':
            if get('service') == 'bot':
                svc.forget('bot')
                await svc.stop_bot()
            elif get('service') == 'drive':
                svc.forget('drive')
                svc.drive, svc.account = None, ''
            else:
                return error('服务不存在')
            message = '已断开连接'
        else:
            return error('接口不存在', 404)
    return JSONResponse({'message': message})


@asynccontextmanager
async def lifespan(app):
    app.state.service = Service(os.getenv('DATABASE', 'tasks.db'))
    try:
        app.state.auth = AdminAuth(app.state.service.db)
        app.state.secure_cookie = os.getenv('ADMIN_COOKIE_SECURE', '').lower() in ('1', 'true')
        await app.state.service.restore()
        yield
    finally:
        await app.state.service.close()


async def home(request):
    return FileResponse(STATIC / ('index.html' if request.state.admin else 'login.html'))


async def vault_error(request, exc):
    return error('加密存储不可用，请检查密钥和数据卷，未确认保存', 503)


app = Starlette(lifespan=lifespan, exception_handlers={VaultError:vault_error}, routes=[Route('/', home), Route('/api/{action}', api, methods=['GET','POST']),
                                         Mount('/static', app=StaticFiles(directory=STATIC))])


async def protect(request, call_next):
    path = request.url.path
    if path == '/healthz' and request.method in ('GET', 'HEAD'):
        return PlainTextResponse('ok' if not app.state.service.worker.done() else 'failed',
                                 status_code=503 if app.state.service.worker.done() else 200)
    request.state.admin = request.app.state.auth.read(request.cookies.get(COOKIE))
    public_view = request.method in ('GET', 'HEAD') and path in ('/', '/static/login.css', '/static/login.js')
    public_login = request.method == 'POST' and path == '/api/login'
    if request.state.admin is None and not (public_view or public_login):
        response = error('请先登录云递', 401)
    else:
        response = await call_next(request)
    response.headers.update({'Cache-Control':'no-store', 'Referrer-Policy':'no-referrer',
                             'X-Content-Type-Options':'nosniff',
                             'Content-Security-Policy':"default-src 'self'; img-src 'self' data:; frame-ancestors 'none'; base-uri 'none'; form-action 'self'"})
    return response


app.add_middleware(BaseHTTPMiddleware, dispatch=protect)
