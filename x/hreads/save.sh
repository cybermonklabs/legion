#!/bin/bash
# save.sh : the scripts, label lists, heads and body texts of HumaReads on INFRA-10462/wip-humareads
cd /legion/scratch/tmp/i10462
export GIT_INDEX_FILE=/tmp/hreads/save.index; rm -f $GIT_INDEX_FILE
for f in x/hreads/*.py x/hreads/*.sh x/hreads/*.txt x/hreads/*.head x/hreads/L0 x/hreads/L1 x/hreads/t.* x/hreads/hr.0* x/hreads/s-own x/hreads/r-own x/hreads/sbs/* body/huma-shared.md body/schema-on-huma.md body/received-on-huma.md body/index-on-huma.md; do
  [ -f "$f" ] || continue
  git -C clone1 update-index --add --cacheinfo 100644,$(git -C clone1 hash-object -w "$PWD/$f"),"$f"
done
C=$(echo "wip: scripts and texts of the reads on Huma (INFRA-10462)" | git -C clone1 commit-tree $(git -C clone1 write-tree)); rm -f $GIT_INDEX_FILE; unset GIT_INDEX_FILE
[ ${#C} = 40 ] || { echo "REFUSED: no commit"; exit 1; }; git -C clone1 push --no-verify --force origin $C:refs/heads/INFRA-10462/wip-humareads 2>&1 | tail -1; echo "saved $C"
