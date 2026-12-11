#!/usr/bin/env bash
# Scratch audit: run every daemon package with a no-write positive control.
set -euo pipefail
root=$(git rev-parse --show-toplevel)
: "${EVIDENCE_DIR:?the workflow must name the evidence directory}"
mkdir -p "$EVIDENCE_DIR"
go -C "$root/packages/daemon" list -json ./... > "$EVIDENCE_DIR/packages.json"
python3 "$root/scripts/e2e/lib/infra-8409-audit-controls.py" "$EVIDENCE_DIR/packages.json" "$EVIDENCE_DIR"
set +e
timeout --signal=TERM --kill-after=30s 35m go -C "$root/packages/daemon" test -json -count=1 -race=false -p=4 -parallel=4 -timeout=30m ./... | tee "$EVIDENCE_DIR/audit.jsonl"
status=${PIPESTATUS[0]}
set -e
printf '%s\n' "$status" > "$EVIDENCE_DIR/exit-status.txt"
exit "$status"
