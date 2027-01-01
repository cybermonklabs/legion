#!/usr/bin/env bash
# people-anew-cost2.sh: the cost of a sign-in on legacy on each side of the first jump, with a CPU profile of the brokers
set -uo pipefail; export GOMAXPROCS=16
python3 -I wipcheck/people-anew-cost.py "$PWD" && python3 -I wipcheck/people-anew-profile.py "$PWD" || exit 3
export LEGION_WAVES_MORE="legacy-to-agent=24d8f16d8105446d9ea0237f7e8f0e3e66b03550 legacy-uses-out=f22096003fcde9e0b249d740faa8170907474cf0 legacy-before-roles=8e7b3e53c66a0a7f7a26d5f277467887ba3f6010 legacy-roles=0cbfabe62a00c5fe3524dfb1b7da5e5eb5576cda legacy-login-length=787c1df0a9a456b1e27534b4c953965342b12f74 legacy-after-length=60dcc7f305138591654a6d5aa5f90b5c68417fc6 legacy-before-ends=95a518ab8c42361537bc909739becab73ec73995 legacy-hub-ends=af3a81a8e73780feb60f97bfc9b58ab63bb10a46"
mkdir -p /work/waves/prof; bash scripts/e2e/sign-in-waves.sh --baseline 49ea8cf701c5d9d40635362778572d10ec1d4115 --evidence-dir /work/waves --rounds "${1:-2}" --hangs 0; echo "WAVES_EXIT $?"
cd /work/waves/prof && ls | wc -l
P() { go -C "$OLDPWD/packages/envoy" tool pprof "$@" 2>/dev/null; }; D=/work/waves/prof
for s in main legacy-before-roles legacy-roles legacy-before-ends legacy-hub-ends legacy-change; do P -proto -output="$D/$s.pb" "$D/$s"@*.pb.gz; done
show() { echo "PROFILE $1"; shift; P -top -nodecount=25 "$@" | cut -c1-170; }
for pair in "main legacy-hub-ends" "legacy-before-roles legacy-roles" "main legacy-before-roles"; do set -- $pair
  show "$1 to $2, flat" -flat -diff_base="$D/$1.pb" "$D/$2.pb"; show "$1 to $2, cumulative" -cum -diff_base="$D/$1.pb" "$D/$2.pb"; done
for s in main legacy-hub-ends; do show "$s alone, cumulative" -cum -focus='natscallout|oauth' "$D/$s.pb"; done; echo PROFILES_END
