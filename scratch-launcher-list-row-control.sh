#!/usr/bin/env bash
set -uo pipefail
export GOMAXPROCS=4 GOMEMLIMIT=5GiB GOFLAGS=-p=2
name=TestClaudeKeeperAcquisitionMarksAnUnreadableLocalFileIncompleteBeforeRestore
log=$(mktemp "$RUNNER_TEMP/list-row-control.XXXXXX")
go -C packages/daemon test ./internal/launcher -vet=off -count=1 -v -timeout=3m -run "^$name\$" >"$log" 2>&1
status=$?
cat "$log"
if [ "$status" -eq 0 ]; then
  echo 'Control failed: the test passed although the list read error is not reported.' >&2
  exit 1
fi
grep -q -- "--- FAIL: $name/unreadable_list" "$log" || { echo 'Control failed: the unreadable-list row did not fail.' >&2; exit 1; }
grep -q -- "--- PASS: $name/unreadable_transcript" "$log" || { echo 'Control failed: the unreadable-transcript row did not pass.' >&2; exit 1; }
grep -q -- "--- PASS: $name/absent_transcript" "$log" || { echo 'Control failed: the absent-transcript row did not pass.' >&2; exit 1; }
printf 'LIST_UNREADABLE_CONTROL_OBSERVED exit=%s\n' "$status"
