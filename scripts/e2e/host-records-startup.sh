#!/usr/bin/env bash
set -euo pipefail
root=$(cd "$(dirname "$0")/../.." && pwd -P)
case ${1:-} in
  --help|-h)
    printf '%s\n' 'usage: host-records-startup.sh --evidence-dir directory'
    exit 0 ;;
esac
if [ "$#" != 2 ] || [ "$1" != --evidence-dir ]; then
  printf '%s\n' 'host-records-startup: expected --evidence-dir directory' >&2
  exit 2
fi
export HOST_RECORDS_PLACEMENT=local
exec bash "$root/scripts/e2e/host-records-relay.sh" --host claude --case startup --schedule keeper-message "$@"
