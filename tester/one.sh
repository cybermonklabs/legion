#!/bin/bash
d=$TMPDIR/test10507-small-rows
exec 9> "$d/packing.lock"; flock 9
if [ -n "${AFTER:-}" ]; then for _ in $(seq 90); do [ -s "$AFTER" ] && break; sleep 10; done; fi
set -o pipefail
bash "$d/start-all.sh" "$@" 2>&1 9>&- | while IFS= read -r line; do
  printf '%s\n' "$line"
  case $line in *"job builds/"*|*refused*) flock -u 9 ;; esac
done
