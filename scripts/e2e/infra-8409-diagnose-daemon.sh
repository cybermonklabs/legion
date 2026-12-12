#!/usr/bin/env bash
# Scratch comparison of named daemon CI failures against one commit.
set -euo pipefail
root=$(git rev-parse --show-toplevel)
: "${EVIDENCE_DIR:?the workflow must name the evidence directory}"
mkdir -p "$EVIDENCE_DIR"
python3 "$root/scripts/e2e/lib/infra-8885-verdict.py" --self-test
result=0
for item in daemon:./internal/daemon store:./internal/store cmd:./cmd/legion; do
  group=${item%%:*}
  package=${item#*:}
  tests="$root/scripts/e2e/lib/infra-8409-$group-tests.txt"
  pattern="^($(paste -sd'|' "$tests"))$"
  cp "$tests" "$EVIDENCE_DIR/$group-expected.txt"
  go -C "$root/packages/daemon" test -race -list "$pattern" "$package" > "$EVIDENCE_DIR/$group-listed.txt"
  python3 "$root/scripts/e2e/lib/infra-8409-check-named-tests.py" "$tests" "$EVIDENCE_DIR/$group-listed.txt"
  set +e
  timeout --signal=TERM --kill-after=30s 25m go -C "$root/packages/daemon" test -json -count=1 -race -p=2 -parallel=4 -timeout=23m -run "$pattern" "$package" | tee "$EVIDENCE_DIR/$group-audit.jsonl"
  status=${PIPESTATUS[0]}
  python3 "$root/scripts/e2e/lib/infra-8885-verdict.py" "$tests" "$EVIDENCE_DIR/$group-audit.jsonl" | tee "$EVIDENCE_DIR/$group-verdict.json"
  verdict=${PIPESTATUS[0]}
  set -e
  printf '%s %s\n' "$status" "$verdict" > "$EVIDENCE_DIR/$group-exit-status.txt"
  if ((status != 0 || verdict != 0)); then result=1; fi
done
exit "$result"
