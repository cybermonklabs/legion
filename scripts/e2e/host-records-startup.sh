#!/usr/bin/env bash
set -euo pipefail
root=$(cd "$(dirname "$0")/../.." && pwd -P)
usage='usage: host-records-startup.sh [--host claude|pi] --evidence-dir directory'
case ${1:-} in
  --help|-h)
    printf '%s\n' "$usage"
    exit 0 ;;
esac
host=claude
if [ "${1:-}" = --host ]; then
  host=${2:-}
  shift "$(( $# < 2 ? $# : 2 ))"
fi
case $host in claude|pi) ;; *) printf '%s\n' "$usage" >&2; exit 2 ;; esac
if [ "$#" != 2 ] || [ "$1" != --evidence-dir ]; then
  printf '%s\n' "$usage" >&2
  exit 2
fi
export HOST_RECORDS_PLACEMENT=local
exec bash "$root/scripts/e2e/host-records-relay.sh" --host "$host" --case startup "$@"
