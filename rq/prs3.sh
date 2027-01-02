#!/bin/bash
# the names of this change in each Dispatch migration that an open pull request adds
G=/legion/repos/github.com/cybermonklabs/legion; D=/legion/scratch/tmp/rq
N='refs_grammar_owe|block_grammar_owe|refs_decisions_forms|refs_store_forms|refs_result_forms|refs_one_source|refs_forms_owe'
cur=null; : > $D/prs3.tsv
while :; do
  if [ "$cur" = null ]; then a=(); else a=(-F c="$cur"); fi
  r=$(gh api graphql -f query='query($c:String){repository(owner:"cybermonklabs",name:"legion"){pullRequests(states:OPEN,first:50,after:$c){pageInfo{hasNextPage endCursor} nodes{number headRefOid headRefName isDraft files(first:100){totalCount nodes{path changeType}}}}}}' "${a[@]}") || exit 1
  jq -r '.data.repository.pullRequests.nodes[] as $p|$p.files.nodes[]|select(.changeType=="ADDED" and (.path|test("dispatch/store/migrations/.*\\.sql$")))|[$p.number,$p.headRefOid,$p.headRefName,.path]|@tsv' <<<"$r" >> $D/prs3.tsv
  jq -r '.data.repository.pullRequests.nodes[]|select(.files.totalCount>100)|"over 100 files: #\(.number) \(.headRefName)"' <<<"$r"
  [ "$(jq -r .data.repository.pullRequests.pageInfo.hasNextPage <<<"$r")" = true ] || break
  cur=$(jq -r .data.repository.pullRequests.pageInfo.endCursor <<<"$r")
done
echo "$(cut -f1 $D/prs3.tsv | sort -u | wc -l) pull requests add $(wc -l < $D/prs3.tsv) migration files"
git -C $G fetch -q --no-tags origin $(cut -f2 $D/prs3.tsv | sort -u) 2>&1 | tail -3
while IFS=$'\t' read -r n h b p; do
  t=$(git -C $G show $h:$p 2>/dev/null) || { echo "#$n unread $p"; continue; }
  grep -qE "$N" <<<"$t" && echo "#$n $b ${p##*/}: $(grep -oE "$N[a-z_]*" <<<"$t" | sort | uniq -c | tr '\n' ';')"
done < $D/prs3.tsv
echo done
