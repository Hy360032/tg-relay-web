# 用 Let's Encrypt 签正式 HTTPS 证书（Cloudflare DNS-01）

云递默认不带证书，自签证书会被浏览器标记「不安全」。如果你的域名托管在
Cloudflare，可以按本页一次配好 Let's Encrypt 免费证书，之后自动续期，
浏览器直接显示绿锁，无需向客户端分发证书。

## 前提

- 域名托管在 Cloudflare；
- 部署目录已经能正常 `docker compose up -d`；
- 域名的 A/AAAA 记录已指向这台 NAS（例如 `yundi.sqfynb.xyz -> 192.168.31.39`）。

## 1. 填 Cloudflare 凭据

编辑部署目录的 `.env`，加入三项（Token 是凭据，不要提交到 Git）：

```dotenv
CF_Token=你的 Cloudflare API Token
CF_Account_ID=你的账户 ID
CF_Zone_ID=你的域名 Zone ID
```

- API Token 在 Cloudflare「我的个人资料 → API 令牌」创建，权限给
  `Zone.DNS` 的 Edit 即可；
- Account ID 在域名概览页右侧能看到；
- Zone ID 在域名概览页右侧能看到。

## 2. 启动 acme.sh

```bash
cd /vol1/1000/docker/tg-relay-web
docker compose up -d acme
```

## 3. 首次签发

把 `yundi.sqfynb.xyz` 换成你的域名（推荐用子域，如 `yundi.你的域名`）：

```bash
docker compose exec acme acme.sh --issue --dns dns_cf \
  -d yundi.sqfynb.xyz \
  --key-file /tls/key.pem \
  --fullchain-file /tls/cert.pem \
  --reloadcmd "chown 10001:10001 /tls/cert.pem /tls/key.pem && chmod 0644 /tls/cert.pem && chmod 0640 /tls/key.pem"
```

成功后证书会写到 `./tls/`（`cert.pem` + `key.pem`）。

## 4. 切到 HTTPS

首次签发后重启一次云递，让它从 HTTP 切到 HTTPS：

```bash
docker compose restart yundi
```

然后访问 `https://yundi.sqfynb.xyz:18115`，地址栏应为正常锁图标。

## 续期与热加载

- acme.sh 以后台 `daemon` 运行，到期前会自动续期；
- 云递每次 TLS 握手都重新读取 `./tls/cert.pem`，续期后**无需重启**即生效；
- 若续期后发现仍是旧证书，手动 `docker compose restart yundi` 即可。

## 换域名 / 重新签发

```bash
docker compose exec acme acme.sh --remove -d 旧域名
# 再按第 3 步签发新域名
```

## 没有 Cloudflare 域名

继续用自签证书即可：把 `cert.pem` 导入每台客户端的
「受信任的根证书颁发机构」。本页的 acme 服务可以不启动。
