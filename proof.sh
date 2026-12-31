#!/usr/bin/env bash
set -u; mkdir -p "${TMPDIR:=/tmp}"; export DISPATCH_TEST_DATABASE_URL="${LEGION_TEST_PG_DSN:-}" BROKER_TEST_DATABASE_URL="${LEGION_TEST_PG_DSN:-}" GOFLAGS=-mod=readonly
W=$(mktemp -d); R=$PWD
(cd packages/daemon && go build -o $W/nats-server github.com/nats-io/nats-server/v2 ); export TESTNATS_SERVER_2_15_4=$W/nats-server; (cd packages/envoy && go build -o $W/natsimage ./internal/testnats/cmd/natsimage) && export LEGION_TEST_NATS_IMAGE_HELPER=$W/natsimage
f() { grep -aE '^\s*--- FAIL|^(ok|FAIL|panic|\?)|_test\.go:[0-9]+: |^\s+Error:|cannot use|undefined' | cut -c1-330 | head -${1:-60}; }
FILES=$(git diff --name-only HEAD~2 HEAD~1 | grep -E '\.(go|ts|sh)$')
echo "== changed go files"; echo "$FILES"
echo "== gofmt"; gofmt -l $FILES
echo "== uncomment"; go run ./tools/uncomment -check $FILES; echo "exit $?"
echo "== changelog fragments"; bash .github/scripts/changelog-fragments.test.sh 2>&1 | tail -5; echo "exit ${PIPESTATUS[0]}"
cd packages/envoy
echo "== vet envoy"; go vet ./... 2>&1 | tail -20; echo "exit ${PIPESTATUS[0]}"
echo "== vet envoy testhooks"; go vet -tags testhooks ./... 2>&1 | tail -20; echo "exit ${PIPESTATUS[0]}"
echo "== vet infra"; (cd infra && go vet ./... 2>&1 | tail -20; echo "exit ${PIPESTATUS[0]}")
P="./natsgrant/... ./consumernames/... ./natslevel ./natslayout/... ./staticcensus/... ./natscensus/... ./testnatscallout/... ./internal/testnats/... ./internal/cipher/natscallout/..."
echo "== tests"; go test -vet=off -count=1 -timeout 1500s $P 2>&1 | f 80
echo "== tests, testhooks"; go test -vet=off -tags testhooks -count=1 -timeout 1500s ./natsgrant ./consumernames/... ./natslevel ./internal/cipher/natscallout 2>&1 | f 60
echo "== tests, natslive tag of natsgrant"; go test -vet=off -tags natslive -count=1 -timeout 1500s ./natsgrant 2>&1 | f 40
echo "== broker: a daemon held to its projects"; go test -vet=off -tags testhooks -count=1 -timeout 900s ./cmd/cipherd -run '^TestADaemonIsHeldToItsProjectsAtTheHub$' -v 2>&1 | grep -aE '^\s*--- |^(ok|FAIL)|_test\.go:[0-9]+: ' | cut -c1-300 | head -10
echo "== infra tests"; cd infra; go test -vet=off -count=1 -timeout 2400s ./core/... ./gcp/... ./staticcensus/... ./census/... ./barrierread/... 2>&1 | f 60
cd $R/packages/daemon
echo "== vet daemon"; go vet ./...  2>&1 | tail -5; echo "exit ${PIPESTATUS[0]}"
echo "== intake, race"; go test -race -vet=off -count=1 -timeout 2400s ./internal/intake 2>&1 | f
echo "== daemon tests of the grant and the auth service hub"
go test -vet=off -count=1 -timeout 1500s ./internal/daemon -run '^(TestABootedDaemonPresentsItsServiceTokenOnEveryConnectionThroughTheAuthService|TestABootedDaemonStoresItsGithubRateMessages|TestABootedDaemonTakesAMoveWhoseMessageTheStreamLostFromTheRosterOfAReconnect|TestABootedDaemonTakesTheScopedIntakeAcrossAReconnect|TestACopyOnTheLegacySubjectBesideAPrivateOneAppliesOnce|TestADaemonThatCannotPublishTakesTheAccumulatorOffItsCounter|TestAFailedReadOfTheReleasesKeepsTheLastSetAndAReleaseNeverMovesBack|TestAKeyedDaemonsSetIsTheRateReadingsLastList|TestAKeyedDaemonsSetTakesEachListBeforeItsReads|TestAQuietDaemonMessageNamesEveryCallerKindWithNoCalls|TestATokenCommandDaemonsSetIsItsLastSevenDaysOfReleases|TestATokenCommandDaemonsStopReadsItsSetWithoutAFailedRead|TestAWakeOfASessionTheDaemonDoesNotKnowWaitsForNoProjectBarrier|TestAnIssuesEventsAcrossAChangeOfVisibilityApplyOnceInOrder|TestCheckStartNamesTheAccountOfTheDaemonsServiceToken|TestDaemonPermissionsOnRealServers|TestEachFreshGenerationsConnectionIsWatchedForItsReconnect|TestEveryConnectionOfAFreshDaemonDialsAsItsOwn|TestNoDaemonHearsAReportOfAFailedRoleMessage|TestTheAppMessageCarriesTheCallsItsJWTSignedUnderTheirCaller|TestTheBootWaitsOutARefusalOfItsServiceTokenThroughTheAuthService|TestTheDaemonPublishesItsRateEventsUnderItsOwnGrant|TestTheDaemonPublishesOnceClickHousesDurableReadsTheLane|TestTheDaemonsRatePassStopsAfterServingNotWithIt|TestTheWorkflowConnectsThroughTheAuthServiceByItsServiceToken)$' -v 2>&1 | grep -aE '^\s*--- (FAIL|PASS|SKIP)|^(ok|FAIL|panic)|_test\.go:[0-9]+: ' | grep -vE '^\s+--- PASS' | cut -c1-330 | tail -120
echo "== end"
