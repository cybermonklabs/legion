#!/usr/bin/env bash
# deliver.sh [go]: checks the four document parts at the head, then main; with "go" it pushes, sets the description and the label.
set -euo pipefail
cd /legion/scratch/tmp/edit-size.EMSQLO; unset GIT_INDEX_FILE GIT_NO_LAZY_FETCH
H=95fb237fba90d3483f9d7ae839fc6366c3204950; R=legion/INFRA-7364.edit-size; G="git -C push-clone.git"; total=0
for k in 0 1 2 3; do
  l=fix52-part-$k.log
  grep -q "$H" join50/command-fix52-part-$k.sh || { echo "part $k ran at another head"; exit 1; }
  t=$(tr -d '\026' < $l)
  s=$(grep -aoE 'STATUS [0-9]+' <<<"$t" | tail -1) || true
  [[ $s == 'STATUS 0' ]] || { echo "part $k: ${s:-no status yet}"; exit 1; }
  ! grep -aqE '^ *--- FAIL|^panic' <<<"$t" || { echo "part $k names a failed test"; exit 1; }
  n=$(awk '/^===== /{d=($2=="docs")} d&&/^passed: [0-9]+/{s+=$2} END{print s+0}' <<<"$t"); ((n > 0)) || { echo "part $k counted no test"; exit 1; }; echo "part $k passed $n"; total=$((total+n))
done
echo "total $total"
$G fetch -q origin main:refs/remotes/origin/main; m=$($G rev-parse origin/main)
$G merge-tree --write-tree $m $H >/dev/null || { echo "conflict with main at $m"; exit 1; }
echo "no conflict with main at $m"
[[ ${1:-} == go ]] || exit 0
$G -c pack.threads=1 -c pack.window=0 -c push.negotiate=true push origin $H:refs/heads/$R
printed=$(python3 -I -c "print(f'{$total:,}')"); grep -q TOTAL join52/docs-result.txt && sed -i "s/TOTAL/$printed/" join52/docs-result.txt
python3 -I join52/body.py; ! grep -n 'TOTAL\|@[A-Z]*@' join52/body-new.md
gh pr edit 17019 -R cybermonklabs/legion --body-file join52/body-new.md
gh pr edit 17019 -R cybermonklabs/legion --add-label full-ci
gh pr view 17019 -R cybermonklabs/legion --json headRefOid,labels,mergeable -q '[.headRefOid,.mergeable,([.labels[].name]|join(","))]|join(" ")'; date -u +%TZ
