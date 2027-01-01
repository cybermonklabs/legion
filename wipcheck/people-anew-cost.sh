#!/usr/bin/env bash
# people-anew-cost.sh: what one sign-in of a known session on legacy costs at each of Main's commits, in turn, on one machine
set -uo pipefail; export GOMAXPROCS=16
python3 -I wipcheck/people-anew-cost.py "$PWD" || exit 3
export LEGION_WAVES_MORE="legacy-hub-ends=af3a81a8e73780feb60f97bfc9b58ab63bb10a46 legacy-project-loss=50bbd9eb1343cd799e18e1bd1c641e15b0af2422 legacy-own-rights=e246a7c30df2287c8c22cd484c4822660a545455 legacy-losses=6da4bec6cf0803bda3eb843e43022457daefd8ec legacy-together=2a1036e925281aac38df4371fd17bd1d221c0c14 legacy-before-keys=04dc19faf1c2eeb03588fe14118f63973ad9f70d legacy-keys=03f09d5ad258c0294c2615dd40280598818c7760 legacy-on-use=69216a0d49847d1a71acf3d95d5590001a58e74f"
bash scripts/e2e/sign-in-waves.sh --baseline 49ea8cf701c5d9d40635362778572d10ec1d4115 --evidence-dir /work/waves --rounds "${1:-3}" --hangs 0 ${2:+--sessions $2}; echo "WAVES_EXIT $?"
