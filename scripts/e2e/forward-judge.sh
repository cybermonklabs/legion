#!/usr/bin/env bash
set -euo pipefail
umask 077

root=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.." && pwd -P)
mode=${1:---controls}
if [ "$#" -gt 0 ]; then shift; fi
reader=$root/scripts/e2e/lib/forward-judge-evidence.py
case "$mode" in
  --controls)
    [ "$#" -eq 0 ] || exit 2
    subject=$(git -C "$root" rev-parse HEAD)
    evidence=$(mktemp -d "${TMPDIR:-/tmp}/forward-judge-controls.XXXXXXXX")
    python3 -B "$reader" controls "$subject" "$evidence" >/dev/null
    if [ -n "${LEGION_E2E_CASE_RECEIPTS:-}" ]; then
      jq -r '.controls[].control' "$evidence/summary.json" >>"$LEGION_E2E_CASE_RECEIPTS"
    fi
    jq -c . "$evidence/summary.json"
    ;;
  --live)
    [ "$#" -ge 2 ] && [ "$1" = --source ] ||
      { echo 'usage: forward-judge.sh --live --source CHECKOUT [--kit DIR] [--case NAME]' >&2; exit 2; }
    subject=$(git -C "$2" rev-parse HEAD)
    evidence=${SINGLE_NODE_EVIDENCE_DIR:-$(mktemp -d "${TMPDIR:-/tmp}/forward-judge-live.XXXXXXXX")}
    mkdir -p "$evidence"
    evidence=$(realpath -e "$evidence")
    mkdir "$evidence/controls"
    python3 -B "$reader" controls "$subject" "$evidence/controls" >/dev/null
    status=0
    SINGLE_NODE_EVIDENCE_DIR="$evidence" bash "$root/scripts/e2e/single-node-acceptance.sh" \
      --scenario v-forward-judge "$@" >&2 || status=$?
    if [ "$status" -ne 0 ]; then
      if [ ! -s "$evidence/summary.json" ]; then
        python3 -B "$reader" summarize "$subject" "$evidence" >/dev/null || true
      fi
      jq -c --argjson exit "$status" '.kind = "incomplete" | .exit = $exit' "$evidence/summary.json" |
        tee "$evidence/incomplete.json"
    else
      cat "$evidence/summary.json"
    fi
    exit "$status"
    ;;
  *) echo 'usage: forward-judge.sh [--controls] | --live --source CHECKOUT [--kit DIR] [--case NAME]' >&2; exit 2 ;;
esac
