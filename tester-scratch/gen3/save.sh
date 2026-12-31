#!/usr/bin/env bash
# save.sh <message>: my own files of gen3 and c-live onto scratch/INFRA-9586-tester, with no working copy.
set -euo pipefail
G=$(cd "$(dirname "$0")" && pwd); T=/legion/scratch/tmp/infra9586-tester-next-XAoNBp/trial; U=$(git --no-optional-locks -C "$LEGION_WORKSPACE" remote get-url origin)
git -C $T fetch -q --no-tags --depth=1 "$U" +refs/heads/scratch/INFRA-9586-tester:refs/tester/save; P=$(git -C $T rev-parse refs/tester/save)
export GIT_INDEX_FILE=$G/save.idx; rm -f $GIT_INDEX_FILE; git -C $T read-tree $P
cd $G; { for f in $(find ctl parts pos drive roll labels keep -type f) *.py *.sh *.tsv *.json head $(ls rec/* logs/*.sum 2>/dev/null || true); do printf '%s\tgen3/%s\n' "$G/$f" "$f"; done
printf '%s\tc-live/notes.md\n' "$G/../c-live/notes.md"; for f in $G/../c-live/prod/*.py; do printf '%s\tc-live/prod/%s\n' "$f" "$(basename $f)"; done; } > save.list
cut -f1 save.list | git -C $T hash-object -w --stdin-paths > save.ids
paste save.ids save.list | awk -F'\t' '{print "100644 " $1 "\ttester-scratch/" $3}' | git -C $T update-index --add --index-info
t=$(git -C $T write-tree); c=$(GIT_AUTHOR_NAME=legion-tester GIT_AUTHOR_EMAIL=legion-tester@users.noreply.github.com GIT_COMMITTER_NAME=legion-tester GIT_COMMITTER_EMAIL=legion-tester@users.noreply.github.com git -C $T commit-tree $t -p $P -m "$1")
git -C $T push -q "$U" $c:refs/heads/scratch/INFRA-9586-tester; echo "saved ${c:0:10}"
