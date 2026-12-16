#!/bin/bash
set -euo pipefail
here="$(cd -- "$(dirname -- "$0")" && pwd)"
bot="$(dirname "$here")"
if [[ "${1:-}" == --pilot ]]; then
  export FAZWAZ_AUDIT_PILOT=1
  shift
fi
backend="${1:-$bot/../fazwaz-backend}"
work="$(mktemp -d /tmp/fazwaz-audit.XXXXXX)"
echo "Evidence directory $work"
mkdir -p "$work/bot" "$work/images"
cp "$bot/"*.go "$bot/go.mod" "$bot/go.sum" "$work/bot/"
cp "$here/bot_audit.go.txt" "$work/bot/audit_local_test.go"
export GOCACHE="${GOCACHE:-/tmp/fazwaz-audit-cache}"
(cd "$backend" && go build -o "$work/backend" ./cmd/api)
(cd "$work/bot" && go test -c -o "$work/bot.test")
python3 "$here/run.py" "$work" "$here" "$backend"
