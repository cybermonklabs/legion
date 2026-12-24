#!/usr/bin/env bash
# Runs after the go test chains: c-import's label and control through the label, the real-binary run, the e2e launcher.
set -uo pipefail
T=/legion/scratch/tmp/infra9586-tester
F=$T/fullclone
B="bazel --output_user_root=$TMPDIR/bazel --host_jvm_args=-Xmx1536m"
FL="--config=ci --experimental_convenience_symlinks=ignore --spawn_strategy=local --jobs=2 --local_test_jobs=1 --local_resources=cpu=2 --local_resources=memory=2048"
L=//packages/envoy/internal/textcheck:textcheck_orbit_imports_test
SRC=$T/tbclone $T/row.sh r2-mut-m02b ./internal/dispatch/outbox/ '^TestAStoppedLaneRunReplaysItsSuffixBeforeTheNextRunBatches$' -overlay=$T/mutants3/m02/overlay.json -timeout 600s
for m in m27b m27c; do SRC=$T/tbclone $T/row.sh r2-mut-$m ./cmd/dispatch/ '^TestTheOutboxSendsNothingWhileItsInboxIsRefused$' -overlay=$T/mutants3/$m/overlay.json -timeout 600s; done
cd $F
echo "== c-import label at $(git rev-parse HEAD)"
timeout 2400 $B test $FL $L > $T/r2/cimport-label.log 2>&1; echo "label exit=$?"; grep -E 'PASSED|FAILED|NO STATUS|ERROR' $T/r2/cimport-label.log | head -5
printf 'package outbox\n\nimport _ "github.com/synadia-io/orbit.go/jetstreamext"\n' > $F/packages/envoy/internal/dispatch/outbox/zz_orbit_import_mutant.go
timeout 2400 $B test $FL $L > $T/r2/cimport-label-mutant.log 2>&1; echo "mutant exit=$?"; grep -E 'PASSED|FAILED|NO STATUS|ERROR|imports' $T/r2/cimport-label-mutant.log | head -8
rm -f $F/packages/envoy/internal/dispatch/outbox/zz_orbit_import_mutant.go
for f in $($B info output_path 2>/dev/null)/*/testlogs/packages/envoy/internal/textcheck/textcheck_orbit_imports_test/test.log; do echo "testlog $f"; grep -E 'imports|FAIL|PASS|ok' $f | head -6; done
$B shutdown
echo "== real-binary run"
$T/real2/real-run.sh > $T/real2/real-run.out 2>&1; echo "real exit=$?"
echo "== e2e launcher scripts/e2e/architecture-kinds.sh"
db=tester_archkinds_$$
base=${LEGION_TEST_PG_DSN%/*}
createdb -d "${LEGION_TEST_PG_DSN}" "$db" 2>&1 || psql "$LEGION_TEST_PG_DSN" -c "create database $db" 2>&1
DATABASE_URL="$base/$db?sslmode=disable" ARCHITECTURE_KINDS_E2E_DISPATCH_PORT=29191 ARCHITECTURE_KINDS_E2E_ENVOY_PORT=29193 ARCHITECTURE_KINDS_E2E_GITHUB_PORT=29195 \
  timeout 1500 bash $F/scripts/e2e/architecture-kinds.sh > $T/r2/archkinds.out 2>&1; echo "archkinds exit=$?"
tail -15 $T/r2/archkinds.out
psql "$LEGION_TEST_PG_DSN" -c "drop database if exists $db" 2>&1 | tail -1
echo AFTER DONE
