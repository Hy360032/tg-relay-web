"""Optional browser check with temporary in-memory data and fake external services."""
import os
import hashlib
import secrets
import socket
import threading
import time
from unittest.mock import patch

import uvicorn
from playwright.sync_api import sync_playwright
from test_server import DummyDrive, DummyBot, server
from test_monitor import OfflineLogin
from tglogin import _png


class BrowserLogin(OfflineLogin):
    async def start(self, api_id, api_hash, *, phone=None):
        self.phase = 'code' if phone else 'qr'

    async def code(self, value):
        assert value == '01234'
        self.phase = 'password'

    def state(self):
        info = super().state()
        if self.phase == 'qr':
            info['qr'] = _png('offline-ui-test')
            self.phase = 'password'
        return info


def check():
    password = secrets.token_hex(24)
    with socket.socket() as sock, patch.dict(os.environ, ADMIN_SHA256=hashlib.sha256(password.encode()).hexdigest(), DATABASE=':memory:'), \
            patch.multiple(server, Drive=DummyDrive, Bot=DummyBot, Login=BrowserLogin):
        sock.bind(('127.0.0.1', 0))
        url = 'http://127.0.0.1:' + str(sock.getsockname()[1])
        runner = uvicorn.Server(uvicorn.Config(server.app, log_level='warning', access_log=False))
        thread = threading.Thread(target=runner.run, kwargs={'sockets':[sock]}, daemon=True)
        thread.start()
        try:
            for _ in range(200):
                if runner.started:
                    break
                time.sleep(.025)
            assert runner.started
            with sync_playwright() as pw:
                browser = pw.chromium.launch(channel='chrome')
                page = browser.new_page(viewport={'width': 1366, 'height': 840})
                page.set_default_timeout(6000)
                errors = []
                page.on('pageerror', lambda e: errors.append(str(e)))
                page.goto(url + '/#home')
                page.wait_for_selector('#login-form')
                for width, height in [(1366, 840), (390, 844), (2560, 1271)]:
                    page.set_viewport_size({'width': width, 'height': height})
                    assert page.evaluate('document.documentElement.scrollWidth <= innerWidth')
                    if os.getenv('PREVIEW'):
                        page.screenshot(path=f'{os.environ["PREVIEW"]}/webui-login-{width}.png')
                page.fill('#login-username', 'admin')
                page.fill('#login-password', 'smoke-incorrect')
                page.click('#login-form button[type=submit]')
                page.wait_for_selector('#login-error:text("不正确")')
                assert page.input_value('#login-password') == ''
                page.fill('#login-password', password)
                page.press('#login-password', 'Enter')
                page.wait_for_selector('#driveState:text("未连接")')
                assert page.url.endswith('#home')
                for width in [1366,1920,390]:
                    page.set_viewport_size({'width':width,'height':840})
                    for path in ['home','settings']:
                        if width <= 1000:
                            page.click('#menu')
                        page.click(f'nav a[href="#{path}"]')
                        page.wait_for_selector('#'+path)
                        assert page.evaluate('document.documentElement.scrollWidth <= innerWidth')
                        if os.getenv('PREVIEW'):
                            page.screenshot(path=f'{os.environ["PREVIEW"]}/{path}-{width}.png', full_page=True)
                page.click('#account summary')
                page.fill('#cookie','dummy-cookie')
                page.click('#drive button')
                page.wait_for_selector('#driveName:text("测试用户")')
                assert not page.input_value('#cookie')
                page.click('#menu')
                page.click('nav a[href="#directory"]')
                page.locator('#route-share .route-browse').first.click()
                page.click('#folderMore')
                page.click('#folderList button:text("剧集")')
                page.wait_for_selector('#folderPath button:text("剧集")')
                page.click('#folderPath button:text("根目录")')
                page.click('#folderList button:text("电影")')
                page.wait_for_selector('#folderPath button:text("电影")')
                page.click('#folderChoose')
                assert page.input_value('#route-share .route-default') == '1234567890123456789'
                page.fill('#route-ed2k .route-default','2345678901234567890')
                page.click('#route-ed2k .route-add')
                page.fill('#route-ed2k [name=keyword]','-中文-')
                page.click('#route-ed2k .route-rule .route-browse')
                page.click('#folderMore')
                page.click('#folderList button:text("剧集")')
                page.wait_for_selector('#folderPath button:text("剧集")')
                page.click('#folderChoose')
                page.click('#route-ed2k .route-add')
                page.locator('#route-ed2k [name=keyword]').last.fill('-C-')
                page.locator('#route-ed2k .route-rule [name=folder]').last.fill('1234567890123456789')
                page.locator('#route-ed2k .route-up').last.click()
                page.fill('#route-magnet .route-default','9876543210123456789')
                page.click('#action')
                page.wait_for_selector('#notice:text("保存目录与分流规则已更新")')
                page.reload()
                page.wait_for_selector('#route-ed2k .route-rule')
                assert page.locator('#route-ed2k [name=keyword]').first.input_value() == '-C-'
                assert page.locator('#route-ed2k .route-rule [name=folder]').last.input_value() == '9876543210123456789'
                for width in [390,1366]:
                    page.set_viewport_size({'width':width,'height':1050})
                    assert page.evaluate('document.documentElement.scrollWidth <= innerWidth')
                    if os.getenv('PREVIEW'):
                        page.screenshot(path=f'{os.environ["PREVIEW"]}/directory-{width}.png',full_page=True)
                page.locator('#route-share .route-browse').first.click()
                page.click('#folderMore')
                page.wait_for_selector('#folderList button:text("剧集")')
                if os.getenv('PREVIEW'):
                    page.screenshot(path=f'{os.environ["PREVIEW"]}/folders.png')
                page.click('#folderCancel')
                page.set_viewport_size({'width':390,'height':840})
                page.keyboard.press('Control+k')
                page.fill('#query','bot')
                page.keyboard.press('Enter')
                page.fill('#owner','123456')
                page.fill('#token',secrets.token_hex(12))
                page.click('#bot button')
                page.wait_for_selector('#botName:text("demo_bot")')
                assert not page.input_value('#token')
                page.click('#menu')
                page.click('nav a[href="#home"]')
                page.fill('#text','magnet:?xt=urn:btih:'+'a'*40+'\ned2k://|file|test.bin|54321|'+'b'*32+'|/')
                page.click('#send')
                page.click('#menu')
                page.click('nav a[href="#history"]')
                page.click('#action')
                page.wait_for_selector('#tasks tr.failed')
                assert page.locator('#tasks tr').count() == 3
                page.select_option('#filter','failed')
                assert page.locator('#tasks tr').count() == 1
                assert page.evaluate('document.documentElement.scrollWidth <= innerWidth')
                page.click('#menu')
                page.click('nav a[href="#monitor"]')
                page.wait_for_selector('#notice',state='hidden')
                page.wait_for_selector('#tgPhase:text("未登录")')
                if not page.is_visible('#tgApiId'):
                    page.click('#tgLogin summary')
                for width in [390,1366]:
                    page.set_viewport_size({'width':width,'height':900})
                    assert page.evaluate('document.documentElement.scrollWidth <= innerWidth')
                    if os.getenv('PREVIEW'):
                        page.screenshot(path=f'{os.environ["PREVIEW"]}/login-{width}.png',full_page=True)
                page.fill('#tgApiId','123456')
                page.fill('#tgApiHash',secrets.token_hex(16))
                page.fill('#tgPhone','+1 202-555-0142')
                page.click('#tgStart')
                page.wait_for_selector('#tgCode')
                assert not page.input_value('#tgPhone')
                page.fill('#tgCode','01234')
                page.click('#tgConfirmCode')
                page.wait_for_selector('#tgPassword')
                assert not page.input_value('#tgCode')
                page.fill('#tgPassword',secrets.token_hex(8))
                page.click('#tgVerify')
                page.wait_for_selector('#tgPhase:text("已登录")')
                page.once('dialog',lambda dialog:dialog.accept())
                page.click('#tgStop')
                page.click('#tgByQr')
                assert not page.is_visible('#tgPhone')
                page.fill('#tgApiId','123456')
                page.fill('#tgApiHash',secrets.token_hex(16))
                page.click('#tgStart')
                page.wait_for_selector('#tgQr')
                assert page.locator('#tgQr').evaluate('async img => { await img.decode(); return img.naturalWidth > 0; }')
                page.wait_for_selector('#tgPassword')
                assert not page.locator('#tgQr').count()
                assert not page.input_value('#tgApiHash')
                page.fill('#tgPassword',secrets.token_hex(8))
                page.click('#tgVerify')
                page.wait_for_selector('#tgPhase:text("已登录")')
                assert not page.input_value('#tgPassword')
                if page.is_visible('#tgStop'):
                    page.click('#tgLogin summary')
                page.click('#tgSwitch summary')
                page.check('#tgEnabled')
                page.click('#tgConfig summary')
                page.click('#tgAdd')
                assert not page.is_checked('.tg-rule [name=direct]')
                page.check('.tg-rule [name=direct]')
                page.fill('.tg-rule [name=name]','测试频道转存')
                page.select_option('.tg-picker','-1000000000123')
                page.fill('.tg-rule [name=exclude]','预告|广告')
                page.click('#tgAddCommand')
                for k,v in [('name','测试私聊'),('source','@example'),('target','123456'),('prefix','/save')]:
                    page.fill(f'.tg-command [name={k}]',v)
                page.click('#action')
                page.wait_for_selector('#tgStatus:text("已启用")')
                page.wait_for_selector('#notice',state='hidden')
                page.evaluate('window.scrollTo(0,0)')
                for width in [1366,390]:
                    page.set_viewport_size({'width':width,'height':900})
                    assert page.evaluate('document.documentElement.scrollWidth <= innerWidth')
                    if os.getenv('PREVIEW'):
                        page.screenshot(path=f'{os.environ["PREVIEW"]}/rules-{width}.png',full_page=True)
                page.reload()
                page.wait_for_selector('#tgStatus:text("已启用")')
                assert page.locator('.tg-rule').count() == 2

                page.click('#menu')
                page.click('nav a[href="#admin"]')
                page.wait_for_selector('#admin-save:enabled')
                assert page.input_value('#admin-username') == 'admin'
                for width in (390, 1366):
                    page.set_viewport_size({'width': width, 'height': 844})
                    assert page.evaluate('document.documentElement.scrollWidth <= innerWidth')
                    if os.getenv('PREVIEW'):
                        page.screenshot(path=f'{os.environ["PREVIEW"]}/webui-admin-{width}.png')
                replacement = secrets.token_hex(16)
                page.fill('#admin-username', 'relay-admin')
                page.fill('#admin-current-password', password)
                page.fill('#admin-new-password', replacement)
                page.fill('#admin-confirm-password', 'smoke-mismatch')
                page.click('#admin-save')
                page.wait_for_selector('#admin-error:text("不一致")')
                page.fill('#admin-confirm-password', replacement)
                page.click('#admin-save')
                page.wait_for_selector('#notice:text("已更新")')
                assert page.input_value('#admin-current-password') == ''
                page.reload()
                page.wait_for_selector('#admin-save:enabled')
                assert page.input_value('#admin-username') == 'relay-admin'
                page.click('#admin-logout')
                page.wait_for_selector('#login-form')
                assert not page.url.endswith('#admin')
                page.fill('#login-username', 'relay-admin')
                page.fill('#login-password', replacement)
                page.click('#login-form button[type=submit]')
                page.wait_for_selector('#rail')
                assert not errors, errors
                browser.close()
                print('Chrome login, credential updates, logout and workspace flows: OK')
        finally:
            runner.should_exit = True
            thread.join(5)


if __name__ == '__main__':
    check()
