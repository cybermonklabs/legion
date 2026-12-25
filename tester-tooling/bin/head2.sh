#!/usr/bin/env bash
# head2.sh HEAD BASE TAG: while cybermonklabs/legion#13661 is not in BASE, make BASE2 (BASE merged with #13661's
# approved head 2625d75c) and HEAD2 (HEAD merged with BASE2) with git merge-tree, push HEAD2 to a scratch branch, and
# run c-list's listing and inventory there with LEGION_BASE_SHA=BASE2 (Verification v25 and v26). Refuses a conflict.
set -u
R=/legion/workspaces/cybermonklabs/legion/infra-9444 H=$1 B=$2 TAG=$3
P=2625d75c26ba89c8f976b79b7ce7b69f994a2901
cd "$TMPDIR/tester9444" || exit 2
if git -C "$R" merge-base --is-ancestor $P "$B"; then echo "#13661 is in BASE: no HEAD2"; exit 0; fi
merge() { # merge A B MESSAGE
  local t; t=$(git -C "$R" merge-tree --write-tree "$1" "$2") || { echo "CONFLICT $3" >&2; exit 2; }
  git -C "$R" -c user.name=tester -c user.email=tester@invalid commit-tree "$t" -p "$1" -p "$2" -m "$3"
}
B2=$(merge "$B" $P "scratch: BASE with #13661's approved head (INFRA-9444 tester, never merge)") || exit 2
H2=$(merge "$H" "$B2" "scratch: HEAD with BASE2 (INFRA-9444 tester, never merge)") || exit 2
echo "BASE2 $B2 HEAD2 $H2" | tee "logs/$TAG-head2.shas"
git -C "$R" push origin "+$H2:refs/heads/scratch/INFRA-9444-tester-$TAG-head2" > "logs/push-$TAG-head2.log" 2>&1 || { tail -2 "logs/push-$TAG-head2.log"; exit 2; }
setsid nohup bin/shjob "$TAG-clist-head2" "$H2" 16Gi "echo $(base64 -w0 bin/clist-query.sh) | base64 -d > /tmp/clist.sh && bash /tmp/clist.sh $B2" > /dev/null 2>&1 &
