//go:build testhooks

package checks_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/checkkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/poolguard"
)

func TestAReadRefusedTheClaimNeverAnswersWithoutTheHeadAnotherReadFinds(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		run  func(t *testing.T, rig *discoveryRig, gates *raceGates, b discoveryCaller, head string)
	}{
		{
			name: "B is refused the claim while A holds it, and A stores after B answers",
			run: func(t *testing.T, rig *discoveryRig, gates *raceGates, b discoveryCaller, head string) {
				bClaiming := gates.Hold(raceClaiming, raceB)
				aClaimed := gates.Hold(raceClaimed, raceA)
				bAnswer := rig.startClaimDiscovery(t, raceRead(t.Context(), raceB), b)
				testwait.Receive(t, "B to reach the claim of the commit", bClaiming.arrived)
				aAnswer := rig.start(t, raceRead(t.Context(), raceA), discoveryWriter)
				testwait.Receive(t, "A to take the claim of the commit", aClaimed.arrived)
				bClaiming.Open()
				read := rig.Finish(t, testwait.Receive(t, "B's answer", bAnswer), b, "B's read")
				aClaimed.Open()
				rig.Finish(t, testwait.Receive(t, "A's answer", aAnswer), discoveryWriter, "A's read")
				wantLearnedHead(t, rig, read, head)
			},
		},
		{
			name: "B is refused the claim after A has stored",
			run: func(t *testing.T, rig *discoveryRig, gates *raceGates, b discoveryCaller, head string) {
				bClaiming := gates.Hold(raceClaiming, raceB)
				aClaimed := gates.Hold(raceClaimed, raceA)
				bAnswer := rig.startClaimDiscovery(t, raceRead(t.Context(), raceB), b)
				testwait.Receive(t, "B to reach the claim of the commit", bClaiming.arrived)
				aAnswer := rig.start(t, raceRead(t.Context(), raceA), discoveryWriter)
				testwait.Receive(t, "A to take the claim of the commit", aClaimed.arrived)
				aClaimed.Open()
				rig.Finish(t, testwait.Receive(t, "A's answer", aAnswer), discoveryWriter, "A's read")
				bClaiming.Open()
				read := rig.Finish(t, testwait.Receive(t, "B's answer", bAnswer), b, "B's read")
				wantLearnedHead(t, rig, read, head)
			},
		},
		{
			name: "B's stored-heads check finds the head A stored after B read its bases",
			run: func(t *testing.T, rig *discoveryRig, gates *raceGates, b discoveryCaller, head string) {
				bReading := gates.Hold(raceReadingThrough, raceB)
				bAnswer := rig.startClaimDiscovery(t, raceRead(t.Context(), raceB), b)
				testwait.Receive(t, "B to reach the stored-heads check of the commit", bReading.arrived)
				aAnswer := rig.start(t, raceRead(t.Context(), raceA), discoveryWriter)
				rig.Finish(t, testwait.Receive(t, "A's answer", aAnswer), discoveryWriter, "A's read")
				bReading.Open()
				read := rig.Finish(t, testwait.Receive(t, "B's answer", bAnswer), b, "B's read")
				wantLearnedHead(t, rig, read, head)
			},
		},
		{
			name: "A claims before B's speculative reads, so B asks GitHub itself",
			run: func(t *testing.T, rig *discoveryRig, gates *raceGates, b discoveryCaller, head string) {
				aClaimed := gates.Hold(raceClaimed, raceA)
				aAnswer := rig.start(t, raceRead(t.Context(), raceA), discoveryWriter)
				testwait.Receive(t, "A to take the claim of the commit", aClaimed.arrived)
				before := rig.github.Snapshot()
				read := rig.Finish(t, testwait.Receive(t, "B's answer", rig.startClaimDiscovery(t, raceRead(t.Context(), raceB), b)), b, "B's read")
				asked := rig.github.Since(before)
				t.Logf("B, while A held the claim, asked GitHub %v", asked)
				if stored := learnedHeadRows(t, rig); stored != 0 {
					t.Errorf("while A held the claim, Dispatch stored %d rows of pull request 61, want none: B stores nothing", stored)
				}
				aClaimed.Open()
				rig.Finish(t, testwait.Receive(t, "A's answer", aAnswer), discoveryWriter, "A's read")
				wantLearnedHead(t, rig, read, head)
				wantAsked(t, asked, pullsKey(parityRepo, unheadedCommit), 1)
				if stored := learnedHeadRows(t, rig); stored != 1 {
					t.Errorf("after A's read Dispatch stores %d rows of pull request 61, want A's one", stored)
				}
			},
		},
		{
			name: "A's ask fails, and B, refused by A's claim, answers read_failed",
			run: func(t *testing.T, rig *discoveryRig, gates *raceGates, b discoveryCaller, head string) {
				rig.github.Answer(pullsKey(parityRepo, unheadedCommit), discoveryServerError)
				rig.Finish(t, testwait.Receive(t, "A's answer", rig.start(t, raceRead(t.Context(), raceA), discoveryWriter)), discoveryWriter, "A's read")
				read, asked := rig.Read(t, b, "B's read")
				rig.wantStands(t, read, "k1", passAtUnheaded, notKnownResult)
				rig.wantStands(t, read, "k1", passAtHead, model.CommitAtBasis+" "+head)
				wantPass(t, read, "k1", notKnownPass, head+": yes")
				wantPass(t, read, "k3", notKnownPass, head+": no (fail)")
				wantAsked(t, asked, pullsKey(parityRepo, unheadedCommit), 0)
			},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			forEachCaller(t, func(t *testing.T, b discoveryCaller) {
				rig, head := newDiscoveryIssue(t, apitest.FixtureAppPEM(t), false)
				rig.Record(t, passAtUnheaded, "k1", "pass", unheadedCommit)
				rig.github.Answer(pullsKey(parityRepo, unheadedCommit), discoveryAnswered(parityOpenPull(61, unheadedCommit, rig.issue)))
				gates := newRaceGates(t)
				gates.install(rig.served)
				row.run(t, rig, gates, b, head)
			})
		})
	}
}

// The route queues same-issue writers before prefetch. Exercise the lower-level
// claim races with a writer that enters discovery directly, as internal callers still do.
func (r *discoveryRig) startClaimDiscovery(t *testing.T, ctx context.Context, caller discoveryCaller) <-chan *httptest.ResponseRecorder {
	t.Helper()
	if caller == discoveryReadOnly {
		return r.start(t, ctx, caller)
	}
	settleAndQuiesce(t, r.stack.rig, r.stack.documentClock)
	response := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		answer := httptest.NewRecorder()
		body, _, err := api.ServerReadIssueChecksForTest(r.served, poolguard.WithTransactionTracking(ctx), r.issue, checkkit.NoCommitNamed, false, nil, nil)
		if err != nil {
			http.Error(answer, err.Error(), http.StatusInternalServerError)
		} else {
			issues.AnswerCompatibilityCurrencyForTest(body.Checks, checkkit.NoCommitNamed)
			core.WriteJSON(answer, http.StatusOK, body)
		}
		response <- answer
	}()
	return response
}

func wantLearnedHead(t *testing.T, rig *discoveryRig, read apitest.IssueResults, head string) {
	t.Helper()
	learned := fmt.Sprintf("pull request 61 at %.7s", unheadedCommit)
	rig.wantStands(t, read, "k1", passAtUnheaded, model.CommitAtBasis+" "+learned)
	rig.wantStands(t, read, "k1", passAtHead, model.CommitAtBasis+" "+head)
	rig.wantStands(t, read, "k3", failAtHead, model.CommitAtBasis+" "+head)
	wantPass(t, read, "k1", model.PassStandsYes, head+": yes", learned+": yes")
	wantPass(t, read, "k3", model.PassStandsNo, head+": no (fail)", learned+": no (no_result)")
}

func learnedHeadRows(t *testing.T, rig *discoveryRig) int {
	t.Helper()
	var count int
	if err := rig.stack.rig.Database.Pool.QueryRow(t.Context(),
		`select count(*) from pull_request_heads where repo = $1 and number = 61`, parityRepo).Scan(&count); err != nil {
		t.Fatalf("count the rows of pull request 61: %v", err)
	}
	return count
}

type raceReadKey struct{}

const (
	raceA = "A"
	raceB = "B"
)

func raceRead(ctx context.Context, name string) context.Context {
	return context.WithValue(ctx, raceReadKey{}, name)
}

type racePoint int

const (
	raceReadingThrough racePoint = iota
	raceClaiming
	raceClaimed
)

type raceGates struct {
	t     *testing.T
	gates map[racePoint]map[string]*claimGate
}

type claimGate struct {
	arrived chan struct{}
	release chan struct{}
	reached sync.Once
	opened  sync.Once
}

func newRaceGates(t *testing.T) *raceGates {
	return &raceGates{t: t, gates: map[racePoint]map[string]*claimGate{}}
}

func (g *raceGates) Hold(point racePoint, name string) *claimGate {
	if g.gates[point] == nil {
		g.gates[point] = map[string]*claimGate{}
	}
	gate := &claimGate{arrived: make(chan struct{}), release: make(chan struct{})}
	g.gates[point][name] = gate
	return gate
}

func (g *raceGates) install(served *api.ServerForTest) {
	(*api.ServerResultsReadingThroughForTest(served)) = g.Hook(raceReadingThrough)
	(*api.ServerResultsClaimingForTest(served)) = g.Hook(raceClaiming)
	(*api.ServerResultsClaimedForTest(served)) = g.Hook(raceClaimed)
}

func (g *raceGates) Hook(point racePoint) func(ctx context.Context, repo, sha string) {
	return func(ctx context.Context, _, sha string) {
		name, _ := ctx.Value(raceReadKey{}).(string)
		gate := g.gates[point][name]
		if gate == nil || sha != unheadedCommit {
			return
		}
		gate.reached.Do(func() { close(gate.arrived) })
		select {
		case <-gate.release:
		case <-ctx.Done():
		case <-g.t.Context().Done():
		}
	}
}

func (g *claimGate) Open() {
	g.opened.Do(func() { close(g.release) })
}
