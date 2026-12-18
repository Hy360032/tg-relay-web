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
                def navigate_app(path):
                    if page.locator('#menu').is_visible():
                        page.click('#menu')
                    page.click(f'nav a[href="#{path}"]')
                page.goto(url + '/#home')
                page.wait_for_selector('#login-form')
                assert page.is_visible('#login-remember')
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
                page.check('#login-remember')
                page.press('#login-password', 'Enter')
                page.wait_for_selector('#driveState:text("未连接")')
                assert page.inner_text('#appVersion').startswith('v1.0.0')
                assert page.evaluate("JSON.parse(localStorage.getItem('yundi.login.remember') || 'null')") == {'username':'admin','password':password}
                assert page.url.endswith('#home')
                for width in [1366,1920,390]:
                    page.set_viewport_size({'width':width,'height':840})
                    for path in ['home','settings']:
                        if width <= 1000:
                            page.click('#menu')
                        page.click(f'nav a[href="#{path}"]')
                        page.wait_for_selector('#'+path)
                        assert page.evaluate('document.documentElement.scrollWidth <= innerWidth')
                        if path == 'settings' and width == 1366:
                            xs = page.eval_on_selector_all('#admin .setting-row .state', 'els => els.map(e => Math.round(e.getBoundingClientRect().left))')
                            assert len(xs) == 2 and xs[0] == xs[1], xs
                        if os.getenv('PREVIEW'):
                            page.screenshot(path=f'{os.environ["PREVIEW"]}/{path}-{width}.png', full_page=True)
                page.click('#drive-manage')
                page.fill('#cookie','dummy-cookie')
                page.click('#drive button[type=submit]')
                page.wait_for_selector('#driveName:text("测试用户")')
                assert not page.input_value('#cookie')
                navigate_app('settings')
                page.locator('#routingGroups li').filter(has_text='115 分享').locator('.route-edit').click()
                page.locator('#route-folder').focus()
                page.locator('#route-folder').fill('0')
                page.locator('#route-folder').dispatch_event('input')
                page.locator('#routingDialog .route-browse').first.click()
                page.click('#folderMore')
                page.click('#folderList button:text("剧集")')
                page.wait_for_selector('#folderPath button:text("剧集")')
                page.click('#folderPath button:text("根目录")')
                page.click('#folderList button:text("电影")')
                page.wait_for_selector('#folderPath button:text("电影")')
                page.click('#folderChoose')
                assert page.input_value('#route-folder') == '1234567890123456789'
                page.click('#routingDialog .route-add')
                page.locator('#route-rules [name=keyword]').last.fill('-中文-')
                page.locator('#route-rules .route-browse').last.click()
                page.click('#folderMore')
                page.click('#folderList button:text("剧集")')
                page.wait_for_selector('#folderPath button:text("剧集")')
                page.click('#folderChoose')
                page.locator('#route-rules [name=folder]').last.fill('9876543210123456789')
                with page.expect_response(lambda response: response.url.endswith('/api/routing') and response.request.method == 'POST') as saved:
                    page.click('#routingSave')
                assert saved.value.status == 200, saved.value.text()
                page.wait_for_selector('#routingDialog',state='hidden')
                page.reload()
                page.locator('#routingGroups li').filter(has_text='115 分享').locator('.route-edit').click()
                assert page.locator('#route-rules .route-rule').count() > 0, page.locator('#routingGroups').inner_text() + ' / ' + page.locator('#route-editor-error').inner_text()
                assert page.locator('#route-rules [name=keyword]').first.input_value() == '-中文-'
                assert page.locator('#route-rules .route-rule [name=folder]').first.input_value() == '9876543210123456789'
                for width in [390,1366]:
                    page.set_viewport_size({'width':width,'height':1050})
                    assert page.evaluate('document.documentElement.scrollWidth <= innerWidth')
                    if os.getenv('PREVIEW'):
                        page.screenshot(path=f'{os.environ["PREVIEW"]}/directory-{width}.png',full_page=True)
                page.locator('#routingDialog .route-browse').first.click()
                page.click('#folderMore')
                page.wait_for_selector('#folderList button:text("剧集")')
                if os.getenv('PREVIEW'):
                    page.screenshot(path=f'{os.environ["PREVIEW"]}/folders.png')
                page.click('#folderCancel')
                page.click('#routingDialog [data-close]')
                page.set_viewport_size({'width':390,'height':840})
                page.keyboard.press('Control+k')
                page.fill('#query','bot')
                page.keyboard.press('Enter')
                page.wait_for_selector('#bot-dialog[open]')
                page.fill('#owner','123456')
                page.fill('#token',secrets.token_hex(12))
                page.click('#bot button[type=submit]')
                page.wait_for_selector('#botName:text("demo_bot")')
                assert not page.input_value('#token')
                if page.locator('#menu').is_visible():
                    page.click('#menu')
                page.click('nav a[href="#home"]')
                page.fill('#text','magnet:?xt=urn:btih:'+'a'*40+'\ned2k://|file|test.bin|54321|'+'b'*32+'|/')
                page.click('#send')
                page.wait_for_selector('#tasks tr.failed')
                assert page.locator('#tasks tr').count() == 3
                page.select_option('#filter','failed')
                assert page.locator('#tasks tr').count() == 1
                assert page.evaluate('document.documentElement.scrollWidth <= innerWidth')
                navigate_app('monitor')
                page.wait_for_selector('#notice',state='hidden')
                page.click('#tgRelogin')
                page.wait_for_selector('#tgApiId:visible')
                page.wait_for_selector('#tgPhase:text("尚未登录")')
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
                page.wait_for_selector('#tgStop:visible')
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
                assert not page.input_value('#tgPassword')
                if page.locator('#tgLoginDialog').is_visible():
                    page.click('#tgLoginDialog [data-close]')
                if page.locator('#menu').is_visible():
                    page.click('#menu')
                page.click('nav a[href="#monitor"]')
                page.check('#tgEnabled')
                page.click('#tgAdd')
                assert page.is_visible('#ruleEditor')
                page.fill('#ruleForm [name=name]','测试频道转存')
                page.locator('#ruleForm [name=source]').fill('-1000000000123')
                page.select_option('#ruleForm .tg-picker','-1000000000123')
                page.fill('#ruleForm [name=exclude]','预告|广告')
                page.check('#ruleForm [name=direct]')
                page.click('#ruleApply')
                page.wait_for_selector('#tgRules .tg-rule')
                page.click('#tgAddCommand')
                for k,v in [('name','测试私聊'),('source','@example'),('target','123456'),('prefix','/save')]:
                    page.fill(f'#ruleForm [name={k}]',v)
                page.click('#ruleApply')
                page.click('#tgSave')
                page.wait_for_selector('#tgStatus:text("频道规则")')
                page.wait_for_selector('#notice',state='hidden')
                page.evaluate('window.scrollTo(0,0)')
                for width in [1366,390]:
                    page.set_viewport_size({'width':width,'height':900})
                    assert page.evaluate('document.documentElement.scrollWidth <= innerWidth')
                    if os.getenv('PREVIEW'):
                        page.screenshot(path=f'{os.environ["PREVIEW"]}/rules-{width}.png',full_page=True)
                page.reload()
                page.wait_for_selector('#tgStatus:text("频道规则")')
                assert page.locator('.tg-rule').count() == 2

                navigate_app('settings')
                page.click('#admin-edit')
                page.wait_for_selector('#admin-save:enabled')
                assert page.input_value('#admin-username') == 'admin'
                for width in (390, 1366):
                    page.set_viewport_size({'width': width, 'height': 844})
                    assert page.evaluate('document.documentElement.scrollWidth <= innerWidth')
                    if os.getenv('PREVIEW'):
                        page.screenshot(path=f'{os.environ["PREVIEW"]}/webui-admin-{width}.png')
                replacement = '短'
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
                page.click('#admin-edit')
                page.wait_for_selector('#admin-save:enabled')
                assert page.input_value('#admin-username') == 'relay-admin'
                page.click('#admin-dialog [data-close]')
                page.click('#admin-logout')
                page.wait_for_selector('#login-form')
                assert not page.url.endswith('#admin')
                assert page.input_value('#login-username') == 'admin'
                assert page.input_value('#login-password') == password
                assert page.is_checked('#login-remember')
                page.fill('#login-username', 'relay-admin')
                page.fill('#login-password', replacement)
                page.click('#login-form button[type=submit]')
                page.wait_for_selector('#rail')
                assert page.evaluate("JSON.parse(localStorage.getItem('yundi.login.remember') || 'null')") == {'username':'relay-admin','password':replacement}
                assert not errors, errors
                browser.close()
                print('Chrome login, credential updates, logout and workspace flows: OK')
        finally:
            runner.should_exit = True
            thread.join(5)


if __name__ == '__main__':
    check()
