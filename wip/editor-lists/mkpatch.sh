#!/usr/bin/env bash
# mkpatch.sh: my two rules, their tests and the shared examples as a patch on the trial merge with Go's first list commit
set -euo pipefail
G=/legion/repos/github.com/cybermonklabs/legion E=/legion/scratch/tmp/el
b=$(git -C $G merge-tree --write-tree d7bda79632e1c51ecbde173a2f165dcdd700e83c fffcc05ac2d9d603de77a15e00dd9df0d947a7c0)
export GIT_INDEX_FILE=$E/index.$$; git -C $G read-tree "$b"
(cd $E/mine && find . -type f) | while read -r f; do f=${f#./}; git -C $G update-index --add --cacheinfo "100644,$(git -C $G hash-object -w "$E/mine/$f"),$f"; done
t=$(git -C $G write-tree); rm -f "$GIT_INDEX_FILE"; git -C $G diff --binary --full-index "$b" "$t" > $E/rules.patch; git -C $G diff --stat "$b" "$t"
