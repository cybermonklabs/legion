#!/bin/bash
# usage: savenotes.sh <message>
set -e
cp $TMPDIR/pr/first.md $TMPDIR/notes-src/pr-first.md; cp $TMPDIR/pr/last.md $TMPDIR/notes-src/pr-last.md
cp $TMPDIR/bin/{all,size,late,vet,live,composed,savenotes}.sh $TMPDIR/labels.txt $TMPDIR/notes-src/
cd $TMPDIR/c/one
git fetch -q origin INFRA-10568/scratch-notes; P=$(git rev-parse FETCH_HEAD)
export GIT_INDEX_FILE=$(mktemp -u $TMPDIR/idx.XXXX)
git --work-tree=$TMPDIR/notes-src add -A -f .
T=$(git write-tree); rm -f "$GIT_INDEX_FILE"; unset GIT_INDEX_FILE
C=$(git commit-tree "$T" -p "$P" -m "notes: INFRA-10568 $1")
git push -q origin "$C:refs/heads/INFRA-10568/scratch-notes"
echo "$C"; git ls-tree -r --name-only "$C" | wc -l
