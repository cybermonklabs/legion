#!/usr/bin/env bash
# people-cutpause-vet.sh BASE: vet of the module in both build modes on the joined tree, then the checks against the base
set -uo pipefail; bad=0
for tag in none testhooks; do f=(); [ $tag = none ] || f=(-tags $tag); go -C packages/envoy vet "${f[@]}" ./...; rc=$?; echo "CUTPAUSE_VET_${tag}_EXIT $rc"; [ $rc = 0 ] || bad=1; done
bash wipcheck/people-migrations2.sh "$1" || bad=1
echo "CUTPAUSE_JOIN_EXIT $bad"; exit $bad
