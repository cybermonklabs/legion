#!/bin/bash
# savenotes.sh : the scripts, notes and drafts of this lane as one commit on INFRA-10462/wip-hdeploys
H=/legion/scratch/tmp/i10462/f/hdeploys; cd /legion/scratch/tmp/i10462/clone1 || exit 1
export GIT_INDEX_FILE=/tmp/hdeploys-notes.$$
for f in $(cd $H; ls *.sh *.py *.md *.txt *.yaml *.labels *.head *.sites *.patch sbs/* acts/* 2>/dev/null); do git update-index --add --cacheinfo 100644,$(git hash-object -w $H/$f),wip/hdeploys/$f; done
for b in deploys-on-huma acts-on-huma tests-mount-modules; do [ -f ../body/$b.md ] && git update-index --add --cacheinfo 100644,$(git hash-object -w ../body/$b.md),wip/hdeploys/body/$b.md; done
C=$(printf 'wip: notes and scripts of the deploys and acts (INFRA-10462)\n\nOmp-Session: 01a2c9fb-b466-73d9-a41e-8035ff8c9369\nLegion-Role: implementer\n' | git commit-tree $(git write-tree)); rm -f $GIT_INDEX_FILE; unset GIT_INDEX_FILE
echo "notes $C"; git push -q -f https://github.com/cybermonklabs/legion $C:refs/heads/INFRA-10462/wip-hdeploys; echo "push $?"
