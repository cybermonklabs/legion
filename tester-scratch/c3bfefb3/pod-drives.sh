#!/usr/bin/env bash
# pod-drives.sh: the three drives of the real programs at the clone's head; a drive whose dev-stack did not get ready in its 60 s is started once more, and its first output is kept.
N=$(cat /legion/scratch/tmp/infra9586-tester-current); S=$(git -C $N/clone rev-parse --short=8 HEAD); D=$N/pod-$S; mkdir -p $D
for x in rule novar reply; do for try in 1 2; do for d in $(psql "$LEGION_TEST_PG_DSN" -Atc "select datname from pg_database where datname like 'tester\_rule\_%'"); do psql "$LEGION_TEST_PG_DSN" -Atqc "drop database \"$d\" with (force)"; done
  bash $N/drive-$x.sh > $D/drive-$x.out 2>&1; c=$?; echo "$x try $try exit $c"; grep -q 'dev-stack did not get ready' $D/drive-$x.out || break; cp $D/drive-$x.out $D/drive-$x.first; done; done
[ -z "$(git -C $N/clone status --short)" ] && echo "checkout clean at $S"
