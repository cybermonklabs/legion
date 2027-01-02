#!/bin/bash
# migrations newer than main's baseline that stand in a head of over 100 files and not on main
G=/legion/repos/github.com/cybermonklabs/legion; D=/legion/scratch/tmp/rq; M=packages/envoy/internal/dispatch/store/migrations
N='refs_grammar_owe|block_grammar_owe|refs_decisions_forms|refs_store_forms|refs_result_forms|refs_one_source|refs_forms_owe'
awk -F'\t' '$5>100' $D/prs2.tsv > $D/big.tsv; wc -l < $D/big.tsv
git -C $G fetch -q --no-tags origin $(cut -f2 $D/big.tsv | sort -u) 2>&1 | tail -3
git -C $G ls-tree --name-only origin/main $M/ | sort > $D/main.migs
while IFS=$'\t' read -r n h b _; do
  git -C $G ls-tree --name-only $h $M/ 2>/dev/null | sort | comm -23 - $D/main.migs | awk -F/ '{split($NF,a,"_"); if (a[1]>20261229092756) print}' | while read -r p; do
    git -C $G show $h:$p | grep -qE "$N" && echo "#$n $b ${p##*/}"
  done
done < $D/big.tsv
echo done
