# both.sh: commits the overlay on nb/base with what both Jobs need, and pushes it once; writes nb/forall and nb/forgo
set -e; cd $TMPDIR/re
a=$(python3 nb/wip.py dump/cmp.ts dump/merge.ts dump/given.json dump/dump_test.go sign/open.ts sign/cell.ts sign/empty.ts sign/kinds.ts sign/alone.ts)
s=$(python3 surface.py $a | tail -1); s=$(python3 contract.py $s | tail -1)
echo $a > nb/forall; echo $s > nb/forgo; echo "$a $s"
bash push.sh $s infra-8402/reading-editor-wip2
