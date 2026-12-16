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


def check():
    password = secrets.token_hex(24)
    with socket.socket() as sock, patch.dict(os.environ, ADMIN_SHA256=hashlib.sha256(password.encode()).hexdigest(), DATABASE=':memory:'), \
            patch.multiple(server, Drive=DummyDrive, Bot=DummyBot):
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
                page = browser.new_page(http_credentials={'username':'admin','password':password})
                page.set_default_timeout(6000)
                errors = []
                page.on('pageerror', lambda e: errors.append(str(e)))
                page.goto(url)
                page.wait_for_selector('#driveState:text("未连接")')
                for width in [1366,390]:
                    page.set_viewport_size({'width':width,'height':840})
                    for path in ['home','settings']:
                        page.click(f'nav a[href="#{path}"]')
                        page.wait_for_selector('#'+path)
                        assert page.evaluate('document.documentElement.scrollWidth <= innerWidth')
                        if os.getenv('PREVIEW'):
                            page.screenshot(path=f'{os.environ["PREVIEW"]}/{path}-{width}.png', full_page=True)
                page.fill('#cookie','dummy-cookie')
                page.click('#drive button')
                page.wait_for_selector('#driveName:text("测试用户")')
                assert not page.input_value('#cookie')
                page.fill('#folderId','1234567890123456789')
                page.click('#folder button')
                page.wait_for_selector('#notice:text("保存目录已更新")')
                page.fill('#owner','123456')
                page.fill('#token',secrets.token_hex(12))
                page.click('#bot button')
                page.wait_for_selector('#botName:text("demo_bot")')
                assert not page.input_value('#token')
                page.click('nav a[href="#home"]')
                page.fill('#text','magnet:?xt=urn:btih:'+'a'*40+'\ned2k://|file|test.bin|54321|'+'b'*32+'|/')
                page.click('#send')
                page.click('#refresh')
                page.wait_for_selector('#tasks tr.failed')
                assert page.locator('#tasks tr').count() == 3
                page.select_option('#filter','failed')
                assert page.locator('#tasks tr').count() == 1
                assert page.evaluate('document.documentElement.scrollWidth <= innerWidth')
                assert not errors, errors
                browser.close()
                print('Chrome desktop/mobile, settings, queue, results and filtering: OK')
        finally:
            runner.should_exit = True
            thread.join(5)


if __name__ == '__main__':
    check()
