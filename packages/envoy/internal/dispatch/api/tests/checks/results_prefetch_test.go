//go:build testhooks

package checks_test

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestParallelResultsFetchesKeepReadOnlyParity(t *testing.T) {
	t.Parallel()
	for _, branch := range []bool{false, true} {
		t.Run(fmt.Sprintf("branch=%t", branch), func(t *testing.T) {
			t.Parallel()
			pair := newParityPair(t, apitest.FixtureAppPEM(t))
			verification, check := siblingChecks, "k1"
			if branch {
				verification, check = apitest.ParityDefaultBranchCheck, "d1"
			}
			issue := pair.Issue(t, "PFP", verification)
			for _, sha := range []string{behindHeadCommit, apitest.StrayCommit, apitest.IntegrationCommit} {
				pair.Record(t, issue, check, sha)
				if !branch {
					pair.Record(t, issue, "k3", sha)
				}
			}
			pair.each(func(stack *parityStack) {
				var mu sync.Mutex
				seen := map[string]int{}
				together := make(chan struct{})
				arrive := func(sha string) {
					mu.Lock()
					seen[sha]++
					if len(seen) == 3 && seen[sha] == 1 {
						close(together)
					}
					mu.Unlock()
					select {
					case <-together:
					case <-t.Context().Done():
					}
				}
				if branch {
					stack.github.answersCompare(func(_, sha string) (int, string) { arrive(sha); return http.StatusOK, "diverged" })
				} else {
					stack.github.answersPulls(func(sha string) string { arrive(sha); return parityOpenPull(61, apitest.HeadCommit, issue) })
				}
			})
			read := pair.Read(t, issue, "three independent historical fetches")
			if branch {
				read.Calls(t, parityCompare, 3)
			} else {
				read.Calls(t, parityPulls, 3)
			}
			for _, result := range apitest.CheckOf(t, read.writer, check).Results {
				apitest.StandsAt(t, read.writer, check, result.ID, "the historical result", model.CommitOtherCommit, false)
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestSpeculativeCommitAnswersAreAppliedInDocumentOrder(t *testing.T) {
	t.Parallel()
	pair := newParityPair(t, apitest.FixtureAppPEM(t))
	issue := pair.Issue(t, "ORD", siblingChecks)
	pair.Record(t, issue, "k1", behindHeadCommit)
	pair.Record(t, issue, "k3", apitest.HeadCommit)
	pair.each(func(stack *parityStack) {
		later := make(chan struct{})
		doneLater := sync.OnceFunc(func() { close(later) })
		stack.github.answersPulls(func(sha string) string {
			if sha == behindHeadCommit {
				select {
				case <-later:
				case <-t.Context().Done():
				}
				return parityOpenPull(61, apitest.HeadCommit, issue)
			}
			doneLater()
			return parityOpenPull(62, apitest.NewHeadCommit, issue)
		})
	})
	read := pair.Read(t, issue, "reverse-completing fetches")
	read.Calls(t, parityPulls, 2)
	standsAtBasis(t, read.writer, "k3", pair.writer.ids[1], fmt.Sprintf("pull request 61 at %.7s", apitest.HeadCommit))
	rows := parityRows(t, pair.writer.rig.Database)
	if len(rows) != 1 || !rows[fmt.Sprintf("pull request head %s#61 at %s, base main, open, issue %s", parityRepo, apitest.HeadCommit, issue)] {
		t.Errorf("ordered applications left %v, want only pull request 61", rows)
	}
}

func TestAQueuedCommitThatAnotherReadFinishedIsNotAskedAgain(t *testing.T) {
	t.Parallel()
	appKey := apitest.FixtureAppPEM(t)
	for _, fails := range []bool{false, true} {
		t.Run(fmt.Sprintf("the other read fails %t", fails), func(t *testing.T) {
			t.Parallel()
			forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
				rig := newDiscoveryRig(t, appKey, "PFQ")
				rig.Upload(t, parityBeforeMergeCheck)
				other := *rig
				other.issue = testserver.IssueInRepository(t, rig.stack.rig.Handler, "PFO", parityRepo, "Work that names one of the commits").Key
				other.Upload(t, parityBeforeMergeCheck)
				commits := make([]string, core.ResultsReadConcurrencyForTest+1)
				for index := range commits {
					commits[index] = fmt.Sprintf("%040x", 0xc100+index)
					rig.Record(t, commits[index], "k1", "pass", commits[index])
				}
				last := commits[0]
				other.Record(t, "the other read's pass", "k1", "pass", last)
				gate := newPullsGate()
				rig.github.Holds(gate.Hold)
				before := rig.github.Snapshot()
				reading := rig.start(t, t.Context(), caller)
				queued := commits
				for range core.ResultsReadConcurrencyForTest {
					started := testwait.Receive(t, "the read's first commits to reach GitHub", gate.arrived)
					queued = slices.DeleteFunc(slices.Clone(queued), func(sha string) bool { return sha == started })
				}
				if !slices.Equal(queued, []string{last}) {
					t.Fatalf("the read left %v unasked, want %s", queued, last)
				}
				rig.github.Answer(pullsKey(parityRepo, last), discoveryAnswered(parityOpenPull(62, last, rig.issue)))
				finishing := other.start(t, t.Context(), discoveryWriter)
				if asked := testwait.Receive(t, "the other read's commit to reach GitHub", gate.arrived); asked != last {
					t.Fatalf("the other read asked GitHub about %s, want %s", asked, last)
				}
				want := fmt.Sprintf("%s pull request 62 at %.7s", model.CommitAtBasis, last)
				var answer *apitest.DiscoveryAnswer
				if fails {
					want, answer = notKnownResult, &discoveryServerError
				}
				gate.Answer(last, answer)
				other.Finish(t, testwait.Receive(t, "the other read to answer", finishing), discoveryWriter, "the read that finishes the queued commit")
				gate.Release()
				read := rig.Finish(t, testwait.Receive(t, "the read to answer", reading), caller, "the read that queued the commit")
				wantAsked(t, rig.github.Since(before), pullsKey(parityRepo, last), 1)
				rig.wantStands(t, read, "k1", last, want)
			})
		})
	}
}

// A pull request that nobody holds waits for a repository id recorded after its read, so a read of
// GitHub that took long is stored under the time at which it began, not the time of its write.
func TestAFetchedCommitAnswerIsStoredUnderTheTimeOfItsRead(t *testing.T) {
	t.Parallel()
	pair := newParityPair(t, apitest.FixtureAppPEM(t))
	issue := pair.Issue(t, "PFT", siblingChecks)
	pair.Record(t, issue, "k1", apitest.HeadCommit)
	began := pair.clock.Now()
	pair.each(func(stack *parityStack) {
		stack.github.answersPulls(func(string) string {
			pair.clock.advance(20 * time.Second)
			return parityOpenPull(61, apitest.HeadCommit, issue)
		})
	})
	pair.writersRead(t, issue, "a read that GitHub answers twenty seconds later").Calls(t, parityPulls, 1)
	var checkedAt time.Time
	if err := pair.writer.rig.Database.Pool.QueryRow(t.Context(),
		`select checked_at from pull_request_heads where repo = $1 and number = 61`, parityRepo).Scan(&checkedAt); err != nil {
		t.Fatal(err)
	}
	if !checkedAt.Equal(began) {
		t.Errorf("the pull request is stored as read at %s, want %s, when its read began", checkedAt, began)
	}
}

func TestReadOnlyBranchApplicationStoresNoAnswer(t *testing.T) {
	t.Parallel()
	_, database, served := testserver.ResultsGitHubServed(t, map[string]bool{parityRepo: true}, nil, "main",
		func(string, string) (int, string) { return http.StatusOK, "diverged" })
	now := api.ServerResultsNowForTest(served)
	if branch, read, _ := api.ServerBranchesForTest(served).DefaultBranchOf(t.Context(), api.ServerDepsForTest(served).GitHub, api.ServerBranchWriteForTest(served), parityRepo, now); read != delivery.RepositoryReadable || branch != "main" {
		t.Fatalf("resolved branch = %q, read = %v", branch, read)
	}
	var carry delivery.BranchCarry
	fetched := api.ServerBranchesForTest(served).PrefetchDefaultBranchCommit(t.Context(), database.Pool, api.ServerDepsForTest(served).GitHub,
		delivery.HeadAnswers{}, &carry, parityRepo, "main", apitest.HeadCommit, now)
	if fetched == nil {
		t.Fatal("the cold default-branch comparison was not fetched")
	}
	answer, _, _ := api.ServerBranchesForTest(served).ApplyCommitOnBranch(t.Context(), nil, database.Pool, api.ServerDepsForTest(served).GitHub,
		delivery.HeadAnswers{}, &carry, parityRepo, "main", apitest.HeadCommit, now, fetched)
	if answer != delivery.BranchDoesNotCarry {
		t.Fatalf("read-only branch answer = %v, want no", answer)
	}
	if got := parityRows(t, database); len(got) != 0 {
		t.Errorf("a read-only branch application stored %v", got)
	}
}

func TestCancelledBranchApplicationDiscardsACompletedFetch(t *testing.T) {
	t.Parallel()
	_, database, served := testserver.ResultsGitHubServed(t, map[string]bool{parityRepo: true}, nil, "main",
		func(string, string) (int, string) { return http.StatusOK, "diverged" })
	now := api.ServerResultsNowForTest(served)
	if branch, read, _ := api.ServerBranchesForTest(served).DefaultBranchOf(t.Context(), api.ServerDepsForTest(served).GitHub, api.ServerBranchWriteForTest(served), parityRepo, now); read != delivery.RepositoryReadable || branch != "main" {
		t.Fatalf("resolved branch = %q, read = %v", branch, read)
	}
	fetched := api.ServerBranchesForTest(served).PrefetchDefaultBranchCommit(t.Context(), database.Pool, api.ServerDepsForTest(served).GitHub,
		delivery.HeadAnswers{}, nil, parityRepo, "main", apitest.HeadCommit, now)
	if fetched == nil {
		t.Fatal("the cold default-branch comparison was not fetched")
	}
	if got := parityRows(t, database); len(got) != 0 {
		t.Fatalf("the pure fetch stored %v", got)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	answer, _, _ := api.ServerBranchesForTest(served).ApplyCommitOnBranch(ctx, nil, database.Pool, api.ServerDepsForTest(served).GitHub,
		delivery.HeadAnswers{}, nil, parityRepo, "main", apitest.HeadCommit, now, fetched)
	if answer != delivery.BranchUnknown {
		t.Errorf("cancelled branch application = %v, want unknown", answer)
	}
	if got := parityRows(t, database); len(got) != 0 {
		t.Errorf("the cancelled application stored %v", got)
	}
}
