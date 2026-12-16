#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")"
docker compose version >/dev/null
command -v sha256sum >/dev/null
read -rsp '设置后台 admin 密码（至少 16 位，建议使用随机密码）: ' password
printf '\n'
if (( ${#password} < 16 )); then echo '密码过短'; exit 1; fi
read -rsp '请再次输入: ' confirm
printf '\n'
if [[ "$password" != "$confirm" ]]; then echo '密码不一致'; exit 1; fi
digest=$(printf '%s' "$password" | sha256sum)
unset password confirm
export ADMIN_SHA256=${digest%% *}
docker compose config --quiet
docker compose up -d --build --wait
printf '云递已启动，监听 %s:%s，用户名 admin\n' "${BIND_IP:-127.0.0.1}" "${WEB_PORT:-18115}"
