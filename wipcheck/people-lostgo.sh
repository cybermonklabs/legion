#!/usr/bin/env bash
# people-lostgo.sh: the lost-project change at its final head: both vets, its own tests, and the planted faults that had no result yet
set -uo pipefail; bad=0
for tag in none testhooks; do f=(); [ $tag = none ] || f=(-tags $tag); go -C packages/envoy vet "${f[@]}" ./...; rc=$?; echo "LOSTGO_VET_${tag}_EXIT $rc"; [ $rc = 0 ] || bad=1; done
bash wipcheck/people-final-own.sh; rc=$?; echo "LOSTGO_OWN_EXIT $rc"; [ $rc = 0 ] || bad=1
bash wipcheck/people-final-lostfaults.sh later-use-of-a-lost-list-is-one-without-a-list blocked-by-skips-a-lost-token create-skips-a-lost-token create-v1-without-its-hook create-v2-without-its-hook dispatch-asks-for-the-effective-projects parent-skips-a-lost-token principal-forgets-the-loss-at-the-listener result-check-skips-a-lost-token retraction-skips-a-lost-token sockets-compare-nothing; rc=$?; echo "LOSTGO_FAULTS_EXIT $rc"; [ $rc = 0 ] || bad=1
echo "LOSTGO_EXIT $bad"; exit $bad
