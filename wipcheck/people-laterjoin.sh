#!/usr/bin/env bash
# people-laterjoin.sh BASE FAULT...: the second slow-reads change on the cut: both vets, the packages it touches, its planted faults and those cut again, the base checks, Gazelle and the Bazel parts
set -uo pipefail; bad=0; C=./internal/cipher; E=//packages/envoy; base=$1; shift
for tag in none testhooks; do f=(); [ $tag = none ] || f=(-tags $tag); go -C packages/envoy vet "${f[@]}" ./...; rc=$?; echo "LATER_VET_${tag}_EXIT $rc"; [ $rc = 0 ] || bad=1; done
go -C packages/envoy test -tags testhooks -count=1 -p 3 -timeout 25m $C/logindb $C/ends $C/closer $C/sessionpath $C/sessionlist $C/oauthstore $C/oauth $C/api $C/natscallout $C/store/... ./cmd/cipherd >/tmp/o.log 2>&1; rc=$?
grep -aE '^(ok|FAIL|panic)|--- FAIL|cannot find' /tmp/o.log | cut -c1-200; [ $rc = 0 ] || { bad=1; grep -aE '_test\.go:[0-9]+: |\.go:[0-9]+:[0-9]+: ' /tmp/o.log | cut -c1-500 | tail -60; }; echo "LATER_TEST_EXIT $rc"
bash wipcheck/why.sh "$@" 2>&1 | cut -c1-500; [ ${PIPESTATUS[0]} = 0 ] || bad=1
bash wipcheck/people-migrations2.sh "$base" || bad=1
JOBS=3 bash wipcheck/people-inboxes-bazel.sh --gazelle //:gazelle_test //scripts:bun_test_semantic_line_breaks_guides //:changelog_fragments_test $E/scripts:airlock_mutants_apply_test $E/internal/cipher/logindb:all $E/internal/cipher/ends:all $E/internal/cipher/sessionpath:all $E/internal/cipher/oauthstore:all || bad=1
echo "LATER_EXIT $bad"; exit $bad
