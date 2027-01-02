#!/bin/bash
# save.sh: commit the scratch files to INFRA-10516/scratch-talks-drafts, and the worktree's own state too
set -e
cd /legion/workspaces/cybermonklabs/legion/infra-10516.talks
export GIT_INDEX_FILE=/legion/scratch/tmp/talks/.idx; rm -f $GIT_INDEX_FILE
for f in $(cd /legion/scratch/tmp/talks && find patch trial mute m plan prod $(ls *.sh *.msg *.py) run.sh remote.sh save.sh member3.sh landing2.sh two-runs.sh full.sh gen.sh newreds.sh reasons.sh plan.txt pr-body.md body-all.md -type f | sort -u); do
  h=$(git hash-object -w /legion/scratch/tmp/talks/$f); git update-index --add --cacheinfo 100644,$h,talks-drafts/$f
done
t=$(git write-tree)
p=$(git ls-remote origin refs/heads/INFRA-10516/scratch-talks-drafts | cut -f1)
[ -n "$p" ] && git fetch -q origin "$p"
c=$(printf 'Scripts and drafts of the task talks, not for the pull request\n\nOmp-Session: 01a2d4f8-22db-729e-ae87-f78dd9d1dcfa\nLegion-Role: implementer\n' | git commit-tree $t ${p:+-p $p})
unset GIT_INDEX_FILE
git push origin $c:refs/heads/INFRA-10516/scratch-talks-drafts
