#!/usr/bin/env bash
# people-cuts-final.sh: the live cut cases at the exact commit, with their ten seconds unscaled
set -uo pipefail
export GOMAXPROCS=8; j=$TMPDIR/cuts.json
go -C packages/envoy test -tags testhooks -count=1 -timeout 15m -json -run '^(TestDispatchLossCutsOnlyAffectedConnections|TestHeldPersonCutsWithoutAnotherTokenRequest|TestOneLostProjectGetsNewAuthority|TestLimitedMemberLossCutsWithoutPrivateRowChange)$' ./cmd/cipherd > "$j"; rc=$?
grep -E '"Output":"(--- |ok|FAIL|panic| +[a-z_]+_test.go)' "$j" | sed -E 's/.*"Output":"(.*)\\n".*/\1/' | grep -vE '(\\u003[ce]|[<>]) (POST|PUT|GET|[0-9]{3})' | cut -c1-400; echo "FINAL_cuts_EXIT $rc"; exit $rc
