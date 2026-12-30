//go:build testhooks

package checks_test

import (
	"fmt"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestResultsReadersSeeAHeadOnlyAfterTheWriterStoresIt(t *testing.T) {
	t.Parallel()
	rig, head := discoveryWithUnrecordedResult(t)
	key := pullsKey(parityRepo, unheadedCommit)
	rig.github.Answer(key, discoveryAnswered(parityOpenPull(61, unheadedCommit, rig.issue)))
	rig.github.Answer(messagesKey(parityRepo, 61), discoveryAnswered(apitest.CommitListAt(unheadedCommit)))
	entered, resume := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(resume) })
	defer release()
	var held atomic.Bool
	rig.github.Holds(func(_ http.ResponseWriter, request *http.Request, lookup string) bool {
		if lookup != key || !held.CompareAndSwap(false, true) {
			return false
		}
		close(entered)
		select {
		case <-resume:
		case <-request.Context().Done():
		}
		return false
	})
	type settled struct {
		outcome delivery.SettleOutcome
		err     error
	}
	before := rig.github.Snapshot()
	done := make(chan settled, 1)
	go func() {
		outcome, err := api.NewResultsFacts(rig.stack.rig.Deps).Settle(t.Context(), rig.issue,
			delivery.SettlePolicy{Writer: "test", FailedBy: t.Name(), RefuseOnFailure: true}, delivery.NewReadCap(1))
		done <- settled{outcome, err}
	}()
	testwait.Receive(t, "the writer's lookup of the unrecorded head to reach GitHub", entered)
	wantAsked(t, rig.github.Since(before), key, 1)
	for _, caller := range discoveryCallers {
		read := readDiscoveryWithoutSends(t, rig, caller, "the read while the producer is waiting for GitHub")
		wantComparedWith(t, read, "k1", head)
		rig.wantStands(t, read, "k1", passAtUnheaded, "unknown (not_recorded)")
		rig.wantStands(t, read, "k1", passAtHead, model.CommitAtBasis+" "+head)
		wantPass(t, read, "k1", "unknown (not_recorded)", head+": yes")
		wantPass(t, read, "k3", "unknown (not_recorded)", head+": no (fail)")
	}
	if stored := learnedHeadRows(t, rig); stored != 0 {
		t.Errorf("while the writer waits, GET left %d rows for pull request 61, want none", stored)
	}
	release()
	got := testwait.Receive(t, "the writer's settlement to finish", done)
	if got.err != nil || !got.outcome.Complete || got.outcome.Resolved != 1 {
		t.Fatalf("the writer settled %+v, %v; want the one new head resolved", got.outcome, got.err)
	}
	wantAsked(t, rig.github.Since(before), key, 1)
	if stored := learnedHeadRows(t, rig); stored != 1 {
		t.Errorf("after the writer settled, pull request 61 has %d stored rows, want one", stored)
	}
	for _, caller := range discoveryCallers {
		read := readDiscoveryWithoutSends(t, rig, caller, "the read after the producer has stored the head")
		wantLearnedHead(t, rig, read, head)
	}
}

func TestResultsReadersSeeAStoredFailureAlongsideTheKnownHead(t *testing.T) {
	t.Parallel()
	rig, head := discoveryWithUnrecordedResult(t)
	key := pullsKey(parityRepo, unheadedCommit)
	rig.github.Answer(key, discoveryServerError)
	before := rig.github.Snapshot()
	outcome, err := api.NewResultsFacts(rig.stack.rig.Deps).Settle(t.Context(), rig.issue,
		delivery.SettlePolicy{Writer: "test", FailedBy: t.Name()}, delivery.NewReadCap(1))
	if err != nil || outcome.Unread != 1 || outcome.Resolved != 0 {
		t.Fatalf("the writer settled %+v, %v; want the discovery failure stored unread", outcome, err)
	}
	if asked := rig.github.Since(before); asked[key] == 0 {
		t.Fatalf("the writer sent %v, want a lookup of %s", asked, key)
	}
	pool := rig.stack.rig.Database.Pool
	coverage, err := delivery.StoredCommitPullCoverage(t.Context(), pool, parityRepo, []string{unheadedCommit})
	if got := coverage[unheadedCommit]; err != nil || got.Read || got.Unread.Reason != delivery.UnreadReadFailed || got.Unread.By != t.Name() {
		t.Fatalf("stored coverage = %+v, %v; want this writer's recorded failure", got, err)
	}
	rig.github.Answer(key, discoveryAnswered(parityOpenPull(61, unheadedCommit, rig.issue)))
	for _, caller := range discoveryCallers {
		read := readDiscoveryWithoutSends(t, rig, caller, "the read of the producer's failure")
		rig.wantStands(t, read, "k1", passAtUnheaded, notKnownResult)
		rig.wantStands(t, read, "k1", passAtHead, model.CommitAtBasis+" "+head)
		rig.wantStands(t, read, "k3", failAtHead, model.CommitAtBasis+" "+head)
		wantPass(t, read, "k1", notKnownPass, head+": yes")
		wantPass(t, read, "k3", notKnownPass, head+": no (fail)")
	}
	if stored := learnedHeadRows(t, rig); stored != 0 {
		t.Errorf("the failed lookup left %d rows for pull request 61, want none", stored)
	}
}

func discoveryWithUnrecordedResult(t *testing.T) (*discoveryRig, string) {
	t.Helper()
	rig, head := newDiscoveryIssue(t, apitest.FixtureAppPEM(t), false)
	handler, _, _, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Store: rig.stack.rig.Database})
	result := testserver.RecordStored(t, handler, rig.issue, "k1", unheadedCommit)
	rig.ids[passAtUnheaded], rig.names[result.ID] = result.ID, passAtUnheaded
	return rig, head
}

func readDiscoveryWithoutSends(t *testing.T, rig *discoveryRig, caller discoveryCaller, what string) apitest.IssueResults {
	t.Helper()
	counter := rig.stack.counter
	before := len(counter.Requests())
	read, _ := rig.Read(t, caller, what)
	if requests := counter.Requests()[before:]; len(requests) != 0 {
		t.Errorf("%s, by %s, sent %s, want no requests", what, caller.who, coldRequestsText(requests))
	}
	return read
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
