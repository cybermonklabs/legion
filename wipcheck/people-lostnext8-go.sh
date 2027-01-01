#!/usr/bin/env bash
# people-lostnext8-go.sh: after the merge of #19316, the vets, the own tests, the redirect's tests, main's test of a bound token's reach, the planted faults and the five of the two broker clients, then every generator with what it would change
export BROKER_TEST_DATABASE_URL="${BROKER_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}" DISPATCH_TEST_DATABASE_URL="${DISPATCH_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}"
bad=0; done_() { echo "FIVE_$1_EXIT $2"; [ "$2" = 0 ] || bad=1; }
echo "FIVE_TREE $(git rev-parse 'HEAD^{tree}')"
for tag in none testhooks "testhooks multiprocess"; do f=(); [ "$tag" = none ] || f=(-tags "$tag"); go -C packages/envoy vet "${f[@]}" ./... 2>&1 | tail -20; done_ "VET_${tag// /_}" "${PIPESTATUS[0]}"; done
run() { go -C packages/envoy test -tags testhooks -count=1 -timeout 15m -v "$@" 2>&1 | grep -aE '^(--- |ok|FAIL|panic|#)|^ +--- FAIL|\.go:[0-9]+:' | grep -av 'cloned from' | cut -c1-600 | head -90; return "${PIPESTATUS[0]}"; }
run ./internal/dispatch/cipher ./internal/ciphertoken/...; done_ CLIENT $?
run -run 'TestARevokeThatTheBrokersAddressRedirectsIsNotReportedAsDone|TestCredentialRoute|TestSignInRoutes|TestACredentialRoute|TestCredentialCapabilities|TestATokenThatLostItsProjectReachesNoOtherPrivateProject|Bound|Reach' ./internal/dispatch/api/tests/access; done_ REDIRECT_AND_REACH $?
run -run 'TestATieAndAPlacingUseOfOneSessionBothCommit' ./internal/dispatch/store; done_ LOCK_ORDER $?
bash wipcheck/people-lostnext8-own.sh; done_ OWN $?
bash wipcheck/people-lostnext8-faults.sh; done_ FAULTS $?
bash wipcheck/why.sh nats-loss-introspection-redirect-followed nats-loss-revoke-redirect-followed nats-loss-redirect-followed nats-loss-any-success-is-a-yes nats-loss-losses-cut-off-early; done_ REDIRECT_FAULTS $?
bash wipcheck/people-lostnext-gen.sh; done_ GENERATORS $?
echo "FIVE_GO_EXIT $bad"; exit $bad
