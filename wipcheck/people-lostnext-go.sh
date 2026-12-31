#!/usr/bin/env bash
# people-lostnext-go.sh: both vets, then the own tests and the planted faults of the follow-up to the lost projects
bad=0
for tag in none testhooks "testhooks multiprocess"; do f=(); [ "$tag" = none ] || f=(-tags "$tag"); go -C packages/envoy vet "${f[@]}" ./... 2>&1 | tail -20; rc=${PIPESTATUS[0]}; echo "NEXT_VET_${tag// /_}_EXIT $rc"; [ $rc = 0 ] || bad=1; done
bash wipcheck/people-lostnext-own.sh; rc=$?; echo "NEXT_OWN_EXIT $rc"; [ $rc = 0 ] || bad=1
bash wipcheck/people-lostnext-faults.sh; rc=$?; echo "NEXT_FAULTS_EXIT $rc"; [ $rc = 0 ] || bad=1
bash wipcheck/people-lostnext-plan.sh; rc=$?; echo "NEXT_PLAN_EXIT $rc"; [ $rc = 0 ] || bad=1
bash wipcheck/people-lostnext-census.sh || bad=1
echo "NEXT_GO_EXIT $bad"; exit $bad
