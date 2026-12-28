#!/usr/bin/env bash
root=$(cd "$(dirname "$0")/../.." && pwd); cd "$root/packages/envoy" || exit 1
export BROKER_TEST_DATABASE_URL="${BROKER_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}"
m=internal/cipher/sessionpath/testdata/mutants
for name in late-judged-by-the-path-alone refusal-not-kept link-read-before-the-lock link-before-the-repeat repeat-tells-the-present-link late-judged-by-the-changes-link link-of-the-row-alone clean-up-takes-native new-link-answered-as-made new-link-without-the-comparison new-link-recorded new-link-writes-the-row-anew move-without-an-after new-link-over-an-unknown-word; do
  p=$m/nats-session-path-$name.patch
  tests=$(sed -n 's/^# must fail: \([^/]*\).*/\1/p' "$p" | sort -u | paste -sd'|')
  echo "=== LINES $name: $tests"
  patch -d "$root" -p1 -s --no-backup-if-mismatch <"$p" || { echo "LINES $name: DOES NOT APPLY"; continue; }
  go test -count=1 -timeout 60s -run "^($tests)\$" ./internal/cipher/sessionpath/ >/tmp/lines.log 2>&1; echo "LINES $name: exit $?"
  grep -E '^ *--- FAIL|_test.go:[0-9]+:|^panic|\.go:[0-9]+:[0-9]+:' /tmp/lines.log | cut -c1-430
  patch -d "$root" -p1 -s -R --no-backup-if-mismatch <"$p" || exit 1
done
scripts/airlock-mutants.sh nats-session-path-refusal-before-the-repeat; echo "MUTANT exit $?"
