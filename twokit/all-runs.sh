# usage: all-runs.sh <full head> <pair head> <log prefix> : labels, faults and live stress at the head; the loss cases and the speed at the pair
set -u
K=$(dirname "$(readlink -f "$0")"); H=$1; M=$2; P=$K/$3; export KIT=${KIT:-/legion/scratch/tmp/tgap/kit-1310}
again() { local sum=$1; shift; for try in 1 2 3; do "$@" > "$sum" 2>&1; grep -q '^code 70' "$sum" || break; sleep 20; done; }
again "$P-labels.sum" bash "$K/../signinkit/cluster.sh" "$H" "$K/all-labels.txt" "$P-labels" & sleep 20
again "$P-stress.sum" bash "$K/live-stress.sh" "$H" "$P-stress" & sleep 20
again "$P-faults.sum" bash "$K/faults.sh" "$H" "$K/faults15.py" "$P-faults" & sleep 20
again "$P-cases-a.sum" bash "$K/cases2.sh" "$M" "$P-cases-a" '^TestNewerComesBack$' '^TestNewerComesBackAtOnce$' '^TestBothStartTogether$' & sleep 20
again "$P-cases-b.sum" bash "$K/cases2.sh" "$M" "$P-cases-b" '^TestGapIsNotTakenBeforeTheEnd$' '^TestOlderGoesOnWithATopicOfItsOwn$' '^TestPlainRolloutWithANewTopic$' & sleep 20
again "$P-cases-c.sum" bash "$K/cases2.sh" "$M" "$P-cases-c" '^TestOlderMissesAListBetween$' '^TestQuietRestartAtAnOldReader$' '^TestACopyThatWaitsSaysWhyAndGoesOn$' '^TestOldReader$' '^TestRestartsBringNoNeedlessGap$' & sleep 20
again "$P-cases-d.sum" bash "$K/cases2.sh" "$M" "$P-cases-d" '^TestReadServiceGoesAwayWhileATopicIsTakenOff$' '^TestReadServiceGoesAwayWithAQuietTopic$' '^TestTheTopicLeftOutIsBusyInTheOutage$' '^TestOneUnansweredTopicHoldsAll$' '^TestRollbackBeforeTheAnswer$' & sleep 20
BEFORE=063bed22784d2a10107ab5defaef96f0c43b5372 again "$P-busy.sum" bash "$K/cases2.sh" "$M" "$P-busy" '^TestBusyCopyIsNotSlower$' & sleep 20
BEFORE=063bed22784d2a10107ab5defaef96f0c43b5372 RATE_SLOWER=30ms again "$P-busycontrol.sum" bash "$K/cases2.sh" "$M" "$P-busycontrol" '^TestBusyCopyIsNotSlower$' & wait
echo "== labels: $(grep -c PASSED "$P-labels.sum") pass"; grep -v PASSED "$P-labels.sum" | cut -c1-300
echo "== stress"; grep -v 'job cleanup' "$P-stress.sum" | cut -c1-500; echo "longest $(grep -o '([0-9.]*s)' "$P-stress.sum" | tr -d '()s' | sort -n | tail -1)"
echo "== faults: $(grep -c ' caught' "$P-faults.sum") caught"; grep -v ' caught' "$P-faults.sum" | cut -c1-600
for c in a b c d; do echo "== cases-$c"; grep '^code\|^== \|BAD\|MINE\|^--- FAIL\|ONLY THE LIMIT\|build failed' "$P-cases-$c.sum" | cut -c1-200; done
for c in busy busycontrol; do echo "== $c"; grep '^code\|BUSY\|BAD\|MINE\|build failed' "$P-$c.sum" | cut -c1-300; done
