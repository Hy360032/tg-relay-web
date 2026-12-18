#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")"
docker compose version >/dev/null
command -v sha256sum >/dev/null
export ADMIN_USERNAME="${ADMIN_USERNAME:-admin}"
IFS= read -rsp "输入首次部署用的 ${ADMIN_USERNAME} 密码: " password
printf '\n'
if [[ -z "$password" ]]; then echo '密码不能为空'; exit 1; fi
IFS= read -rsp '请再次输入: ' confirm
printf '\n'
if [[ "$password" != "$confirm" ]]; then echo '密码不一致'; exit 1; fi
digest=$(printf '%s' "$password" | sha256sum)
unset password confirm
export ADMIN_PASSWORD=
export ADMIN_SHA256=${digest%% *}
docker compose config --quiet
docker compose pull
docker compose up -d --wait --pull never
printf '云递已启动，监听 %s:%s。已有账号使用后台保存的用户名和密码。\n' "${BIND_IP:-127.0.0.1}" "${WEB_PORT:-18115}"
