#!/usr/bin/env bash
# people-cutnext-go.sh BASE: the cut on the newest main: vet in both build modes, the checks against the base, and the tests of what the join reaches, but for cmd/cipherd, which the Bazel run has
set -uo pipefail; bad=0; C=./internal/cipher
bash wipcheck/people-cutpause-vet.sh "$1" || bad=1
go -C packages/envoy test -tags testhooks -count=1 -p 3 -timeout 28m $C/closer $C/natscallout $C/api $C/ends $C/oauth $C/oauthstore $C/oauthwire $C/dispatchread $C/sessionpath $C/sessionlist $C/projectaccess $C/logindb $C/store/... ./natslevel/... ./internal/holdrecord/... ./internal/testnats ./cmd/cipher-refgen/... ./infra/cmd/envoy-infra/... >/tmp/o.log 2>&1; rc=$?
grep -aE '^(ok|FAIL|panic)|--- FAIL|no test files|cannot find' /tmp/o.log | cut -c1-200; [ $rc = 0 ] || { bad=1; grep -aE '_test\.go:[0-9]+: |\.go:[0-9]+:[0-9]+: ' /tmp/o.log | cut -c1-500 | tail -60; }; echo "CUTNEXT_TEST_EXIT $rc"
echo "CUTNEXT_GO_EXIT $bad"; exit $bad
