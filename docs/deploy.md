# 快速部署（Docker Compose）

[返回首页](../README.md) · [查看 Compose](../compose.yaml) · [查看启动脚本](../deploy.sh)

云递适用于支持 Docker Compose v2 的 NAS 和 Linux 主机。通过工作台或 Telegram 接收链接，115 分享转存到网盘指定目录，磁力链和 ED2K 交给 115 离线下载。SQLite 数据、加密密钥和 HTTPS 证书分别放在部署目录中的 `data/`、`keys/` 和 `tls/`。

## 1. 准备 Compose 目录和初始账号

在 NAS 上准备 Docker Engine 和 Docker Compose v2。下载 [Compose 配置](../compose.yaml)，放在一个独立的部署目录。从旧版命名卷升级的用户先看第 7 节。

在部署目录执行以下命令，准备全新安装所需的目录权限：

```bash
sudo install -d -o 10001 -g 10001 -m 0700 ./data
sudo install -d -o 0 -g 10001 -m 0750 ./keys ./tls
```

在 NAS 的 Compose 项目变量中填入初始账号，或者在 `compose.yaml` 同目录新建本机的 `.env`。将第二行的空值换成你自己生成的随机密码，不能留空。

```dotenv
ADMIN_USERNAME=admin
ADMIN_PASSWORD=''
```

直接编辑本机 Compose 时，在 `services.yundi.environment` 中修改这两项。用户名留空时程序用 `admin`。

```yaml
      ADMIN_USERNAME: "admin"
      ADMIN_PASSWORD: ""  # 填入自己的初始密码
```

YAML 字面值里的 `$` 需写作 `$$`。Docker 管理员可以查看以明文传入的初始密码。请把真实值留在本机配置中。

同时下载 [启动脚本](../deploy.sh) 时，也可在准备好目录后运行它，交互输入初始密码。选择此方式后，可直接跳到第 3 步。

```bash
ADMIN_USERNAME=admin bash deploy.sh
```

## 2. 启动容器

镜像已发布到 GitHub Container Registry：`ghcr.io/hy360032/yundi:latest`。在 `compose.yaml` 所在目录执行以下命令即可（只需要这一个 compose 文件）。如果用 NAS 图形面板，将项目的工作目录指向该目录，选择拉取并启动。

```bash
docker compose config --quiet
docker compose pull
docker compose up -d --wait --pull never
docker compose ps -a
curl -fsS http://127.0.0.1:18115/healthz
```

修改源码后自行构建时，先下载完整源码，再在仓库根目录执行 `docker build -t "$(docker compose config --images)" .`，然后用 `docker compose up -d --wait --pull never` 启动本地镜像。

`yundi` 启动时生成或校验 `/keys/relay.key`，然后降权到 UID/GID `10001` 运行。启动后应显示 `healthy`，`/healthz` 返回 `ok`。若使用了 HTTPS 或自定义绑定地址，请按实际访问地址检查。可用 `docker compose logs --tail 100 yundi` 查看启动日志。

## 3. 首次登录与修改账号

部署机本地打开 <http://127.0.0.1:18115>，用第 1 步设置的用户名和密码登录。想让局域网直接访问，在 `.env` 设 `BIND_IP=0.0.0.0`（或 NAS 的局域网 IP）后 `docker compose up -d`，打开 `http://NAS地址:18115`。远程使用时，可将 NAS 的 HTTPS 反向代理指向本机端口，或在支持端口转发的 SSH 服务上用以下方式连接。如果部署目录有 `./tls/key.pem` 和 `./tls/cert.pem`，容器会自动启用 HTTPS。

```bash
ssh -N -L 18115:127.0.0.1:18115 用户名@NAS地址
```

启用 HTTPS 时，证书和私钥都必须能被容器的 UID/GID `10001` 读取，私钥不应对其他用户公开。登录后可在「设置 → 账号设置」修改账号。Compose 的初始账号只在数据库尚无管理员时使用，之后以后台保存的账号为准。服务重启后需要重新登录后台，不影响已加密保存的 115 和 Telegram 接入信息。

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

在云递后台「设置 → 接入 → Telegram 代理」可以选择部署默认（使用 `TG_PROXY`）、自定义代理或直连。自定义 HTTP 和 SOCKS5 地址可先点「检测延迟」，在保存前测试到 Telegram 的耗时；检测不修改当前配置。HTTP 和 SOCKS5 代理都要填写端口，地址必须能从容器访问。保存后云递会尝试用原存档重连 Telegram 个人账号和 Bot；Telegram 和 Telegraph 使用这项设置，115 仍然直连。自定义地址通过凭据库加密保存，不会回填到输入框。反代时推荐让 Compose 保持本机监听，再设置 HTTPS。

## 6. 更新、备份和忘记密码

- 日常更新用 `docker compose pull` 和 `docker compose up -d --wait --pull never`，保留原目录和本机网络设置。首次登录后可以清掉本机配置中的初始密码。
- 分别备份 `data/`、`keys/` 以及本机配置和证书，恢复时使用同一份数据对应的原密钥。复制数据库前请先停止容器，以免漏复制尚未落盘的数据。
- 忘记后台密码时，在部署目录执行 `docker compose exec yundi /app/yundi reset-admin`，按提示输入新密码。该命令只更新管理账号。
- Bot 没有回复时，检查代理、绑定用户 ID、Bot 私聊和其他轮询实例。转存或离线失败时，先查 115 的任务状态，再核对分享提取码、目录与配额。

## 7. 从旧版命名卷升级

更新前备份旧 Compose、原镜像和本机配置。用 `docker inspect yundi` 核对 `/data` 与 `/keys` 对应的卷名；旧版默认是 `tg-relay-web_relay-data` 和 `tg-relay-web_relay-key`。下列命令应在 Docker 所在的 Linux 主机、原部署目录执行，且 `data` 和 `keys` 尚不存在。请等待旧版任务处理完成再停止服务。

```bash
test ! -e ./data && test ! -e ./keys || exit 1
docker compose stop relay
sudo cp -a -- "$(docker volume inspect -f '{{.Mountpoint}}' tg-relay-web_relay-data)" ./data
sudo cp -a -- "$(docker volume inspect -f '{{.Mountpoint}}' tg-relay-web_relay-key)" ./keys
sudo chown 10001:10001 ./data
sudo chmod 0700 ./data
sudo chown 0:10001 ./keys
sudo chmod 0750 ./keys
```

确认 `data/tasks.db` 和对应的 `keys/relay.key` 已复制，保留文件原始属主与权限。保留 `.env` 和 `tls/`，再替换 Compose，拉取镜像，用 `docker compose up -d --wait --pull never --remove-orphans` 启动。参数 `--remove-orphans` 会移除同项目中旧服务 `relay` 的容器，使用前确认这是只运行云递的项目。先验收登录、规则和任务记录，再决定是否清理旧卷。若切换失败，恢复旧 Compose 和原镜像，继续使用原卷；初次迁移时不要执行 `docker compose down -v`。
