#!/usr/bin/env bash
set -euo pipefail

if (($# == 0)); then
  printf 'usage: serve-dispatch.sh <server> [argument…]\n' >&2
  exit 2
fi
if env -i PATH="$PATH" "$1" migrate --help >/dev/null 2>&1; then
  env -u DISPATCH_LISTEN_FD "$1" migrate
  export DISPATCH_MIGRATE_STEP=on
fi
exec "$@"
