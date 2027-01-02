# Makes two commits on today's main: #22160 and #22250 landed (rv/main), and #22929 landed on that (rv/landed).
set -eu
cd /legion/workspaces/cybermonklabs/legion/infra-10514.old-gone
H=$(cat $TMPDIR/og/next.commit); N=00e163a8434cbd2172f321a25e38cb64a76566fa; S=eeb2a6b3253bda5bd6acd4dc29468203dc39f3d7
M=$(git ls-remote origin refs/heads/main | cut -f1); git fetch -q origin $M
t=$(git merge-tree --write-tree $M $S); L1=$(git commit-tree "$t" -p $M -m "rehearsal: #22160 on main")
t=$(git merge-tree --write-tree --merge-base=$S $L1 $N); L2=$(git commit-tree "$t" -p $L1 -m "rehearsal: #22250 on main")
t=$(git merge-tree --write-tree --merge-base=$N $L2 $H); SQ=$(git commit-tree "$t" -p $L2 -m "rehearsal: #22929 on main")
echo $L2 > $TMPDIR/og/rv/main; echo $SQ > $TMPDIR/og/rv/landed
echo "main ${M:0:12} -> ${L2:0:12} -> ${SQ:0:12}:$(git diff --shortstat $L2 $SQ)"
