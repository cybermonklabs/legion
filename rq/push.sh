#!/bin/bash
# push.sh: push the finished commits below the working copy to the scratch ref, fast-forward only
set -e
W=/legion/workspaces/cybermonklabs/legion/infra-10507.ref-queues; G=/legion/repos/github.com/cybermonklabs/legion
R=legion/INFRA-10507.ref-queues-scratch-2
[ "$(jj -R $W log -r @ --no-graph -T empty)" = true ] || { echo "the working copy holds edits: commit them first"; exit 4; }
[ -z "$(jj -R $W --ignore-working-copy log -r 'main@origin..@- & conflicts()' --no-graph -T 'commit_id.short()')" ] || { echo "a commit holds a conflict"; exit 5; }
C=$(jj -R $W --ignore-working-copy log -r @- --no-graph -T commit_id)
git -C $G push origin $C:refs/heads/$R 2>&1 | tail -3
[ "$(git -C $G ls-remote origin refs/heads/$R | cut -f1)" = "$C" ] || { echo "origin does not hold $C"; exit 6; }
echo $C > /legion/scratch/tmp/rq/head; echo head $C
