#!/usr/bin/env bash
# people-name-faults.sh FAULT...: check/why.sh on NATS's own server, for the faults whose tests start the program
echo "database for the faults: ${BROKER_TEST_DATABASE_URL:+named}${BROKER_TEST_DATABASE_URL:-taken from the tests}" | sed -E 's,postgres[a-z]*://[^ ]*,<url>,g'
export BROKER_TEST_DATABASE_URL="${BROKER_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}"
sed -i 's/^\t\techo "UNKNOWN: $name — its named tests fail without the mutant: $missed/\t\tgrep -vE "^=== " "$missed_log" | head -n 60 | cut -c1-400 | sed "s,^,BASELOG: ," || true\n&/' packages/envoy/scripts/airlock-mutants.sh
grep -c BASELOG packages/envoy/scripts/airlock-mutants.sh
bash wipcheck/why.sh "$@" > /tmp/mutants.log 2>&1; a=$?
grep -E '^(BASELOG|WHY|PASS|MISS|FAIL|UNKNOWN|BASELINE|[0-9]+ mutants)' /tmp/mutants.log | cut -c1-600; echo "mutants $a"; exit $a
