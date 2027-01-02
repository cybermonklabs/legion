#!/usr/bin/env bash
# today-full.sh <worktree> <base commit, on GitHub> <name>: writes $TMPDIR/remote/<name>.full.sh from the worktree's whole difference from the base. It starts nothing.
set -euo pipefail
TMPDIR=/legion/scratch/tmp; W=$1; B=$(git -C "$1" rev-parse "$2^{commit}"); O=$TMPDIR/remote/$3.full.sh
I=$(mktemp -p $TMPDIR rc-idx.XXXXXX); cp "$(cd "$W"; git rev-parse --path-format=absolute --git-path index)" $I
{ printf 'set -u\nexport TMPDIR=/work/tmp; mkdir -p $TMPDIR; bad=0; echo "on $(git rev-parse HEAD)"\n'
echo "base64 -d <<'PATCH64' | xz -d > /work/tmp/own.patch"
(cd "$W"; export GIT_INDEX_FILE=$I; git add -u -- packages docs; git ls-files -o --exclude-standard -z -- packages docs | xargs -0 -r git add --; git diff --cached --binary --no-renames "$B"; git write-tree > $TMPDIR/comment-list-work/$3.tree) | xz -9e | base64 -w 200
echo PATCH64; cat $TMPDIR/remote/dh-reds.part; cat $TMPDIR/comment-list-work/today-full-body.sh; } > $O; rm -f $I
bash -n $O; stat -c '%s bytes' $O; [ "$(stat -c %s $O)" -lt 131072 ]; echo "tree of the worktree: $(cat $TMPDIR/comment-list-work/$3.tree)"
