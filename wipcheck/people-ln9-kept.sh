#!/usr/bin/env bash
# people-ln9-kept.sh: the kept connections to the auth service: the vets, the new test twenty times and five with the race detector, its planted fault (the code before the repair), the faults beside it, and the load program
export BROKER_TEST_DATABASE_URL="${BROKER_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}" DISPATCH_TEST_DATABASE_URL="${DISPATCH_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}"
echo "KEPT_TREE $(git rev-parse 'HEAD^{tree}')"
bad=0; done_() { echo "KEPT_$1_EXIT $2"; [ "$2" = 0 ] || bad=1; }
T=TestABurstOfQuestionsReusesTheConnectionsOfTheOneBefore
for args in "-count=20" "-race -count=5"; do
  # shellcheck disable=SC2086
  go -C packages/envoy test -tags testhooks $args -timeout 15m -v -run "$T" ./internal/ciphertoken >/tmp/kept.out 2>&1; rc=$?
  grep -aE '^(--- |ok|FAIL|panic|#|WARNING)|_test\.go:[0-9]+:' /tmp/kept.out | sed -E 's/\([0-9.]+s\)//' | sort | uniq -c | cut -c1-300 | head -40; done_ "TEST${args// /_}" $rc
done
bash wipcheck/why.sh nats-introspection-keeps-two-connections nats-loss-introspection-redirect-followed nats-batch-observation-drifts nats-batch-timing-omits-outside nats-loss-report-wants-a-part-of-a-validation; done_ FAULTS $?
go -C packages/envoy vet -tags testhooks ./scripts/testdata/revocation-probe ./cmd/cipherd/testdata/released-scalar-client; done_ PROBE_VET $?
go -C packages/envoy test -tags testhooks -count=1 ./scripts/testdata/revocation-probe; done_ PROBE_TEST $?
for tag in none testhooks "testhooks multiprocess"; do f=(); [ "$tag" = none ] || f=(-tags "$tag"); go -C packages/envoy vet "${f[@]}" ./... 2>&1 | tail -20; done_ "VET_${tag// /_}" "${PIPESTATUS[0]}"; done
echo "KEPT_GO_EXIT $bad"; exit $bad
