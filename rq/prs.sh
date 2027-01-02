#!/bin/bash
# names of this change in the open pull requests' own diffs of packages/envoy
G=/legion/repos/github.com/cybermonklabs/legion
N='refs_grammar_ow|block_grammar_ow|refs_decisions_forms|refs_store_forms|refs_result_forms|refs_one_source|refs_forms_ow|RefsFormsOwed|RefsGrammarOwed|BlockGrammarOwed|OneSource(Owed|Seed)|OweBlockGrammar|SettlingGrammar|ReconcileRefsForms|refs-forms'
cur=null
: > /legion/scratch/tmp/rq/prs.tsv
while :; do
  r=$(gh api graphql -f query='query($c:String){repository(owner:"cybermonklabs",name:"legion"){pullRequests(states:OPEN,first:100,after:$c){pageInfo{hasNextPage endCursor} nodes{number headRefOid headRefName isDraft}}}}' -F c="$cur") || exit 1
  jq -r '.data.repository.pullRequests.nodes[]|[.number,.headRefOid,.headRefName,.isDraft]|@tsv' <<<"$r" >> /legion/scratch/tmp/rq/prs.tsv
  [ "$(jq -r .data.repository.pullRequests.pageInfo.hasNextPage <<<"$r")" = true ] || break
  cur=$(jq -r .data.repository.pullRequests.pageInfo.endCursor <<<"$r")
done
wc -l < /legion/scratch/tmp/rq/prs.tsv
git -C $G fetch -q origin main $(cut -f2 /legion/scratch/tmp/rq/prs.tsv) --no-tags 2>&1 | tail -3
while IFS=$'\t' read -r n h b d; do
  [ "$b" = legion/INFRA-10507.ref-queues ] && continue
  base=$(git -C $G merge-base origin/main $h 2>/dev/null) || { echo "$n no base"; continue; }
  git -C $G diff --name-only $base $h -- packages/envoy | grep -q . || continue
  hits=$(git -C $G diff -U0 $base $h -- packages/envoy packages/dispatch/e2e | grep -E '^[+]' | grep -cE "$N")
  [ "$hits" -gt 0 ] && echo "$n $b draft=$d hits=$hits"
done < /legion/scratch/tmp/rq/prs.tsv
echo done
