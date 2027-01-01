#!/usr/bin/env bash
# people-losscipher-trips.sh: the trips to the database of an ordinary trade, now and at the base
set -uo pipefail
O=packages/envoy/internal/cipher/oauth
count() {
  cp wipcheck/people-losscipher-tripstest.sh $O/zz_trips_test.go
  sed -i 's/testpool.NewPool(context.Background(), dsn)/tracedPool(testpool.NewPool, dsn)/' $O/provider_test.go
  echo "=== $1"
  go -C packages/envoy test -v -tags testhooks -count=1 -run '^TestTrips$' ./internal/cipher/oauth >/tmp/t.log 2>&1; echo "rc $?"
  grep -aE 'TRIP|_test\.go:[0-9]+|^ok|^FAIL|^panic' /tmp/t.log | cut -c1-260
  rm $O/zz_trips_test.go; git checkout -q -- $O/provider_test.go
}
count now
git apply -R --whitespace=nowarn wipcheck/people-losscipher-allpatch.sh && count base
echo TREE_IS_NOW_THE_BASE; exit 0
