#!/usr/bin/env bash
N=$(cat /legion/scratch/tmp/infra9586-tester-current)
git -C $N/clone checkout -q --detach 6eaea8cab5fc66645d77dfc28c9dc3384621350d || exit 9
[ -z "$(git -C $N/clone status --short)" ] || { echo dirty; exit 9; }
for d in $(psql "$LEGION_TEST_PG_DSN" -Atc "select datname from pg_database where datname like 'tester\_rule\_%'"); do psql "$LEGION_TEST_PG_DSN" -Atqc "drop database \"$d\" with (force)"; done
exec bash $N/drive-novar.sh
