# 云递部署教程：从安装到收到第一条 Bot 回执

[返回首页](../README.md) · [查看 Compose](../compose.yaml) · [查看启动脚本](../deploy.sh)

云递运行在 NAS 或 Linux 主机上。你把链接发给自己的 Telegram Bot，或者直接粘贴到工作台。115 分享会转存到指定目录；磁力链和 ed2k 会交给 115 离线下载，不占用 NAS 的媒体存储空间。

## 1. 准备源码

在 NAS 上安装 Docker Engine 和 Docker Compose v2。确认终端可以执行 `docker compose version`，并且 `docker compose up --help` 中有 `--wait`。首次构建要能访问 Docker Hub 和 PyPI。

在 GitHub 登录有权限的账号，打开[项目首页](https://github.com/Hy360032/tg-relay-web)，点 **Code → Download ZIP**。将压缩包解压到 NAS 的应用目录。进入能看到 `Dockerfile`、`compose.yaml`、`deploy.sh` 和 `static` 的那一层，而不是它的父目录。

如果 NAS 上已登录 GitHub CLI，也可以直接执行：

```bash
gh repo clone Hy360032/tg-relay-web
cd tg-relay-web
```

**不能只粘贴 YAML。** 本项目从本地源码构建镜像，不依赖已发布的公共镜像。以下两种方式任选一种。

## 2A. 推荐：用终端启动

```bash
bash deploy.sh
```

输入两次相同的管理密码，建议使用密码管理器生成至少 16 位随机字符。输入时终端没有回显是正常现象。脚本会先校验配置，再构建和启动服务。看到「云递已启动」后执行：

```bash
curl -fsS http://127.0.0.1:18115/healthz
```

返回 `ok` 表示服务和任务队列在运行，不代表外部账号已登录。

端口被占用或 Telegram 需要代理时，在启动前设置相应变量。例如下面使用 18116 端口，并把 Telegram 请求交给局域网代理。按实际情况修改地址；不需要代理就省略 `TG_PROXY`。

```bash
WEB_PORT=18116 TG_PROXY=http://192.168.1.20:7890 bash deploy.sh
```

容器内的 `127.0.0.1` 指容器自身，不是 NAS。代理必须允许来自容器网络的连接。只代理 Telegram，不代理 115，也不影响 Docker 拉取镜像。

## 2B. 手动 Compose / NAS 项目管理器

将项目工作目录指向解压好的源码目录，使用项目自带的 [compose.yaml](../compose.yaml)。如果面板不能从本地 Dockerfile 构建，请使用方法 2A。

| 变量 | 默认值 | 用途 |
| --- | --- | --- |
| `ADMIN_SHA256` | 必填 | 后台密码的 SHA-256 小写十六进制摘要，不是明文密码 |
| `BIND_IP` | `127.0.0.1` | 宿主机监听地址 |
| `WEB_PORT` | `18115` | 宿主机端口，容器端口固定为 8080 |
| `TG_PROXY` | 空 | Telegram 的 HTTP 或 SOCKS5 代理 |

Compose 首次启动会通过独立的 `relay-key-init` 一次性服务创建密钥卷，之后把密钥只读挂载给主服务。`relay-key` 与 `relay-data` 是两个独立命名卷；请分别备份，并将密钥卷放在受信任的 NAS。若用 NAS 图形面板，确认面板支持 `depends_on.condition: service_completed_successfully`、`network_mode: none` 和 capability 配置。

在 Bash 中生成摘要，不要把密码作为命令行参数：

```bash
read -rsp '后台随机密码（至少 16 位）: ' pw; echo
export ADMIN_SHA256=$(printf '%s' "$pw" | sha256sum | cut -d ' ' -f 1)
unset pw
```

在同一终端执行以下命令。首次启动会自动初始化密钥卷。若使用面板，在你自己的安全终端用 `printf '%s\n' "$ADMIN_SHA256"` 取得摘要，填入项目环境变量，执行「构建并启动」即可。不要公开摘要或截图。

```bash
docker compose config --quiet
docker compose up -d --build --wait
docker compose ps
```

## 3. 打开后台

部署机本地打开 <http://127.0.0.1:18115>。如果浏览器在另一台电脑，默认直接访问 NAS 的 IP 不通。在**电脑上**打开终端，替换 SSH 用户名和 NAS 地址后执行：

```bash
ssh -N -L 18115:127.0.0.1:18115 用户名@NAS地址
```

保持这个窗口开启，再用电脑浏览器访问 <http://127.0.0.1:18115>。若 NAS 改用 18116，只需把命令中最后的 `18115` 改为 `18116`。也可以用 NAS 同机的 HTTPS 反向代理转到该服务。后台采用 HTTP Basic，不要将未加密的管理端口直接开放到公网。

登录用户名为 `admin`，密码是第 2 步设置的**原始密码**，不是摘要。

![工作台](home.png)

## 4. 先连接 115，单独验证一次转存

![接入设置](settings.png)

1. 进入「接入设置」，在 **115 Cookie** 输入自己账号有效的 CK，只填值，不包含 `Cookie:` 前缀。点「连接 115 网盘」，成功后会显示账号 ID。
2. 在 115 新建测试文件夹，进入该目录，取网页地址中 `cid` 对应的数字，填入「目录 ID」并保存。填 `0` 表示根目录。不要填文件夹名称或 NAS 路径。
3. 返回「工作台」，粘贴一条自己有权保存的小型分享。可直接使用带 `?password=abcd` 的链接，或在链接后一行写 `提取码: abcd`，将 `abcd` 换成真实提取码。点「提交任务」。
4. 在任务记录中查看处理结果，再到 115 目标目录确认文件。Web 手动提交不需要先连接机器人。

## 5. 接入 Telegram Bot

1. 在 Telegram 打开 [@BotFather](https://t.me/BotFather)，发送 `/newbot`，按提示设置显示名称和以 `bot` 结尾的用户名。保存 BotFather 返回的 Token，仅在自己的云递后台填写。
2. 「Telegram 用户 ID」填你自己的数字 ID，不是 `@用户名`、手机号或 Bot 的 ID。若不清楚，可在 Telegram Desktop 的「设置 → 高级 → 导出 Telegram 数据」中仅选择个人信息并导出 JSON，查看个人信息中的 `user_id`。无需上传导出文件。
3. 点击「连接机器人」。打开你刚创建的机器人，点击「开始」，私发一条 115 分享。收到回执后，在网页检查任务来源是否为「机器人」。群聊和其他用户的消息会被忽略。
4. 再分别发送有效的 `magnet:?xt=urn:btih:…` 和 `ed2k://|file|…|/` 文件链接。多条链接建议一行一条。**离线任务提交成功不等于下载完成**，最终结果以 115 离线列表为准。

## 6. 更新、重启与排查

- **更新**：在原项目目录执行 `git pull --ff-only`，或用新 ZIP 更新源码，然后重新执行 `bash deploy.sh`。保留原目录名称和 Compose 项目名，否则可能挂到新的数据卷。之前自定义的端口和代理也要再次传入。
- **启停和日志**：用 `docker ps -a` 找到容器名，再执行 `docker logs --tail 100 容器名`、`docker stop 容器名` 或 `docker start 容器名`。脚本退出后不会把 `ADMIN_SHA256` 留在父终端；直接运行 Compose 管理命令提示缺变量时，按 2B 重新导出摘要。
- **登录持久化**：Compose 首次启动时，隔离的 `relay-key-init` 服务会在独立的 `relay-key` 命名卷生成 32 字节安全随机二进制密钥（属主 10001:10001、权限 0400），主应用以只读方式挂载并用 AES-256-GCM 保存登录状态。首次登录后才产生加密存档。请像备份 `/data` 一样单独备份密钥卷，不能用新的密钥覆盖已有数据库；丢失密钥时保存的凭据无法解密。不要运行 `docker compose down -v`，它会一并删除卷。密钥和数据库同时泄露会失去保护。主动断开会删除对应存档；凭据被上游撤销时仍需重新登录。
- **Bot 不回消息**：确认使用本人私聊、数字 ID 正确，检查代理是否可达。同一 Bot 不能同时运行多个轮询服务；已有 Webhook 时需先处理冲突。
- **转存或离线失败**：先查看 115 是否已有结果，再检查 CK 有效期、分享提取码、保存目录、可用空间与离线配额。避免在超时后反复提交。

本项目使用 115 Web 客户端接口，接口变更可能影响使用。离线测试和浏览器模拟测试不能替代真实账号与容器验证。
