#!/usr/bin/env bash
# people-lostcarry-go.sh: the vets, the own tests, the broker client's tests, main's rule for a repeated result, the planted faults, the plan and the census of the carried follow-up with the redirect repair
export BROKER_TEST_DATABASE_URL="${BROKER_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}" DISPATCH_TEST_DATABASE_URL="${DISPATCH_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}"
bad=0; done_() { echo "CARRY_$1_EXIT $2"; [ "$2" = 0 ] || bad=1; }
for tag in none testhooks "testhooks multiprocess"; do f=(); [ "$tag" = none ] || f=(-tags "$tag"); go -C packages/envoy vet "${f[@]}" ./... 2>&1 | tail -20; done_ "VET_${tag// /_}" "${PIPESTATUS[0]}"; done
run() { go -C packages/envoy test -tags testhooks -count=1 -timeout 15m -v "$@" 2>&1 | grep -aE '^(--- |ok|FAIL|panic|#)|^ +--- FAIL|\.go:[0-9]+:' | grep -av 'cloned from' | cut -c1-600 | head -90; return "${PIPESTATUS[0]}"; }
run ./internal/dispatch/cipher; done_ CLIENT $?
run -run 'TestARevokeThatTheBrokersAddressRedirectsIsNotReportedAsDone|TestCredentialRoute|TestSignInRoutes|TestACredentialRoute|TestCredentialCapabilities' ./internal/dispatch/api/tests/access; done_ REDIRECT $?
run -run 'TestAKeptResult|TestAKeptRefusalOfAResult|TestARepeatedResult' ./internal/dispatch/api/tests/routes; done_ REPEATED_RESULT $?
bash wipcheck/people-lostnext-own.sh; done_ OWN $?
bash wipcheck/people-lostcarry-faults.sh; done_ FAULTS $?
bash wipcheck/people-lostnext-plan.sh; done_ PLAN $?
bash wipcheck/people-lostnext-census.sh; done_ CENSUS $?
bash wipcheck/why.sh nats-loss-revoke-redirect-followed nats-loss-redirect-followed nats-loss-any-success-is-a-yes nats-loss-losses-cut-off-early; done_ REDIRECT_FAULTS $?
echo "CARRY_GO_EXIT $bad"; exit $bad
