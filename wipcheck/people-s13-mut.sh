#!/usr/bin/env bash
# people-s13-mut.sh: each stored fault that this change rewrites still makes the test fail that it names
set -uo pipefail; M=packages/envoy/internal/cipher/api/testdata/mutants
for n in nats-cut-ended-operator-reads-the-hold nats-cut-routes-forget-an-ended-account nats-cut-unread-end-takes-the-caller; do
  patch -p1 --fuzz=0 <$M/$n.patch || { echo "MUT_${n}_EXIT does not apply"; continue; }
  t=$(sed -n 's/^# must fail: //p' $M/$n.patch)
  go -C packages/envoy test -tags testhooks -count=1 -timeout 6m -v -run "^($t)\$" ./internal/cipher/api 2>&1 | grep -E '^ *--- |^ok|^FAIL|_test\.go:[0-9]+:|^#|\.go:[0-9]+:[0-9]+' | cut -c1-300 | sed -n 1,20p
  printf 'MUT_%s_EXIT %d (1 is right)\n' "$n" "${PIPESTATUS[0]}"; patch -R -p1 <$M/$n.patch >/dev/null
done
git diff --stat HEAD -- packages/envoy | cat
