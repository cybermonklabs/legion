#!/usr/bin/env bash
# people-keptb-all.sh: vet in both build modes, every package that the change reaches, and the ends package of another pull request
bash wipcheck/people-sweep-vet.sh; a=$?
bash wipcheck/people-sweep-packages.sh; b=$?
bash wipcheck/people-keptb-ends.sh; c=$?
echo "KEPTB_ALL_EXIT vet $a packages $b ends $c"; exit $((a+b+c))
