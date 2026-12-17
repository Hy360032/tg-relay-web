# 快速部署（Docker Compose）

[返回首页](../README.md) · [查看 Compose](../compose.yaml) · [查看启动脚本](../deploy.sh)

云递适用于飞牛 fnOS、群晖等支持 Docker Compose v2 的 NAS，以及 Linux 主机。通过工作台或 Telegram 接收链接，115 分享转存到网盘指定目录，磁力链和 ED2K 交给 115 离线下载。项目使用 SQLite，由 Compose 创建两个卷，分别保存应用数据和凭据加密密钥。

## 1. 准备 Compose 和初始账号

在 NAS 上准备 Docker Engine 和 Docker Compose v2。首次构建需要访问 Docker Hub 和 PyPI。从 GitHub 下载完整源码，进入 `compose.yaml` 所在目录。[下载 ZIP](https://github.com/Hy360032/tg-relay-web/archive/refs/heads/main.zip)

也可以在 NAS 终端克隆公开仓库。

```bash
git clone https://github.com/Hy360032/tg-relay-web.git
cd tg-relay-web
```

在 NAS 的 Compose 项目变量中填入初始账号，或者在 `compose.yaml` 同目录新建本机的 `.env`。将第二行的空值换成你自己生成的随机密码，不能留空。

```dotenv
ADMIN_USERNAME=admin
ADMIN_PASSWORD=''
```

直接编辑本机 Compose 时，在原有 `services.relay.environment` 中修改这两项。

```yaml
      ADMIN_USERNAME: "admin"
      ADMIN_PASSWORD: ""  # 填入自己的初始密码
```

YAML 字面值里的 `$` 需写作 `$$`。Docker 管理员可以查看以明文传入的初始密码。请把真实值留在本机配置中。

也可在终端运行交互脚本，输入首次启动用的账号密码。选择此方式后，可直接跳到第 3 步。

```bash
ADMIN_USERNAME=admin bash deploy.sh
```

## 2. 启动容器

镜像已发布到 GitHub Container Registry：`ghcr.io/hy360032/tg-relay-web:latest`。在 `compose.yaml` 所在目录执行以下命令即可（只需要这一个 compose 文件）。如果用 NAS 图形面板，将项目的工作目录指向该目录，选择拉取并启动。

```bash
docker compose config --quiet
docker compose pull
docker compose up -d --wait
docker compose ps -a
curl -fsS http://127.0.0.1:18115/healthz
```

改了源码要自己构建时用 `docker compose up -d --build --wait`（需要完整源码和 Dockerfile）。

`yundi` 启动时由入口脚本生成或校验 `/keys/relay.key`，然后降权运行服务。启动后应显示 `healthy`，`/healthz` 返回 `ok`。可以用 `docker compose logs --tail 100 relay` 查看启动日志。

## 3. 首次登录与修改账号

部署机本地打开 <http://127.0.0.1:18115>，用第 1 步设置的用户名和密码登录。想让局域网直接访问，在 `.env` 设 `BIND_IP=0.0.0.0`（或 NAS 的局域网 IP）后 `docker compose up -d`，打开 `http://NAS地址:18115`。远程使用时，可将 NAS 的 HTTPS 反向代理指向本机端口，或在支持端口转发的 SSH 服务上用以下方式连接。如果部署目录有 `./tls/key.pem` 和 `./tls/cert.pem`，容器会自动启用 HTTPS。

```bash
ssh -N -L 18115:127.0.0.1:18115 用户名@NAS地址
```

登录后在「设置 → 账号设置」打开账号对话框，输入当前密码，再修改用户名或设置新密码。新密码留空可单独改名，保存后其他浏览器会话失效。Compose 的初始账号只在数据库尚无管理员时使用，之后以后台保存的账号为准。旧版有 `ADMIN_SHA256` 的部署可继续用原密码登录。服务重启后需要重新登录后台，不影响已加密保存的 115 和 Telegram 接入信息。

![云递登录页](login.png)

## 4. 登录后接入 115 和 Telegram

1. 在「设置 → 接入」的 115 网盘一行点「连接」。Cookie 输入框只填 Cookie 的值。连接成功后进入「设置 → 保存目录」，给 115 分享、磁力和 ED2K 各编辑一个目录，可额外配置关键词分流。
2. 在「工作台」提交一条小型 115 分享，检查任务列表和目标目录，再接入机器人。
3. 通过 BotFather 创建 Bot 后，在「设置 → 接入」的 Bot 一行点「管理」，填入 Token 和自己的 Telegram 数字用户 ID。打开 Bot 私聊，点「开始」，发送一条链接，核对机器人回执及工作台的任务列表。[BotFather](https://t.me/BotFather)
4. 需要自动接收频道消息时，再配置「万能转发」页：登录个人账号、添加转发规则并打开频道监听总开关。每条规则可发给自己的 Bot，或直接交给 115。[频道设置](../README.md#万能转发与-tg-api)
5. 磁力和 ED2K 的下载进度在 115 离线任务列表中查看。

## 5. NAS 常用设置

| 变量 | 默认值 | 用途 |
| --- | --- | --- |
| `ADMIN_USERNAME` | `admin` | 首次创建管理员的用户名 |
| `ADMIN_PASSWORD` | 空 | 首次创建管理员时填写，不能为空 |
| `ADMIN_SHA256` | 空 | 可选的旧版管理员密码摘要，仅在未设置初始密码时使用 |
| `BIND_IP` | `127.0.0.1` | NAS 监听地址 |
| `WEB_PORT` | `18115` | 浏览器访问的 NAS 端口 |
| `TG_PROXY` | 空 | Telegram 与 Telegraph 的 HTTP 或 SOCKS5 代理 |
| `ADMIN_COOKIE_SECURE` | `0` | 使用 HTTPS 反代时设为 `1`，使登录 Cookie 只通过 HTTPS 发送 |

端口映射的格式是 `NAS 端口:容器内端口`。默认 `18115:8080` 只占用 NAS 的 `18115`，不占用 NAS 的 `8080` 或 `18080`。如果 `18115` 已被占用，只需将 `WEB_PORT` 改为其他空闲端口，右边的容器内 `8080` 不变。

代理要使用容器可访问的地址。`TG_PROXY` 供 Telegram 和 Telegraph 使用，115 直连。反代时推荐让 Compose 保持本机监听，再设置 HTTPS。新装时保留 `relay-data` 和 `relay-key` 两个命名卷，可避免共享目录权限差异。

## 6. 更新、备份和忘记密码

- 在原目录更新源码并运行 `docker compose up -d --build --wait`。保留原 Compose 项目名、数据卷、密钥卷和本机网络设置。首次登录后可以清掉本机配置中的初始密码再重建容器。
- 分开备份 `relay-data` 与 `relay-key`，迁移时同时恢复这两个卷。`docker compose down -v` 会删除对应卷，遗失密钥会导致已保存的接入凭据无法恢复。
- 忘记后台密码时，在部署目录执行 `docker compose exec relay python -m admin_auth reset`，按提示输入新密码。刷新网页登录。该命令只更新管理账号，接入设置与任务数据存放于同一数据卷的其他表。
- Bot 没有回复时，检查代理、绑定用户 ID、Bot 私聊和其他轮询实例。转存或离线失败时，先查 115 的任务状态，再核对分享提取码、目录与配额。
