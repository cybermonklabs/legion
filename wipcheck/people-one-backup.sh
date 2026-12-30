#!/usr/bin/env bash
# people-one-backup.sh FAULT...: vet of cmd/cipherd in both build modes, the stored ends across copies and restores once and again under load, and the named faults
set -uo pipefail
export GOMAXPROCS=8
bad=0
report() { printf 'BACKUP_%s_EXIT %d\n' "$1" "$2"; [ "$2" = 0 ] || bad=1; }
printf 'BACKUP_HEAD %s\n' "$(git rev-parse HEAD)"
go -C packages/envoy vet ./cmd/cipherd/; report VET_none $?
go -C packages/envoy vet -tags testhooks ./cmd/cipherd/; report VET_testhooks $?
o=$(mktemp)
go -C packages/envoy test -tags testhooks -count=1 -v -timeout 60s -run '^TestStoredEndsAcrossCopiesAndRestores$' ./cmd/cipherd/ > "$o" 2>&1; rc=$?
grep -E '^\s*--- |^(ok|FAIL|panic|#)|_test\.go:[0-9]+: ' "$o" | grep -vE '> (CONNECT|GET|POST|PUT)|< ' | cut -c1-700 | tail -40; report FIRST "$rc"
if [ "$rc" = 0 ]; then
  go -C packages/envoy test -tags testhooks -count=8 -timeout 8m -run '^TestStoredEndsAcrossCopiesAndRestores$' ./cmd/cipherd/ 2>&1 | grep -E '^(ok|FAIL|panic)|--- FAIL|_live_test\.go:[0-9]+: ' | cut -c1-500 | tail -30; report EIGHT "${PIPESTATUS[0]}"
  bash wipcheck/people-restore-why.sh "$@"; report FAULTS $?
fi
printf 'BACKUP_EXIT %d\n' "$bad"; exit "$bad"
