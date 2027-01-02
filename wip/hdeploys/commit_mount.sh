#!/bin/bash
# commit_mount.sh <base> <branch> : the changed tests of /tmp/tm as one commit on <base>, pushed to <branch>
cd /legion/scratch/tmp/i10462/clone1 || exit 1
H=/legion/scratch/tmp/i10462/f/hdeploys; export GIT_INDEX_FILE=/tmp/hdeploys-mount.$$
git read-tree "$1" || exit 1
while read -r f; do [ -n "$f" ] && printf '100644 %s\t%s\n' "$(git hash-object -w "/tmp/tm/$f")" "$f"; done < /tmp/tm.list.changed | git update-index --index-info || exit 1
[ -s "$H/mount-gazelle.patch" ] && { git apply --cached "$H/mount-gazelle.patch" || exit 1; }
C=$(git commit-tree "$(git write-tree --missing-ok)" -p "$1" -F $H/m-mount.txt) || exit 1
rm -f "$GIT_INDEX_FILE"; unset GIT_INDEX_FILE; echo "$C" > $H/mount.head; echo "head $C"
git push -q -f https://github.com/cybermonklabs/legion "$C:refs/heads/$2"; echo "push $?"
