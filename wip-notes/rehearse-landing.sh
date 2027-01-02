# rehearse-landing.sh: one commit that holds #22929 as its squash would land on the fetched main: rv/main and rv/landed.
set -eu
cd /legion/workspaces/cybermonklabs/legion/infra-10514.old-gone
H=$(cat $TMPDIR/og/next.commit); M=$(git rev-parse origin/main)
t=$(git merge-tree --write-tree $M $H) || { echo "$t" | grep CONFLICT; exit 1; }
SQ=$(git commit-tree "$t" -p $M -m "rehearsal: #22929 on main")
echo $M > $TMPDIR/og/rv/main; echo $SQ > $TMPDIR/og/rv/landed
echo "main ${M:0:12} -> ${SQ:0:12}:$(git diff --shortstat $M $SQ)"
