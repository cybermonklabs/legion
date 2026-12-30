//go:build testhooks

package checks_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestACancelledResultsReadLetsItsFixedComparisonFinish(t *testing.T) {
	t.Parallel()
	for index, token := range coldTokens {
		t.Run(token.name, func(t *testing.T) {
			t.Parallel()
			rig := newColdRig(t)
			c := seedColdCase(t, coldFixture{rig: rig, repo: coldRepo, afterMerge: true})
			rig.recordKeyed(t, c.b, "k6", c.m1)
			atM2 := rig.recordKeyless(t, c.b, "k5", c.m2)
			path := coldComparePath(coldRepo, c.m2, c.m1)
			hold := rig.github.hold(t, path)
			first := rig.server(t, nil)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			request := rig.request(t, coldRoutes[index].path(c.b), token.token).WithContext(ctx)
			before := apitest.ParityStored(t, rig.database)
			mark := rig.github.mark()
			done := make(chan *httptest.ResponseRecorder, 1)
			go func() { done <- first.rig.Serve(request) }()
			testwait.Receive(t, "the uncached fixed comparison to reach GitHub", hold.entered)
			firstSends := rig.github.since(mark)
			if compares := coldCompares(firstSends); len(compares) != 1 || compares[0].Method != http.MethodGet || compares[0].Path != path || compares[0].Query != "per_page=1&page=2" {
				t.Fatalf("the first read sent %s, want the one GET %s?per_page=1&page=2", coldRequestsText(compares), path)
			}
			afterFirstCompare := mark + len(firstSends)
			cancel()
			testwait.Receive(t, "the cancelled reader to return while GitHub is still held", done)
			if after := apitest.ParityStored(t, rig.database); after != before {
				t.Errorf("the cancelled GET changed durable rows before GitHub answered\nbefore %s\nafter %s", before, after)
			}
			pool := rig.database.Pool
			if answer, stored, err := delivery.StoredCommitHolds(t.Context(), pool, coldRepo, c.m2, c.m1); err != nil || stored {
				t.Fatalf("stored comparison while GitHub is held = %v, stored=%t, %v; want no row", answer, stored, err)
			}
			hold.release()

			name := "results-pair:" + coldRepo + ":" + c.m2 + ":" + c.m1
			testwait.Until(t, "the first comparison to release its hold after GitHub answered", func() (string, bool) {
				token, remaining, err := duty.HoldToken(t.Context(), pool, name)
				if err != nil {
					t.Fatal(err)
				}
				if token != "" && remaining <= 0 {
					t.Fatalf("the first comparison's hold lapsed after its caller left: %s", token)
				}
				return token, token == ""
			})
			if answer, stored, err := delivery.StoredCommitHolds(t.Context(), pool, coldRepo, c.m2, c.m1); err != nil || !stored || answer != delivery.Holds {
				t.Fatalf("stored comparison from the first reader = %v, stored=%t, %v; want yes", answer, stored, err)
			}

			route := coldRoutes[1-index]
			read := rig.read(t, rig.server(t, nil), route.path(c.b), token.token, "the other server's read of the same fixed pair")
			coldStands(t, read, "k5", atM2, c.m2, model.CommitAtBasis, "")
			coldNoSends(t, read)
			if sent := rig.github.since(afterFirstCompare); len(sent) != 0 {
				t.Errorf("GitHub received %s after the first comparison, want no later sends", coldRequestsText(sent))
			}
		})
	}
}

func TestAnInterruptedResultsWriterLeavesItsCommitUnrecorded(t *testing.T) {
	t.Parallel()
	rig := newColdRig(t)
	issue := rig.issue(t, coldRepo, "Work whose writer is interrupted", parityBeforeMergeCheck)
	pull := rig.github.opened(coldRepo, issue, 97)
	result := rig.recordKeyless(t, issue, "k1", pull.head)
	path := "/repos/" + coldRepo + "/commits/" + pull.head + "/pulls"
	hold := rig.github.hold(t, path)
	writer := rig.server(t, nil)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	settled := make(chan error, 1)
	before := apitest.ParityStored(t, rig.database)
	mark := rig.github.mark()
	go func() {
		_, err := coldFactsOf(writer).Settle(ctx, issue, delivery.SettlePolicy{Writer: "test", FailedBy: t.Name(), RefuseOnFailure: true}, delivery.NewReadCap(1))
		settled <- err
	}()
	testwait.Receive(t, "the writer's commit-to-pull-request lookup to reach GitHub", hold.entered)
	wantColdCommitPullReads(t, rig.github.since(mark), pull.head)
	cancel()
	if err := testwait.Receive(t, "the interrupted writer to return", settled); !errors.Is(err, context.Canceled) {
		t.Errorf("interrupted writer returned %v, want context cancellation", err)
	}
	hold.release()
	if after := apitest.ParityStored(t, rig.database); after != before {
		t.Errorf("the interrupted writer changed durable rows\nbefore %s\nafter %s", before, after)
	}
	if facts, err := delivery.StoredCommitPullCoverage(t.Context(), rig.database.Pool, coldRepo, []string{pull.head}); err != nil || len(facts) != 0 {
		t.Fatalf("interrupted writer left coverage %v, %v; want no row for %s", facts, err, pull.head)
	}
	coldReadEach(t, rig, issue, func(read coldRead) {
		coldNoSends(t, read)
		coldStands(t, read, "k1", result, pull.head, model.CommitUnknown, "not_recorded")
		coldCause(t, read, causeWant{dependency: "a commit's pull requests",
			fields: map[string]any{"repo": coldRepo, "commit": pull.head}})
	})
}

func TestCompletedEmptyResultsCoverageSurvivesTheOldReadWindow(t *testing.T) {
	t.Parallel()
	rig := newColdRig(t)
	issue := rig.issue(t, coldRepo, "A commit with no pull request", parityBeforeMergeCheck)
	commit := rig.github.stray(coldRepo)
	result := rig.recordKeyless(t, issue, "k1", commit)
	writer := coldSettle{rig: rig, server: rig.server(t, nil)}
	outcome, sent, err := writer.settle(t, issue, delivery.SettlePolicy{Writer: "test", FailedBy: t.Name()}, delivery.NewReadCap(1))
	if err != nil || !outcome.Complete || outcome.Resolved != 1 {
		t.Fatalf("settle %s: %+v, %v; want one resolved empty answer", issue, outcome, err)
	}
	wantColdCommitPullReads(t, sent, commit)
	pool := rig.database.Pool
	coverage, err := delivery.StoredCommitPullCoverage(t.Context(), pool, coldRepo, []string{commit})
	if err != nil || !coverage[commit].Read {
		t.Fatalf("stored coverage for commit %s = %v, %v; want covered", commit, coverage, err)
	}
	for _, route := range coldRoutes {
		read := rig.read(t, rig.server(t, nil), route.path(issue), coldWriter, "the stored empty commit coverage")
		coldNoSends(t, read)
		coldStands(t, read, "k1", result, commit, model.CommitOtherCommit, "")
		later := rig.server(t, nil)
		standingResultsClock(later.rig.Served).Advance(delivery.CommitPullReadStaleAfter + time.Second)
		read = rig.read(t, later, route.path(issue), coldReader, "the same coverage past the old read-through window")
		coldNoSends(t, read)
		coldStands(t, read, "k1", result, commit, model.CommitOtherCommit, "")
		if check, ok := coldCheckOf(t, read, "k1"); ok && check.ComparedNothing != model.ReasonNoPullRequestOrBranch {
			t.Errorf("compared_nothing = %q, want %q", check.ComparedNothing, model.ReasonNoPullRequestOrBranch)
		}
	}
}
