#!/usr/bin/env bash
# mutants.sh N SHA NAME...: run the named stored faults in full
n=$1 sha=$2; shift 2
cd /legion/scratch/tmp/impl/login-log || exit 2
LEGION_REMOTE_TEST_OWN_ACCOUNT=1 "$LEGION_REMOTE_TEST" --ref "$sha" --cpus 8 --mem 32Gi --title "INFRA-9351: faults of the login's log lines" \
  --out "$PWD/run-$n.log" --script packages/envoy/scripts/airlock-mutants.sh "$@" >"$PWD/run-$n.console" 2>&1
echo "run $n exit $?"
grep -hE '^(PASS|FAIL|UNKNOWN|BASELINE)|mutants, |TEST_EXIT' run-$n.log | cut -c1-300 | sort -u
