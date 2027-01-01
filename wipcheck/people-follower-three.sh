#!/usr/bin/env bash
# people-follower-three.sh: the three additions for #16813's next push: vets, the packages they change, and their planted faults
set -uo pipefail
cd packages/envoy
P="./internal/cipher/config/ ./internal/cipher/natscallout/ ./internal/login/people/... ./internal/cipher/oauth/ ./internal/cipher/projectaccess/"
go vet -tags testhooks $P ./cmd/cipherd/; echo "THREE_VET $?"
go test -tags testhooks -count=1 $P 2>&1 | grep -E '^(--- FAIL|    --- FAIL|ok|FAIL|panic)|_test.go:' | cut -c1-300; echo "THREE_GREEN ${PIPESTATUS[0]}"
M=internal/cipher/natscallout/testdata/mutants
for f in nats-people-machine-under-a-name-needs-no-list nats-people-keys-of-commas-alone-as-unset; do
  (cd ../.. && git apply "packages/envoy/$M/$f.patch") || { echo "THREE_FAULT $f does not apply"; continue; }
  p=$(sed -n 's/^# package: //p' "$M/$f.patch"); t=$(sed -n 's/^# must fail: //p' "$M/$f.patch" | sed 's,/.*,,' | sort -u)
  go test -tags testhooks -count=1 -run "^$t\$" "$p" -v > /tmp/f.log 2>&1
  sed -n 's/^# must fail: //p' "$M/$f.patch" | while read -r want; do grep -qF -- "--- FAIL: $want " /tmp/f.log && echo "THREE_CAUGHT $want" || echo "THREE_MISSED $want"; done
  grep -E -- '--- FAIL' /tmp/f.log | cut -c1-200 | head -12
  (cd ../.. && git apply -R "packages/envoy/$M/$f.patch")
done
