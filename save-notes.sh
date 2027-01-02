#!/usr/bin/env bash
# save-notes.sh: puts the notes and helpers on origin scratch/INFRA-9025-notes
set -euo pipefail; cd /legion/scratch/tmp; export GIT_INDEX_FILE=$PWD/notes.index; rm -f "$GIT_INDEX_FILE"
for f in STATE-now.md *.commit *.sh body-*.md c-7055.md target-log.py scr/*.txt; do [ -e "$f" ] || continue; b=$(git -C no hash-object -w "$PWD/$f"); git -C no update-index --add --cacheinfo "100644,$b,$f"; done
t=$(git -C no write-tree); P=$(git -C no rev-parse refs/keep/notes)
export GIT_AUTHOR_NAME='legion-implementer[bot]' GIT_AUTHOR_EMAIL='343353655+legion-implementer[bot]@users.noreply.github.com'; export GIT_COMMITTER_NAME="$GIT_AUTHOR_NAME" GIT_COMMITTER_EMAIL="$GIT_AUTHOR_EMAIL"
K=$(printf 'Notes and helpers (INFRA-9025)\n\nOmp-Session: 01a267a6-17fb-7979-a5bc-036fb89fb69a\nLegion-Role: implementer\n' | git -C no commit-tree "$t" -p "$P"); [ ${#K} = 40 ]
git -C no push -q origin "$K:refs/heads/scratch/INFRA-9025-notes"; git -C no update-ref refs/keep/notes "$K"; echo "$K"
