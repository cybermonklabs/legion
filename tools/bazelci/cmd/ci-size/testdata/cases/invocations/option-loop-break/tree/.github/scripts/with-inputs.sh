#!/bin/bash
set -euo pipefail
# The loop ends at a break, so the walk reads its body once, and its shifts leave the arguments
# that start at --.
while [ "$#" -gt 0 ] && [ "$1" != -- ]; do
  case $1 in
    --web-dist | --binaries) shift 2 ;;
    *) break ;;
  esac
done
[ "${1:-}" = -- ] || exit 2
shift
exec "$@"
