#!/usr/bin/env bash
# pod-c3bf.sh: my two whole-Dispatch cases, the roles drive, the three older drives and the listener drive, at the clone's head. The older drives' extra settings: a holder without ENVOY_MACHINE_ID paused.
N=$(cat /legion/scratch/tmp/infra9586-tester-current); S=$(git -C $N/clone rev-parse --short=8 HEAD); D=$N/pod-$S; mkdir -p $D
clear() { for d in $(psql "$LEGION_TEST_PG_DSN" -Atc "select datname from pg_database where datname like 'tester\_%'"); do psql "$LEGION_TEST_PG_DSN" -Atqc "drop database \"$d\" with (force)"; done; }
echo "##### whole-Dispatch cases"; bash $N/repro/withdrawn-head.sh
clear; for t in 1 2; do echo "##### roles, try $t"; bash $N/drive-roles.sh > $D/drive-roles.out 2>&1; echo "exit $?"; grep -q 'did not get ready' $D/drive-roles.out || break; clear; done
echo "##### rule, novar, reply"; bash $N/pod-drives.sh
clear; echo "##### a paused holder without the variable"; bash $N/drive-rule-novar.sh > $D/drive-rule-novar.out 2>&1; echo "exit $?"
echo POD DONE
