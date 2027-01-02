# the next reader's files, all from one commit
B=/legion/scratch/tmp/t8535b; H=$1; s=${H:0:8}; D=$B/reader4; mkdir -p $D/texts $D/scenes
cp $B/reader3/{spec.md,verification.md,decisions.txt} $D/; cp $B/joined/*.go $B/joined/*.py $B/reader2/*.go $B/reader2/plant_*.py $B/reader2/pod-controls.sh $D/scenes/
for j in scenes controls again reader expiry latewake wakes; do cp $B/runs/$j-0d920025.log $D/; done; cp $B/runs/{acts,rules}-{built,planted}.log $D/
cp $B/rec3/lc-v-*.{run,observed,negative} $D/texts/; (cd $B && python3 -I named.py "$(cat art-f87a.path)") > $D/named.txt
git -C $B/rules fetch -q origin main 2>/dev/null; m=$(git -C $B/rules merge-base origin/main $H); git -C $B/rules diff $m $H > $D/change.diff; git -C $B/rules diff --stat $m $H | tail -1; wc -c $D/* 2>/dev/null | tail -1
