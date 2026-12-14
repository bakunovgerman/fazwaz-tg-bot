#!/usr/bin/env bash
set -Eeuo pipefail

# Build and deploy the Telegram bot to an existing fazwaz-tg-bot systemd service.
# Usage: ./deploy/deploy-bot.sh [user@host]

script_dir="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
bot_dir="$(cd -- "$script_dir/.." && pwd)"
target="${1:-root@129.101.127.47}"

if [[ "$target" != *@* || "$target" == *$'\n'* ]]; then
  echo "Укажите SSH-подключение в формате user@host или передайте SSH-алиас." >&2
  exit 2
fi

arch="$(ssh -o BatchMode=yes "$target" 'uname -m')"
case "$arch" in
  x86_64) goarch=amd64 ;;
  aarch64|arm64) goarch=arm64 ;;
  *) echo "Неизвестная архитектура VPS: $arch" >&2; exit 2 ;;
esac

local_binary="$bot_dir/bin/fazwaz-tg-bot"
remote_binary="/tmp/fazwaz-tg-bot.new.$$"
stamp="$(date +%Y%m%d-%H%M%S)"

mkdir -p "$bot_dir/bin"
echo "Собираю Linux/$goarch..."
(cd "$bot_dir" && CGO_ENABLED=0 GOOS=linux GOARCH="$goarch" go build -o "$local_binary" .)

echo "Копирую бинарник на $target..."
scp "$local_binary" "$target:$remote_binary"

echo "Устанавливаю новую версию и перезапускаю сервис..."
ssh "$target" sudo bash -s -- "$remote_binary" "$stamp" <<'REMOTE'
set -Eeuo pipefail
new_binary="$1"
stamp="$2"
bot_bin=/srv/fazwaz/bin/fazwaz-tg-bot
if [[ ! -x "$bot_bin" ]]; then
  echo "Не найден установленный бот: $bot_bin" >&2
  exit 1
fi
cp -p "$bot_bin" "${bot_bin}.pre-${stamp}"
install -o root -g fazwaz -m 750 "$new_binary" "${bot_bin}.new"
mv -f "${bot_bin}.new" "$bot_bin"
rm -f "$new_binary"
systemctl restart fazwaz-tg-bot
systemctl is-active --quiet fazwaz-tg-bot || {
  systemctl status fazwaz-tg-bot --no-pager || true
  journalctl -u fazwaz-tg-bot -n 40 --no-pager || true
  exit 1
}
systemctl status fazwaz-tg-bot --no-pager
echo "Предыдущий бинарник: ${bot_bin}.pre-${stamp}"
REMOTE

echo "Деплой бота завершён."
