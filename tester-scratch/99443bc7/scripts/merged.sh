#!/usr/bin/env bash
# merged.sh <full sha> <ref> <full merge base with main> [changed tests pkg:Test,...]: at the head that merges main into 0fcddb6c: show what the merge settled by hand, compare the controls, check out, stage every case group and main's other outbox tests, launch pos, base, labels and twobuild, then the roles drive in the pod.
set -euo pipefail
N=$(cat /legion/scratch/tmp/infra9586-tester-current); H=$1 R=$2 B=$3 CH=${4:-}; S=${H:0:8}; cd $N; P=0fcddb6cfb46a9d3945d0e2859c485d53fb475a3; J=$N/jobs
U=$(git --no-optional-locks -C "$LEGION_WORKSPACE" remote get-url origin)
git -C $N/clone fetch -q "$U" "+$R:refs/tester/merged" +refs/heads/main:refs/tester/main; [ "$(git -C $N/clone rev-parse refs/tester/merged)" = "$H" ] || { echo "$R is not $H"; exit 2; }
git -C $N/clone merge-base --is-ancestor $P $H && echo "contains 0fcddb6c"; [ "$(git -C $N/clone merge-base $H refs/tester/main)" = "$B" ] && echo "merge base ${B:0:8}"
git -C $N/clone log --oneline --first-parent $P..$H | cat
for m in $(git -C $N/clone rev-list --first-parent $P..$H); do echo "== by hand in ${m:0:8}"; git -C $N/clone show --remerge-diff --format= $m | tee -a $N/diffs/byhand-$S.diff | cut -c1-170 | head -150; done
echo "== controls"; python3 $N/cmpfuncs.py $N/clone $P $H $N/mut-0fcddb6c | cut -c1-900
for w in clone2 clone; do [ -z "$(git -C $N/$w status --short)" ]; git -C $N/$w checkout -q --detach $H; done
bash $J/stage-merged.sh $H $B "" "$CH"; T=$(git -C $N/clone2 rev-parse "$H^{tree}")
python3 - $J/0fcddb6c/plan-base.json $J/$S/plan-base.json $H $T <<'PY'
import json,sys
a,b,h,t=sys.argv[1:]; p=json.load(open(a)); p.update(head=h,tree=t); p['positive']+=json.load(open(a.rsplit('/',2)[0]+'/extra-positive.json')); json.dump(p,open(b,'w'),indent=1)
PY
o=infra/INFRA-9586/tester-$S/plan-base.json; gcloud storage cp -q $J/$S/plan-base.json gs://theorem-build-io/in/$o >/dev/null 2>&1; g=$(gcloud storage objects describe gs://theorem-build-io/in/$o --format='value(generation)')
read -r I L M < $J/$S/inputs-pos; printf '%s %s %s\n' "$I" "$o#$g@$(sha256sum $J/$S/plan-base.json | cut -d' ' -f1)" "$M" > $J/$S/inputs-base
BASE_SHA=$B bash $N/launch-seq45.sh $H pos base labels twobuild & W=$!
mkdir -p $N/pod-$S; sed "s#pod-c3bfefb3#pod-$S#" $N/pod-roles2.sh > $N/pod-roles-$S.sh; bash $N/detached.sh $N/pod-roles-$S.sh $N/pod-roles-$S.out || true; grep -vE '^go: downloading|^NOTICE|Failed to connect|Killed ' $N/pod-$S/drive-roles2.out | cut -c1-260
git -C $N/clone worktree remove --force $N/mainwt 2>/dev/null || true; git -C $N/clone worktree add -q --detach $N/mainwt $B; bash $N/detached.sh $N/pod-listener.sh $N/pod-listener-$S.out || true; cut -c1-260 $N/pod-listener-$S.out
wait $W; for p in pos base; do echo "== $p"; grep -hE '^(OK|BAD)|^ |ORDER JOB|stored as gs' $N/logs/order-$S-$p.log | cut -c1-330; done
echo "== labels"; grep -hE 'tester: |^LABELS|stored as gs' $N/logs/labels-$S.log | cut -c1-200; echo "== twobuild"; grep -hE '^(TWO|want once)|stored as gs' $N/logs/twobuild-$S.log | cut -c1-200; echo MERGED DONE
