#!/usr/bin/env bash
# commit.sh [main commit] [half-merged tree]: resolves, writes the merge commit of e615a313 and main to join50/merge.sha.
set -euo pipefail; cd /legion/scratch/tmp/edit-size.EMSQLO; unset GIT_INDEX_FILE GIT_NO_LAZY_FETCH; G="git -C push-clone.git"
M=${1:-3dcf7b911259ab95b87217c097ade9f32ad3ad36}; TREE=${2:-b0b4c37c364946cd890090273e674a0f32102255}; O=e615a3136c2357369e8c4eda4c503356bac2716d; D=packages/envoy/internal/dispatch/docs
rm -f join50/out/*.go; python3 -I join50/resolve.py >/dev/null; python3 -I join50/resolve2.py >/dev/null
n=$(gofmt -l join50/out/*.go); [[ -z $n ]] || { echo "gofmt: $n"; exit 1; }
X=$PWD/join50/index; rm -f "$X"; GIT_INDEX_FILE=$X $G read-tree "$TREE"
for f in join50/out/*.go; do echo "100644 $($G hash-object -w "$PWD/$f")	$D/$(basename "$f")"; done | GIT_INDEX_FILE=$X $G update-index --index-info
W=$(GIT_INDEX_FILE=$X $G write-tree)
export GIT_AUTHOR_NAME="$($G log -1 --format=%an $O)" GIT_AUTHOR_EMAIL="$($G log -1 --format=%ae $O)" GIT_COMMITTER_NAME="$($G log -1 --format=%cn $O)" GIT_COMMITTER_EMAIL="$($G log -1 --format=%ce $O)"
$G commit-tree "$W" -p $O -p "$M" -F "$PWD/join50/msg" > join50/merge.sha; cat join50/merge.sha
