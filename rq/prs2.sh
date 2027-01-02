#!/bin/bash
# open pull requests that touch packages/envoy or the e2e reset, then the names of this change in each one's own diff
G=/legion/repos/github.com/cybermonklabs/legion; D=/legion/scratch/tmp/rq
N='refs_grammar_ow|block_grammar_ow|refs_decisions_forms|refs_store_forms|refs_result_forms|refs_one_source|refs_forms_ow|RefsFormsOwed|RefsGrammarOwed|BlockGrammarOwed|OneSource(Owed|Seed)|OweBlockGrammar|SettlingGrammar|ReconcileRefsForms|refs-forms'
cur=null; : > $D/prs2.tsv
while :; do
  if [ "$cur" = null ]; then a=(); else a=(-F c="$cur"); fi
  r=$(gh api graphql -f query='query($c:String){repository(owner:"cybermonklabs",name:"legion"){pullRequests(states:OPEN,first:50,after:$c){pageInfo{hasNextPage endCursor} nodes{number headRefOid headRefName isDraft files(first:100){totalCount nodes{path}}}}}}' "${a[@]}") || exit 1
  jq -r '.data.repository.pullRequests.nodes[]|select(.files.totalCount>100 or any(.files.nodes[]; .path|test("^packages/(envoy|dispatch/e2e)/")))|[.number,.headRefOid,.headRefName,.isDraft,.files.totalCount]|@tsv' <<<"$r" >> $D/prs2.tsv
  [ "$(jq -r .data.repository.pullRequests.pageInfo.hasNextPage <<<"$r")" = true ] || break
  cur=$(jq -r .data.repository.pullRequests.pageInfo.endCursor <<<"$r")
done
echo "$(wc -l < $D/prs2.tsv) open pull requests touch packages/envoy or the e2e files"
