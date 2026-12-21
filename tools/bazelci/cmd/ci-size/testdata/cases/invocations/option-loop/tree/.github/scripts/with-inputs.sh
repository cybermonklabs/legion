#!/bin/bash
set -euo pipefail
while [ "$#" -gt 0 ] && [ "$1" != -- ]; do
  case $1 in
    --web-dist | --binaries) ;;
    *) exit 2 ;;
  esac
  shift 2
done
[ "${1:-}" = -- ] || exit 2
shift
exec "$@"
