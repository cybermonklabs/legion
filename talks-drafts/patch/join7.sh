#!/bin/bash
# join7.sh <ours> <theirs>: prints a merge commit of a join that holds #6945 into talks, without a working tree
set -euo pipefail
cd /legion/workspaces/cybermonklabs/legion/infra-10516.talks
P=packages/envoy/internal/dispatch
ours=$(git rev-parse "$1"); theirs=$(git rev-parse "$2")
T=$(mktemp -d); trap 'rm -r "$T"' EXIT
set +e; git merge-tree --write-tree --name-only "$ours" "$theirs" > "$T/out"; set -e
tree=$(head -1 "$T/out")
sed -n '2,/^$/p' "$T/out" | sed '/^$/d' | sort > "$T/conflicts"
printf '%s\n' $P/api/core/unread_replies.go $P/api/inbox/mark_reads.go $P/api/tests/inbox/marks_page_test.go $P/inbox/inboxsql/agents.go | sort > "$T/known"
diff "$T/known" "$T/conflicts" >&2 || { echo "other conflicts than the four known ones" >&2; exit 1; }
files="api/inbox/mark_reads.go api/inbox/agent_states.go inbox/inboxsql/agents.go api/tests/inbox/marks_page_test.go api/tests/inbox/agent_states_test.go"
for f in $files; do mkdir -p "$T/w/$(dirname $f)"; git show "$tree:$P/$f" > "$T/w/$f"; done
python3 -I /legion/scratch/tmp/talks/patch/port6945.py "$T/w" >&2
gofmt -l "$T/w" >&2
export GIT_INDEX_FILE=$T/index
git read-tree "$tree"
git update-index --force-remove $P/api/core/unread_replies.go
for f in $files; do git update-index --cacheinfo "100644,$(git hash-object -w "$T/w/$f"),$P/$f"; done
git commit-tree "$(git write-tree)" -p "$ours" -p "$theirs" -F /legion/scratch/tmp/talks/patch/join7-message.txt
