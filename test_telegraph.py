import unittest
from unittest.mock import AsyncMock,patch
from urllib.parse import quote
import httpx
from bot import Bot,resolve_links,parse,_pages
from server import destination

PAGE = 'https://telegra.ph/Example-12-16'
ED = 'ed2k://|file|Example-C.mkv|5649544814|'+'A1'*16+'|/'
MAG = 'magnet:?xt=urn:btih:'+'a'*40


class Telegraph(unittest.IsolatedAsyncioTestCase):
    def setUp(self):
        self.calls = []
        self.nodes = [{'tag':'p','children':[ED[:17],{'tag':'b','children':[ED[17:]]}]}]
        def handle(request):
            self.calls.append(request.url.host)
            if request.url.host == 'telegra.ph':
                return httpx.Response(200,text=self.html)
            return httpx.Response(200,json={'ok':True,'result':{'title':'测试标题','content':self.nodes}})
        client=httpx.AsyncClient
        self.enterContext(patch('bot.httpx.AsyncClient',side_effect=lambda **kwargs:client(transport=httpx.MockTransport(handle),**kwargs)))

    async def test_button_to_ed2k(self):
        bot=Bot('test',7)
        bot._call=AsyncMock()
        submit=AsyncMock(return_value='已提交')
        msg={'chat':{'id':7,'type':'private'},'from':{'id':7},'caption':'测试标题\n分辨率：1080P',
             'reply_markup':{'inline_keyboard':[[{'text':'🔎 链接地址','url':PAGE}]]}}
        await bot._handle(None,msg,submit)
        submit.assert_awaited_once()
        link=submit.await_args.args[0]
        self.assertEqual(link.value,ED)
        self.assertEqual(destination(link,{'ed2k':{'folder':'0','rules':[dict(keyword='-C.',folder='123')]}}),'123')
        self.assertIn('1080p',link.caption)
        self.assertEqual(self.calls,['api.telegra.ph'])

    async def test_article_mixed_and_duplicate(self):
        self.nodes += [{'tag':'p','children':[{'tag':'a','attrs':{'href':'https://115.com/s/demo'},'children':['分享']},' 提取码: Ab12']},
                       {'tag':'p','children':[MAG+'&dn=title']}, {'tag':'p','children':[PAGE]}]
        links,notice=await resolve_links(MAG+'\n'+PAGE+'\n'+PAGE+'?via=test\n'+ED.lower())
        self.assertFalse(notice)
        self.assertEqual([x.kind for x in links],['magnet','ed2k','share'])
        self.assertEqual(links[-1].password,'Ab12')
        self.assertEqual(len(self.calls),1)

    async def test_instant_view_and_aliases(self):
        for url in [PAGE.replace('telegra.ph','graph.org'),PAGE.replace('telegra.ph','te.legra.ph'),
                    'https://t.me/iv?url='+quote(PAGE,safe='')+'&rhash=xyz']:
            links,notice=await resolve_links(url)
            self.assertEqual(links[0].value,ED)
            self.assertFalse(notice)

    async def test_html_fallback(self):
        self.nodes=None
        self.html='<p>'+MAG+'</p><article><script>'+MAG+'</script><p>'+ED.replace('|','&#124;')+'</p></article>'
        links,notice=await resolve_links(PAGE)
        self.assertEqual([x.value for x in links],[ED])
        self.assertFalse(notice)
        self.assertEqual(self.calls,['api.telegra.ph','telegra.ph'])

    async def test_one_nested_hop_and_loop(self):
        with patch('bot._fetch_page',side_effect=['https://telegra.ph/next',ED]) as fetch:
            links,notice=await resolve_links(PAGE)
            self.assertEqual(links[0].value,ED)
            self.assertFalse(notice)
            self.assertEqual(fetch.await_count,2)
        with patch('bot._fetch_page',return_value=PAGE) as fetch:
            links,notice=await resolve_links(PAGE)
            self.assertFalse(links)
            self.assertIn('未找到',notice)
            fetch.assert_awaited_once()

    async def test_failed_page_keeps_direct(self):
        self.nodes=None
        self.html='unavailable'
        links,notice=await resolve_links(MAG+'\n'+PAGE)
        self.assertEqual(links[0].value,MAG)
        self.assertIn('读取失败',notice)
        self.assertNotIn('Example',notice)

    async def test_untrusted_and_limits(self):
        for url in ['https://telegra.ph.evil.test/post','https://telegra.ph@localhost/path',
                    'https://telegra.ph/../post','https://t.me/iv?url=http://localhost/abc']:
            self.assertEqual(list(_pages(url)),[])
        links,notice=await resolve_links('\n'.join(PAGE+str(i) for i in range(6)))
        self.assertFalse(links)
        self.assertIn('5 篇',notice)
        self.assertFalse(self.calls)

    def test_encoded_and_invisible(self):
        for value in [ED.replace('|','%7C'),quote(ED,safe=''),ED.replace('|',' | '),ED.replace('file','fi\u200ble')]:
            self.assertEqual(parse(value)[0].value,ED)
