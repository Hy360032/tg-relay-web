[![云递](docs/logo.svg)](docs/logo.svg)

# 云递

![Docker Compose](https://img.shields.io/badge/Docker%20Compose-%E5%8D%95%E5%AE%B9%E5%99%A8-2496ED?style=for-the-badge&logo=docker&logoColor=white)
![Python 3.14](https://img.shields.io/badge/Python-3.14-3776AB?style=for-the-badge&logo=python&logoColor=white)
![Telegram](https://img.shields.io/badge/Telegram-Bot%20%2B%20%E4%B8%AA%E4%BA%BA%E8%B4%A6%E5%8F%B7-26A5E4?style=for-the-badge&logo=telegram&logoColor=white)

**Telegram → 115 · 链接转存与离线下载**

[完整部署教程](docs/deploy.md) · [Docker 镜像](https://github.com/Hy360032/tg-relay-web/pkgs/container/tg-relay-web) · [Compose 配置](compose.yaml) · [启动脚本](deploy.sh)

云递是一个通过 Docker 自部署的 Telegram 链接转存工具。把 Telegram 里看到的 115 分享、磁力链接和 ED2K 文件链接，交给 115 的分享转存或离线下载。支持工作台、Bot 私聊和个人账号频道监听三种入口，三种入口共用同一套保存目录与关键词分流。程序本身不下载文件到 NAS。

## 功能概览

| 功能 | 可以做什么 |
| --- | --- |
| 工作台 | 粘贴一条或多条链接并提交，查看最近任务的时间、类型、状态与处理结果，可按状态筛选。 |
| Telegram Bot 私聊 | 把带链接的文字或图片说明发给自己的 Bot，按识别顺序回执；仅接受所配置用户的私聊。 |
| 个人账号 · 频道监听 | 登录 Telegram 个人账号，监听已加入的频道和群组，按转发规则自动处理消息。 |
| 转发规则 | 每条规则含来源、目标、过滤条件与命令头：可转发给自己的 Bot、其他私聊，或直接交给 115。支持白名单 / 黑名单正则、命令头、防剧透。 |
| Telegraph 文章 | 读取 Telegraph 正文、隐藏超链接和 Telegram 实际传入的 URL 按钮里的 115、磁力、ED2K 链接；支持 telegra.ph、graph.org、te.legra.ph 与 t.me/iv 即时预览。 |
| 按关键词分流 | 115 分享、ED2K、磁力三类各有默认目录和有序关键词规则，先匹配链接所在行和文件名，同级取第一条。 |
| 保存目录 | 三类目录可分别编辑默认 CID，并用 115 目录选择器逐级选文件夹。 |
| 加密保存 | AES-256-GCM 加密保存 115 CK、Bot Token、Telegram API 凭据与登录会话；密钥在独立的 relay-key 卷。 |
| 任务记录 | 最近 500 条脱敏历史；界面显示最近 100 条，网页一次最多 30 条。 |
| 账号与登录 | 管理员用户名、密码、退出登录；登录页可勾选「记住密码」，凭证存在当前浏览器本地。 |
| 单容器部署 | 一个 compose 文件、一个 yundi 容器就能跑；首次启动自动生成凭据密钥，有 tls 证书时自动 HTTPS。 |

## 支持的入口

| 入口 | 主要能力 |
| --- | --- |
| 工作台 | 一次粘贴多条链接，最近任务与处理结果一页查看 |
| Telegram Bot 私聊 | 文字、图片说明与 Telegraph 链接，按识别顺序回执 |
| 个人账号 · 频道监听 | 频道/群组监听，转发规则与自动转发 |

## 界面预览

以下为浅色主题前端截图，点击图片可查看大图。

### 工作台

[![云递工作台](docs/home.png)](docs/home.png)

### 万能转发

[![云递万能转发](docs/rules.png)](docs/rules.png)

### 设置

[![云递设置](docs/settings.png)](docs/settings.png)

### 登录

[![云递登录](docs/login.png)](docs/login.png)

## Docker Compose 部署

### 1. 准备目录

准备一台可以运行 Docker 的 NAS 或 Linux 设备，安装 Docker Engine 和 Docker Compose v2。镜像已发布在 GitHub Container Registry：`ghcr.io/hy360032/tg-relay-web:latest`。只下载 [compose.yaml](compose.yaml) 放到任意目录也能用。

```bash
git clone https://github.com/Hy360032/tg-relay-web.git
cd tg-relay-web
```

### 2. 设置初始账号

在 `compose.yaml` 同目录新建 `.env`，填入首次登录用的管理员账号和密码（或在 Compose 项目变量中设置）：

```dotenv
ADMIN_USERNAME=admin
ADMIN_PASSWORD=换成你自己的密码
```

也可以 `bash deploy.sh` 交互设置初始密码。Compose 的初始账号只在数据库尚无管理员时使用，之后以后台保存的账号为准。

### 3. 启动与访问

```bash
docker compose pull
docker compose up -d --wait
docker compose ps -a
curl -fsS http://127.0.0.1:18115/healthz
```

改源码后要自己构建时用 `docker compose up -d --build --wait`。

在浏览器打开 `http://127.0.0.1:18115` 登录。默认只监听部署主机；想用局域网地址直接访问，在 `.env` 设 `BIND_IP=0.0.0.0`（或 NAS 的局域网 IP，例如 `192.168.31.39`）再 `docker compose up -d`，打开 `http://NAS地址:18115`。部署目录有 `tls/` 证书时自动走 HTTPS。也可建 SSH 隧道访问同一地址：

```bash
ssh -N -L 18115:127.0.0.1:18115 用户名@NAS地址
```

一个 compose 文件、一个 `yundi` 容器就能跑：首次启动自动生成凭据密钥；部署目录有 `tls/key.pem` 和 `tls/cert.pem` 时自动启用 HTTPS。`/healthz` 返回 `ok` 表示进程与任务消费者正常，不表示外部账号在线。

| 配置 | 填写说明 |
| --- | --- |
| `ADMIN_USERNAME` / `ADMIN_PASSWORD` | 首次创建管理员的用户名和密码，只在数据库尚无管理员时使用 |
| `BIND_IP` | NAS 监听地址，默认 `127.0.0.1` |
| `WEB_PORT` | 浏览器访问的 NAS 端口，默认 `18115` |
| `TG_PROXY` | Telegram 与 Telegraph 的 HTTP 或 SOCKS5 代理 |
| `ADMIN_COOKIE_SECURE` | 使用 HTTPS 反代时设为 `1`，登录 Cookie 只通过 HTTPS 发送 |

更多变量与说明见 [完整部署教程](docs/deploy.md)。一个 Bot 只需运行一个长轮询实例；若已在其他程序或 Webhook 中使用，先处理原来的配置。

## 首次配置

| 顺序 | 前端入口 | 操作与核对 |
| --- | --- | --- |
| 1 | 设置 → 接入 → 115 网盘 | 点「连接」，填入有效的 115 Cookie 字符串（不含 `Cookie:` 前缀），验证后显示账号 ID。 |
| 2 | 设置 → 保存目录 | 分别编辑 115 分享、ED2K、磁力链三行，用目录选择器选文件夹或手填 CID（根目录 `0`），可加关键词分流。 |
| 3 | 工作台 | 粘贴一条小型 115 分享，核对网盘中实际收到的内容和任务记录。 |
| 4 | 设置 → 接入 → Telegram Bot | 点「管理」，填 BotFather 的 Token 和自己的 Telegram 数字用户 ID；先给 Bot 发 `/start`，再发链接测试。 |
| 5 | 万能转发 | 登录个人账号（API ID、API Hash）→ 添加转发规则 → 打开「频道监听」总开关 → 保存。 |
| 6 | 工作台 | 用 magnet 和 ed2k 链接各测一条；页面「成功」只表示 115 已受理，**不等于下载完成**。 |

## 万能转发（个人账号 · 频道监听）

1. 打开「万能转发」页，在会话状态行点「登录」进入个人账号对话框，使用自己在 [Telegram 开发者平台](https://my.telegram.org/apps) 申请的 API ID 和 API Hash。选择「手机号登录」，填写带国际区号的号码后点「获取验证码」，根据提示查看已登录的 Telegram 设备或短信，输入验证码。也可选择「扫码登录」，手机 Telegram → 设置 → 设备 → 连接桌面设备。两种方式都只在账号已启用两步验证时要求密码。仅在本机或可信 HTTPS 页面操作，不分享验证码和二维码。
2. 在「万能转发」页添加普通规则。选择已加入的频道或群组，也可填带负号的会话 ID、`@用户名` 或 `t.me/用户名`。不会自动加群，也不会补抓历史。白名单留空即不限制；黑名单优先。两者使用不区分大小写的正则，例如 `广告|预告`。
3. **普通卡片目标留空**：转发给已连接的自己的 Bot，确保 Bot 配置的用户 ID 与扫码账号一致，并先向机器人发送 `/start`。**直接交给 115**：勾选后在本机处理链接，不经过 Bot；旧版留空规则自动保留此行为。**发往其他私聊**：填写可访问的正数用户或机器人 ID。携带命令头的规则必须指定私聊目标。相册取首条有文字的消息，视频只发文字，限制转发的消息跳过。测试转发会真实发送一条测试消息，不会补发历史。
4. 打开「频道监听」总开关并点「保存」。开关与所有规则一起保存。相同消息命中同一目标时只处理一次。关闭监听不会撤销已经发出的任务。请通过工作台的任务列表核对结果。
5. 规则含频道 ID、目标、过滤条件与命令头，会写入本地数据库，不要在这些字段里填密码或 Token。启用加密保存后服务重启会尝试恢复个人账号和该账号的监听开关；否则需重新登录并手动启用。退出异常时可在 Telegram 设备列表结束残留会话。

## Telegraph 文章

Bot 私聊、工作台和频道直接交给 115 均可读取 Telegraph 文章正文中的 115、磁力和 ED2K 链接。支持文字、图片说明、隐藏超链接和 Telegram 实际传入的 URL 按钮。可直接粘贴 `telegra.ph`、`graph.org`、`te.legra.ph` 的文章网址，或包含这些网址的 `t.me/iv` 即时预览。无需上传截图，程序不会对图片做 OCR。

先读公开页面 API，失败再尝试同站正文。没有直链且仅指向另一篇 Telegraph 时再读一层，每条消息最多读取 5 篇。不会访问其他跳转站、执行页面脚本或点击回调按钮。同一消息按分享码、磁力哈希、ED2K 文件大小与哈希去重；不同消息独立处理。频道正则仍先筛选原消息，因此只在文章里出现的关键词不能作为频道白名单条件。解析成功后再按分流规则选择目录。

## 按关键词分流

工作台、Bot 私聊和个人号监听共用三组分流设置。每行一个普通关键词和一个目标目录，大小写不敏感，标点按原样匹配，不是正则。可以上下调整顺序。先匹配链接所在行的文字及 ED2K 文件名或磁力链接的 `dn` 名称，再匹配消息中不带链接的说明行；每一层只用第一条命中规则。都没命中则走该类型默认目录。批量粘贴建议每行一条链接并把对应说明放在同一行。115 分享不会为匹配规则读取网盘内文件名。修改只影响此后入队的任务。

## 使用时留意

- 目录 ID、转发规则和脱敏任务历史写入 `/data/tasks.db`（Docker 命名卷）。保留最近 500 条，界面显示最近 100 条；网页一次最多 30 条，单条消息内相同链接去重，跨消息不去重。
- 首次启动时容器入口会在独立的 `relay-key` 卷中生成 32 字节随机密钥（UID 10001、权限 0400），并用 AES-256-GCM 加密保存验证成功的 115 CK、Bot Token、用户 ID、Telegram API 凭据与登录会话。验证码、两步验证密码、待处理链接不保存。主动断开将移除对应存档。请与 `/data` 数据卷分开备份密钥卷；丢失密钥会导致保存的凭据无法解密。
- 服务为单进程，不要增加 worker 或多副本。`/healthz` 仅检查进程与任务消费者，不表示外部账号在线。若请求超时，不要盲目重发。
- ED2K、磁力离线任务使用新版 `clouddownload.115.com/web/` 表单接口，提交前查重，提交后回查 115 离线列表（最多 10 页）。识别到重复任务会跳过；若只拿到受理回执但尚未核实列表，会提示先检查网盘，绝不自动重投。
- 服务不包含自动分类归档、下载进度轮询或其他网盘。目录由用户指定。只处理你有权保存的资源。

## 更新与备份

```bash
docker compose up -d --build --wait
docker compose logs -f --tail=100 relay
```

更新前保留源码、`compose.yaml`、`.env`、`tls/` 与数据卷。`relay-data` 与 `relay-key` 务必分开备份，迁移时同时恢复；`docker compose down -v` 会删除卷，遗失密钥会导致已保存的凭据无法恢复。忘记后台密码时，在部署目录执行 `docker compose exec relay python -m admin_auth reset`，按提示输入新密码。

## 本地测试

Python 3.14，安装 `pip install -r requirements.txt` 后执行 `python -m unittest discover -v`。测试通过模拟 Telegram 和 115 响应完成，不需要真实凭据。可另装 Playwright 后使用已安装的 Google Chrome 执行 `python smoke_web.py`，临时本机服务在测试结束后关闭。

## 项目与使用范围

请仅管理本人拥有或已获授权的文件，并遵守相关服务条款。项目不提供任何资源，待转存链接与网盘账号由用户自行提供。接口不是 115 服务可用性承诺，遇到风控、登录过期或接口变更可能失败。
