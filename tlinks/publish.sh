#!/bin/bash
# publish.sh [commit]: put the files of this directory on INFRA-10495/scratch-tlinks, on top of a commit of T
W=/legion/scratch/tmp/i10495; D=$W/tlinks; G="git -C $W/c"; export GIT_OPTIONAL_LOCKS=0
cd "$D" || exit 1; BASE=${1:-e13a25c7acb5711dff853ea90514b201300a24fe}
export GIT_INDEX_FILE=$W/idx.tlinks.$$
$G read-tree "$BASE"
put() { $G update-index --add --cacheinfo "$1,$($G hash-object -w "$D/$2"),$3"; }
put 100644 tlinks-scratch.e2e.ts packages/dispatch/e2e/tlinks-scratch.e2e.ts
for f in cmd.sh pod.sh start.sh publish.sh passed-*.txt wrong-input.txt; do put 100755 $f tlinks/$f; done
$G update-index --force-remove zz-loop.sh
T=$($G write-tree); rm -f "$GIT_INDEX_FILE"; unset GIT_INDEX_FILE
C=$(git -c user.name=loop -c user.email=loop@example.com -C "$W/c" commit-tree "$T" -p "$BASE" -m "scratch: the runner of c-old-links")
$G push -q --force origin "$C:refs/heads/INFRA-10495/scratch-tlinks"; echo "push exit $?"; $G ls-remote origin refs/heads/INFRA-10495/scratch-tlinks; echo "commit $C"
