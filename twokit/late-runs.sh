# usage: late-runs.sh <full head> <log prefix> : labels, faults and live stress at the head; the loss cases and the speed stand at all-runs.sh's pair
set -u
K=$(dirname "$(readlink -f "$0")"); H=$1; P=$K/$2; export KIT=$(cat /legion/scratch/tmp/gapruns.dir)/kit
again() { local sum=$1; shift; for try in 1 2 3; do "$@" > "$sum" 2>&1; grep -q '^code 70' "$sum" || break; sleep 20; done; }
again "$P-labels.sum" bash "$K/../signinkit/cluster.sh" "$H" "$K/all-labels.txt" "$P-labels" & sleep 20
again "$P-stress.sum" bash "$K/live-stress.sh" "$H" "$P-stress" & sleep 20
again "$P-faults.sum" bash "$K/faults.sh" "$H" "$K/faults14.py" "$P-faults" & wait
echo "== labels: $(grep -c PASSED "$P-labels.sum") pass"; grep -v PASSED "$P-labels.sum" | cut -c1-300
echo "== stress"; grep -v 'job cleanup' "$P-stress.sum" | cut -c1-500; echo "longest $(grep -o '([0-9.]*s)' "$P-stress.sum" | tr -d '()s' | sort -n | tail -1)"
echo "== faults: $(grep -c ' caught' "$P-faults.sum") caught"; grep -v ' caught' "$P-faults.sum" | cut -c1-600
