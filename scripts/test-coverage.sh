#!/bin/sh
set -eu

cd "$(dirname "$0")/.."
profile=$(mktemp "${TMPDIR:-/tmp}/fazwaz-coverage.XXXXXX")
trap 'rm -f "$profile"' EXIT

go test -coverprofile="$profile" ./...
awk '
  NR > 1 { total += $2; if ($3 > 0) covered += $2 }
  END {
    if (!total) exit 1
    percent = 100 * covered / total
    printf "Coverage: %.1f%% (minimum 90%%)\n", percent
    if (percent < 90) exit 1
  }
' "$profile"
