# usage: last-runs.sh <full head> <log prefix> : labels, faults, live stress and the steps' times at one head, side by side
set -u
K=$(dirname "$(readlink -f "$0")"); H=$1; P=$K/$2
again() { local sum=$1; shift; for try in 1 2 3; do "$@" > "$sum" 2>&1; grep -q '^code 70' "$sum" || break; sleep 20; done; }
again "$P-labels.sum" bash "$K/../signinkit/cluster.sh" "$H" "$K/all-labels.txt" "$P-labels" & sleep 20
again "$P-stress.sum" bash "$K/live-stress.sh" "$H" "$P-stress" & sleep 20
again "$P-times.sum" bash "$K/live-times.sh" "$H" "$P-times" & sleep 20
again "$P-faults.sum" bash "$K/faults.sh" "$H" "$K/faults12.py" "$P-faults" & wait
echo "== labels: $(grep -c PASSED "$P-labels.sum") pass"; grep -v PASSED "$P-labels.sum" | cut -c1-300
echo "== stress"; cut -c1-1200 "$P-stress.sum"
echo "== times"; grep -a '^code\|^RESULT ==' "$P-times.sum" | cut -c1-220
echo "== faults: $(grep -c ' caught' "$P-faults.sum") caught"; grep -v ' caught$' "$P-faults.sum" | cut -c1-900
