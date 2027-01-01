#!/usr/bin/env bash
# people-cutafter-away.sh: the tester's live test of a hub that was away, twice, then the broker's line for a server that its setting lacks
set -uo pipefail; bad=0
bash wipcheck/people-cutpause-away.sh || bad=1
go -C packages/envoy test -count=1 -tags testhooks -timeout 10m -v -run '^TestTesterAServerOutsideTheSettingIsToldOfOnce$' ./cmd/cipherd >/tmp/u.log 2>&1; rc=$?; grep -aE '^ *(--- |ok|FAIL|PASS|panic)|SEEN \||UNMET \||_test\.go:[0-9]+' /tmp/u.log | cut -c1-420 | head -40; echo "CUTAFTER_UNNAMED_EXIT $rc"; [ $rc = 0 ] || bad=1
echo "CUTAFTER_AWAY_EXIT $bad"; exit $bad
