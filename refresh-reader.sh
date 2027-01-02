# the next reader's files, all from one head whose first parent is the join with main
set -u; B=/legion/scratch/tmp/t8535b; H=$1; s=${H:0:8}; O=$2; o=${O:0:8}; D=$B/reader5; mkdir -p $D/texts $D/scenes $D/logs
cp $B/reader3/{spec.md,verification.md,decisions.txt} $D/
cp $B/joined/*.go $B/joined/*.py $B/joined/*.sh $B/reader2/*.go $B/reader2/plant_*.py $B/reader2/*.sh $B/podjob/engine.sh $D/scenes/
for j in six priv unseen r5 expiry2; do cp $B/runs/$j-$s.log $D/logs/; done; for j in six scenes controls again reader latewake wakes unseen engine rules-built rules-planted; do cp $B/runs/$j-$o.log $D/logs/; done; cp $B/runs/unseen-f87af28d.log $D/logs/unseen-without-the-repair-f87af28d.log; cp $B/runs/allevents-old.log $D/logs/allevents-without-the-repair.log
cp $B/rec3/lc-v-*.{run,observed,negative} $D/texts/; (cd $B && python3 -I named.py "$(cat art-$s.path)") > $D/named.txt
M=$(git -C $B/rules rev-parse $H^2); git -C $B/rules diff $M $H > $D/change.diff; git -C $B/rules diff $O $H -- packages/envoy/internal/bus packages/envoy/internal/kvwatch packages/envoy/internal/store packages/envoy/internal/visible packages/envoy/listenerwire packages/envoy/presence > $D/what-the-last-join-changed-in-the-code-under-test.diff; git -C $B/rules diff f87af28df699 6b340be616bc > $D/repair-of-R5.diff; echo "base on main $M"; git -C $B/rules diff --stat $M $H | tail -1
sed -i '/^=== message e1dfc140/,$d' $D/decisions.txt  # withdrawn by comment e389b1c1
{ echo; echo "=== comment e389b1c1 on INFRA-8535 (architect), the repair of R5"; dispatch read --comment e389b1c1-fe28-4997-9618-314b53dc7f24 2>/dev/null | sed -n '/^Body/,/^Reply chain/p'; echo "=== message of the architect to the tester, 04:15Z"; grep '04:15Z architect' $B/evidence.md; } >> $D/decisions.txt
[ -n "${3:-}" ] && { git -C $B/rules diff --stat=200 $H $3 > $D/carry.stat; git -C $B/rules diff $H $3 -- $(sed 's#$#/*.go#; s#^#:(glob)#' $B/deps-now.txt) ':(glob)packages/envoy/**/*.qnt' MODULE.bazel packages/envoy/go.mod packages/envoy/go.sum > $D/carry-code-under-test.diff; cp $B/deps-now.txt $D/packages-the-tests-compile.txt; }
du -sh $D; ls $D $D/logs
