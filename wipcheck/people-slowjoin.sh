#!/usr/bin/env bash
# people-slowjoin.sh BASE: the slow reads' repair on the cut: both vets, the packages that either touches, its planted faults, the base checks, Gazelle and the Bazel parts
set -uo pipefail; bad=0; C=./internal/cipher; E=//packages/envoy
for tag in none testhooks; do f=(); [ $tag = none ] || f=(-tags $tag); go -C packages/envoy vet "${f[@]}" ./...; rc=$?; echo "SLOWJOIN_VET_${tag}_EXIT $rc"; [ $rc = 0 ] || bad=1; done
go -C packages/envoy test -tags testhooks -count=1 -p 3 -timeout 25m $C/closer $C/ends $C/natscallout $C/sessionpath $C/sessionlist $C/logindb $C/oauth $C/oauthstore $C/store/... $C/config ./cmd/cipherd >/tmp/o.log 2>&1; rc=$?
grep -aE '^(ok|FAIL|panic)|--- FAIL|cannot find' /tmp/o.log | cut -c1-200; [ $rc = 0 ] || { bad=1; grep -aE '_test\.go:[0-9]+: |\.go:[0-9]+:[0-9]+: ' /tmp/o.log | cut -c1-500 | tail -60; }; echo "SLOWJOIN_TEST_EXIT $rc"
bash wipcheck/why.sh nats-sweep-batch-chosen-for-each-row nats-sweep-held-refresh-token-stays nats-sweep-kept-plan nats-sweep-waits-for-a-held-refresh-token nats-sweep-waits-for-a-held-row nats-session-list-sweep-waits-for-a-login nats-session-path-clean-up-keeps-its-plan nats-session-path-clean-up-takes-native nats-session-path-full-reads-allowed nats-session-path-number-changes-counted nats-session-path-replaced-session-read-with-all nats-session-path-successor-by-the-names-holder nats-session-path-successor-of-a-person-alone nats-session-path-successor-of-anybody nats-session-path-successor-passes-over-an-unknown-word nats-session-path-sweep-waits-for-a-login 2>&1 | cut -c1-600; [ ${PIPESTATUS[0]} = 0 ] || bad=1
bash wipcheck/people-migrations2.sh "$1" || bad=1
JOBS=3 bash wipcheck/people-inboxes-bazel.sh --gazelle //:gazelle_test //scripts:bun_test_semantic_line_breaks_guides //:changelog_fragments_test $E/scripts:airlock_mutants_apply_test $E/internal/cipher/sessionpath:all $E/internal/cipher/ends:all $E/internal/cipher/oauthstore:all || bad=1
echo "SLOWJOIN_EXIT $bad"; exit $bad
