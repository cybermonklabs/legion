//go:build testhooks

package checks_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/checkkit"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/auth"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const cutShortCommits = 2*checkkit.CommitPullReadConcurrencyForTest + 1

type cutShortHolds struct {
	held    chan string
	release chan struct{}
	open    func()
}

func newCutShortHolds(t *testing.T) *cutShortHolds {
	t.Helper()
	h := &cutShortHolds{held: make(chan string, 4*cutShortCommits), release: make(chan struct{})}
	h.open = sync.OnceFunc(func() { close(h.release) })
	testcleanup.Add(t, h.open)
	return h
}

func (h *cutShortHolds) Hold(ctx context.Context, id string) {
	h.held <- id
	select {
	case <-h.release:
	case <-ctx.Done():
	}
}

func (h *cutShortHolds) releaseAll() { h.open() }

type cutShortGitHub struct {
	*cutShortHolds
	mu       sync.Mutex
	issue    string
	free     int
	answered []string
	asked    map[string]int
}

func newCutShortGitHub(t *testing.T, issue string, free int) *cutShortGitHub {
	t.Helper()
	return &cutShortGitHub{cutShortHolds: newCutShortHolds(t), issue: issue, free: free, asked: map[string]int{}}
}

func (g *cutShortGitHub) Answer(ctx context.Context) func(repo, sha string) string {
	return func(repo, sha string) string {
		g.mu.Lock()
		g.asked[sha]++
		atOnce := len(g.answered) < g.free
		if atOnce {
			g.answered = append(g.answered, sha)
		}
		g.mu.Unlock()
		if !atOnce {
			g.Hold(ctx, sha)
		}
		return apitest.OpenPullAt(97, g.issue)(repo, apitest.NewHeadCommit)
	}
}

func (g *cutShortGitHub) answeredAtOnce() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.answered)
}

func (g *cutShortGitHub) askedFrom() map[string]int {
	g.mu.Lock()
	defer g.mu.Unlock()
	asked := g.asked
	g.asked = map[string]int{}
	return asked
}

func cutShort(t *testing.T, handler http.Handler, request *http.Request, held <-chan string, fake *apitest.CommitPullsFake, want int) int {
	t.Helper()
	ctx, cancel := context.WithCancel(request.Context())
	defer cancel()
	request = request.WithContext(ctx)
	done := make(chan struct{})
	go func() { handler.ServeHTTP(httptest.NewRecorder(), request); close(done) }()
	for range want {
		testwait.Receive(t, "the read's asks to be held at GitHub", held)
	}
	sent := fake.Sent()
	cancel()
	testwait.Receive(t, "the read cut short to return", done)
	return sent
}

func cutShortIssue(t *testing.T, handler http.Handler, served *api.ServerForTest, project string) (string, []string, []string) {
	t.Helper()
	issue := testserver.IssueInRepository(t, handler, project, parityRepo, "A read its caller leaves")
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", parityBeforeMergeCheck)
	commits, ids := latencyResults(t, handler, issue.Key, "k1", cutShortCommits)
	testserver.AwaitBackgroundWrites(t, served)
	return issue.Key, commits, ids
}

func TestAResultsReadAsksGitHubNothingOnceItsCallerHasGone(t *testing.T) {
	t.Parallel()
	handler, _, served, fake := testserver.ReadThroughGitHub(t, parityRepo)
	standingResultsClock(served)
	issue, _, _ := cutShortIssue(t, handler, served, "GONE")
	github := newCutShortGitHub(t, issue, 0)
	fake.Answers(github.Answer(t.Context()))
	request := apitest.NewDispatchRequest(t, http.MethodGet, "/api/v1/issues/"+issue+"/results", nil, "alice")
	sent := cutShort(t, handler, request, github.held, fake, checkkit.CommitPullReadConcurrencyForTest)
	github.releaseAll()
	testserver.AwaitBackgroundWrites(t, served)
	if late := fake.Sent() - sent; late != 0 {
		t.Errorf("Dispatch sent GitHub %d requests after the read's caller had gone, want none", late)
	}
}

// If this test fails because it is brittle, delete it.
// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // the second read measures the daemon's ten-second HTTP client deadline (deadlineResults).
func TestAReadCutShortKeepsWhatItFetchedForEveryProcess(t *testing.T) {
	standIn := testserver.NewReadThroughStandIn(t, parityRepo)
	first, database, firstServed := standIn.Process(t, nil)
	clock := standingResultsClock(firstServed)
	issue, commits, ids := cutShortIssue(t, first, firstServed, "CUT")
	github := newCutShortGitHub(t, issue, checkkit.CommitPullReadConcurrencyForTest)
	standIn.Fake.Answers(github.Answer(t.Context()))
	request := apitest.NewDispatchRequest(t, http.MethodGet, "/api/v1/issues/"+issue+"/results", nil, "alice")
	sent := cutShort(t, first, request, github.held, standIn.Fake, checkkit.CommitPullReadConcurrencyForTest)
	github.releaseAll()
	testserver.AwaitBackgroundWrites(t, firstServed)
	if late := standIn.Fake.Sent() - sent; late != 0 {
		t.Errorf("Dispatch sent GitHub %d requests after the read's caller had gone, want none", late)
	}
	var stored bool
	if err := database.Pool.QueryRow(t.Context(), `
		select exists (
			select 1 from pull_request_heads
			where repo = $1 and number = 97 and head_sha = $2 and issue_key = $3 and attribution_complete
		)
	`, parityRepo, apitest.NewHeadCommit, issue).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if !stored {
		t.Fatal("the cut read did not store pull request 97's attributed head")
	}
	kept := github.answeredAtOnce()
	if len(kept) != checkkit.CommitPullReadConcurrencyForTest {
		t.Fatalf("GitHub answered %d commits before the cut, want %d", len(kept), checkkit.CommitPullReadConcurrencyForTest)
	}
	github.askedFrom()

	second, _, secondServed := standIn.Process(t, database)
	(*api.ServerResultsClockForTest(secondServed)) = clock.Now
	read := deadlineResults(t, second, issue, "the second process's read")
	asked := github.askedFrom()
	for _, sha := range commits {
		want := 1
		if slices.Contains(kept, sha) {
			want = 0
		}
		if asked[sha] != want {
			t.Errorf("the second process asked GitHub about %s %d times, want %d (kept before the cut: %t)", sha, asked[sha], want, want == 0)
		}
	}
	assertLatencyResults(t, read, "k1", ids, model.CommitOtherCommit)
	if got := parityBases(apitest.CheckOf(t, read, "k1")); !slices.Equal(got, []string{fmt.Sprintf("pull request 97 at %.7s", apitest.NewHeadCommit)}) {
		t.Errorf("the second process compared k1 with %v, want pull request 97's head", got)
	}
}

func TestAReadOnlyReadCutShortKeepsNothing(t *testing.T) {
	t.Parallel()
	standIn := testserver.NewReadThroughStandIn(t, parityRepo)
	pair := newParityIdentity(t, standIn.Pem)
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{
		App:           &auth.AppConfig{ClientID: "Iv1.test", PEM: standIn.Pem},
		GithubAPIBase: standIn.Upstream,
	})
	rig.Broker.Says(parityWriterToken, pair.writing)
	rig.Broker.Says(parityReadOnlyToken, pair.narrowed)
	standingResultsClock(rig.Served)
	issue, _, _ := cutShortIssue(t, rig.Handler, rig.Served, "NARROW")
	github := newCutShortGitHub(t, issue, checkkit.CommitPullReadConcurrencyForTest)
	standIn.Fake.Answers(github.Answer(t.Context()))
	found := apitest.ParityStored(t, rig.Database)
	request := pair.caller.Presenting(t, http.MethodGet, "/api/v1/issues/"+issue+"/results", parityReadOnlyToken, nil)
	cutShort(t, rig.Handler, request, github.held, standIn.Fake, checkkit.CommitPullReadConcurrencyForTest)
	github.releaseAll()
	testserver.AwaitBackgroundWrites(t, rig.Served)
	if left := apitest.ParityStored(t, rig.Database); left != found {
		t.Errorf("the read-only read cut short changed the stored rows; it found\n%s\nand left\n%s", found, left)
	}
}

func TestAFetchTheCutInterruptedIsNotKept(t *testing.T) {
	t.Parallel()
	handler, database, served, fake := testserver.ReadThroughGitHub(t, parityRepo)
	clock := standingResultsClock(served)
	issue, commits, _ := cutShortIssue(t, handler, served, "MID")
	fake.Answers(func(_, sha string) string { return "[" + parityOpenPullTitled(97, sha, "Tidy the build") + "]" })
	holds := newCutShortHolds(t)
	fake.ListsCommits(func(_, number string) string {
		holds.Hold(t.Context(), number)
		return `[]`
	})
	found := apitest.ParityStored(t, database)
	request := apitest.NewDispatchRequest(t, http.MethodGet, "/api/v1/issues/"+issue+"/results", nil, "alice")
	cutShort(t, handler, request, holds.held, fake, 1)
	holds.releaseAll()
	testserver.AwaitBackgroundWrites(t, served)
	if left := apitest.ParityStored(t, database); left != found {
		t.Errorf("the read cut short kept a fetch the cut interrupted; it found\n%s\nand left\n%s", found, left)
	}
	for _, sha := range commits {
		if hold := api.ServerCommitPullsForTest(served).Held(parityRepo, sha, clock.Now()); hold != delivery.CommitPullUnheld {
			t.Errorf("the read cut short left %s held %v, want unheld", sha, hold)
		}
	}
}

func TestKeptAnswersDiscardAFetchedAnswerAtAHeadTheyAlreadyStored(t *testing.T) {
	t.Parallel()
	standIn := testserver.NewReadThroughStandIn(t, parityRepo)
	first, database, served := standIn.Process(t, nil)
	clock := standingResultsClock(served)
	issue := testserver.IssueInRepository(t, first, "ORDER", parityRepo, "Kept answers in walk order").Key
	apitest.UploadDocument(t, first, "/api/v1/issues/"+issue, "verification.md", parityBeforeMergeCheck)
	commits, _ := latencyResults(t, first, issue, "k1", 2)
	testserver.AwaitBackgroundWrites(t, served)
	standIn.Fake.Answers(func(repo, sha string) string {
		head := commits[1]
		if sha == commits[1] {
			head = commits[0]
		}
		return apitest.OpenPullAt(97, issue)(repo, head)
	})
	holds := newCutShortHolds(t)
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		(*api.ServerResultsPrefetchedForTest(served)) = func() { holds.Hold(r.Context(), "the completed prefetch") }
		first.ServeHTTP(w, r)
	})
	request := apitest.NewDispatchRequest(t, http.MethodGet, "/api/v1/issues/"+issue+"/results", nil, "alice")
	cutShort(t, handler, request, holds.held, standIn.Fake, 1)
	(*api.ServerResultsPrefetchedForTest(served)) = nil
	holds.releaseAll()
	var head string
	if err := database.Pool.QueryRow(t.Context(), `
		select head_sha from pull_request_heads where repo = $1 and number = 97
	`, parityRepo).Scan(&head); err != nil {
		t.Fatal(err)
	}
	if head != commits[0] {
		t.Errorf("the kept answers left head %s, want the first answer's %s", head, commits[0])
	}
	if held := api.ServerCommitPullsForTest(served).Held(parityRepo, commits[0], clock.Now()); held != delivery.CommitPullUnheld {
		t.Errorf("the discarded answer left its commit held %v, want unheld", held)
	}
	if got := api.ServerCommitPullsForTest(served).Completions(); got != 1 {
		t.Errorf("the kept answers completed %d claims, want only the first answer's one", got)
	}
	second, _, secondServed := standIn.Process(t, database)
	(*api.ServerResultsClockForTest(secondServed)) = clock.Now
	spent := standIn.Fake.Asks(parityRepo)
	apitest.ReadResults(t, second, issue)
	if asked := standIn.Fake.Asks(parityRepo) - spent; asked != 0 {
		t.Errorf("the next process asked about the stored head or the answered commit %d times, want none", asked)
	}
}

func TestACompletedEmptyAnswerHoldsEveryProcessUntilItsSpanEnds(t *testing.T) {
	t.Parallel()
	standIn := testserver.NewReadThroughStandIn(t, parityRepo)
	first, database, served := standIn.Process(t, nil)
	clock := standingResultsClock(served)
	issue := testserver.IssueInRepository(t, first, "EMPTY", parityRepo, "No pull request yet").Key
	apitest.UploadDocument(t, first, "/api/v1/issues/"+issue, "verification.md", parityBeforeMergeCheck)
	latencyResults(t, first, issue, "k1", 1)
	testserver.AwaitBackgroundWrites(t, served)
	standIn.Fake.Answers(func(_, _ string) string { return `[]` })
	spent := standIn.Fake.Asks(parityRepo)
	apitest.ReadResults(t, first, issue)
	if asked := standIn.Fake.Asks(parityRepo) - spent; asked != 1 {
		t.Fatalf("the first process asked about the commit %d times, want once", asked)
	}
	second, _, secondServed := standIn.Process(t, database)
	(*api.ServerResultsClockForTest(secondServed)) = clock.Now
	spent = standIn.Fake.Asks(parityRepo)
	apitest.ReadResults(t, second, issue)
	if asked := standIn.Fake.Asks(parityRepo) - spent; asked != 0 {
		t.Errorf("the second process asked about the completed commit %d times before its span ended, want none", asked)
	}
	clock.Advance(delivery.CommitPullReadStaleAfter)
	spent = standIn.Fake.Asks(parityRepo)
	apitest.ReadResults(t, second, issue)
	if asked := standIn.Fake.Asks(parityRepo) - spent; asked != 1 {
		t.Errorf("the second process asked about the completed commit %d times at the end of its span, want once", asked)
	}
}

func TestALateHolderCannotRecordAnAnswerOverAReplacementFailure(t *testing.T) {
	t.Parallel()
	handler, database, served, fake := testserver.ReadThroughGitHub(t, parityRepo)
	clock := standingResultsClock(served)
	issue := testserver.IssueInRepository(t, handler, "LATE", parityRepo, "A replaced read-through claim").Key
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue, "verification.md", parityBeforeMergeCheck)
	commits, _ := latencyResults(t, handler, issue, "k1", 1)
	testserver.AwaitBackgroundWrites(t, served)
	fake.Answers(func(repo, _ string) string { return apitest.OpenPullAt(97, issue)(repo, apitest.NewHeadCommit) })
	(*api.ServerResultsClaimedForTest(served)) = func(_ context.Context, repo, sha string) {
		clock.Advance(delivery.CommitPullReadStaleAfter)
		again := clock.Now()
		if !api.ServerCommitPullsForTest(served).Claim(repo, sha, again) {
			t.Fatal("the replacement holder was refused after the first claim lapsed")
		}
		api.ServerCommitPullsForTest(served).Fail(repo, sha, again)
	}
	apitest.ReadResults(t, handler, issue)
	(*api.ServerResultsClaimedForTest(served)) = nil
	answered, err := delivery.AnsweredCommitPulls(t.Context(), database.Pool, commits, clock.Now())
	if err != nil {
		t.Fatal(err)
	}
	if len(answered) != 0 {
		t.Errorf("the late holder recorded shared answers over the replacement failure: %v", answered)
	}
	if held := api.ServerCommitPullsForTest(served).Held(parityRepo, commits[0], clock.Now()); held != delivery.CommitPullFailed {
		t.Errorf("the late holder changed the replacement failure to %v", held)
	}
	if got := api.ServerCommitPullsForTest(served).Completions(); got != 0 {
		t.Errorf("the rejected completion was counted %d times, want none", got)
	}
}

func TestAnAnswerStoredAsTheCallerLeavesIsRecordedForEveryProcess(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"settled head", "completed empty"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			standIn := testserver.NewReadThroughStandIn(t, parityRepo)
			first, database, served := standIn.Process(t, nil)
			clock := standingResultsClock(served)
			issue := testserver.IssueInRepository(t, first, "STORED", parityRepo, "A stored answer whose caller left").Key
			apitest.UploadDocument(t, first, "/api/v1/issues/"+issue, "verification.md", parityBeforeMergeCheck)
			latencyResults(t, first, issue, "k1", 1)
			testserver.AwaitBackgroundWrites(t, served)
			standIn.Fake.Answers(func(repo, _ string) string {
				if kind == "completed empty" {
					return `[]`
				}
				return apitest.OpenPullAt(97, issue)(repo, apitest.NewHeadCommit)
			})
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			stored := false
			(*api.ServerResultsStoredForTest(served)) = func(_ context.Context, _, _ string) { stored = true; cancel() }
			request := apitest.NewDispatchRequest(t, http.MethodGet, "/api/v1/issues/"+issue+"/results", nil, "alice").WithContext(ctx)
			first.ServeHTTP(httptest.NewRecorder(), request)
			(*api.ServerResultsStoredForTest(served)) = nil
			if !stored {
				t.Fatal("the read did not reach its completed store")
			}
			testserver.AwaitBackgroundWrites(t, served)
			second, _, secondServed := standIn.Process(t, database)
			(*api.ServerResultsClockForTest(secondServed)) = clock.Now
			spent := standIn.Fake.Asks(parityRepo)
			apitest.ReadResults(t, second, issue)
			if asked := standIn.Fake.Asks(parityRepo) - spent; asked != 0 {
				t.Errorf("the second process asked about the already-stored answer %d times, want none", asked)
			}
		})
	}
}
