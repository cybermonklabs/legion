#!/usr/bin/env bash
# Scratch: capture the REST jobs and the GraphQL steps of each fixture run (plan W2's commands).
set -uo pipefail
d=$(dirname "$0")
q1='query($id: ID!) { node(id: $id) { ... on WorkflowRun { databaseId runNumber checkSuite { checkRuns(first: 100, filterBy: {checkType: ALL}) { pageInfo { hasNextPage endCursor } nodes { name databaseId steps(first: 100) { nodes { number name status conclusion startedAt completedAt } } } } } } } }'
q2='query($id: ID!, $after: String!) { node(id: $id) { ... on WorkflowRun { databaseId runNumber checkSuite { checkRuns(first: 100, after: $after, filterBy: {checkType: ALL}) { pageInfo { hasNextPage endCursor } nodes { name databaseId steps(first: 100) { nodes { number name status conclusion startedAt completedAt } } } } } } } }'
for r in "$@"; do
  per=100
  [ "$r" = 47336879925 ] && per=30
  gh api --paginate "repos/cybermonklabs/legion/actions/runs/$r/jobs?filter=all&per_page=$per" > "$d/jobs-$r.raw" || echo "jobs FAIL $r"
  id=$(jq -r .node_id "$d/run-$r.json")
  n=1
  gh api graphql -F id="$id" -f query="$q1" > "$d/steps-$r-$n.json" || echo "steps FAIL $r $n"
  while [ "$(jq -r '.data.node.checkSuite.checkRuns.pageInfo.hasNextPage' "$d/steps-$r-$n.json")" = true ]; do
    after=$(jq -r '.data.node.checkSuite.checkRuns.pageInfo.endCursor' "$d/steps-$r-$n.json")
    n=$((n + 1))
    gh api graphql -F id="$id" -F after="$after" -f query="$q2" > "$d/steps-$r-$n.json" || { echo "steps FAIL $r $n"; break; }
  done
  echo "$r: steps pages $n, jobs $(wc -c < "$d/jobs-$r.raw") bytes"
done
