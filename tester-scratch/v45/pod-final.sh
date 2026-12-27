#!/usr/bin/env bash
# pod-final.sh: at the head in the clone, my whole-Dispatch test with control 29, then the three drives of the real programs.
N=$(cat /legion/scratch/tmp/infra9586-tester-current); S=$(git -C $N/clone rev-parse --short=8 HEAD); D=$N/pod-$S; mkdir -p $D
bash $N/repro/whole.sh > $D/whole.out 2>&1
for x in rule novar reply; do for d in $(psql "$LEGION_TEST_PG_DSN" -Atc "select datname from pg_database where datname like 'tester\_rule\_%'"); do psql "$LEGION_TEST_PG_DSN" -Atqc "drop database \"$d\" with (force)"; done; bash $N/drive-$x.sh > $D/drive-$x.out 2>&1; echo "$x exit $?"; done
[ -z "$(git -C $N/clone status --short)" ] && echo "checkout clean at $S"
