//go:build testhooks

package checks_test

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
	"github.com/sjawhar/envoy/poolguard"
)

var (
	formerC = strings.Repeat("c", 40)
	formerD = strings.Repeat("d", 40)
	formerE = strings.Repeat("e", 40)
)

func formerSecond(seconds int) time.Time {
	return time.Date(2026, 11, 21, 10, 0, 0, 0, time.UTC).Add(time.Duration(seconds) * time.Second)
}

type headWrite struct {
	action, head, before string
	at                   time.Time
}

func pushOf(before, head string, at int) headWrite {
	return headWrite{"synchronize", head, before, formerSecond(at)}
}
func prEventOf(action, head string, at int) headWrite {
	return headWrite{action, head, "", formerSecond(at)}
}

func (r *marksRig) writeHead(t *testing.T, repo string, number int, issue string, w headWrite) {
	t.Helper()
	writeHeadOf(t, r.database, repo, number, issue, w)
}

func writeHeadOf(t *testing.T, database *store.Store, repo string, number int, issue string, w headWrite) {
	t.Helper()
	at, now := w.at, time.Now()
	head := delivery.PullRequestHead{
		Repo: repo, Number: number, HeadSHA: w.head, HeadRef: "legion/work", BaseRef: "main", State: "open",
		AttributionSource: "none", AttributionComplete: true, Title: "The work", EventAt: &at, CheckedAt: &now,
		FromEvent: w.action != "read", Before: w.before, Reopened: w.action == "reopened",
	}
	if issue != "" {
		head.IssueKey, head.AttributionSource = &issue, "title"
	}
	switch w.action {
	case "closed":
		head.State = "closed"
	case "merged":
		head.State, head.MergeCommitSHA, head.MergedAt = "merged", apitest.MergeCommit, &at
	}
	if err := delivery.UpsertPullRequestHead(context.Background(), database.Pool, nil, head); err != nil {
		t.Fatalf("write %s of %s#%d at %.7s: %v", w.action, repo, number, w.head, err)
	}
}

func newSettlingMarksRig(t *testing.T, issues int) *marksRig {
	t.Helper()
	return settleMarksRig(t, newMarksRig(t, issues), issues)
}

func newSettlingMarksResultRig(t *testing.T, issues int) (*marksRig, *testserver.DaemonStepHandler) {
	t.Helper()
	handler, database, _, _ := testserver.NewStepTestServer(t, testserver.TestServerOptions{})
	return settleMarksRig(t, seedMarksRig(t, handler, database, issues), issues), handler
}

func settleMarksRig(t *testing.T, r *marksRig, issues int) *marksRig {
	t.Helper()
	for n := 1; n <= issues; n++ {
		apitest.UploadDocument(t, r.handler, fmt.Sprintf("/api/v1/issues/%s-%d", marksProject, n), "verification.md", marksVerification)
	}
	testserver.AwaitSettledDocuments(t, r.database)
	served, _ := testserver.NewSettlerServer(t, r.database)
	callers, err := r.database.Pool.Leases()
	if err != nil {
		t.Fatalf("open the lease pool: %v", err)
	}
	leases, err := callers.For("check states")
	if err != nil {
		t.Fatalf("reserve a lease connection for the settler: %v", err)
	}
	r.settler = api.NewCheckStatesSettlerForTest((*api.ServerDepsForTest(served)), leases, testserver.CheckStatesTestSchedule, core.CheckStatesHooksForTest{})
	r.Settle(t)
	return r
}

func (r *marksRig) Settle(t *testing.T) []apitest.CheckStatesEvent {
	t.Helper()
	return testserver.SettleOwedBy(t, r.database, r.settler)
}

func (r *marksRig) subjects(t *testing.T, issue string) map[string][]int {
	t.Helper()
	computed, err := api.CheckStatesSettlerComputeForTest(r.settler, poolguard.WithTransactionTracking(t.Context()), issue)
	if err != nil {
		t.Fatalf("compute the states of %s: %v", issue, err)
	}
	subjects := map[string][]int{}
	for _, head := range api.CheckStatesComputedHeadsForTest(&computed) {
		subjects[api.HeadStatesHeadForTest(&head)] = (*api.HeadStatesPullRequestsForTest(&head))
	}
	return subjects
}

func (r *marksRig) requireSubjects(t *testing.T, step, issue, repo string, want map[string][]int) {
	t.Helper()
	got := r.subjects(t, issue)
	if !maps.EqualFunc(got, want, slices.Equal[[]int]) {
		t.Fatalf("after %s, %s's heads are %v, want %v", step, issue, abbreviatedSubjects(got), abbreviatedSubjects(want))
	}
	heads := []string{}
	for head := range want {
		heads = append(heads, repo+"@"+head)
	}
	slices.Sort(heads)
	if published := publishedHeads(t, r.database, issue); !slices.Equal(append([]string{}, published...), heads) {
		t.Fatalf("after %s, %s's published heads are %v, want %v", step, issue, published, heads)
	}
}

func abbreviatedSubjects(subjects map[string][]int) map[string][]int {
	short := map[string][]int{}
	for head, numbers := range subjects {
		short[head[:min(7, len(head))]] = numbers
	}
	return short
}

func (r *marksRig) formerHeadsOf(t *testing.T, repo string, number int) []string {
	t.Helper()
	var heads []string
	for _, held := range r.formerHeads(t) {
		key, sha, _ := strings.Cut(held, "@")
		if strings.EqualFold(key, repo+"#"+strconv.Itoa(number)) {
			heads = append(heads, sha)
		}
	}
	slices.Sort(heads)
	return heads
}

func (r *marksRig) headOf(t *testing.T, repo string, number int) (state, head string) {
	t.Helper()
	if err := r.database.Pool.QueryRow(context.Background(),
		`select state, head_sha from pull_request_heads where repo = $1 and number = $2`, repo, number).Scan(&state, &head); err != nil {
		t.Fatalf("read the row of %s#%d: %v", repo, number, err)
	}
	return state, head
}

func (r *marksRig) requireFormerHeads(t *testing.T, step string, repo string, number int, want ...string) {
	t.Helper()
	want = slices.Clone(want)
	slices.Sort(want)
	if got := r.formerHeadsOf(t, repo, number); !slices.Equal(got, want) {
		t.Fatalf("after %s, %s#%d holds the former heads %v, want %v", step, repo, number, abbreviated(got), abbreviated(want))
	}
}

func (r *marksRig) requireHead(t *testing.T, step string, repo string, number int, state, head string) {
	t.Helper()
	if gotState, gotHead := r.headOf(t, repo, number); gotState != state || gotHead != head {
		t.Fatalf("after %s, %s#%d is %s at %.7s, want %s at %.7s", step, repo, number, gotState, gotHead, state, head)
	}
}

func abbreviated(commits []string) []string {
	short := make([]string, len(commits))
	for index, commit := range commits {
		short[index] = commit[:min(7, len(commit))]
	}
	return short
}

func TestAFormerHeadIsAHeadAPushEventNamed(t *testing.T) {
	t.Parallel()
	const repo = marksOwnRepo

	t.Run("a push records its before and not the head stored before it", func(t *testing.T) {
		t.Parallel()
		r := newSettlingMarksRig(t, 1)
		r.writeHead(t, repo, 70, "ACME-1", prEventOf("opened", apitest.FormerA, 0))
		r.Settle(t)
		before := lastMark(t, r.database)
		r.writeHead(t, repo, 70, "ACME-1", pushOf(apitest.FormerB, formerC, 10))
		r.requireFormerHeads(t, "a push from B to C over A", repo, 70, apitest.FormerB)
		requireMarks(t, marksAfter(t, r.database, before), []string{"ACME-1"}, nil)
		events := r.Settle(t)
		wantEventSet(t, "a push from B to C over A", events,
			apitest.StateWant{Check: "k1", Head: apitest.FormerB, State: "no", Reason: "no_result"}, apitest.StateWant{Check: "k2", Head: apitest.FormerB, State: "no", Reason: "no_result"},
			apitest.StateWant{Check: "k1", Head: formerC, State: "no", Reason: "no_result"}, apitest.StateWant{Check: "k2", Head: formerC, State: "no", Reason: "no_result"})
		r.requireSubjects(t, "a push from B to C over A", "ACME-1", repo, map[string][]int{apitest.FormerB: {70}, formerC: {70}})
	})

	t.Run("a late push after the reconcile learned a newer head records its before alone", func(t *testing.T) {
		t.Parallel()
		r := newSettlingMarksRig(t, 1)
		r.writeHead(t, repo, 71, "ACME-1", prEventOf("opened", apitest.FormerA, 0))
		r.writeHead(t, repo, 71, "ACME-1", prEventOf("read", formerC, 20))
		r.writeHead(t, repo, 71, "ACME-1", pushOf(apitest.FormerA, apitest.FormerB, 10))
		r.requireFormerHeads(t, "the late push from A to B", repo, 71, apitest.FormerA)
		r.requireHead(t, "the late push from A to B", repo, 71, "open", formerC)
		r.Settle(t)
		r.requireSubjects(t, "the late push from A to B", "ACME-1", repo, map[string][]int{apitest.FormerA: {71}, formerC: {71}})
	})

	t.Run("a same-second force push back keeps both heads it replaced", func(t *testing.T) {
		t.Parallel()
		r, daemon := newSettlingMarksResultRig(t, 1)
		r.writeHead(t, repo, 72, "ACME-1", prEventOf("opened", apitest.FormerA, 0))
		r.writeHead(t, repo, 72, "ACME-1", pushOf(apitest.FormerA, apitest.FormerB, 10))
		r.writeHead(t, repo, 72, "ACME-1", pushOf(apitest.FormerB, apitest.FormerA, 10))
		r.requireFormerHeads(t, "the push back", repo, 72, apitest.FormerA, apitest.FormerB)
		r.requireHead(t, "the push back", repo, 72, "open", apitest.FormerB)
		events := r.Settle(t)
		if at := eventsAt(events, repo, apitest.FormerB); len(at) != 2 {
			t.Fatalf("the push back published %v at B, want one event of each check: B, the open head and a former head, is one subject", apitest.EventLines(at))
		}
		r.requireSubjects(t, "the push back", "ACME-1", repo, map[string][]int{apitest.FormerA: {72}, apitest.FormerB: {72}})
		r.writeHead(t, repo, 72, "ACME-1", prEventOf("read", apitest.FormerA, 20))
		r.requireFormerHeads(t, "the reconcile's read of A", repo, 72, apitest.FormerA, apitest.FormerB)
		r.requireHead(t, "the reconcile's read of A", repo, 72, "open", apitest.FormerA)
		r.Settle(t)
		testserver.EachHeadResult(t, daemon, "ACME-1", "k1", "tester", "fail", apitest.FormerB)
		apitest.WantEvents(t, "a tester's fail at B once the reconcile read A", r.Settle(t), apitest.StateWant{Check: "k1", Head: apitest.FormerB, State: "no", Reason: "fail"})
	})

	t.Run("a duplicate delivery records once and marks nothing more", func(t *testing.T) {
		t.Parallel()
		r := newSettlingMarksRig(t, 1)
		r.writeHead(t, repo, 73, "ACME-1", prEventOf("opened", apitest.FormerA, 0))
		r.writeHead(t, repo, 73, "ACME-1", pushOf(apitest.FormerA, apitest.FormerB, 10))
		before := lastMark(t, r.database)
		r.writeHead(t, repo, 73, "ACME-1", pushOf(apitest.FormerA, apitest.FormerB, 10))
		r.requireFormerHeads(t, "the push delivered twice", repo, 73, apitest.FormerA)
		requireMarks(t, marksAfter(t, r.database, before), nil, []string{"ACME-1"})
	})

	t.Run("a head the reconcile learns records no former head", func(t *testing.T) {
		t.Parallel()
		r, daemon := newSettlingMarksResultRig(t, 1)
		r.writeHead(t, repo, 74, "ACME-1", prEventOf("opened", apitest.FormerA, 0))
		r.writeHead(t, repo, 74, "ACME-1", prEventOf("read", formerC, 20))
		r.requireFormerHeads(t, "the reconcile's move from A to C", repo, 74)
		r.Settle(t)
		testserver.EachHeadResult(t, daemon, "ACME-1", "k1", "tester", "fail", apitest.FormerA)
		if events := r.Settle(t); len(events) != 0 {
			t.Fatalf("a result at A, which no push named, published %v, want nothing", apitest.EventLines(events))
		}
		r.requireSubjects(t, "a result at A", "ACME-1", repo, map[string][]int{formerC: {74}})
	})

	t.Run("a force push back to a head leaves it the open head and one former head", func(t *testing.T) {
		t.Parallel()
		r := newSettlingMarksRig(t, 1)
		r.writeHead(t, repo, 75, "ACME-1", prEventOf("opened", apitest.FormerA, 0))
		r.writeHead(t, repo, 75, "ACME-1", pushOf(apitest.FormerA, apitest.FormerB, 10))
		r.writeHead(t, repo, 75, "ACME-1", pushOf(apitest.FormerB, apitest.FormerA, 20))
		r.requireFormerHeads(t, "the push back to A", repo, 75, apitest.FormerA, apitest.FormerB)
		r.requireHead(t, "the push back to A", repo, 75, "open", apitest.FormerA)
		events := r.Settle(t)
		wantEventSet(t, "the push back to A", eventsAt(events, repo, apitest.FormerA),
			apitest.StateWant{Check: "k1", Head: apitest.FormerA, State: "no", Reason: "no_result"}, apitest.StateWant{Check: "k2", Head: apitest.FormerA, State: "no", Reason: "no_result"})
		r.requireSubjects(t, "the push back to A", "ACME-1", repo, map[string][]int{apitest.FormerA: {75}, apitest.FormerB: {75}})
	})

	t.Run("a result's commit alone makes no former head", func(t *testing.T) {
		t.Parallel()
		r := newSettlingMarksRig(t, 1)
		r.writeHead(t, repo, 76, "ACME-1", prEventOf("opened", formerD, 0))
		r.storedPass(t, "ACME-1", repo)
		if heads := r.formerHeads(t); slices.ContainsFunc(heads, func(held string) bool { return strings.HasSuffix(held, "@"+apitest.HeadCommit) }) {
			t.Fatalf("the former heads are %v, want none at %.7s, the commit of a result no push named", heads, apitest.HeadCommit)
		}
		if at := eventsAt(r.Settle(t), repo, apitest.HeadCommit); len(at) != 0 {
			t.Fatalf("a result at a commit no event named published %v, want nothing", apitest.EventLines(at))
		}
		r.requireSubjects(t, "a result at a commit no event named", "ACME-1", repo, map[string][]int{formerD: {76}})
	})
}

func TestAMergedPullRequestKeepsItsFormerHeads(t *testing.T) {
	t.Parallel()
	const repo = marksOwnRepo
	r := newMarksRig(t, 1)

	r.writeHead(t, repo, 70, "ACME-1", prEventOf("opened", apitest.FormerA, 0))
	r.writeHead(t, repo, 70, "ACME-1", pushOf(apitest.FormerA, apitest.FormerB, 10))
	r.writeHead(t, repo, 70, "ACME-1", pushOf(apitest.FormerB, formerC, 20))
	r.requireFormerHeads(t, "two pushes", repo, 70, apitest.FormerA, apitest.FormerB)
	r.writeHead(t, repo, 70, "ACME-1", prEventOf("merged", formerC, 30))
	r.requireHead(t, "the merge", repo, 70, "merged", formerC)
	r.requireFormerHeads(t, "the merge", repo, 70, apitest.FormerA, apitest.FormerB)

	r.writeHead(t, repo, 70, "ACME-1", prEventOf("closed", apitest.FormerB, 25))
	r.requireFormerHeads(t, "a delayed close after the merge was stored", repo, 70, apitest.FormerA, apitest.FormerB)
	r.writeHead(t, repo, 70, "ACME-1", prEventOf("reopened", formerC, 40))
	r.requireHead(t, "an attempted reopen", repo, 70, "merged", formerC)
	r.requireFormerHeads(t, "an attempted reopen", repo, 70, apitest.FormerA, apitest.FormerB)

	r.writeHead(t, repo, 71, "ACME-1", prEventOf("opened", apitest.FormerA, 0))
	r.writeHead(t, repo, 71, "ACME-1", pushOf(apitest.FormerA, apitest.FormerB, 10))
	r.requireFormerHeads(t, "the push to #71", repo, 71, apitest.FormerA)
	r.writeHead(t, repo, 71, "ACME-1", prEventOf("closed", apitest.FormerB, 20))
	r.requireHead(t, "the unmerged close", repo, 71, "closed", apitest.FormerB)
	r.requireFormerHeads(t, "the unmerged close", repo, 71)
}
func TestAPullRequestsFormerHeadsEndWithItsOpenLifetime(t *testing.T) {
	t.Parallel()
	const repo = marksOwnRepo

	t.Run("a merge ends settlement at the retained former head", func(t *testing.T) {
		t.Parallel()
		r := newSettlingMarksRig(t, 2)
		r.writeHead(t, repo, 80, "ACME-1", prEventOf("opened", apitest.FormerA, 0))
		r.writeHead(t, repo, 80, "ACME-1", pushOf(apitest.FormerA, apitest.FormerB, 10))
		r.Settle(t)
		r.requireSubjects(t, "the push", "ACME-1", repo, map[string][]int{apitest.FormerA: {80}, apitest.FormerB: {80}})
		before := lastMark(t, r.database)
		r.writeHead(t, repo, 80, "ACME-1", prEventOf("merged", apitest.FormerB, 20))
		r.requireFormerHeads(t, "the merge", repo, 80, apitest.FormerA)
		requireMarks(t, marksAfter(t, r.database, before), []string{"ACME-1"}, nil)
		r.Settle(t)
		r.requireSubjects(t, "the merge", "ACME-1", repo, map[string][]int{})
	})

	t.Run("a close and a reopen end the old lifetime's, and a delayed push from before them restores none", func(t *testing.T) {
		t.Parallel()
		r := newSettlingMarksRig(t, 2)
		r.writeHead(t, repo, 81, "ACME-1", prEventOf("opened", apitest.FormerA, 0))
		r.writeHead(t, repo, 81, "ACME-1", pushOf(apitest.FormerA, apitest.FormerB, 10))
		r.writeHead(t, repo, 81, "ACME-1", prEventOf("closed", apitest.FormerB, 20))
		r.requireFormerHeads(t, "the close", repo, 81)
		r.writeHead(t, repo, 81, "ACME-1", prEventOf("reopened", apitest.FormerB, 30))
		r.writeHead(t, repo, 81, "ACME-1", pushOf(apitest.FormerB, formerC, 15))
		r.requireFormerHeads(t, "the reopen and the delayed push", repo, 81)
		r.requireHead(t, "the reopen and the delayed push", repo, 81, "open", apitest.FormerB)
		r.Settle(t)
		r.requireSubjects(t, "the reopen and the delayed push", "ACME-1", repo, map[string][]int{apitest.FormerB: {81}})
	})

	t.Run("a reopen delivered before its close ends them and the late close leaves the pull request open", func(t *testing.T) {
		t.Parallel()
		r := newSettlingMarksRig(t, 2)
		r.writeHead(t, repo, 82, "ACME-1", prEventOf("opened", apitest.FormerA, 0))
		r.writeHead(t, repo, 82, "ACME-1", pushOf(apitest.FormerA, apitest.FormerB, 10))
		r.writeHead(t, repo, 82, "ACME-1", prEventOf("reopened", apitest.FormerB, 30))
		r.requireFormerHeads(t, "the reopen", repo, 82)
		r.writeHead(t, repo, 82, "ACME-1", prEventOf("closed", apitest.FormerB, 20))
		r.requireHead(t, "the late close", repo, 82, "open", apitest.FormerB)
		r.requireFormerHeads(t, "the late close", repo, 82)
		r.Settle(t)
		r.requireSubjects(t, "the late close", "ACME-1", repo, map[string][]int{apitest.FormerB: {82}})
	})

	t.Run("a close delivered after a later push keeps that push's former head alone", func(t *testing.T) {
		t.Parallel()
		r, daemon := newSettlingMarksResultRig(t, 2)
		r.writeHead(t, repo, 83, "ACME-1", prEventOf("opened", apitest.FormerA, 0))
		r.writeHead(t, repo, 83, "ACME-1", pushOf(apitest.FormerA, apitest.FormerB, 10))
		r.writeHead(t, repo, 83, "ACME-1", pushOf(formerC, formerD, 30))
		r.writeHead(t, repo, 83, "ACME-1", prEventOf("closed", apitest.FormerB, 20))
		r.requireHead(t, "the late close", repo, 83, "open", formerD)
		r.requireFormerHeads(t, "the late close", repo, 83, formerC)
		var closedAt time.Time
		if err := r.database.Pool.QueryRow(context.Background(),
			`select closed_at from pull_request_heads where repo = $1 and number = 83`, repo).Scan(&closedAt); err != nil || !closedAt.Equal(formerSecond(20)) {
			t.Fatalf("%s#83's closed_at = %v, %v; want %s, the late close's", repo, closedAt, err, formerSecond(20))
		}
		r.Settle(t)
		testserver.EachHeadResult(t, daemon, "ACME-1", "k1", "tester", "fail", apitest.FormerA)
		if events := r.Settle(t); len(events) != 0 {
			t.Fatalf("a result at A, of the lifetime before the close, published %v, want nothing", apitest.EventLines(events))
		}
		testserver.EachHeadResult(t, daemon, "ACME-1", "k1", "tester", "fail", formerC)
		apitest.WantEvents(t, "a result at C", r.Settle(t), apitest.StateWant{Check: "k1", Head: formerC, State: "no", Reason: "fail"})
	})

	t.Run("a reopen of an open pull request that ends a shared former head marks the issue", func(t *testing.T) {
		t.Parallel()
		r := newSettlingMarksRig(t, 2)
		r.writeHead(t, repo, 84, "ACME-1", prEventOf("opened", apitest.FormerA, 0))
		r.writeHead(t, repo, 84, "ACME-1", pushOf(apitest.FormerA, apitest.FormerB, 10))
		r.writeHead(t, repo, 85, "ACME-1", prEventOf("opened", apitest.FormerA, 0))
		r.requireFormerHeads(t, "the push of #84", repo, 84, apitest.FormerA)
		r.Settle(t)
		before := lastMark(t, r.database)
		r.writeHead(t, repo, 84, "ACME-1", prEventOf("reopened", apitest.FormerB, 40))
		r.requireFormerHeads(t, "the reopen of #84", repo, 84)
		requireMarks(t, marksAfter(t, r.database, before), []string{"ACME-1"}, []string{"ACME-2"})
		r.Settle(t)
		r.requireSubjects(t, "the reopen of #84", "ACME-1", repo, map[string][]int{apitest.FormerA: {85}, apitest.FormerB: {84}})
	})

	t.Run("a close of a linked pull request at a shared head marks the linking issue", func(t *testing.T) {
		t.Parallel()
		r := newSettlingMarksRig(t, 2)
		r.link(t, "ACME-2", "https://github.com/"+marksLinkedRepo+"/pull/86")
		r.link(t, "ACME-2", "https://github.com/"+marksLinkedRepo+"/pull/87")
		r.writeHead(t, marksLinkedRepo, 86, "", prEventOf("opened", apitest.FormerA, 0))
		r.writeHead(t, marksLinkedRepo, 87, "", prEventOf("opened", apitest.FormerA, 0))
		r.Settle(t)
		r.requireSubjects(t, "the two linked pull requests at A", "ACME-2", marksLinkedRepo, map[string][]int{apitest.FormerA: {86, 87}})
		before := lastMark(t, r.database)
		r.writeHead(t, marksLinkedRepo, 86, "", prEventOf("closed", apitest.FormerA, 10))
		requireMarks(t, marksAfter(t, r.database, before), []string{"ACME-2"}, []string{"ACME-1"})
		r.requireHead(t, "the close of #86", marksLinkedRepo, 87, "open", apitest.FormerA)
		r.Settle(t)
		r.requireSubjects(t, "the close of #86", "ACME-2", marksLinkedRepo, map[string][]int{apitest.FormerA: {87}})
	})

	t.Run("a push after the reopen delivered before it, and a delayed push after it, keep both", func(t *testing.T) {
		t.Parallel()
		r, daemon := newSettlingMarksResultRig(t, 2)
		r.writeHead(t, repo, 88, "ACME-1", prEventOf("opened", apitest.FormerB, 0))
		r.writeHead(t, repo, 88, "ACME-1", prEventOf("closed", apitest.FormerB, 5))
		r.writeHead(t, repo, 88, "ACME-1", pushOf(formerC, formerD, 12))
		r.writeHead(t, repo, 88, "ACME-1", prEventOf("reopened", apitest.FormerB, 10))
		r.writeHead(t, repo, 88, "ACME-1", pushOf(apitest.FormerB, formerC, 11))
		r.writeHead(t, repo, 88, "ACME-1", pushOf(apitest.FormerA, apitest.FormerB, 3))
		r.requireFormerHeads(t, "the pushes after the reopen and one before the close", repo, 88, apitest.FormerB, formerC)
		r.requireHead(t, "the pushes", repo, 88, "open", formerD)
		r.Settle(t)
		testserver.EachHeadResult(t, daemon, "ACME-1", "k1", "tester", "fail", apitest.FormerB)
		apitest.WantEvents(t, "a result at B", r.Settle(t), apitest.StateWant{Check: "k1", Head: apitest.FormerB, State: "no", Reason: "fail"})
		testserver.EachHeadResult(t, daemon, "ACME-1", "k1", "tester", "fail", apitest.FormerA)
		if events := r.Settle(t); len(events) != 0 {
			t.Fatalf("a result at A, the pre-close push's before, published %v, want nothing", apitest.EventLines(events))
		}
	})

	t.Run("decision B's cases", func(t *testing.T) {
		t.Parallel()
		r := newSettlingMarksRig(t, 2)
		r.writeHead(t, repo, 89, "ACME-1", prEventOf("opened", apitest.FormerA, 0))
		r.writeHead(t, repo, 89, "ACME-1", pushOf(apitest.FormerA, apitest.FormerB, 10))
		r.writeHead(t, repo, 89, "ACME-1", prEventOf("closed", apitest.FormerB, 10))
		r.writeHead(t, repo, 89, "ACME-1", prEventOf("reopened", apitest.FormerB, 10))
		r.requireFormerHeads(t, "a push, the close and the reopen of one second", repo, 89)

		r.writeHead(t, repo, 90, "ACME-1", prEventOf("opened", apitest.FormerB, 0))
		r.writeHead(t, repo, 90, "ACME-1", prEventOf("reopened", apitest.FormerB, 10))
		r.writeHead(t, repo, 90, "ACME-1", pushOf(apitest.FormerB, formerC, 10))
		r.writeHead(t, repo, 90, "ACME-1", prEventOf("closed", apitest.FormerB, 10))
		r.requireFormerHeads(t, "a push in the reopen's own second", repo, 90)
		r.requireHead(t, "a push in the reopen's own second", repo, 90, "open", formerC)

		r.writeHead(t, repo, 91, "ACME-1", prEventOf("opened", apitest.FormerB, 0))
		r.writeHead(t, repo, 91, "ACME-1", prEventOf("closed", apitest.FormerB, 5))
		r.writeHead(t, repo, 91, "ACME-1", prEventOf("reopened", apitest.FormerB, 10))
		r.writeHead(t, repo, 91, "ACME-1", pushOf(apitest.FormerB, formerC, 11))
		r.requireFormerHeads(t, "a push a second after the reopen", repo, 91, apitest.FormerB)

		r.writeHead(t, repo, 92, "ACME-1", prEventOf("opened", apitest.FormerB, 10))
		r.writeHead(t, repo, 92, "ACME-1", pushOf(apitest.FormerB, formerC, 10))
		r.requireFormerHeads(t, "opened and a push of one second", repo, 92, apitest.FormerB)
		r.Settle(t)
		r.requireSubjects(t, "decision B's cases", "ACME-1", repo, map[string][]int{apitest.FormerB: {89, 91, 92}, formerC: {90, 91, 92}})
	})

	t.Run("a move of the pull request to another issue marks both", func(t *testing.T) {
		t.Parallel()
		r := newSettlingMarksRig(t, 2)
		r.writeHead(t, repo, 93, "ACME-1", prEventOf("opened", apitest.FormerA, 0))
		r.writeHead(t, repo, 93, "ACME-1", pushOf(apitest.FormerA, apitest.FormerB, 10))
		r.Settle(t)
		r.requireSubjects(t, "the push", "ACME-1", repo, map[string][]int{apitest.FormerA: {93}, apitest.FormerB: {93}})
		before := lastMark(t, r.database)
		r.writeHead(t, repo, 93, "ACME-2", prEventOf("read", apitest.FormerB, 20))
		requireMarks(t, marksAfter(t, r.database, before), []string{"ACME-1", "ACME-2"}, nil)
		r.requireFormerHeads(t, "the move", repo, 93, apitest.FormerA)
		events := r.Settle(t)
		r.requireSubjects(t, "the move", "ACME-1", repo, map[string][]int{})
		r.requireSubjects(t, "the move", "ACME-2", repo, map[string][]int{apitest.FormerA: {93}, apitest.FormerB: {93}})
		for _, event := range events {
			if event.Issue != "ACME-2" {
				t.Fatalf("the move published %s on %s, want ACME-2's states alone", event.Line(), event.Issue)
			}
		}
	})

	t.Run("of two pull requests at one head, the one that stays open keeps it", func(t *testing.T) {
		t.Parallel()
		r := newSettlingMarksRig(t, 2)
		r.writeHead(t, repo, 94, "ACME-1", prEventOf("opened", formerE, 0))
		r.writeHead(t, repo, 94, "ACME-1", pushOf(formerE, apitest.FormerA, 10))
		r.writeHead(t, repo, 95, "ACME-1", prEventOf("opened", apitest.FormerA, 0))
		r.Settle(t)
		before := lastMark(t, r.database)
		r.writeHead(t, repo, 94, "ACME-1", prEventOf("closed", apitest.FormerA, 20))
		requireMarks(t, marksAfter(t, r.database, before), []string{"ACME-1"}, nil)
		r.requireFormerHeads(t, "the close of #94", repo, 94)
		r.requireHead(t, "the close of #94", repo, 95, "open", apitest.FormerA)
		r.Settle(t)
		r.requireSubjects(t, "the close of #94", "ACME-1", repo, map[string][]int{apitest.FormerA: {95}})
	})

	t.Run("a reopen that ends a shared former head leaves the head's state to the pull request still at it", func(t *testing.T) {
		t.Parallel()
		rig := testserver.NewCheckStatesRig(t, apitest.CheckStatesWithCI)
		writeHeadOf(t, rig.Database, apitest.CiJobRepository, 70, rig.Issue, prEventOf("opened", apitest.EachHeadH1, 0))
		writeHeadOf(t, rig.Database, apitest.CiJobRepository, 70, rig.Issue, pushOf(apitest.EachHeadH1, eachHeadH2, 10))
		writeHeadOf(t, rig.Database, apitest.CiJobRepository, 71, rig.Issue, prEventOf("opened", apitest.EachHeadH1, 0))
		rig.Ci.Webhook(apitest.CiJobRepository, apitest.EachHeadH1, apitest.CheckStatesJob, 700, "completed", "success", "2026-11-21T10:00:05Z")
		if at := apitest.EventsOfCheck(testserver.SettleOwed(t, rig), "k3", apitest.EachHeadH1); len(at) != 1 || at[0].State() != "yes" || !slices.Equal(at[0].Payload.PullRequests, []int{70, 71}) {
			t.Fatalf("k3 at H1, which the record of H1 proves, published %v, want yes naming [70 71]", apitest.EventLines(at))
		}
		before := lastMark(t, rig.Database)
		writeHeadOf(t, rig.Database, apitest.CiJobRepository, 70, rig.Issue, prEventOf("reopened", eachHeadH2, 40))
		requireMarks(t, marksAfter(t, rig.Database, before), []string{rig.Issue}, nil)
		if at := eventsAt(testserver.SettleOwed(t, rig), apitest.CiJobRepository, apitest.EachHeadH1); len(at) != 0 {
			t.Fatalf("the reopen of #70 at H2 published %v at H1, want nothing: k3 stays yes for #71", apitest.EventLines(at))
		}
		wantPublished(t, "the reopen of #70 at H2", rig, "k3", apitest.CiJobRepository, apitest.EachHeadH1, stateAt{state: "yes", ciCase: "success", roles: []string{core.CiResultRoleForTest}})
		if numbers := computedPullRequests(t, rig, apitest.CiJobRepository, apitest.EachHeadH1); !slices.Equal(numbers, []int{71}) {
			t.Fatalf("H1 after the reopen names the pull requests %v, want [71]", numbers)
		}
	})

	t.Run("a close of a linked pull request at a shared head leaves the head's state to the pull request still open there", func(t *testing.T) {
		t.Parallel()
		rig := testserver.NewCheckStatesRig(t, apitest.CheckStatesWithCI)
		const linked = "acme/gadgets"
		for _, number := range []int{70, 71} {
			rig.Exec(t, `insert into issue_external_links (issue_key, url, kind) values ($1, $2, 'url')`,
				rig.Issue, "https://github.com/"+linked+"/pull/"+strconv.Itoa(number))
			writeHeadOf(t, rig.Database, linked, number, "", prEventOf("opened", apitest.EachHeadH1, 0))
		}
		rig.Ci.Webhook(linked, apitest.EachHeadH1, apitest.CheckStatesJob, 700, "completed", "success", "2026-11-21T10:00:05Z")
		if at := apitest.EventsOfCheck(testserver.SettleOwed(t, rig), "k3", apitest.EachHeadH1); len(at) != 1 || at[0].State() != "yes" {
			t.Fatalf("k3 at H1, which the record of H1 proves, published %v, want yes", apitest.EventLines(at))
		}
		before := lastMark(t, rig.Database)
		writeHeadOf(t, rig.Database, linked, 70, "", prEventOf("closed", apitest.EachHeadH1, 10))
		requireMarks(t, marksAfter(t, rig.Database, before), []string{rig.Issue}, nil)
		if at := eventsAt(testserver.SettleOwed(t, rig), linked, apitest.EachHeadH1); len(at) != 0 {
			t.Fatalf("the close of #70 at H1 published %v, want nothing: k3 stays yes for #71", apitest.EventLines(at))
		}
		wantPublished(t, "the close of #70 at H1", rig, "k3", linked, apitest.EachHeadH1, stateAt{state: "yes", ciCase: "success", roles: []string{core.CiResultRoleForTest}})
		if numbers := computedPullRequests(t, rig, linked, apitest.EachHeadH1); !slices.Equal(numbers, []int{71}) {
			t.Fatalf("H1 of %s after the close names the pull requests %v, want [71]", linked, numbers)
		}
	})
}

func computedPullRequests(t *testing.T, rig *testserver.CheckStatesRig, repo, head string) []int {
	t.Helper()
	computed, err := api.CheckStatesSettlerComputeForTest(rig.Settler, poolguard.WithTransactionTracking(t.Context()), rig.Issue)
	if err != nil {
		t.Fatalf("compute the states of %s: %v", rig.Issue, err)
	}
	for _, at := range api.CheckStatesComputedHeadsForTest(&computed) {
		if api.HeadStatesRepoForTest(&at) == repo && api.HeadStatesHeadForTest(&at) == head {
			return (*api.HeadStatesPullRequestsForTest(&at))
		}
	}
	return nil
}

func wantNoStateAt(t *testing.T, what string, database *store.Store, issue, repo, head string, checks ...string) {
	t.Helper()
	if holdsPublishedSet(t, database, issue, repo, head) {
		t.Fatalf("%s: a set of checks at %.7s of %s is still published", what, head, repo)
	}
	for _, check := range checks {
		if _, held := apitest.PublishedRow(t, database, issue, repo, head, check); held {
			t.Fatalf("%s: the state of %s at %.7s of %s is still published", what, check, head, repo)
		}
	}
}

// TestAFormerHeadOfAnOpenPullRequestKeepsItsStates: #70 moves from H1 to H2 while the tester tests
// H1, and the tester's results at H1 still publish its states there.
//
// In the first case the implementer passes k1 and k2 at H1, a push moves #70 to H2, and the tester
// records a fail of k2 at H1: one event, naming #70, k2 at H1 unknown for pass_and_fail, the state
// of a commit holding a pass and a fail, as at an open head. Its retraction publishes k2 at H1
// back to yes. Once #70 is closed no state of H1 or H2 is published any more, and a later result
// at H1 publishes nothing. In the second case nobody passed before the move, and the tester's
// passes of k1 and k2 at H1 after it publish yes at H1, from the tester. In the third, H1's record
// holds k3's run in progress when #70 moves; the run at H2 concludes with success, and k3 at H2 is
// published yes while k3 at H1 stays no for not_completed: a later head's result never counts at a
// former head, and a later settle publishes nothing at H1. In the fourth, H1's record holds job A's
// run in progress and no run of job B when #70 moves: job A's late success at H1 marks ACME-1
// through H1's former head row (check_states_owe_commit) and is published yes at H1, while k4
// stays no, absent, with no request to GitHub. It fails where no settler keeps a former head, and
// its cases that wait for a state fail at a settler that appends no check.state_changed; with
// check_states_owe_commit marking no former head, the fourth fails at its mark.
func TestAFormerHeadOfAnOpenPullRequestKeepsItsStates(t *testing.T) {
	t.Parallel()
	t.Run("a fail at the tested head after a move", func(t *testing.T) {
		t.Parallel()
		rig := testserver.NewCheckStatesRig(t, apitest.CheckStatesTwoChecks)
		pushHead(t, rig.Database, apitest.CiJobRepository, 70, "", apitest.EachHeadH1, rig.Issue, formerSecond(0))
		wantEventSet(t, "#70 opens at H1", testserver.SettleOwed(t, rig),
			apitest.StateWant{Check: "k1", Head: apitest.EachHeadH1, State: "no", Reason: "no_result"}, apitest.StateWant{Check: "k2", Head: apitest.EachHeadH1, State: "no", Reason: "no_result"})
		testserver.EachHeadResult(t, rig.Handler, rig.Issue, "k1", "implementer", "pass", apitest.EachHeadH1)
		testserver.EachHeadResult(t, rig.Handler, rig.Issue, "k2", "implementer", "pass", apitest.EachHeadH1)
		wantEventSet(t, "the implementer's passes at H1", testserver.SettleOwed(t, rig),
			apitest.StateWant{Check: "k1", Head: apitest.EachHeadH1, State: "yes", Reason: ""}, apitest.StateWant{Check: "k2", Head: apitest.EachHeadH1, State: "yes", Reason: ""})
		pushHead(t, rig.Database, apitest.CiJobRepository, 70, apitest.EachHeadH1, eachHeadH2, rig.Issue, formerSecond(10))
		wantEventSet(t, "#70 moves to H2", testserver.SettleOwed(t, rig),
			apitest.StateWant{Check: "k1", Head: eachHeadH2, State: "no", Reason: "no_result"}, apitest.StateWant{Check: "k2", Head: eachHeadH2, State: "no", Reason: "no_result"})

		fail := testserver.EachHeadResult(t, rig.Handler, rig.Issue, "k2", "tester", "fail", apitest.EachHeadH1)
		events := testserver.SettleOwed(t, rig)
		apitest.WantEvents(t, "the tester's fail of k2 at H1 after the move", events, apitest.StateWant{Check: "k2", Head: apitest.EachHeadH1, State: "unknown", Reason: "pass_and_fail"})
		if !slices.Equal(events[0].Payload.PullRequests, []int{70}) || !slices.Equal(events[0].Payload.Checks, []string{"k1", "k2"}) {
			t.Fatalf("the state of k2 at H1 names the pull requests %v and the checks %v, want [70] and [k1 k2]",
				events[0].Payload.PullRequests, events[0].Payload.Checks)
		}
		wantPublishedIsComputed(t, "the tester's fail of k2 at H1", rig, "k2", apitest.EachHeadH1)

		if retracted := apitest.RetractAsPerson(t, rig.Handler, fail, "The run was against the wrong build."); retracted.Code != 201 {
			t.Fatalf("retract the tester's fail: status=%d body=%s", retracted.Code, retracted.Body.String())
		}
		apitest.WantEvents(t, "the tester's fail retracted", testserver.SettleOwed(t, rig), apitest.StateWant{Check: "k2", Head: apitest.EachHeadH1, State: "yes", Reason: ""})

		writeHeadOf(t, rig.Database, apitest.CiJobRepository, 70, rig.Issue, prEventOf("closed", eachHeadH2, 20))
		if events := testserver.SettleOwed(t, rig); len(events) != 0 {
			t.Fatalf("#70 closed: the settler published %v, want nothing", apitest.EventLines(events))
		}
		wantNoStateAt(t, "#70 closed", rig.Database, rig.Issue, apitest.CiJobRepository, apitest.EachHeadH1, "k1", "k2")
		wantNoStateAt(t, "#70 closed", rig.Database, rig.Issue, apitest.CiJobRepository, eachHeadH2, "k1", "k2")
		testserver.EachHeadResult(t, rig.Handler, rig.Issue, "k1", "tester", "fail", apitest.EachHeadH1)
		if events := testserver.SettleOwed(t, rig); len(events) != 0 {
			t.Fatalf("a fail at H1 after #70 closed: the settler published %v, want nothing", apitest.EventLines(events))
		}
		wantNoStateAt(t, "a fail at H1 after #70 closed", rig.Database, rig.Issue, apitest.CiJobRepository, apitest.EachHeadH1, "k1")
	})
	t.Run("passes at the tested head after a move", func(t *testing.T) {
		t.Parallel()
		rig := testserver.NewCheckStatesRig(t, apitest.CheckStatesTwoChecks)
		pushHead(t, rig.Database, apitest.CiJobRepository, 70, "", apitest.EachHeadH1, rig.Issue, formerSecond(0))
		wantEventSet(t, "#70 opens at H1", testserver.SettleOwed(t, rig),
			apitest.StateWant{Check: "k1", Head: apitest.EachHeadH1, State: "no", Reason: "no_result"}, apitest.StateWant{Check: "k2", Head: apitest.EachHeadH1, State: "no", Reason: "no_result"})
		pushHead(t, rig.Database, apitest.CiJobRepository, 70, apitest.EachHeadH1, eachHeadH2, rig.Issue, formerSecond(10))
		wantEventSet(t, "#70 moves to H2", testserver.SettleOwed(t, rig),
			apitest.StateWant{Check: "k1", Head: eachHeadH2, State: "no", Reason: "no_result"}, apitest.StateWant{Check: "k2", Head: eachHeadH2, State: "no", Reason: "no_result"})

		testserver.EachHeadResult(t, rig.Handler, rig.Issue, "k1", "tester", "pass", apitest.EachHeadH1)
		testserver.EachHeadResult(t, rig.Handler, rig.Issue, "k2", "tester", "pass", apitest.EachHeadH1)
		events := testserver.SettleOwed(t, rig)
		wantEventSet(t, "the tester's passes at H1 after the move", events,
			apitest.StateWant{Check: "k1", Head: apitest.EachHeadH1, State: "yes", Reason: ""}, apitest.StateWant{Check: "k2", Head: apitest.EachHeadH1, State: "yes", Reason: ""})
		for _, event := range events {
			if !slices.Equal(event.Payload.Roles, []string{"tester"}) {
				t.Fatalf("the state %s names the roles %v, want [tester]", event.Line(), event.Payload.Roles)
			}
		}
	})
	t.Run("a run at the tested head that never ends after a move", func(t *testing.T) {
		t.Parallel()
		rig := testserver.NewCheckStatesRig(t, apitest.CheckStatesWithCI)
		rig.Ci.Webhook(apitest.CiJobRepository, apitest.EachHeadH1, apitest.CheckStatesJob, 701, "in_progress", "", "")
		pushHead(t, rig.Database, apitest.CiJobRepository, 70, "", apitest.EachHeadH1, rig.Issue, formerSecond(0))
		if at := apitest.EventsOfCheck(testserver.SettleOwed(t, rig), "k3", apitest.EachHeadH1); len(at) != 1 || at[0].State() != "no" || at[0].Payload.CICase != core.CiCaseNotCompletedForTest {
			t.Fatalf("k3 at H1 while its run goes on: %v, want no for %s", apitest.EventLines(at), core.CiCaseNotCompletedForTest)
		}
		pushHead(t, rig.Database, apitest.CiJobRepository, 70, apitest.EachHeadH1, eachHeadH2, rig.Issue, formerSecond(10))
		testserver.SettleOwed(t, rig)
		rig.Ci.Webhook(apitest.CiJobRepository, eachHeadH2, apitest.CheckStatesJob, 702, "completed", "success", "2026-11-21T10:00:20Z")
		events := testserver.SettleOwed(t, rig)
		apitest.WantEvents(t, "the run at H2 concludes", events, apitest.StateWant{Check: "k3", Head: eachHeadH2, State: "yes", Reason: ""})
		if row, held := apitest.PublishedRow(t, rig.Database, rig.Issue, apitest.CiJobRepository, apitest.EachHeadH1, "k3"); !held || row.State != "no" || row.CiCase != core.CiCaseNotCompletedForTest {
			t.Fatalf("k3 at H1 after the run at H2 passed is %s/%s (held %v), want no for %s", row.State, row.CiCase, held, core.CiCaseNotCompletedForTest)
		}
		rig.Owe(t, rig.Issue)
		if at := eventsAt(testserver.SettleOwed(t, rig), apitest.CiJobRepository, apitest.EachHeadH1); len(at) != 0 {
			t.Fatalf("a later settle published %v at H1, want nothing", apitest.EventLines(at))
		}
	})
	t.Run("job A's late success at a former head, beside no run of job B", func(t *testing.T) {
		t.Parallel()
		rig := testserver.NewCheckStatesRig(t, checkStatesWithTwoJobs)
		rig.Ci.Webhook(apitest.CiJobRepository, apitest.EachHeadH1, apitest.CheckStatesJob, 901, "in_progress", "", "")
		pushHead(t, rig.Database, apitest.CiJobRepository, 70, "", apitest.EachHeadH1, rig.Issue, formerSecond(0))
		pushHead(t, rig.Database, apitest.CiJobRepository, 70, apitest.EachHeadH1, eachHeadH2, rig.Issue, formerSecond(10))
		testserver.SettleOwed(t, rig)
		rig.Ci.Webhook(apitest.CiJobRepository, apitest.EachHeadH1, apitest.CheckStatesJob, 901, "completed", "success", apitest.CiRunCompletedAt)
		if marks := dueMarksHeld(t, rig.Database, rig.Issue); marks != 1 {
			t.Fatalf("job A's late success at the former head H1 left %d marks of %s, want 1", marks, rig.Issue)
		}
		events := testserver.SettleOwed(t, rig)
		wantCISuccess(t, "job A's late success at H1", apitest.EventsOfCheck(events, "k3", apitest.EachHeadH1), apitest.EachHeadH1)
		if k4 := apitest.EventsOfCheck(events, "k4", apitest.EachHeadH1); len(k4) != 0 {
			t.Fatalf("job A's success published k4 at H1: %v, want k4 unchanged", apitest.EventLines(k4))
		}
		if row, held := apitest.PublishedRow(t, rig.Database, rig.Issue, apitest.CiJobRepository, apitest.EachHeadH1, "k4"); !held || row.State != "no" || row.CiCase != "absent" {
			t.Fatalf("k4 at H1 is published %+v (held %v), want no with CI case absent", row, held)
		}
		if logged := rig.Github.Logged(); len(logged) != 0 {
			t.Fatalf("the settles asked GitHub %v, want nothing", logged)
		}
	})
}

func TestAFormerHeadOfAnOpenPullRequestKeepsItsStatesInLegacyMode(t *testing.T) {
	t.Parallel()
	t.Run("a run at the tested head that never ends after a move", func(t *testing.T) {
		t.Parallel()
		rig := newCheckStatesRigWith(t, apitest.CheckStatesWithCI, apitest.CheckStatesRigOptions{})
		owner, name, _ := strings.Cut(apitest.CiJobRepository, "/")
		rig.Listener.Webhook(owner, name, 70, apitest.EachHeadH1, apitest.CheckStatesJob, 701, "in_progress", "", "")
		pushHead(t, rig.Database, apitest.CiJobRepository, 70, "", apitest.EachHeadH1, rig.Issue, formerSecond(0))
		if at := apitest.EventsOfCheck(testserver.SettleOwed(t, rig), "k3", apitest.EachHeadH1); len(at) != 1 || at[0].State() != "no" || at[0].Payload.CICase != core.CiCaseNotCompletedForTest {
			t.Fatalf("k3 at H1 while its run goes on: %v, want no for %s", apitest.EventLines(at), core.CiCaseNotCompletedForTest)
		}
		pushHead(t, rig.Database, apitest.CiJobRepository, 70, apitest.EachHeadH1, eachHeadH2, rig.Issue, formerSecond(10))
		testserver.SettleOwed(t, rig)
		rig.Listener.Webhook(owner, name, 70, eachHeadH2, apitest.CheckStatesJob, 702, "completed", "success", "2026-11-21T10:00:20Z")
		rig.Owe(t, rig.Issue)
		events := testserver.SettleOwed(t, rig)
		apitest.WantEvents(t, "the run at H2 concludes", events, apitest.StateWant{Check: "k3", Head: eachHeadH2, State: "yes", Reason: ""})
		if row, held := apitest.PublishedRow(t, rig.Database, rig.Issue, apitest.CiJobRepository, apitest.EachHeadH1, "k3"); !held || row.State != "no" || row.CiCase != core.CiCaseNotCompletedForTest {
			t.Fatalf("k3 at H1 after the run at H2 passed is %s/%s (held %v), want no for %s", row.State, row.CiCase, held, core.CiCaseNotCompletedForTest)
		}

		h1 := rig.Listener.Revision(owner, name, 70, apitest.EachHeadH1)
		standIn, client := newReconcileStandIn(t)
		rig.Reconciler(t, client, nil).Pass(t.Context())
		if asked := standIn.askedAbout(apitest.EachHeadH1); asked != 0 {
			t.Fatalf("the CI reconcile asked GitHub %d times about H1, which no open pull request is at", asked)
		}
		if after := rig.Listener.Revision(owner, name, 70, apitest.EachHeadH1); after != h1 {
			t.Fatalf("the CI reconcile wrote H1's record (revision %d to %d), which no open pull request is at", h1, after)
		}
		rig.Owe(t, rig.Issue)
		if at := eventsAt(testserver.SettleOwed(t, rig), apitest.CiJobRepository, apitest.EachHeadH1); len(at) != 0 {
			t.Fatalf("after the CI reconcile's pass, H1 published %v, want nothing", apitest.EventLines(at))
		}
	})
	t.Run("3 a run at the tested head that never ends after a move, with verification on and a read request", func(t *testing.T) {
		t.Parallel()
		rig := newCISettlementRigWith(t, apitest.CheckStatesWithCI, apitest.CheckStatesRigOptions{CiVerify: true})
		standIn, client := newReconcileStandIn(t)
		rig.Record(70, apitest.EachHeadH1, apitest.CheckStatesJob, 701, "in_progress", "")
		apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 70, apitest.EachHeadH1, "open", rig.Issue)
		rig.ageHead(t, 70)
		rig.startIntake(t, rig.Issue)
		rig.awaitAcked(t, rig.pushed(t, 70, apitest.EachHeadH1, eachHeadH2, rig.Issue, time.Now()), "the intake acknowledging the move to H2")
		testserver.SettleOwed(t, rig.CheckStatesRig)
		h1 := rig.Listener.Revision(apitest.CiSettlementOwner, apitest.CiSettlementName, 70, apitest.EachHeadH1)
		read := rig.readRequest(t, 70, apitest.EachHeadH1)
		standIn.concluded(eachHeadH2, 702, "success")
		rig.Record(70, eachHeadH2, apitest.CheckStatesJob, 702, "completed", "success")
		reconciler := rig.Reconciler(t, client, nil)
		reconciler.Pass(t.Context())
		verifyRead(t, reconciler, standIn, eachHeadH2, 0)
		testwait.Until(t, "the read request of H1 deleted", func() (bool, bool) {
			reconciler.Verify(t.Context())
			gone := !rig.Listener.Holds(read)
			return gone, gone
		})
		rig.awaitSettlement(t, 70, 1)
		wantCISuccess(t, "the verified run at H2", apitest.EventsOfCheck(testserver.SettleOwed(t, rig.CheckStatesRig), "k3", eachHeadH2), eachHeadH2)
		if asked := standIn.askedAbout(apitest.EachHeadH1); asked != 0 {
			t.Fatalf("the reconcile's stand-in was asked %d times about H1, which no open pull request is at", asked)
		}
		if after := rig.Listener.Revision(apitest.CiSettlementOwner, apitest.CiSettlementName, 70, apitest.EachHeadH1); after != h1 {
			t.Fatalf("the CI reconcile wrote H1's record (revision %d to %d), want it as it was", h1, after)
		}
		if row, held := apitest.PublishedRow(t, rig.Database, rig.Issue, apitest.CiJobRepository, apitest.EachHeadH1, "k3"); !held || row.State != "no" || row.CiCase != core.CiCaseNotCompletedForTest {
			t.Fatalf("k3 at H1 is %s/%s (held %v), want no for %s", row.State, row.CiCase, held, core.CiCaseNotCompletedForTest)
		}
	})
	t.Run("3b(i) a move while the pass reads a head it listed before H1", func(t *testing.T) {
		t.Parallel()
		rig, standIn, client := formerHeadsRig(t, apitest.CheckStatesRigOptions{})
		apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 69, settledH7, "open", "")
		rig.Exec(t, `update pull_request_heads set event_at = now() - interval '1 hour' where repo = $1 and number in (69, 70)`, apitest.CiJobRepository)
		arrived, release := standIn.Hold(settledH7)
		done := goPass(t, rig.Reconciler(t, client, nil))
		awaitClosed(t, "the pass's read of #69", arrived)
		rig.awaitAcked(t, rig.pushed(t, 70, apitest.EachHeadH1, eachHeadH2, rig.Issue, time.Now()), "the intake acknowledging the move to H2")
		release()
		awaitClosed(t, "the pass to end", done)
		if asked := standIn.askedAbout(apitest.EachHeadH1); asked != 0 {
			t.Fatalf("the pass asked GitHub %d times about H1 after the move, want none", asked)
		}
		wantNoRecord(t, rig, 70, apitest.EachHeadH1)
	})
	for _, read := range []string{"the pass's", "a read request's", "a verify request's"} {
		t.Run("3b(ii) a move while "+read+" read of H1 waits on GitHub", func(t *testing.T) {
			t.Parallel()
			verify := read == "a verify request's"
			rig, standIn, client := formerHeadsRig(t, apitest.CheckStatesRigOptions{CiVerify: verify})
			reconciler := rig.Reconciler(t, client, nil)
			arrived, release := standIn.Hold(apitest.EachHeadH1)
			var done <-chan struct{}
			switch read {
			case "the pass's":
				done = goPass(t, reconciler)
			case "a read request's":
				rig.readRequest(t, 70, apitest.EachHeadH1)
				done = goVerify(t, reconciler, arrived)
			default:
				rig.Record(70, apitest.EachHeadH1, apitest.CheckStatesJob, 701, "completed", "success")
				done = goVerify(t, reconciler, arrived)
			}
			awaitClosed(t, read+" read of H1", arrived)
			rig.awaitAcked(t, rig.pushed(t, 70, apitest.EachHeadH1, eachHeadH2, rig.Issue, time.Now()), "the intake acknowledging the move to H2")
			release()
			awaitClosed(t, "the read to end", done)
			if !verify {
				wantNoRecord(t, rig, 70, apitest.EachHeadH1)
				return
			}
			if st := rig.Listener.State(apitest.CiSettlementOwner, apitest.CiSettlementName, 70, apitest.EachHeadH1); st.VerifiedRev != 0 || st.SettledEmitted {
				t.Fatalf("the verify read of H1 the move overtook left it verified at %d, settled %v; want neither", st.VerifiedRev, st.SettledEmitted)
			}
		})
	}
	t.Run("3b(iii) a move while the pass writes what it read of H1", func(t *testing.T) {
		t.Parallel()
		rig, _, client := formerHeadsRig(t, apitest.CheckStatesRigOptions{})
		gate := &gatedWriter{entered: make(chan struct{}), release: make(chan struct{})}
		gate.letGo = sync.OnceFunc(func() { close(gate.release) })
		done := goPass(t, rig.Reconciler(t, client, gate.Wrap))
		testcleanup.Add(t, gate.letGo)
		awaitClosed(t, "the pass's write of H1's record", gate.entered)
		moved := rig.pushed(t, 70, apitest.EachHeadH1, eachHeadH2, rig.Issue, time.Now())
		testwait.Until(t, "the move waiting on the lock of #70's head", func() (int, bool) {
			waiting := rig.CountRows(t, `select count(*) from pg_stat_activity where datname = current_database() and `+lockwaittest.WaitingOn("advisory"))
			return waiting, waiting > 0
		})
		if head := rig.headOf(t, 70); head != apitest.EachHeadH1 {
			t.Fatalf("#70 is at %.7s while the pass writes what it read of H1, want H1: the move did not wait", head)
		}
		gate.letGo()
		awaitClosed(t, "the pass to end", done)
		rig.awaitAcked(t, moved, "the intake acknowledging the move to H2")
		if head := rig.headOf(t, 70); head != eachHeadH2 {
			t.Fatalf("#70 is at %.7s after the move, want H2", head)
		}
		if st := rig.Listener.State(apitest.CiSettlementOwner, apitest.CiSettlementName, 70, apitest.EachHeadH1); len(st.Checks) == 0 {
			t.Fatalf("the pass's write of H1, made before the move committed, left no record: %+v", st)
		}
	})
	for _, verify := range []bool{false, true} {
		name := "4 job A's late success at a former head, beside job B's run GitHub alone holds"
		if verify {
			name += ", with verification on"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newCISettlementRigWith(t, checkStatesWithTwoJobs, apitest.CheckStatesRigOptions{CiVerify: verify})
			standIn, client := newReconcileStandIn(t)
			standIn.Set(apitest.EachHeadH1, checkRunAnswer(apitest.EachHeadH1, apitest.CheckStatesJob, 901, "completed", "success"),
				checkRunAnswer(apitest.EachHeadH1, checkStatesJobB, 902, "completed", "success"))
			rig.Record(70, apitest.EachHeadH1, apitest.CheckStatesJob, 901, "in_progress", "")
			apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 70, apitest.EachHeadH1, "open", rig.Issue)
			rig.ageHead(t, 70)
			rig.startIntake(t, rig.Issue)
			rig.awaitAcked(t, rig.pushed(t, 70, apitest.EachHeadH1, eachHeadH2, rig.Issue, time.Now()), "the intake acknowledging the move to H2")
			testserver.SettleOwed(t, rig.CheckStatesRig)
			rig.Record(70, apitest.EachHeadH1, apitest.CheckStatesJob, 901, "completed", "success")
			if verify {
				reconciler := rig.Reconciler(t, client, nil)
				verifyKey := "verify." + cistore.Key(apitest.CiSettlementOwner, apitest.CiSettlementName, "70", apitest.EachHeadH1)
				testwait.Until(t, "a verify pass marking "+rig.Issue+" for the former head H1", func() (int, bool) {
					reconciler.Verify(t.Context())
					marks := dueMarksHeld(t, rig.Database, rig.Issue)
					return marks, marks > 0 && !rig.Listener.Holds(verifyKey)
				})
				if st := rig.Listener.State(apitest.CiSettlementOwner, apitest.CiSettlementName, 70, apitest.EachHeadH1); st.VerifiedRev != 0 {
					t.Fatalf("the verify pass marked the former head H1 verified at %d, want it never verified", st.VerifiedRev)
				}
			} else {
				rig.awaitSettlement(t, 70, 1)
			}
			events := testserver.SettleOwed(t, rig.CheckStatesRig)
			wantCISuccess(t, "job A's late success at H1", apitest.EventsOfCheck(events, "k3", apitest.EachHeadH1), apitest.EachHeadH1)
			if k4 := apitest.EventsOfCheck(events, "k4", apitest.EachHeadH1); len(k4) != 0 {
				t.Fatalf("job A's success published k4 at H1: %v, want k4 unchanged", apitest.EventLines(k4))
			}
			if row, held := apitest.PublishedRow(t, rig.Database, rig.Issue, apitest.CiJobRepository, apitest.EachHeadH1, "k4"); !held || row.State != "no" || row.CiCase != "absent" {
				t.Fatalf("k4 at H1 is published %+v (held %v), want no with CI case absent", row, held)
			}
			if asked := standIn.askedAbout(apitest.EachHeadH1); asked != 0 {
				t.Fatalf("the reconcile's stand-in was asked %d times about the former head H1, want none", asked)
			}
		})
	}
	t.Run("5a the record of a published former head expires with no other write", func(t *testing.T) {
		t.Parallel()
		rig := newCheckStatesRigWith(t, apitest.CheckStatesWithCI, apitest.CheckStatesRigOptions{})
		rig.Listener.Webhook(apitest.CiSettlementOwner, apitest.CiSettlementName, 70, apitest.EachHeadH1, apitest.CheckStatesJob, 701, "completed", "success", apitest.CiRunCompletedAt)
		pushHead(t, rig.Database, apitest.CiJobRepository, 70, "", apitest.EachHeadH1, rig.Issue, formerSecond(0))
		wantCISuccess(t, "k3 at H1", apitest.EventsOfCheck(testserver.SettleOwed(t, rig), "k3", apitest.EachHeadH1), apitest.EachHeadH1)
		pushHead(t, rig.Database, apitest.CiJobRepository, 70, apitest.EachHeadH1, eachHeadH2, rig.Issue, formerSecond(10))
		testserver.SettleOwed(t, rig)
		wantFutureMark(t, rig, rig.Listener.ExpiresAt(apitest.CiSettlementOwner, apitest.CiSettlementName, 70, apitest.EachHeadH1).Add(time.Second))
		rig.ExpireKey(t, apitest.CiSettlementOwner, apitest.CiSettlementName, 70, apitest.EachHeadH1)
		apitest.WantEvents(t, "the former head H1 once its record expired", apitest.EventsOfCheck(settleWhenDue(t, rig), "k3", apitest.EachHeadH1),
			apitest.StateWant{Check: "k3", Head: apitest.EachHeadH1, State: "unknown", Reason: "read_failed"})
	})
	t.Run("5b a former pull request's key expires beside an open one's at the same head", func(t *testing.T) {
		t.Parallel()
		rig := newCheckStatesRigWith(t, apitest.CheckStatesWithCI, apitest.CheckStatesRigOptions{})
		rig.Listener.Webhook(apitest.CiSettlementOwner, apitest.CiSettlementName, 70, apitest.EachHeadH1, apitest.CheckStatesJob, 701, "completed", "success", apitest.CiRunCompletedAt)
		rig.Listener.Webhook(apitest.CiSettlementOwner, apitest.CiSettlementName, 71, apitest.EachHeadH1, "other-job", 702, "completed", "success", apitest.CiRunCompletedAt)
		pushHead(t, rig.Database, apitest.CiJobRepository, 70, "", apitest.EachHeadH1, rig.Issue, formerSecond(0))
		pushHead(t, rig.Database, apitest.CiJobRepository, 70, apitest.EachHeadH1, eachHeadH2, rig.Issue, formerSecond(10))
		pushHead(t, rig.Database, apitest.CiJobRepository, 71, "", apitest.EachHeadH1, rig.Issue, formerSecond(20))
		wantCISuccess(t, "k3 at H1 from #70's key", apitest.EventsOfCheck(testserver.SettleOwed(t, rig), "k3", apitest.EachHeadH1), apitest.EachHeadH1)
		wantFutureMark(t, rig, rig.Listener.ExpiresAt(apitest.CiSettlementOwner, apitest.CiSettlementName, 70, apitest.EachHeadH1).Add(time.Second))
		rig.ExpireKey(t, apitest.CiSettlementOwner, apitest.CiSettlementName, 70, apitest.EachHeadH1)
		at := apitest.EventsOfCheck(settleWhenDue(t, rig), "k3", apitest.EachHeadH1)
		if len(at) != 1 || at[0].State() == "yes" {
			t.Fatalf("k3 at H1 once #70's key expired: %v, want one event that is not yes", apitest.EventLines(at))
		}
	})
}

func TestARepositoryChangeAloneAdmitsALinkedHead(t *testing.T) {
	t.Parallel()
	const linked, h7 = "acme/gadgets", "a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7"
	for _, change := range []struct {
		name          string
		before, after func(t *testing.T, rig *testserver.CheckStatesRig)
	}{
		{
			name: "its own repo",
			before: func(t *testing.T, rig *testserver.CheckStatesRig) {
				rig.Exec(t, `update issues set repo = $2 where key = $1`, rig.Issue, linked)
			},
			after: func(t *testing.T, rig *testserver.CheckStatesRig) {
				rig.Exec(t, `update issues set repo = 'acme/widgets' where key = $1`, rig.Issue)
			},
		},
		{
			name: "its parent",
			before: func(t *testing.T, rig *testserver.CheckStatesRig) {
				gadgets, widgets := rig.FileIssue(t, "Gadgets"), rig.FileIssue(t, "Widgets")
				rig.Exec(t, `update issues set repo = $2 where key = $1`, gadgets, linked)
				rig.Exec(t, `update issues set repo = 'acme/widgets' where key = $1`, widgets)
				rig.Exec(t, `update issues set parent_key = $2 where key = $1`, rig.Issue, gadgets)
			},
			after: func(t *testing.T, rig *testserver.CheckStatesRig) {
				rig.Exec(t, `update issues set parent_key = (select key from issues where title = 'Widgets') where key = $1`, rig.Issue)
			},
		},
		{
			name: "its project",
			before: func(t *testing.T, rig *testserver.CheckStatesRig) {
				rig.Exec(t, `update projects set default_repo = $1 where key = $2`, linked, apitest.CiJobProject)
				if response := apitest.DispatchRequest(t, rig.Handler, "POST", "/api/v1/projects",
					map[string]string{"key": "WIDG", "name": "Widgets project"}, "alice"); response.Code != 201 {
					t.Fatalf("create project WIDG: status=%d body=%s", response.Code, response.Body.String())
				}
				rig.Exec(t, `update projects set default_repo = 'acme/widgets' where key = 'WIDG'`)
				rig.Exec(t, `alter table issues disable trigger issues_key_has_project_prefix`)
			},
			after: func(t *testing.T, rig *testserver.CheckStatesRig) {
				rig.Exec(t, `update issues set project_key = 'WIDG' where key = $1`, rig.Issue)
			},
		},
		{
			name: "its project's default repository",
			before: func(t *testing.T, rig *testserver.CheckStatesRig) {
				rig.Exec(t, `update projects set default_repo = $1 where key = $2`, linked, apitest.CiJobProject)
			},
			after: func(t *testing.T, rig *testserver.CheckStatesRig) {
				rig.Exec(t, `update projects set default_repo = 'acme/widgets' where key = $1`, apitest.CiJobProject)
			},
		},
	} {
		t.Run(change.name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewCheckStatesRig(t, apitest.CheckStatesWithCI)
			change.before(t, rig)
			rig.Exec(t, `insert into issue_external_links (issue_key, url, kind) values ($1, $2, 'url')`,
				rig.Issue, "https://github.com/"+linked+"/pull/71")
			apitest.StoreHead(t, rig.Database, linked, 71, h7, "open", "", formerSecond(0))
			rig.Ci.Webhook(linked, h7, apitest.CheckStatesJob, 771, "completed", "success", "2026-11-21T10:00:00Z")
			if events := eventsAt(testserver.SettleOwed(t, rig), linked, h7); len(events) != 0 {
				t.Fatalf("while %s resolves to %s, the link published %v, want nothing", rig.Issue, linked, apitest.EventLines(events))
			}
			before := lastMark(t, rig.Database)
			change.after(t, rig)
			requireMarks(t, marksAfter(t, rig.Database, before), []string{rig.Issue}, nil)
			wantEventSet(t, "the change of "+change.name, eventsAt(testserver.SettleOwed(t, rig), linked, h7),
				apitest.StateWant{Check: "k1", Head: h7, State: "no", Reason: "no_result"}, apitest.StateWant{Check: "k2", Head: h7, State: "no", Reason: "no_result"}, apitest.StateWant{Check: "k3", Head: h7, State: "yes", Reason: ""})
		})
	}
}
