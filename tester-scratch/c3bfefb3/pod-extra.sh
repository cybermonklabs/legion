#!/usr/bin/env bash
# pod-extra.sh: what the fresh reader asked for at 78f76d80.
N=$(cat /legion/scratch/tmp/infra9586-tester-current); D=$N/pod-78f76d80; F=$N/clone/packages/envoy
echo "##### withdrawn, then a reconnect, a scan in flight"; echo "{\"Replace\":{\"$F/cmd/dispatch/zz_tester_withdrawn_cut_test.go\":\"$N/repro/zz_tester_withdrawn_cut_test.go\"}}" > $N/repro/withdrawn-cut.json
(cd $F && GOWORK=off GOMEMLIMIT=3GiB DISPATCH_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN" GOFLAGS="-p=2 -overlay=$N/repro/withdrawn-cut.json" go test -count=3 -v -timeout 400s -run '^TestTesterAGrantWithdrawnMidScanThenAReconnectSendsNothingMore$' ./cmd/dispatch/ 2>&1 | grep -E '^(ok|FAIL|---|panic)|_test\.go:[0-9]+|\.go:[0-9]+:[0-9]+' | grep -v 'cloned from' | cut -c1-400)
for d in $(psql "$LEGION_TEST_PG_DSN" -Atc "select datname from pg_database where datname like 'tester\_rule\_%'"); do psql "$LEGION_TEST_PG_DSN" -Atqc "drop database \"$d\" with (force)"; done
echo "##### a paused holder without the variable"; bash $N/drive-rule-novar.sh > $D/drive-rule-novar.out 2>&1; echo "exit $?"
echo "##### main's listener, then the head's"; bash $N/drive-listener.sh > $D/drive-listener.out 2>&1; echo "exit $?"
[ -z "$(git -C $N/clone status --short)" ] && echo "checkout clean"
