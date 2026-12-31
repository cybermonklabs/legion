#!/usr/bin/env bash
set -u; mkdir -p "${TMPDIR:=/tmp}"; export DISPATCH_TEST_DATABASE_URL="${LEGION_TEST_PG_DSN:-}" BROKER_TEST_DATABASE_URL="${LEGION_TEST_PG_DSN:-}" GOFLAGS=-mod=readonly
W=$(mktemp -d); R=$PWD
(cd packages/daemon && go build -o $W/nats-server github.com/nats-io/nats-server/v2 ); export TESTNATS_SERVER_2_15_4=$W/nats-server; (cd packages/envoy && go build -o $W/natsimage ./internal/testnats/cmd/natsimage) && export LEGION_TEST_NATS_IMAGE_HELPER=$W/natsimage
f() { grep -aE '^\s*--- FAIL|^(ok|FAIL|panic|\?)|_test\.go:[0-9]+: |^\s+Error:|cannot use|undefined|DATA RACE' | cut -c1-360 | head -${1:-150}; }
v() { grep -aE '^\s*--- (FAIL|PASS|SKIP)|^(ok|FAIL|panic)|_test\.go:[0-9]+: |^\s+Error:|Messages:|cannot use|undefined|declared and not used|imported and not used' | cut -c1-420 | head -${1:-60}; }
cd packages/envoy
echo "== bus"; go test -vet=off -count=1 -timeout 900s ./internal/bus -v -run '^(TestStreamCarriedSubjectsAreMainsList|TestStreamCapturesReadsATopicLiterallyAndAllocatesNothing|TestEveryStoredSubjectPatternHasAFamily|TestEveryFamilyTheBusCarriesHasASubjectProjectRow|TestLoginLevelRecordListenerCapture|TestAStartCreatesItsRetentionDurableBeforeItWritesTheStream|TestTheMigrationListsEveryPageOfNamesAndAFailedPageFailsTheStart|TestRecordFollowsThatOverlapInPartTakeNoPrivateWake|TestAnOwningClientLeavesAStreamANewerGenerationStampedUntouched|TestReduceFilterSubjects)$' 2>&1 | v 80
echo "== listener"; go test -vet=off -tags testhooks -count=1 -timeout 900s ./cmd/listener -v -run '^(TestIsLegionWakeSubjectNamesEveryWakeSubjectAndNoOther|TestThePublishRouteRefusesEveryWakeSubject|TestEveryProjectsWakeSubjectIsRetainedByTheStream|TestAStartLeavesPrivateSubjectsOutOfClickHousesDurable|TestTheDurableAcknowledgesAPrivateProjectsWakeAndReportsNone|TestNoSessionFollowsAPrivateProjectsWake)$' 2>&1 | v 60
echo "== natsgrant"; go test -vet=off -count=1 -timeout 900s ./natsgrant -v -run '^TestHostWakeLaneServerRefusesTheHostUser$' 2>&1 | v 20
echo "== natscallout"; go test -vet=off -count=1 -timeout 900s ./internal/cipher/natscallout -v -run '^(TestTheHubAdmitsASessionThroughTheService|TestAScopedDaemonReadsEachSubjectOfItsWakesThroughItsOwnReader)$' 2>&1 | v 20
echo "== layout"; go test -vet=off -count=1 -timeout 900s ./natslayout/... 2>&1 | v 40
echo "== infra"; (cd infra && go test -vet=off -count=1 -timeout 900s ./core -v -run '^TestTheDeletesAndWakesCrossOnlyIntoTheirAccounts$' 2>&1 | v 20)
cd $R/packages/daemon
echo "== intake"; go test -vet=off -count=1 -timeout 900s ./internal/intake -v -run '^TestAScopedDaemonReadsItsPrivateWakesFromTheStreamTheListenerMakes$' 2>&1 | v 20
echo "== end"
