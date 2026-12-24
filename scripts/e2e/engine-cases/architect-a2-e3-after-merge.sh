#!/usr/bin/env bash
set -Eeuo pipefail

root=$(cd "$(dirname "$0")/../../.." && pwd)
case ${1:-} in
  fix | carry | fix-no-record | fix-no-code) mode=$1; shift ;;
  --help) printf '%s\n' 'Usage: engine-cases.sh architect-a2-e3-after-merge fix|carry|fix-no-record|fix-no-code --source CHECKOUT [--kit DIR]'; exit 0 ;;
  *) printf '%s\n' 'Select fix, carry, fix-no-record or fix-no-code. See --help.' >&2; exit 2 ;;
esac
SINGLE_NODE_E3_AFTER_MERGE=$mode exec bash "$root/scripts/e2e/single-node-acceptance.sh" --scenario architect-a2-e3 "$@"
