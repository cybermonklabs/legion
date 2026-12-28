#!/usr/bin/env bash
N=$(cat /legion/scratch/tmp/infra9586-tester-current); for d in $(psql "$LEGION_TEST_PG_DSN" -Atc "select datname from pg_database where datname like 'tester\_rule\_%'"); do psql "$LEGION_TEST_PG_DSN" -Atqc "drop database \"$d\" with (force)"; done
for t in 1 2; do bash $N/drive-novar.sh; echo "exit $?"; [ -s $N/real/serial.log ] && break; done
