#!/usr/bin/env bash
# runs29.sh: part 8 step 3 with --without-cipher (29) and its red counterpart (28), on part 4's commit 27
cd /legion/scratch/tmp/impl || exit 2
for _ in $(seq 1 120); do B=$(git -C w-lossj rev-parse -q --verify refs/keep/login-log-27) && break; sleep 10; done
[ -n "$B" ] || { echo "no commit 27"; exit 1; }
H=//packages/envoy/internal/hubend:hubend_test A=//packages/envoy/cmd/envoy-admin:envoy-admin_test
bash login-log/go8.sh 29 "$B" t29 msg29.txt files-p8s3.txt || exit 1
bash login-log/go8.sh 28 "$B" t28 msg-wip.txt files-p8s3.txt || exit 1
r() {
  bash login-log/run.sh "$1" "$(git -C w-lossj rev-parse refs/keep/login-log-$1)" "${@:2}"
  echo "== $1"
  grep -hE "^//.* (PASSED|FAILED|TIMEOUT|NO STATUS|FLAKY)|^ERROR|TEST_EXIT=" login-log/run-$1.console | sort -u | cut -c1-180
  grep -hE "^ *--- FAIL" login-log/run-$1.log | sort -u | cut -c1-200
}
r 29 $H $A //packages/envoy/internal/cipher/signinlog:signinlog_test //:gazelle_test //:changelog_fragments_test &
r 28 "--test-arg=-test.run=^(TestWithoutACipherTheHubsHalfAloneIsOut|TestAnEndTakesItsFlags)$" $H $A
wait
