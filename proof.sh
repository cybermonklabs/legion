#!/usr/bin/env bash
set -u; mkdir -p "${TMPDIR:=/tmp}"; export DISPATCH_TEST_DATABASE_URL="${LEGION_TEST_PG_DSN:-}" BROKER_TEST_DATABASE_URL="${LEGION_TEST_PG_DSN:-}" GOFLAGS=-mod=readonly
W=$(mktemp -d); R=$PWD
(cd packages/daemon && go build -o $W/nats-server github.com/nats-io/nats-server/v2 ); export TESTNATS_SERVER_2_15_4=$W/nats-server; (cd packages/envoy && go build -o $W/natsimage ./internal/testnats/cmd/natsimage) && export LEGION_TEST_NATS_IMAGE_HELPER=$W/natsimage
f() { grep -aE '^\s*--- FAIL|^(ok|FAIL|panic|\?)|_test\.go:[0-9]+: |^\s+Error:|cannot use|undefined|DATA RACE' | cut -c1-360 | head -${1:-150}; }
git worktree add -q $W/old HEAD~2 && (cd $W/old/packages/envoy && go build -o $W/old-listener ./cmd/listener) && export ENVOY_LISTENER_OLD_BINARY=$W/old-listener; ls -la $W/old-listener
cd packages/envoy
cat > cmd/listener/zz_test.go <<'G'
//go:build multiprocess

package main

import (
	"fmt"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/testnats"
)

func TestZZTheStepBesideTheBaseBuild(t *testing.T) {
	old, plain := os.Getenv("ENVOY_LISTENER_OLD_BINARY"), cmdtest.Build(t, "envoy-listener")
	uri := mpNATS(t)
	conn := testnats.Connect(t, uri)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	const wake = "private.PUB.notifications.legion.wake"
	look := func(when string) {
		t.Helper()
		info, err := js.StreamInfo(bus.Stream)
		if err != nil {
			t.Fatal(err)
		}
		var keepers []string
		for g := 8; g < 13; g++ {
			if _, err := js.ConsumerInfo(bus.Stream, fmt.Sprintf("keep-to-max-age-g%d", g)); err == nil {
				keepers = append(keepers, fmt.Sprintf("g%d", g))
			}
		}
		ack, err := js.Publish(wake, []byte("{}"))
		t.Logf("SEEN %s: generation %s, %d subjects, the wake among them %t, keepers %v, publish of a wake: stored %t (%v)", when,
			info.Config.Metadata["dispatch.stream-generation"], len(info.Config.Subjects), slices.Contains(info.Config.Subjects, "private.*.notifications.legion.wake"), keepers, ack != nil, err)
		if ack != nil {
			mpEventually(t, 60*time.Second, "the active listener's durable to acknowledge the wake", func() bool {
				durable, err := js.ConsumerInfo(bus.Stream, bus.ListenerDurable(mpMachine))
				return err == nil && durable.AckFloor.Stream >= ack.Sequence && durable.NumAckPending == 0
			})
			t.Logf("SEEN %s: the active listener's durable acknowledged it", when)
		}
	}
	healthy := func(p *mpPod) {
		mpEventually(t, 60*time.Second, p.instance+" to be healthy", func() bool { code, _ := p.health(); return code == http.StatusOK })
	}
	a := mpStartPod(t, old, uri, "pod-old")
	mpWaitActive(t, a, 60*time.Second)
	look("the base build alone")
	b := mpStartPod(t, plain, uri, "pod-new")
	healthy(b)
	look("this build started beside it")
	c := mpStartPod(t, old, uri, "pod-old-again")
	healthy(c)
	look("the base build started again")
	time.Sleep(40 * time.Second)
	look("after a keeper pass of each")
	for _, p := range []*mpPod{a, b, c} {
		for line := range strings.SplitSeq(p.Output.String(), "\n") {
			if strings.Contains(line, "belong to a newer build") || strings.Contains(line, "retention durable deleted") || strings.Contains(line, `"level":"ERROR"`) {
				t.Logf("SEEN log of %s: %.300s", p.instance, line)
			}
		}
	}
}
G
echo "== side by side"; go test -vet=off -tags 'multiprocess testhooks' -count=1 -timeout 900s ./cmd/listener -v -run '^TestZZTheStepBesideTheBaseBuild$' 2>&1 | grep -aE 'SEEN|^\s*--- |^(ok|FAIL|panic)|_test\.go:|undefined|cannot use|imported and' | cut -c1-500 | head -60
rm cmd/listener/zz_test.go
echo "== stamped bus"; go test -vet=off -count=1 -timeout 1200s -ldflags=-X=github.com/nats-io/nats-server/v2/server.gitCommit=e2e7cb1 ./internal/bus 2>&1 | f 20
echo "== two builds"; go test -vet=off -tags 'multiprocess testhooks' -count=1 -timeout 3000s ./cmd/listener -v -run '^TestTwoBuilds' 2>&1 | grep -aE '^\s*--- |^(ok|FAIL|panic)|_test\.go:[0-9]+: .*(want|missing|doubled)' | cut -c1-300 | head -60
echo "== natslive listener"; go test -vet=off -tags 'natslive testhooks' -count=1 -timeout 2400s ./cmd/listener -run '^(TestAnEdgeBusFaultConfirmingASessionAnswersBusUnavailable|TestAnEdgeConfirmsALegionAgentByItsStoredRecord|TestAnEdgeConfirmationThatDoesNotAnswerNamesNoSession|TestAnEdgeRelaysOnlyItsTokensProjects|TestAnEdgeSessionExplicitlyFollowingCIReceivesCopiesAndMarkersOfItsRepository|TestARelaySocketWithNoFreshAnswerHoldsAGitHubEventForItsSession|TestAnEdgeLegionAgentLeaderReadFaultAnswersBusUnavailable|TestAnEdgeFollowsTheLeaderRecordNotTheCachedEntry|TestTheEdgeStartsAndServesUnderItsRenderedGrant|TestASharedListenerMakesTheSpentProofBucketAnEdgeListenerStartsAgainst|TestARoleHeldAtTheEdgeIsReachedThroughASharedListener|TestAnEdgeSessionTakesARoleAnotherSessionHolds|TestAnEdgeSessionIsRelayedARoleMessageWhoseRoleAnotherSessionHolds|TestAnEdgeReadsNoScopeFromAForgedSessionRecord|TestAnEdgeRegistrationTakesNoForgedInterestRow|TestARoleClaimRefreshKeepsTheLeaderRecordsProjects|TestARoleClaimRefreshDropsALeaderRecordNamingNoKey|TestARoleClaimRefreshClearsAForgedRecordsFields|TestARenewalBindsNoCopiedRecord|TestAnEdgeRoleHolderOverARepublishedRecordNamesNoHolder|TestAnEdgeHidesASessionAClaimRefreshedFromARepublishedRecord|TestAnEdgeShowsNoGoneLegionAgentOfTheTokensProject|TestAnEdgeHidesARepublishedRecordOnTheRegistryRoutes|TestAnEdgeClaim409NamesNoRePublishedHolder|TestAnEdgeRoleSendNamesNoRePublishedHolder|TestAnEdgeShowsNoReplacementOverARepublishedRecord|TestAnEdgeHidesAPastWindowRepublishedRecordAsUnknown|TestPruneEdgeInterestsSkipsAnUnadmittedSession|TestAnEdgeRoleMessageReachesNoHolderOfAnotherProjectsRole|TestAServerWrittenRecordReadsAsAbsent|TestAnEdgeRoleClaimWritesNoForgedProjectsBack|TestARelaySocketCarriesFramesAndReceiptsUnderTheEdgeGrant|TestARelaySocketRefusesAnotherSessionsSubjects|TestAProbeOfASocketSessionReadsConnected|TestAnOpenSocketClosesWhenItsTokenIsRevoked|TestAnOpenSocketClosesAfterAResetRevokesItsLogin|TestAnOpenSocketClosesWhenItsPersonLosesTheProject|TestAnOpenSocketClosesWhenTheAnswersProjectsChange|TestAnOpenSocketClosesWhileTheBrokerCannotBeAsked|TestAnOpenSocketClosesWhenItsPersonIsHeld|TestAnOpenSocketClosesWhenItsPersonsDeadlinePasses)$' 2>&1 | f 60
cd infra; echo "== natslive core and gcp"; go test -vet=off -tags natslive -count=1 -timeout 3000s ./core ./gcp 2>&1 | f 40
echo "== end"
