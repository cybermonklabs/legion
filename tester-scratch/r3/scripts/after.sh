#!/usr/bin/env bash
set -uo pipefail
T=/legion/scratch/tmp/infra9586-tester
F=$T/fullclone
E=$F/packages/envoy
echo "== reviewer C1: a process started while NATS is down"
SRC=$T/fullclone $T/row.sh r3-c1-natsdown ./cmd/dispatch/ '^(TestAProcessStartedWhileNATSIsDownServesAndConnectsLater|TestAServerWhoseBusAnswersLateWithoutTheStreamReportsIt|TestHealthzNamesAMissingStream)$' -v -timeout 900s
jq -r 'select(.Action=="output")|.Output' $T/runs/r3-c1-natsdown.json | grep -E '_test.go:[0-9]+:|--- ' | head -6 | cut -c1-300
echo "== reviewer C2: subject cap probe"
CGO_ENABLED=1 SRC=$T/fullclone $T/row.sh r3-c2-subjectcap ./internal/bus/ '^(TestZZProbeSubjectCapOnTheOutboxInbox)$' -overlay=$T/mutants4/probe-subjectcap/overlay.json -v -timeout 300s
jq -r 'select(.Action=="output")|.Output' $T/runs/r3-c2-subjectcap.json | grep -E 'OBSERVE|--- ' | cut -c1-300
echo "== infra/aws (own module)"
(cd $F/packages/envoy/infra && GOWORK=off GOGC=50 go test -p 1 -count=1 -json -run '^(TestDispatchDefaultsMakeWhatItRunsOn|TestDispatchNetworkOutputsCarryTheMadeNetworksEgress|TestDispatchBootstrapVerifiesOnlyWhatTheRDSBundleCovers|TestDispatchBootstrapTakesTheRootsOfTheServersRegion|TestDispatchAdoptAliasesEachChildToItsRootLevelName|TestDispatchBootstrapNamesEachConnectRoleByItsIndex|TestDispatchBucketNamesAreExactUnderANamePrefix|TestDispatchStartServiceFalseHoldsBackTheService|TestDispatchHoldsBackARefusedReleaseOnlyThroughTheTargetGroup|TestDispatchWithoutDeletionProtectionProtectsNothing|TestDispatchRolesCarryTheBoundary|TestDispatchRefusals|TestDispatchSecretAdministratorsLeadTheDeployers|TestDispatchSecretPoliciesLetTheirReadersRead|TestDispatchRefusesABucketNameTooLongForItsSuffix|TestTheStartCommandStartsOnlyAStoppedDispatchWithNothingHoldingIt|TestDispatchRunsAsItsComponentNamesMachine|TestDispatchRefusesANameNoMachineIDTakes)$' ./aws/ > $T/runs/r3-aws.json 2> $T/runs/r3-aws.stderr; echo "aws exit=$?")
jq -r 'select(.Test != null and (.Test|contains("/")|not) and (.Action=="pass" or .Action=="fail")) | .Action' $T/runs/r3-aws.json | sort | uniq -c
echo "== zzstreamtool"
printf '{"Replace":{"%s":"%s"}}\n' "$E/cmd/zzstreamtool/main.go" "$T/zzst/main.go" > $T/zzst/overlay.json
(cd $E && GOWORK=off go build -overlay=$T/zzst/overlay.json -o $T/bin/zzstreamtool ./cmd/zzstreamtool) && echo built
echo "== real-binary run"
$T/real3/real-run.sh > $T/real3/real-run.out 2>&1; echo "real exit=$?"
echo "== e2e launcher scripts/e2e/architecture-kinds.sh"
db=tester_archkinds_$$
base=${LEGION_TEST_PG_DSN%/*}
psql "$LEGION_TEST_PG_DSN" -c "create database $db" 2>&1 | tail -1
DATABASE_URL="$base/$db?sslmode=disable" ARCHITECTURE_KINDS_E2E_DISPATCH_PORT=29191 ARCHITECTURE_KINDS_E2E_ENVOY_PORT=29193 ARCHITECTURE_KINDS_E2E_GITHUB_PORT=29195 \
  timeout 1500 bash $F/scripts/e2e/architecture-kinds.sh > $T/r3/archkinds.out 2>&1; echo "archkinds exit=$?"
tail -4 $T/r3/archkinds.out
psql "$LEGION_TEST_PG_DSN" -c "drop database if exists $db" 2>&1 | tail -1
B="bazel --output_user_root=$TMPDIR/bazel --host_jvm_args=-Xmx1536m"
FL="--config=ci --experimental_convenience_symlinks=ignore --spawn_strategy=local --jobs=2 --local_test_jobs=1 --local_resources=cpu=2 --local_resources=memory=2048"
L=//packages/envoy/internal/textcheck:textcheck_orbit_imports_test
cd $F
echo "== c-import label at $(git rev-parse HEAD)"
timeout 3000 $B test $FL $L > $T/r3/cimport-label.log 2>&1; echo "label exit=$?"; grep -E 'PASSED|FAILED|NO STATUS|^ERROR' $T/r3/cimport-label.log | head -5
printf 'package outbox\n\nimport _ "github.com/synadia-io/orbit.go/jetstreamext"\n' > $E/internal/dispatch/outbox/zz_orbit_import_mutant.go
timeout 3000 $B test $FL $L > $T/r3/cimport-label-mutant.log 2>&1; echo "mutant exit=$?"
rm -f $E/internal/dispatch/outbox/zz_orbit_import_mutant.go
for f in $($B info output_path 2>/dev/null)/*/testlogs/packages/envoy/internal/textcheck/textcheck_orbit_imports_test/test.log; do echo "testlog $f"; grep -E 'imports|FAIL|PASS' $f | head -4; done
$B shutdown
git -C $F status --short | head -3
echo AFTER DONE
