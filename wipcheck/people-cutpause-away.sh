#!/usr/bin/env bash
# people-cutpause-away.sh: the tester's live test of a hub that was away as a whole, twice, and of one server, on the repaired closer
set -uo pipefail; bad=0; cd packages/envoy; go vet -tags testhooks ./cmd/cipherd || exit 4
for i in 1 2; do go test -count=1 -tags testhooks -timeout 20m -v -run '^TestTesterTheWholeHubWasAway$' ./cmd/cipherd >/tmp/w.log 2>&1; rc=$?; grep -aE '^ *(--- |ok|FAIL|PASS|panic)|SEEN \||UNMET \||UNKNOWN' /tmp/w.log | cut -c1-420; echo "CUTPAUSE_AWAY_${i}_EXIT $rc"; [ $rc = 0 ] || bad=1; done
echo "CUTPAUSE_AWAY_EXIT $bad"; exit $bad
