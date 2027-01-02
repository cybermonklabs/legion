#!/usr/bin/env bash
# assemble.sh <head of #22303> <Go's list commit>: builds the next head of #23184 as four commits, pushes nothing, prints the head
set -euo pipefail
G=/legion/repos/github.com/cybermonklabs/legion E=/legion/scratch/tmp/el H=$1 L=$2 TRIAL=d7bda79632e1c51ecbde173a2f165dcdd700e83c OLD=93c38d591a09671b915f5ea45745d3a31017443c
T=$(printf '\nOmp-Session: 01a2d53b-314f-70bf-9bf0-96d5f92a459f\nLegion-Role: implementer\n'; echo x); T=${T%x}
index() { export GIT_INDEX_FILE=$E/index.$$; rm -f "$GIT_INDEX_FILE"; git -C $G read-tree "$1"; }
done_() { git -C $G write-tree; rm -f "$GIT_INDEX_FILE"; unset GIT_INDEX_FILE; }
BUDGET=packages/dispatch/web/route-budgets.json
merge() {
  local o names
  if o=$(git -C $G merge-tree --write-tree --name-only --no-messages "$1" "$2"); then echo "${o%%$'\n'*}"; return; fi
  names=$(sed 1d <<<"$o" | sed '/^$/d')
  [[ $names == "$BUDGET" ]] || { echo "CONFLICT $1 $2: $names" >&2; exit 1; }
  echo "budget line of $2 taken" >&2
  export GIT_INDEX_FILE=$E/index.m$$; git -C $G read-tree "${o%%$'\n'*}"
  git -C $G update-index --cacheinfo "100644,$(git -C $G rev-parse "$2:$BUDGET"),$BUDGET"
  git -C $G write-tree; rm -f "$GIT_INDEX_FILE"; unset GIT_INDEX_FILE
}
S=packages/proof-editor
index $OLD
for f in src/quoted-list-spacing.ts:quoted-list-spacing.html.ts tests/written-lists.test.ts:written-lists.test.html.ts; do
  git -C $G update-index --cacheinfo "100644,$(git -C $G hash-object -w "$E/tree/wip/editor-lists/${f#*:}"),$S/${f%%:*}"; done
t=$(git -C $G write-tree); rm -f "$GIT_INDEX_FILE"; unset GIT_INDEX_FILE
html=$(git -C $G commit-tree "$t" -p $OLD -m "$(cat $E/tree/wip/editor-lists/msg-html.txt)$(printf '\n%s' "$T")")
one=$(git -C $G commit-tree "$(merge $TRIAL $H)" -p "$html" -p $H -m "Merge the head of #22303 into the lists of #23184 (INFRA-10563)$(printf '\n%s' "$T")")
two=$(git -C $G commit-tree "$(merge $one $L)" -p "$one" -p $L -m "Merge the server's half of the lists (INFRA-10563)$(printf '\n%s' "$T")")
index $two
git -C $G apply --cached --3way $E/rules.patch >&2
t=$(git -C $G write-tree); rm -f "$GIT_INDEX_FILE"; unset GIT_INDEX_FILE
head=$(git -C $G commit-tree "$t" -p "$two" -m "$(cat $E/msg-rules.txt)$(printf '\n%s' "$T")")
echo "html $html / #22303 $one / Go $two" >&2; echo "$head"
