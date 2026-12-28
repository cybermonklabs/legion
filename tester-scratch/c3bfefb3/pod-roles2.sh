#!/usr/bin/env bash
N=$(cat /legion/scratch/tmp/infra9586-tester-current); D=$N/pod-c3bfefb3
for t in 1 2; do for d in $(psql "$LEGION_TEST_PG_DSN" -Atc "select datname from pg_database where datname like 'tester\_%'"); do psql "$LEGION_TEST_PG_DSN" -Atqc "drop database \"$d\" with (force)"; done
bash $N/drive-roles.sh > $D/drive-roles2.out 2>&1; echo "exit $?"; grep -q 'did not get ready' $D/drive-roles2.out || break; done
