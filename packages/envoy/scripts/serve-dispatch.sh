#!/usr/bin/env bash
set -euo pipefail

if (($# == 0)); then
  printf 'usage: serve-dispatch.sh <server> [argument…]\n' >&2
  exit 2
fi
probe=0
answer=$(env -u DATABASE_URL "$1" migrate --help 2>&1) || probe=$?
if ((probe > 125)); then
  printf 'serve-dispatch.sh: %s migrate --help ended with status %s, so this says nothing of the build: %s\n' "$1" "$probe" "$answer" >&2
  exit "$probe"
fi
if ((probe > 0)); then
  printf 'serve-dispatch.sh: %s has no migrate command, so it starts without the step\n' "$1" >&2
  exec "$@"
fi

stopped='' step=''
stop_step() {
  stopped=1
  [[ -z $step ]] || { kill -TERM "$step"; sleep 1; kill -TERM "$step"; } 2>/dev/null || :
}
trap stop_step TERM INT
env -u DISPATCH_LISTEN_FD "$1" migrate &
step=$!
[[ -z $stopped ]] || stop_step
while wait "$step"; status=$?; kill -0 "$step" 2>/dev/null; do :; done
trap 'exit 143' TERM INT
[[ -z $stopped ]] || exit 143
((status == 0)) || exit "$status"
export DISPATCH_MIGRATE_STEP=on
exec "$@"
