#!/usr/bin/env bash
# fetch the four commits, then time them. usage: run.sh <before> <base> <head> <main> [<small>x<turns> <large>x<turns>]
set -eu
for t in python3 psql git go; do command -v $t || { echo "no $t here"; exit 70; }; done
for c in "$1" "$2" "$3" "$4"; do git cat-file -e "$c^{commit}" 2>/dev/null || git fetch -q --depth 1 https://github.com/cybermonklabs/legion.git "$c"; done
env | grep -oE '^[A-Z_]*(PG|DATABASE|POSTGRES)[A-Z_]*=' | tr '\n' ' '; echo
export LEGION_TEST_PG_DSN="${LEGION_TEST_PG_DSN:-${DISPATCH_TEST_DATABASE_URL:-}}"
exec python3 "$(dirname "$0")/seed-compare-4.py" "$@"
