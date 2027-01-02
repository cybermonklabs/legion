#!/usr/bin/env bash
# runs26.sh: part 4's commit 27 (the five points and the two rows) and its red counterpart 26, pushed and run
cd /legion/scratch/tmp/impl || exit 2
J=7b8776adce81b7cf0a75e456eb279f35a7f0c87c N=//packages/envoy/internal/cipher/natscallout:natscallout_test
bash login-log/go8.sh 27 $J t27 msg27.txt files-27.txt || exit 1
bash login-log/go8.sh 26 $J t26 msg-wip.txt files-26.txt || exit 1
r() {
  bash login-log/run.sh "$1" "$(git -C w-lossj rev-parse refs/keep/login-log-$1)" "${@:2}"
  echo "== $1"
  grep -hE "^//.* (PASSED|FAILED|TIMEOUT|NO STATUS|FLAKY)|^ERROR|TEST_EXIT=" login-log/run-$1.console | sort -u | cut -c1-180
  grep -hE "^ *--- FAIL" login-log/run-$1.log | sort -u | cut -c1-200
}
r 27 $N //packages/envoy/internal/cipher/signinlog:signinlog_test //packages/envoy/cmd/envoy-admin:envoy-admin_test \
  //packages/envoy/scripts:airlock_mutants_apply_test //:gazelle_test //:changelog_fragments_test &
r 26 "--test-arg=-test.run=^(TestTheHash|TestEachAnswerHasItsLine|TestEachLabelSays|TestASignedAnd|TestEachRightChanges)" $N
wait
