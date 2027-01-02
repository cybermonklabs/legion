# save.sh: notes, texts and scripts of this agent go to scratch/INFRA-10507-implementer-8, as one commit with no parent
set -e
G=/legion/repos/github.com/cybermonklabs/legion; T=/legion/scratch/tmp; S=$T/save; rm -rf $S; mkdir -p $S/rq $S/w2
cd $T/rq; cp -- *.sh *.py STATE.md body.md proven.md notproven.md census.md larger.md verification.md slots.txt res.* note.txt head main mergehead* $S/rq/ 2>/dev/null || true
cd $T/w2; cp -- *.sh *.py *.md head merged $S/w2/ 2>/dev/null || true
cp -- $T/rq/labels.b $T/t19a/*.py $S/rq/ 2>/dev/null || true
for d in m18 m19 m20 m21 m22 m23 m24; do mkdir -p $S/$d; cp -- $T/$d/*.sh $T/$d/*.py $T/$d/msg $T/$d/msg2 $T/$d/msg5b $T/$d/msgfix $T/$d/msgpair $T/$d/msgrevert $T/$d/revert.fragment.yaml $T/$d/labels.pair $T/$d/labels.own $T/$d/*.sql $T/$d/head5b $T/$d/headfix $T/$d/headpair $T/$d/headrevert $T/$d/labels.join $T/$d/t.go $T/$d/solved $T/$d/head $T/$d/main $T/$d/main.new $T/$d/ours $T/$d/tree $S/$d/ 2>/dev/null || true; done
find $S -type f -size +200k -delete
grep -rlE "gs://" $S | xargs -r sed -i -E "s#gs://[A-Za-z0-9._-]+#gs://BUCKET#g"
/usr/local/bin/gitleaks detect --no-git --redact --no-banner -c "$PRIVATE_NAMES_GITLEAKS_CONFIG" --source $S 2>&1 | tail -3
/usr/local/bin/gitleaks detect --no-git --redact --no-banner --source $S 2>&1 | tail -3
export GIT_INDEX_FILE=$T/save.index; rm -f $GIT_INDEX_FILE; git --git-dir=$G/.git --work-tree=$S add -A -f .; TREE=$(git -C $G write-tree); unset GIT_INDEX_FILE
export GIT_AUTHOR_NAME='legion-implementer[bot]' GIT_AUTHOR_EMAIL='343353655+legion-implementer[bot]@users.noreply.github.com'; export GIT_COMMITTER_NAME="$GIT_AUTHOR_NAME" GIT_COMMITTER_EMAIL="$GIT_AUTHOR_EMAIL"
C=$(printf 'notes and scripts of the implementer of ref-queues\n\nOmp-Session: 01a2cf7c-c33b-792d-b320-854ad2b3611b\nLegion-Role: implementer\n' | git -C $G commit-tree $TREE)
git -C $G ls-tree -r --name-only $C | wc -l
[ "$1" = push ] && git -C $G push -q origin +$C:refs/heads/scratch/INFRA-10507-implementer-8 2>&1 | grep -v '^remote' | tail -3; git -C $G ls-remote origin refs/heads/scratch/INFRA-10507-implementer-8; echo $C
