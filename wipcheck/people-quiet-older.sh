#!/usr/bin/env bash
# people-quiet-older.sh: the test of an older release's tables passes, and is red where a later migration changes a table that it does not name
set -uo pipefail
run() { go -C packages/envoy test -count=1 -timeout 10m -run 'TestTheTablesOfAnOlderReleaseAreMadeUpBesideItsReads' ./internal/cipher/logindb 2>&1 | grep -E '^(ok|FAIL|---)|^ +--- |a sign-in reads' | cut -c1-300; return "${PIPESTATUS[0]}"; }
run; echo "QUIET_OLDER_EXIT $?"
f=packages/envoy/internal/cipher/logindb/migrations/0005_session_list_looks.up.sql
cp "$f" /tmp/0005.sql; printf '\nalter table session_paths add column example text;\n' >> "$f"
run; red=$?; cp /tmp/0005.sql "$f"
[ "$red" != 0 ]; r=$?; echo "QUIET_OLDER_CONTROL_EXIT $r (0: the planted change is caught)"; exit "$r"
