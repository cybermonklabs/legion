#!/usr/bin/env bash
# people-cutlast.sh BASE: the cut on the newest main, once more where both changed the same packages: vet, the grants, the layout, the credentials, the topology and the cut itself, then the checks against the base, Gazelle and the cut's live parts
set -uo pipefail; bad=0; C=./internal/cipher; E=//packages/envoy
go -C packages/envoy vet ./... ; rc=$?; echo "CUTLAST_VET_EXIT $rc"; [ $rc = 0 ] || bad=1
go -C packages/envoy vet -tags testhooks ./... ; rc=$?; echo "CUTLAST_VETHOOKS_EXIT $rc"; [ $rc = 0 ] || bad=1
go -C packages/envoy test -tags testhooks -count=1 -p 3 -timeout 25m ./natsgrant/... ./natslayout/... ./natscred/... ./natslevel/... ./topology/... ./internal/topology/... ./internal/testnats/... $C/closer $C/ends $C/natscallout $C/config $C/verify ./cmd/cipher-refgen/... >/tmp/o.log 2>&1; rc=$?
grep -aE '^(ok|FAIL|panic)|--- FAIL|cannot find' /tmp/o.log | cut -c1-200; [ $rc = 0 ] || { bad=1; grep -aE '_test\.go:[0-9]+: |\.go:[0-9]+:[0-9]+: ' /tmp/o.log | cut -c1-500 | tail -60; }; echo "CUTLAST_TEST_EXIT $rc"
bash wipcheck/people-migrations2.sh "$1" || bad=1
JOBS=3 bash wipcheck/people-inboxes-bazel.sh --gazelle //:gazelle_test //scripts:bun_test_semantic_line_breaks_guides //:changelog_fragments_test //docs/site:broker_refusals_test $E/scripts:airlock_mutants_apply_test $E/cmd/cipherd:cipherd_connection_cut_test $E/cmd/cipherd:cipherd_frozen_server_test $E/cmd/cipherd:cipherd_list_look_test || bad=1
echo "CUTLAST_EXIT $bad"; exit $bad
