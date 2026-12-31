#!/usr/bin/env bash
# people-cutafter-last.sh: both vets of the module, then the live parts of the cut on four processors, first as Bazel runs them, then as people-cutfix-parts.sh measured them before
set -uo pipefail; bad=0
for tag in none testhooks; do f=(); [ $tag = none ] || f=(-tags $tag); go -C packages/envoy vet "${f[@]}" ./...; rc=$?; echo "CUTAFTER_VET_${tag}_EXIT $rc"; [ $rc = 0 ] || bad=1; done
bash wipcheck/people-cutafter-times.sh || bad=1
bash wipcheck/people-cutfix-parts.sh >/tmp/parts.txt 2>&1 || bad=1; grep -aE '^PART|CUTFIX_PARTS_EXIT|--- FAIL' /tmp/parts.txt
echo "CUTAFTER_LAST_EXIT $bad"; exit $bad
