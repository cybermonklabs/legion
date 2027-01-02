#!/usr/bin/env bash
# usage: push-scratch.sh   pushes the kit, scripts and notes of INFRA-10507's tester-4 to scratch/INFRA-10507-tester-4
set -euo pipefail
cd /legion/scratch/tmp/t4; I=$(mktemp -u "$PWD/scratch-index.XXXX"); B=scratch/INFRA-10507-tester-4
export GIT_DIR=/legion/repos/github.com/cybermonklabs/legion/.git GIT_INDEX_FILE=$I
trap 'rm -f "$I"' EXIT
for f in state.md evidence.md make-scripts.py new-statements.py read-cases.py nine.md compare-decls.py clash.py run7.sh run8.sh launch.sh push-scratch.sh kit/*.go kit/*.py kit/whole/* head3/result/*.txt head7/result/*.txt head8/review/question.md head8/result/*.txt numbers.py head9/result/*.txt head9/review/question.md next-real/gaps.sh next-prod/production.sh releases.py funcs.py writers.py head9/review/lease-source.txt head9/review/releases.txt; do
  [ -f "$f" ] && git update-index --add --cacheinfo "100644,$(git hash-object -w "$f"),tester-4/$f"
done
c=$(git commit-tree "$(git write-tree)" -m "scratch: test kit and notes of INFRA-10507's tester-4, not for merge")
git push -f origin "$c:refs/heads/$B" 2>&1 | tail -3
echo "$c $(git ls-tree -r --name-only "$c" | wc -l) files"
