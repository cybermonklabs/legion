#!/usr/bin/env bash
set -euo pipefail
T=/legion/scratch/tmp/tester; W=/legion/workspaces/cybermonklabs/legion/infra-8612
D=/legion/scratch/tmp/infra8612.qSP3vY/merge
S=3839f076ab24def94fe021542492fc371b8d5547; B=scratch/INFRA-8612-tester-pod-trial
IMG=ghcr.io/cybermonklabs/legion-worker@sha256:1ccf222cdd575056029f9478478efd2aaac935595c6cbe3aeef68aa73f6cf475
TR=$'Legion-Role: tester\nOmp-Session: 01a2bbc0-4be7-7b53-8a6f-e776d3cfb65d'
git -C $W cat-file -e origin/main || true
export GIT_INDEX_FILE=$T/trial.index; rm -f "$GIT_INDEX_FILE"
git -C $W read-tree $S
G=$(git -C $W rev-parse --absolute-git-dir)
(cd $D && git --git-dir="$G" --work-tree="$D" add -A -- ':(glob)scripts/e2e/**/host-records*')
tree=$(git -C $W write-tree); echo "driver files changed against the snapshot:"; git -C $W diff --stat $S $tree | tail -12
C1=$(git -C $W commit-tree $tree -p $S -m "test(e2e): the newest driver on the joined snapshot, for a trial of the pod schedules (INFRA-8612 tester, scratch)"$'\n\n'"$TR")
python3 - "$C1" "$B" "$IMG" <<'P'
import sys,re
c,b,img=sys.argv[1:]; s=open('/legion/scratch/tmp/tester/pod.yaml').read()
s=s.replace('988ba57919610cf47144b3caa79e7ba6a484cac6',c).replace('scratch/INFRA-8612-tester-pod-988ba579',b).replace('name: Early Claude pod conformance','name: Tester pod trial',1)
a='for selection in '; i=s.index(a); j=s.index('; do',i)
s=s[:i]+a+' '.join('"%s"'%x for x in ['lost-record --schedule old-pod-saves','handled --schedule message-kinds','handled --schedule side-question','handled --schedule nats-restore',f'upgrade --schedule cut-command --base-image {img}',f'lost-record --schedule unseen-post --base-image {img}','handled --schedule answer-behind-a-proxy'])+s[j:]
s=s.replace('name=${words[0]}','name=${words[2]}')
s=s.replace('grep -E "^(PASS|FAIL) " "$log" || tail -n 40 "$log"','grep -E "^(PASS|FAIL|REFUSED) " "$log" || tail -n 60 "$log"')
open('/legion/scratch/tmp/tester/trial.yaml','w').write(s)
P
grep -n 'words\|for selection' trial.yaml | cut -c1-200
bl=$(git -C $W hash-object -w $T/trial.yaml)
git -C $W update-index --add --cacheinfo 100644,$bl,.github/workflows/host-records-early-kind.yaml
C2=$(git -C $W commit-tree $(git -C $W write-tree) -p $C1 -m "ci(e2e): run seven pod schedules once, as a trial (INFRA-8612 tester, scratch)"$'\n\n'"$TR")
unset GIT_INDEX_FILE; echo "$C1 $C2" | tee $T/trial-refs
git -C $W push origin "$C2:refs/heads/$B" 2>&1 | tail -3; date -u +%T
