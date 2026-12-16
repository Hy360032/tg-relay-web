"""云递：单进程运行，只有目录编号和脱敏任务记录进入 SQLite。"""
import asyncio
import base64
import hashlib
import hmac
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

from bot import Bot, parse
from drive import Drive, DriveError

STATIC = Path(__file__).resolve().parent / 'static'
logging.getLogger('httpx').setLevel(logging.WARNING)
logging.getLogger('httpcore').setLevel(logging.WARNING)


class Service:
    def __init__(self, database):
        self.db = sqlite3.connect(database, isolation_level=None)
        self.db.executescript('''
            CREATE TABLE IF NOT EXISTS config(id INTEGER PRIMARY KEY, folder TEXT);
            INSERT OR IGNORE INTO config VALUES(1,'0');
            CREATE TABLE IF NOT EXISTS history(id INTEGER PRIMARY KEY AUTOINCREMENT,
                time TEXT DEFAULT CURRENT_TIMESTAMP, kind TEXT, source TEXT, state TEXT, message TEXT);
            UPDATE history SET state='failed', message='服务重启，结果未知，请先核对网盘' WHERE state='pending';
        ''')
        self.folder = self.db.execute('SELECT folder FROM config WHERE id=1').fetchone()[0]
        self.drive = None
        self.account = self.bot = self.owner = self.status = ''
        self.listener = None
        self.settings_lock = asyncio.Lock()
        self.queue = asyncio.Queue(maxsize=100)
        self.worker = asyncio.create_task(self.process())

    def state(self):
        rows = self.db.execute('''SELECT id,replace(time,' ','T')||'Z',kind,source,state,message
                                  FROM history ORDER BY id DESC LIMIT 100''')
        return dict(drive=self.account, bot=self.bot, status=self.status, owner=self.owner,
                    folder=self.folder, tasks=[dict(zip(('id','time','kind','source','state','message'), r)) for r in rows])

    def enqueue(self, link, source):
        key = self.db.execute("INSERT INTO history(kind,source,state,message) VALUES(?,?,'pending','等待处理')",
                              (link.kind, source)).lastrowid
        future = asyncio.get_running_loop().create_future()
        self.queue.put_nowait((key, link, self.drive, self.folder, future))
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
        self.bot = self.owner = self.status = ''

    async def listen(self, client):
        try:
            await client.run(self.submit_bot, lambda text: setattr(self, 'status', text))
        except Exception:
            self.status = '监听异常，请重新连接'
        finally:
            self.bot = ''

    async def close(self):
        await self.stop_bot()
        self.worker.cancel()
        with suppress(asyncio.CancelledError):
            await self.worker
        self.db.close()


def error(detail, code=400):
    return JSONResponse({'detail': detail}, status_code=code)


async def api(request):
    svc = request.app.state.service
    action = request.path_params['action']
    if request.method == 'GET':
        return JSONResponse(svc.state()) if action == 'state' else error('接口不存在', 404)
    if request.headers.get('x-relay') != '1' or request.headers.get('content-type','').split(';')[0] != 'application/json':
        return error('请求格式错误', 403)
    body = bytearray()
    async for chunk in request.stream():
        if len(body) + len(chunk) > 65536:
            return error('内容超过 64 KB', 413)
        body.extend(chunk)
    try:
        data = json.loads(body)
    except (ValueError, RecursionError):
        return error('无法读取请求')
    if not isinstance(data, dict) or not all(isinstance(v, (str,int)) for v in data.values()):
        return error('参数错误')

    def get(name):
        return str(data.get(name, '')).strip()

    if action == 'submit':
        if not svc.drive:
            return error('请先连接 115')
        links = parse(get('text'))
        if not links:
            return error('未识别到 115 分享、磁力链或 ed2k 链接')
        if len(links) > 30:
            return error('一次最多提交 30 条链接')
        if svc.queue.qsize() + len(links) > svc.queue.maxsize:
            return error('队列繁忙，请稍后重试', 429)
        for link in links:
            svc.enqueue(link, 'web')
        return JSONResponse({'message': f'已加入队列，共 {len(links)} 条'})

    async with svc.settings_lock:
        if action == 'drive':
            try:
                client = Drive(get('cookie'))
                account = await client.account()
            except DriveError as exc:
                return error(str(exc))
            except Exception:
                return error('115 验证失败，请检查网络和 Cookie')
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
            await svc.stop_bot()
            svc.bot, svc.owner, svc.status = name, owner, '正在连接'
            svc.listener = asyncio.create_task(svc.listen(bot))
            message = '机器人已连接'
        elif action == 'folder':
            folder = get('folder')
            if not re.fullmatch(r'0|[1-9][0-9]{0,19}', folder):
                return error('请填写数字目录 ID，根目录为 0')
            svc.db.execute('UPDATE config SET folder=? WHERE id=1', (folder,))
            svc.folder = folder
            message = '保存目录已更新'
        elif action == 'disconnect':
            if get('service') == 'bot':
                await svc.stop_bot()
            elif get('service') == 'drive':
                svc.drive, svc.account = None, ''
            else:
                return error('服务不存在')
            message = '已断开连接'
        else:
            return error('接口不存在', 404)
    return JSONResponse({'message': message})


@asynccontextmanager
async def lifespan(app):
    digest = os.environ.get('ADMIN_SHA256', '')
    if not re.fullmatch('[0-9a-f]{64}', digest):
        raise RuntimeError('请先按说明设置 ADMIN_SHA256')
    app.state.auth = digest
    app.state.service = Service(os.getenv('DATABASE', 'tasks.db'))
    try:
        yield
    finally:
        await app.state.service.close()


async def home(request):
    return FileResponse(STATIC / 'index.html')


app = Starlette(lifespan=lifespan, routes=[Route('/', home), Route('/api/{action}', api, methods=['GET','POST']),
                                         Mount('/static', app=StaticFiles(directory=STATIC))])


async def protect(request, call_next):
    if request.url.path == '/healthz':
        return PlainTextResponse('ok' if not app.state.service.worker.done() else 'failed',
                                 status_code=503 if app.state.service.worker.done() else 200)
    auth = request.headers.get('authorization','')
    try:
        raw = base64.b64decode(auth[6:], validate=True) if auth.startswith('Basic ') else b''
    except ValueError:
        raw = b''
    if not raw.startswith(b'admin:') or not hmac.compare_digest(hashlib.sha256(raw[6:]).hexdigest(), app.state.auth):
        return PlainTextResponse('Authentication required', 401, headers={'WWW-Authenticate':'Basic realm="Relay", charset="UTF-8"'})
    response = await call_next(request)
    response.headers.update({'Cache-Control':'no-store', 'Referrer-Policy':'no-referrer',
                             'X-Content-Type-Options':'nosniff',
                             'Content-Security-Policy':"default-src 'self'; img-src 'self' data:; frame-ancestors 'none'; base-uri 'none'; form-action 'self'"})
    return response


app.add_middleware(BaseHTTPMiddleware, dispatch=protect)
