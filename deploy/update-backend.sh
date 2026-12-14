#!/usr/bin/env bash
set -Eeuo pipefail

# Build fazwaz-backend locally, back up the VPS analytics database and current
# API binary, install the new API binary, restart fazwaz-api, and check health.
# Usage: ./deploy/update-backend.sh [root@VPS] [analytics-db-path] [backend-dir]

target="${1:-root@129.101.127.47}"
analytics_db="${2:-/srv/fazwaz/db/analytics.db}"
script_dir="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
bot_dir="$(cd -- "$script_dir/.." && pwd)"
backend_dir="${3:-$bot_dir/../fazwaz-backend}"

if [[ "$analytics_db" != /* || "$analytics_db" == *$'\n'* || "$analytics_db" == *"'"* ]]; then
  echo "Путь к SQLite базе должен быть абсолютным и не содержать апостроф или перевод строки." >&2
  exit 2
fi
if [[ ! -f "$backend_dir/go.mod" || ! -f "$backend_dir/cmd/api/main.go" ]]; then
  echo "Не найден backend Go-проект: $backend_dir" >&2
  echo "Передайте путь к fazwaz-backend третьим аргументом." >&2
  exit 2
fi

arch="$(ssh "$target" 'uname -m')"
case "$arch" in
  x86_64) goarch=amd64 ;;
  aarch64|arm64) goarch=arm64 ;;
  *) echo "Архитектура VPS не поддерживается автоматически: $arch" >&2; exit 2 ;;
esac

work_dir="$(mktemp -d "${TMPDIR:-/tmp}/fazwaz-backend-deploy.XXXXXX")"
trap 'rm -rf "$work_dir"' EXIT
local_binary="$work_dir/fazwaz-api"
remote_binary="/tmp/fazwaz-api.new.$$"
stamp="$(date +%Y%m%d-%H%M%S)"

echo "Собираю backend для linux/$goarch..."
(cd "$backend_dir" && CGO_ENABLED=0 GOOS=linux GOARCH="$goarch" go build -o "$local_binary" ./cmd/api)

echo "Копирую бинарник на $target..."
scp "$local_binary" "$target:$remote_binary"

echo "Создаю резервные копии и обновляю API..."
ssh "$target" sudo bash -s -- "$remote_binary" "$analytics_db" "$stamp" <<'REMOTE'
set -Eeuo pipefail
new_binary="$1"
db="$2"
stamp="$3"
api_bin=/srv/fazwaz/bin/fazwaz-api
db_backup="${db}.pre-api-${stamp}"
bin_backup="${api_bin}.pre-${stamp}"

if [[ ! -f "$db" ]]; then
  echo "Не найдена SQLite база аналитики: $db" >&2
  exit 1
fi
if [[ ! -x "$api_bin" ]]; then
  echo "Не найден текущий бинарник API: $api_bin" >&2
  exit 1
fi
if ! command -v sqlite3 >/dev/null 2>&1; then
  echo "На VPS не установлена sqlite3; резервная копия базы обязательна." >&2
  exit 1
fi

sudo -u fazwaz sqlite3 "$db" ".backup '$db_backup'"
chown fazwaz:fazwaz "$db_backup"
chmod 640 "$db_backup"
cp -p "$api_bin" "$bin_backup"
install -o root -g fazwaz -m 750 "$new_binary" "${api_bin}.new"
mv -f "${api_bin}.new" "$api_bin"
rm -f "$new_binary"
systemctl restart fazwaz-api

healthy=false
for attempt in {1..15}; do
  if curl -fsS http://127.0.0.1:8080/health >/dev/null; then
    healthy=true
    break
  fi
  sleep 2
done
if [[ "$healthy" != true ]]; then
  echo "API не прошёл health check. Сервис и резервные копии оставлены для диагностики." >&2
  systemctl status fazwaz-api --no-pager || true
  journalctl -u fazwaz-api -n 40 --no-pager || true
  echo "Бинарник до обновления: $bin_backup" >&2
  echo "Резервная копия аналитики: $db_backup" >&2
  exit 1
fi

systemctl status fazwaz-api --no-pager
echo "Health check прошёл: http://127.0.0.1:8080/health"
echo "Бинарник до обновления: $bin_backup"
echo "Резервная копия аналитики: $db_backup"
REMOTE

echo "Обновление backend завершено."
