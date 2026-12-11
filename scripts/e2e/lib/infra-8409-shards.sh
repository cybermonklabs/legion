#!/usr/bin/env bash
# Scratch-only audit. Each run plants a control in its selected package(s).
set -euo pipefail
root=$(git rev-parse --show-toplevel)
: "${EVIDENCE_DIR:?the workflow must name the evidence directory}"
mkdir -p "$EVIDENCE_DIR"
export LEGION_S0_AUDIT_TEE=1
shard=${1:?name the shard}
race=(-race=false)
case "$shard" in
  cmd) packages=(./cmd/legion) ;;
  store) packages=(./internal/store) ;;
  textcheck) packages=(./internal/textcheck) ;;
  failures) packages=(./internal/cipher ./internal/dispatch ./internal/launcher ./internal/runtime/sandbox) ;;
  launcher-race) packages=(./internal/launcher); race=(-race) ;;
  daemon-0|daemon-1|daemon-2|daemon-3) packages=(./internal/daemon) ;;
  *) echo "UNKNOWN: unsupported shard $shard" >&2; exit 2 ;;
esac
printf '%s\n' "$shard" > "$EVIDENCE_DIR/shard.txt"
go -C "$root/packages/daemon" list -json "${packages[@]}" > "$EVIDENCE_DIR/packages.json"
python3 "$root/scripts/e2e/lib/infra-8409-shard-controls.py" "$EVIDENCE_DIR/packages.json" "$EVIDENCE_DIR"
args=()
case "$shard" in
  textcheck) args=(-run '^TestINFRA8409AuditControl$') ;;
  daemon-*)
    go -C "$root/packages/daemon" test -list '^(Test|Example|Fuzz)' ./internal/daemon > "$EVIDENCE_DIR/test-list.txt"
    index=${shard#daemon-}
    regex=$(python3 "$root/scripts/e2e/lib/infra-8409-select-tests.py" "$EVIDENCE_DIR/test-list.txt" "$index" 4 "$EVIDENCE_DIR/selected.txt")
    args=(-run "$regex") ;;
esac
set +e
timeout --signal=TERM --kill-after=30s 32m go -C "$root/packages/daemon" test -json -count=1 "${race[@]}" -p=2 -parallel=4 -timeout=30m "${args[@]}" "${packages[@]}" | tee "$EVIDENCE_DIR/audit.jsonl"
status=${PIPESTATUS[0]}
set -e
printf '%s\n' "$status" > "$EVIDENCE_DIR/exit-status.txt"
exit "$status"
