#!/usr/bin/env bash
# people-quiet-uses.sh: what the rule for a sign-in's tables says of the migrations 0077 and 0078, by the text and the locks, and by the locks alone; and each lock that 0078 holds on a table of a sign-in
set -uo pipefail
f=packages/envoy/internal/cipher/store/signin_tables_test.go; cp "$f" /tmp/signin.go
run() { go -C packages/envoy test -count=1 -v -timeout 10m -run '^TestAChangeOfATableThatASignInReadsIsOneQuery$' ./internal/cipher/store 2>&1 | grep -E '^(ok|FAIL|---)|_test\.go:[0-9]+: ' | cut -c1-600 | sed "s/^/QUIET_USES $1: /"; }
run "as it is"
sed -i 's/^const lastUnmarked = 78$/const lastUnmarked = 76/' "$f"; run "without the exemption, by text and locks"
sed -i 's/for _, table := range named {/for _, table := range named[:0] {/' "$f"; run "without the exemption, by the locks alone"
sed -i "s/, \`select relname::text from pg_locks l join pg_class c on c.oid = l.relation where l.pid = pg_backend_pid() and l.mode = 'AccessExclusiveLock'\`)/, \`select relname::text from pg_locks l join pg_class c on c.oid = l.relation where l.pid = pg_backend_pid() and l.mode in ('ShareRowExclusiveLock', 'ShareLock', 'ExclusiveLock')\`)/" "$f"; run "without the exemption, the tables that no other may write"
cp /tmp/signin.go "$f"
printf 'QUIET_USES_EXIT 0\n'
