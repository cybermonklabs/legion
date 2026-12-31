#!/usr/bin/env bash
# people-lostown.sh: the lost-project change on a new join with main: both vets and its own tests
set -uo pipefail; bad=0
for tag in none testhooks; do f=(); [ $tag = none ] || f=(-tags $tag); go -C packages/envoy vet "${f[@]}" ./...; rc=$?; echo "LOSTOWN_VET_${tag}_EXIT $rc"; [ $rc = 0 ] || bad=1; done
bash wipcheck/people-final-own.sh; rc=$?; echo "LOSTOWN_TESTS_EXIT $rc"; [ $rc = 0 ] || bad=1
echo "LOSTOWN_EXIT $bad"; exit $bad
