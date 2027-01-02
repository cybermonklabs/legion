#!/bin/bash
# scratch.sh <sha>: a commit on <sha> with the files of the breaks and of the comparison with main; prints its sha
cd /legion/scratch/tmp/i10462/c-humaev
export GIT_INDEX_FILE=/legion/scratch/tmp/i10462/f/events/scratch.index
S=../f/events/scratch-sbs
cp ../f/events/sbs/* ../f/events/breaks31.py $S/
git diff --binary $1 $(cat ../f/events/BASE) | gzip -9 > $S/base.patch.gz
git read-tree $1
for f in $S/*; do git update-index --add --cacheinfo 100644,$(git hash-object -w "$f"),scratch-sbs/$(basename "$f"); done
git commit-tree $(git write-tree) -p $1 -m "scratch: files for a run"
