#!/usr/bin/env bash
# people-cutafter-tests.sh: both vets of the module, the package tests that the follow-up touches in both build modes, then the planted faults outside the closer that it adds or whose tests it changes
set -uo pipefail; bad=0
for tag in none testhooks; do f=(); [ $tag = none ] || f=(-tags $tag); go -C packages/envoy vet "${f[@]}" ./...; rc=$?; echo "CUTAFTER_VET_${tag}_EXIT $rc"; [ $rc = 0 ] || bad=1; done
for tag in none testhooks; do f=(); [ $tag = none ] || f=(-tags $tag); go -C packages/envoy test "${f[@]}" -count=1 -timeout 20m ./internal/cipher/ends ./internal/cipher/api ./internal/holdrecord ./cmd/cipher-refgen >/tmp/p.log 2>&1; rc=$?; grep -aE '^(ok|FAIL|panic|---)|^ +--- FAIL|_test\.go:[0-9]+: |^#|\.go:[0-9]+:[0-9]+:' /tmp/p.log | cut -c1-300 | head -40; echo "CUTAFTER_PACKAGES_${tag}_EXIT $rc"; [ $rc = 0 ] || bad=1; done
bash wipcheck/why.sh nats-cut-sweep-waits-for-a-locked-row nats-cut-operators-client-lacks-service-ended nats-cut-row-closes-at-the-logins-end nats-cut-silent-server-counts-as-done nats-session-list-look-silent-server-answers nats-cut-sign-in-waits-for-the-row; rc=$?; echo "CUTAFTER_FAULTS_EXIT $rc"; [ $rc = 0 ] || bad=1
echo "CUTAFTER_TESTS_EXIT $bad"; exit $bad
