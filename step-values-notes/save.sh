cd "$LEGION_WORKSPACE"; export D=$TMPDIR/impl10507 GIT_INDEX_FILE=$TMPDIR/impl10507/idxs; rm -f $GIT_INDEX_FILE
export GIT_AUTHOR_NAME='legion-implementer[bot]' GIT_AUTHOR_EMAIL='343353655+legion-implementer[bot]@users.noreply.github.com'; export GIT_COMMITTER_NAME="$GIT_AUTHOR_NAME" GIT_COMMITTER_EMAIL="$GIT_AUTHOR_EMAIL"
git read-tree --empty; for f in run.sh runc.sh api.sh store-line.sh web.sh post6.sh tbhead.sh merge8.sh check8.sh push8.sh save.sh body.v18.md note-ds.md notes.md; do [ -s $D/$f ] && git update-index --add --cacheinfo 100644,$(git hash-object -w $D/$f),step-values-notes/$f; done
B=refs/heads/scratch/INFRA-10507-implementer-11; P=$(git ls-remote origin $B | cut -f1); [ -n "$P" ] && ! git cat-file -e $P 2>/dev/null && git fetch -q origin $P
C=$(git commit-tree $(git write-tree) ${P:+-p $P} -m "Scratch: scripts and notes of step-values (INFRA-10507)" -m $'Omp-Session: 01a2cf7d-b0e2-7c08-9743-9c125473a141\nLegion-Role: implementer')
git push origin $C:$B 2>&1 | tail -1
