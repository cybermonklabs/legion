#!/usr/bin/env bash
# usage: run7.sh   c-values-kept at c6726dfa beside v102.7.1 and v91.0.0: two jobs of the kit, then two of the servers
cd /legion/scratch/tmp/t4; H=c6726dfa0ea303c5b6a6ada06785879c6e6855a5; O=/legion/scratch/tmp/t4/head7; W=$(head -1 $O/whole.commit)
go() { # log name, arguments
  local n=$1 c; shift
  for try in 1 2 3; do "$LEGION_REMOTE_TEST" "$@" --owner engineering --project infra --out $O/$n.log --tail 6; c=$?; echo "EXIT $n $c"; [ $c = 70 ] || break; sleep 30; done; }
T='-test.run=^(TestThePreviousReleaseServesTheSchemaOfThisTree|TestAReadOnlyPersonalTokenWritesThroughNeitherBuild|TestZZTesterARunningServerSurvivesTheJournalMigrations)$'
servers() { go servers-$1 --ref $W --two-builds-previous legion-envoy-$1 --bazel //packages/envoy/cmd/dispatch:zz_tester_check_journal_test --bazel //packages/envoy/cmd/dispatch:dispatch_twobuild_previous_test --test-arg "$T" --title "INFRA-10507 check-journal tester: whole servers, schema and token beside $1, on c6726dfa"; }
set_() { go $1 --ref $H --sh "$(cat next1027/$1.sh)" --title "INFRA-10507 check-journal tester: $2, at c6726dfa"; }
# Packing the source for a job takes the pod's memory for some minutes, so two start at a time.
set_ set-a "a frozen process, the way back, writes during the copy, budgets" &
sleep 60; set_ set-b "drivers beside v102.7.1 and v91.0.0" &
sleep 540; servers v102.7.1 &
sleep 60; servers v91.0.0 &
wait
