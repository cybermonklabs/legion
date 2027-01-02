#!/usr/bin/env bash
# people-eo3.sh: the shared read with the fix of join: whole packages, the planted faults of it, then the new test without the fix (must be red)
bash wipcheck/people-gotest.sh ./internal/cipher/logindb ./internal/cipher/ends ./internal/cipher/natshold ./cmd/cipherd -count=1 -timeout 25m; g=$?
echo "GREEN-PART exit $g"
bash wipcheck/people-again.sh nats-people-together-error-is-lost nats-people-together-late-one-joins nats-people-together-read-for-nobody nats-people-together-who-leaves-ends-the-read nats-people-together-without-a-bound; f=$?
echo "FAULTS exit $f"
cd packages/envoy || exit 90
sed -i 's/if t\.next == nil || t\.next\.claimed \&\& t\.running < t\.atOnce {/if t.next == nil {/' internal/cipher/logindb/together.go
grep -n 'if t.next == nil' internal/cipher/logindb/together.go
go test -tags testhooks ./internal/cipher/logindb -run 'TestAConnectionThatHangsHoldsUpNobodyOnceAPlaceIsFree' -count=1 2>&1 | tail -20; r=${PIPESTATUS[0]}
echo "RED-PART exit $r (want 1)"
[ $g = 0 ] && [ $f = 0 ] && [ $r = 1 ]
