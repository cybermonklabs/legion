#!/usr/bin/env bash
# people-anew-cost3.sh: the brokers' cost of a sign-in on legacy on each side of #17356 to #20374, and of the change, with a CPU profile of each
set -uo pipefail; export GOMAXPROCS=16
python3 -I wipcheck/people-anew-cost.py "$PWD" && python3 -I wipcheck/people-anew-profile.py "$PWD" || exit 3
export LEGION_WAVES_MORE="legacy-before-holder=c5867a87fc5c0a08a7ad0d7f80328ebd4a9f1d02 legacy-holder=33dd7f77c4642a4a184e815492164bda78da3612 legacy-member=144b47a49d248537c542b9d04dc1d312a59b83d7 legacy-fanout=5bf643c52891b22c9344d22ec7a4dec902f809b0 legacy-together=348d4c0d7d0c05a5c7a6bdf16378a60ff8e08bc5 legacy-two-ends=2a1036e925281aac38df4371fd17bd1d221c0c14 legacy-on-use=69216a0d49847d1a71acf3d95d5590001a58e74f"
mkdir -p /work/waves/prof; bash scripts/e2e/sign-in-waves.sh --baseline 6da4bec6cf0803bda3eb843e43022457daefd8ec --evidence-dir /work/waves --rounds "${1:-2}" --hangs 0; echo "WAVES_EXIT $?"
for pair in "legacy-before-holder legacy-holder" "main legacy-two-ends" "legacy-on-use candidate"; do echo "PROFILE $pair"; python3 -I wipcheck/people-anew-prof.py /work/waves/prof $pair | cut -c1-150; done; echo PROFILES_END
