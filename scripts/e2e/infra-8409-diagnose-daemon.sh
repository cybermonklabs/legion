#!/usr/bin/env bash
# Scratch comparison: the five failed daemon tests under one identical runner.
set -euo pipefail
root=$(git rev-parse --show-toplevel)
: "${EVIDENCE_DIR:?the workflow must name the evidence directory}"
mkdir -p "$EVIDENCE_DIR"
export LEGION_S0_AUDIT_TEE=1
tests="$root/scripts/e2e/lib/infra-8409-daemon-tests.txt"
pattern="^($(paste -sd'|' "$tests"))$"
cp "$tests" "$EVIDENCE_DIR/expected.txt"
go -C "$root/packages/daemon" test -race -list "$pattern" ./internal/daemon > "$EVIDENCE_DIR/listed.txt"
python3 "$root/scripts/e2e/lib/infra-8409-check-named-tests.py" "$tests" "$EVIDENCE_DIR/listed.txt"
set +e
timeout --signal=TERM --kill-after=30s 25m go -C "$root/packages/daemon" test -json -count=1 -race -p=2 -parallel=4 -timeout=23m -run "$pattern" ./internal/daemon | tee "$EVIDENCE_DIR/audit.jsonl"
status=${PIPESTATUS[0]}
set -e
printf '%s\n' "$status" > "$EVIDENCE_DIR/exit-status.txt"
exit "$status"
