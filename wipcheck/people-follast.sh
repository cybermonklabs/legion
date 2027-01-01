#!/usr/bin/env bash
# people-follast.sh BASE: the follower on the cut's pushed head and the newest main: vet, what main brought there with those that call it, the list, the sign-in and the cut, then the checks against the base, Gazelle, the guides and the live parts
set -uo pipefail; bad=0; C=./internal/cipher; E=//packages/envoy
for tag in none testhooks; do f=(); [ $tag = none ] || f=(-tags $tag); go -C packages/envoy vet "${f[@]}" ./...; rc=$?; echo "FOLLAST_VET_${tag}_EXIT $rc"; [ $rc = 0 ] || bad=1; done
go -C packages/envoy test -tags testhooks -count=1 -p 3 -timeout 25m ./natsgrant/... ./natslayout/... ./natscred/... ./natslevel/... ./topology/... ./internal/topology/... ./internal/testnats/... ./internal/login/... ./internal/redirects/... $C/closer $C/ends $C/natscallout $C/config $C/projectaccess $C/dispatchread $C/sessionpath $C/sessionlist $C/logindb $C/oauth $C/requests $C/wake ./cmd/cipher-refgen/... >/tmp/o.log 2>&1; rc=$?
grep -aE '^(ok|FAIL|panic)|--- FAIL|cannot find' /tmp/o.log | cut -c1-200; [ $rc = 0 ] || { bad=1; grep -aE '_test\.go:[0-9]+: |\.go:[0-9]+:[0-9]+: ' /tmp/o.log | cut -c1-500 | tail -60; }; echo "FOLLAST_TEST_EXIT $rc"
bash wipcheck/people-migrations2.sh "$1" || bad=1
JOBS=3 bash wipcheck/people-inboxes-bazel.sh --gazelle //:gazelle_test //scripts:bun_test_semantic_line_breaks_guides //:changelog_fragments_test //docs/site:broker_refusals_test $E/scripts:airlock_mutants_apply_test $E/cmd/cipherd:all || bad=1
echo "FOLLAST_EXIT $bad"; exit $bad
