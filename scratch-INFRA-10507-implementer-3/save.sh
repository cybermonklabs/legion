#!/usr/bin/env bash
set -euo pipefail
D=$TMPDIR/ds
W=/legion/workspaces/cybermonklabs/legion/infra-10507.daemon-step
B=scratch/INFRA-10507-implementer-3
export GIT_INDEX_FILE=$D/save.index
rm -f "$GIT_INDEX_FILE"
K=$(cat "$D/candidate.commit")
cd "$W"
git read-tree "$K"
put() { git update-index --add --cacheinfo "100644,$(git hash-object -w "$1"),$2"; }
for f in notes.md msg.txt files.txt body.md reply.md mkcommit.py surface.py surface.commits contrib.py rel.txt save.sh pod.sh launch.sh cluster-check.sh launch-check.sh merge.sh remote-red.log findings.py launch2.sh msg-findings.txt frag2.yaml quick.sh quick-launch.sh launch-full.sh launch-join.sh rejoin.sh go-join.sh cluster-check.tmpl sum.py join.py bodyedit.py; do
  [ ! -f "$D/$f" ] || put "$D/$f" "scratch-INFRA-10507-implementer-3/$f"
done
T=$(git write-tree)
C=$(git commit-tree "$T" -p "$K" -m "scratch: daemon-step as it stands, with the notes (INFRA-10507)")
git diff --name-status "$K" "$C"
git -c pack.threads=1 -c pack.windowMemory=32m -c pack.deltaCacheSize=8m push -q --force origin "$C:refs/heads/$B"
echo "local $C"
git ls-remote origin "refs/heads/$B"
