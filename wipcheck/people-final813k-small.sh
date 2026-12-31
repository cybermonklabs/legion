#!/usr/bin/env bash
# people-final813k-small.sh: both vets of both modules, and the packages whose lines the join solved by hand; then the faults that were anchored anew
set -uo pipefail; export GOMAXPROCS=12; bad=0; C=./internal/cipher
for m in packages/envoy packages/envoy/infra; do for tag in none testhooks; do f=(); [ $tag = none ] || f=(-tags $tag); go -C $m vet "${f[@]}" ./... >/tmp/v.log 2>&1; rc=$?; echo "K_VET_EXIT $rc $m $tag"; [ $rc = 0 ] || { bad=1; grep -aE '^#|\.go:[0-9]+' /tmp/v.log | cut -c1-300 | head -30; }; done; done
go -C packages/envoy test -tags testhooks -count=1 -p 4 -timeout 28m $C/closer $C/projectaccess/... ./internal/login/... $C/natscallout >/tmp/o.log 2>&1; rc=$?; grep -aE '^(ok|FAIL|panic)|--- FAIL|cannot find' /tmp/o.log | cut -c1-200
[ $rc = 0 ] || { bad=1; grep -aE '_test\.go:[0-9]+: |\.go:[0-9]+:[0-9]+: ' /tmp/o.log | cut -c1-500 | tail -60; }; echo "K_TEST_EXIT $rc"
bash wipcheck/why.sh nats-closer-client-name-as-user nats-closer-younger-cut nats-cut-predicate-client-name nats-cut-predicate-ignores-age nats-closer-level-tag-as-a-label nats-closer-unfinished-sign-in-cut nats-people-only-the-first-tag-is-read; rc=$?; echo "K_FAULTS_EXIT $rc"; [ $rc = 0 ] || bad=1
echo "K_EXIT $bad"; exit $bad
