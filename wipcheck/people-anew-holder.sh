#!/usr/bin/env bash
# people-anew-holder.sh: what one sign-in of a known session on legacy costs before #17356, on main and with the holder's read repaired, in turn, on one machine
set -uo pipefail; export GOMAXPROCS=16
python3 -I wipcheck/people-anew-cost.py "$PWD" || exit 3
export LEGION_WAVES_MORE="legacy-losses=6da4bec6cf0803bda3eb843e43022457daefd8ec legacy-on-use=69216a0d49847d1a71acf3d95d5590001a58e74f"
bash scripts/e2e/sign-in-waves.sh --baseline 49ea8cf701c5d9d40635362778572d10ec1d4115 --evidence-dir /work/waves --rounds "${1:-3}" --hangs 0 ${2:+--sessions $2}; echo "WAVES_EXIT $?"
