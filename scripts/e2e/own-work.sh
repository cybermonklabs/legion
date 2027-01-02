#!/usr/bin/env bash
set -euo pipefail
umask 077

script_dir=$(cd "$(dirname "$0")" && pwd)
usage='usage: bash scripts/e2e/own-work.sh [--controls | --source CHECKOUT [--kit DIR] [--case NAME]]'

if [ "$#" -eq 0 ] || { [ "$#" -eq 1 ] && [ "$1" = --controls ]; }; then
  exec bun "$script_dir/lib/own-work-fixtures.ts"
fi
if [ "$#" -eq 1 ] && { [ "$1" = --help ] || [ "$1" = -h ]; }; then
  printf '%s\n' "$usage"
  exit 0
fi

if [ "$#" -lt 2 ] || [ "$1" != --source ] || [ -z "$2" ]; then
  printf '%s\n' "$usage" >&2
  exit 2
fi

subject=$(git -C "$2" rev-parse HEAD)
evidence=${SINGLE_NODE_EVIDENCE_DIR:-$(mktemp -d "${TMPDIR:-/tmp}/own-work-evidence.XXXXXXXX")}
mkdir -p "$evidence"
evidence=$(realpath -e "$evidence")
controls="$evidence/own-work-controls.json"
(set -o noclobber && LEGION_E2E_CASE_RECEIPTS= bun "$script_dir/lib/own-work-fixtures.ts" >"$controls")
status=0
SINGLE_NODE_EVIDENCE_DIR="$evidence" bash "$script_dir/single-node-acceptance.sh" --scenario v-own-work "$@" >&2 || status=$?
if [ "$status" -ne 0 ]; then
  bun "$script_dir/lib/own-work-evidence.ts" --incomplete "$evidence" "$subject" "$status"
else
  cat "$evidence/summary.json"
fi
exit "$status"
