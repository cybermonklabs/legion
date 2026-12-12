#!/usr/bin/env bash
set -euo pipefail
root=$(git rev-parse --show-toplevel)
: "${EVIDENCE_DIR:?the workflow must name the evidence directory}"
mkdir -p "$EVIDENCE_DIR"
group=${1:?name the package}
case "$group" in
  daemon) package=./internal/daemon; race=(-race) ;;
  api) package=./internal/api; race=(-race) ;;
  supervise) package=./internal/supervise; race=(-race) ;;
  store) package=./internal/store; race=() ;;
  textcheck) package=./internal/textcheck; race=() ;;
  record) package=./internal/record; race=() ;;
  cmd) package=./cmd/legion; race=() ;;
  *) echo "UNKNOWN: unsupported package $group" >&2; exit 2 ;;
esac
python3 "$root/scripts/e2e/lib/infra-8885-full-verdict.py" --self-test
go -C "$root/packages/daemon" test "${race[@]}" -list '^Test' "$package" > "$EVIDENCE_DIR/listed.txt"
set +e
timeout --signal=TERM --kill-after=30s 37m go -C "$root/packages/daemon" test -json "${race[@]}" -count=1 -p=2 -parallel=4 -timeout=35m "$package" | tee "$EVIDENCE_DIR/audit.jsonl"
status=${PIPESTATUS[0]}
python3 "$root/scripts/e2e/lib/infra-8885-full-verdict.py" "$EVIDENCE_DIR/listed.txt" "$EVIDENCE_DIR/audit.jsonl" | tee "$EVIDENCE_DIR/verdict.json"
verdict=${PIPESTATUS[0]}
set -e
printf '%s %s\n' "$status" "$verdict" > "$EVIDENCE_DIR/exit-status.txt"
if ((status != 0 || verdict != 0)); then exit 1; fi
