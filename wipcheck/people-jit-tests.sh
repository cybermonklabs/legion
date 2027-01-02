#!/usr/bin/env bash
# people-jit-tests.sh: the vet of store and logindb, the two tests of jit without the setting (both red) and with it, then both packages whole
set -uo pipefail
S=packages/envoy/internal/cipher/store/store.go; T='^(TestABrokerConnectionRunsWithoutJIT|TestTheLoginsPoolsRunWithoutJIT)$'; P="./internal/cipher/store ./internal/cipher/logindb"
go -C packages/envoy vet -tags testhooks $P; echo "JIT_VET_EXIT $?"
cp $S /tmp/store.go; sed -i '/RuntimeParams, "jit", "off")/d' $S; git diff --stat; go -C packages/envoy test -tags testhooks -count=1 -run "$T" $P 2>&1 | grep -vE 'storetest:' | head -40; echo "JIT_WITHOUT_EXIT ${PIPESTATUS[0]} (1 is right)"
cp /tmp/store.go $S; git diff --quiet || echo CHANGED
go -C packages/envoy test -tags testhooks -count=1 -v -run "$T" $P 2>&1 | grep -E '^(---|ok|FAIL)'; go -C packages/envoy test -tags testhooks -count=1 $P 2>&1 | grep -E '^ *--- FAIL|_test.go:|^ok|^FAIL|panic' | head -60; echo "JIT_PACKAGES_EXIT ${PIPESTATUS[0]}"
