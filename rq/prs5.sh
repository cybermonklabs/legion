#!/bin/bash
# prs4 again, only for heads over 100 files that no earlier pass read
G=/legion/repos/github.com/cybermonklabs/legion; D=/legion/scratch/tmp/rq; M=packages/envoy/internal/dispatch/store/migrations
N='refs_grammar_owe|block_grammar_owe|refs_decisions_forms|refs_store_forms|refs_result_forms|refs_one_source|refs_forms_owe'
[ -f $D/seen.heads ] || awk -F'\t' '$5>100{print $2}' $D/prs2.tsv | sort -u > $D/seen.heads
bash $D/prs2.sh || exit 1
awk -F'\t' '$5>100' $D/prs2.tsv | grep -vFf $D/seen.heads > $D/big5.tsv; echo "$(wc -l < $D/big5.tsv) heads over 100 files are new"
git -C $G fetch -q --no-tags origin $(cut -f2 $D/big5.tsv | sort -u) 2>&1 | tail -3
git -C $G ls-tree --name-only origin/main $M/ | sort > $D/main.migs
while IFS=$'\t' read -r n h b _; do
  git -C $G cat-file -e $h 2>/dev/null || { echo "#$n unread $b"; continue; }
  git -C $G ls-tree --name-only $h $M/ 2>/dev/null | sort | comm -23 - $D/main.migs | awk -F/ '{split($NF,a,"_"); if (a[1]>20261229092756) print}' | while read -r p; do
    git -C $G show $h:$p | grep -qE "$N" && echo "#$n $b ${p##*/}"
  done
  echo $h >> $D/seen.heads
done < $D/big5.tsv
echo done
