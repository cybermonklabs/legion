//go:build testhooks

package checks_test

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func TestParallelResultsFetchesKeepReadOnlyParity(t *testing.T) {
	t.Parallel()
	branchChecks := apitest.ParityDefaultBranchCheck + "\n" +
		strings.ReplaceAll(apitest.ParityDefaultBranchCheck, "#d1", "#d2") + "\n" +
		strings.ReplaceAll(apitest.ParityDefaultBranchCheck, "#d1", "#d3")
	for _, row := range []struct {
		name, verification string
		checks             [3][]string
		branch             bool
	}{
		{"pull requests of commits", siblingChecks, [3][]string{{"k1", "k3"}, {"k1", "k3"}, {"k1", "k3"}}, false},
		{"branch comparisons of one check", apitest.ParityDefaultBranchCheck, [3][]string{{"d1"}, {"d1"}, {"d1"}}, true},
		{"branch comparisons of three checks", branchChecks, [3][]string{{"d1"}, {"d2"}, {"d3"}}, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pair := newParityPair(t, apitest.FixtureAppPEM(t))
			issue := pair.Issue(t, "PFP", row.verification)
			for index, sha := range []string{behindHeadCommit, apitest.StrayCommit, apitest.IntegrationCommit} {
				for _, check := range row.checks[index] {
					pair.Record(t, issue, check, sha)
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
				if row.branch {
					stack.github.answersCompare(func(_, sha string) (int, string) { arrive(sha); return http.StatusOK, "diverged" })
				} else {
					stack.github.answersPulls(func(sha string) string { arrive(sha); return parityOpenPull(61, apitest.HeadCommit, issue) })
				}
			})
			read := pair.Read(t, issue, "three independent historical fetches")
			if row.branch {
				read.Calls(t, parityCompare, 3)
			} else {
				read.Calls(t, parityPulls, 3)
			}
			for _, checks := range row.checks {
				for _, result := range apitest.CheckOf(t, read.writer, checks[0]).Results {
					apitest.StandsAt(t, read.writer, checks[0], result.ID, "the historical result", model.CommitOtherCommit, false)
				}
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
	if branch, read := api.ServerBranchesForTest(served).DefaultBranchOf(t.Context(), api.ServerDepsForTest(served).GitHub, api.ServerBranchWriteForTest(served), parityRepo, now); read != delivery.RepositoryReadable || branch != "main" {
		t.Fatalf("resolved branch = %q, read = %v", branch, read)
	}
	var carry delivery.BranchCarry
	fetched := api.ServerBranchesForTest(served).PrefetchDefaultBranchCommit(t.Context(), database.Pool, api.ServerDepsForTest(served).GitHub,
		delivery.HeadAnswers{}, &carry, parityRepo, "main", apitest.HeadCommit, now)
	if fetched == nil {
		t.Fatal("the cold default-branch comparison was not fetched")
	}
	answer, _ := api.ServerBranchesForTest(served).ObserveCommitOnBranch(t.Context(), nil, database.Pool, api.ServerDepsForTest(served).GitHub,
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
	if branch, read := api.ServerBranchesForTest(served).DefaultBranchOf(t.Context(), api.ServerDepsForTest(served).GitHub, api.ServerBranchWriteForTest(served), parityRepo, now); read != delivery.RepositoryReadable || branch != "main" {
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
	answer, _ := api.ServerBranchesForTest(served).ObserveCommitOnBranch(ctx, nil, database.Pool, api.ServerDepsForTest(served).GitHub,
		delivery.HeadAnswers{}, nil, parityRepo, "main", apitest.HeadCommit, now, fetched)
	if answer != delivery.BranchUnknown {
		t.Errorf("cancelled branch application = %v, want unknown", answer)
	}
	if got := parityRows(t, database); len(got) != 0 {
		t.Errorf("the cancelled application stored %v", got)
	}
}
