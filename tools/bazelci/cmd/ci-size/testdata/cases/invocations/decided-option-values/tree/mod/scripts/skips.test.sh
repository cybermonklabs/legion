#!/usr/bin/env bash
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
COUNTER="$SCRIPT_DIR/skips.sh"
WORK="$(mktemp -d)"

# count NAME COMMAND...: runs COMMAND, keeping its output and exit status as NAME.
count() {
  local name="$1"
  shift
  local code=0
  "$@" >"$WORK/$name.out" 2>"$WORK/$name.err" || code=$?
  echo "$code" >"$WORK/$name.exit"
}

count timeout bash "$COUNTER" --timeout 1s ./internal/a/
count no-timeout bash "$COUNTER" ./internal/b/
for row in "internal/a ^(TestPlantedSkip|TestA)$" "internal/b ^(TestPlantedSkip|TestB)$"; do
  read -r dir run <<<"$row"
  count "planted-${dir//\//-}" env GOFLAGS="-run=$run" bash "$COUNTER" --var DATABASE_URL "./$dir/"
done
