#!/usr/bin/env bash
# wip.sh : pushes the scratch scripts on the work-in-progress branch
set -euo pipefail
cd $TMPDIR/er/work
C=/legion/workspaces/cybermonklabs/legion/infra-10563.editor-reader
b=legion/INFRA-10563.editor-reader-wip
p=$(git -C $C ls-remote origin refs/heads/$b | cut -f1)
export GIT_INDEX_FILE=$(mktemp -u); trap 'rm -f "$GIT_INDEX_FILE"' EXIT
git -C $C read-tree $p
for f in nests5.py nests6.py judge2.py shrink.py dbg.sh one.ts lazy.ts timing.ts join.sh mut/mut2.test.ts q.in q2.in n11.in n14.in gofaults.md comment3.md comment4.md body9.md mkbody9.py nests3.py nests4.py rcommit.sh rpush.sh ck.ts ck.in f1.in fl/scan.py fl/scan2.py full/lines.py rev3/kinds.py body7.src.md mkbody.py box.sh box.jsonl le.jsonl rev.jsonl hb.jsonl dh.jsonl pair.py remote-head.sh reply.py msg-review1 rev3/chars.py rev3/both.sh rev3/compare.py rev3/rest.py rev3/hand.jsonl rev3/h2.jsonl rev3/sets.log body6.md comment1.md kinds.py kinds.full gone2.py gone3.py left.py left.txt three.jsonl deep.md where.py cmp.py commit.sh fuzz.py mine.jsonl mine2.jsonl mine3.jsonl mktest.py testtexts.py paths.txt pack2.gen pack2.sha podsample.sh rem.in.jsonl remote-cmp.sh show.py shr.py why.py wip.sh two.sh nests.py nests2.py reply3.py nestsum.py nestsum2.txt c44.jsonl sp.jsonl ht.jsonl torows.ts ci-note.md body8.md comment2.md mut/mut.test.ts mid.jsonl sb.jsonl.gz cmp-head3.log bazel-head3.log rev3/sets3.log rev3/k1.jsonl rev3/i2.jsonl fzbad.json; do
  [ -f $f ] && printf '100644 %s\twip/editor-reader/%s\n' "$(git -C $C hash-object -w $PWD/$f)" $f | git -C $C update-index --add --index-info
done
export GIT_AUTHOR_NAME="legion-implementer[bot]" GIT_AUTHOR_EMAIL="343353655+legion-implementer[bot]@users.noreply.github.com"
export GIT_COMMITTER_NAME="$GIT_AUTHOR_NAME" GIT_COMMITTER_EMAIL="$GIT_AUTHOR_EMAIL"
w=$(git -C $C commit-tree $(git -C $C write-tree) -p $p -F $PWD/msgw)
git -C $C push -q origin $w:refs/heads/$b && echo $w
