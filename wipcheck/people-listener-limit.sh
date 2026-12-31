#!/usr/bin/env bash
# people-listener-limit.sh: the limit of a listener's question for a person's kind, green, and its two planted faults, each caught by the tests it names
set -uo pipefail
cd packages/envoy
O=./internal/cipher/oauth/ M=internal/cipher/oauth/testdata/mutants
go vet -tags testhooks "$O" ./internal/cipher/projectaccess/; echo "LIMIT_VET $?"
go test -tags testhooks -count=3 -run 'TestAListenerHearsTheKeptKind|TestAListenersWord|TestAnIntrospectionThatAsks' "$O" -v 2>&1 | grep -E '^(---|    ---|ok|FAIL|panic)|_test.go:' | grep -v 'PASS.*/' | cut -c1-300; echo "LIMIT_GREEN ${PIPESTATUS[0]}"
go test -tags testhooks -count=1 -run 'TestTheKeptKindIsReadInTheTimeOfItsCaller' ./internal/cipher/projectaccess/; echo "LIMIT_KEPT $?"
for f in nats-people-listener-asks-as-long-as-its-request nats-session-path-first-side-for-a-reading-token; do
  (cd ../.. && git apply "packages/envoy/$M/$f.patch") || { echo "LIMIT_FAULT $f does not apply"; continue; }
  sed -n 's/^# must fail: //p' "$M/$f.patch" | while read -r want; do
    top=${want%%/*}
    go test -tags testhooks -count=1 -run "^$top\$" "$O" -v > /tmp/f.log 2>&1
    grep -qF -- "--- FAIL: $want " /tmp/f.log && echo "LIMIT_CAUGHT $f by $want" || { echo "LIMIT_MISSED $f by $want"; grep -E 'FAIL|_test.go:' /tmp/f.log | cut -c1-300 | head -20; }
    grep -E '_test.go:' /tmp/f.log | cut -c1-240 | sort | uniq -c | head -4
  done
  (cd ../.. && git apply -R "packages/envoy/$M/$f.patch")
done
