//go:build testhooks

package checks_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func deadlineResults(t *testing.T, handler http.Handler, issue, path string) apitest.IssueResults {
	t.Helper()
	upstream := httptest.NewServer(handler)
	testcleanup.Add(t, upstream.Close)
	request := apitest.NewDispatchRequest(t, http.MethodGet, "/api/v1/issues/"+issue+"/results", nil, "alice")
	request.URL.Scheme, request.URL.Host = "http", upstream.Listener.Addr().String()
	request.RequestURI = ""
	client := upstream.Client()
	client.Timeout = 10 * time.Second
	started := time.Now()
	response, err := client.Do(request)
	var body []byte
	if err == nil {
		body, err = io.ReadAll(response.Body)
		response.Body.Close()
	}
	elapsed := time.Since(started)
	t.Logf("cold %s HTTP elapsed=%s, error=%v", path, elapsed, err)
	if err != nil {
		t.Fatalf("cold %s failed the ten-second client deadline: %v", path, err)
	}
	if response.StatusCode != http.StatusOK {
		t.Fatalf("cold %s status=%d body=%s", path, response.StatusCode, body)
	}
	if elapsed >= 8*time.Second {
		t.Errorf("cold %s elapsed=%s, want well inside the ten-second deadline (<8s)", path, elapsed)
	}
	var read apitest.IssueResults
	if err := json.Unmarshal(body, &read); err != nil {
		t.Fatalf("decode complete results body: %v; body=%s", err, body)
	}
	if read.Issue != issue || read.VerificationArtifactID == "" {
		t.Fatalf("results identity = %+v", read)
	}
	return read
}

func latencyResults(t *testing.T, handler *testserver.DaemonStepHandler, issue, check string, count int) ([]string, []string) {
	t.Helper()
	var commits, ids []string
	for index := range count {
		sha := fmt.Sprintf("%040x", 0x100+index)
		response := testserver.RecordResult(t, handler, issue, apitest.ResultBody(check, "pass", sha, nil))
		if response.Code != http.StatusCreated {
			t.Fatalf("record %s: status=%d body=%s", sha, response.Code, response.Body.String())
		}
		commits = append(commits, sha)
		ids = append(ids, apitest.DecodeBody[apitest.RecordedResult](t, response).Result.ID)
	}
	return commits, ids
}

func assertLatencyResults(t *testing.T, read apitest.IssueResults, check string, ids []string, answer string) {
	t.Helper()
	for _, id := range ids {
		apitest.StandsAt(t, read, check, id, "the historical result", answer, false)
	}
}

func heldFetches(t *testing.T) (hold func(), arrived chan struct{}, free func()) {
	t.Helper()
	arrived = make(chan struct{}, 32)
	release := make(chan struct{})
	free = sync.OnceFunc(func() { close(release) })
	testcleanup.Add(t, free)
	hold = func() {
		arrived <- struct{}{}
		select {
		case <-release:
		case <-t.Context().Done():
		}
	}
	return hold, arrived, free
}

type latencyCalls struct {
	mu             sync.Mutex
	counts         map[string]int
	inFlight, most int
}

func (c *latencyCalls) Begin(key string) func() {
	c.mu.Lock()
	c.counts[key]++
	c.inFlight++
	c.most = max(c.most, c.inFlight)
	c.mu.Unlock()
	return func() { c.mu.Lock(); c.inFlight--; c.mu.Unlock() }
}

func (c *latencyCalls) maximum() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.most
}

func (c *latencyCalls) exact(t *testing.T, keys []string) {
	t.Helper()
	c.mu.Lock()
	defer c.mu.Unlock()
	want := map[string]int{}
	for _, key := range keys {
		want[key] = 1
	}
	if !maps.Equal(c.counts, want) {
		t.Errorf("fetch counts = %v, want each commit exactly once: %v", c.counts, want)
	}
}

func TestCancelledResultsPrefetchLeavesNoClaimsOrStoredAnswers(t *testing.T) {
	t.Parallel()
	for _, branch := range []bool{false, true} {
		t.Run(fmt.Sprintf("branch=%t", branch), func(t *testing.T) {
			t.Parallel()
			held, arrived, free := heldFetches(t)
			var handler *testserver.DaemonStepHandler
			var database *store.Store
			var served *api.ServerForTest
			var github *apitest.CommitPullsFake
			check, verification := "k1", parityBeforeMergeCheck
			if branch {
				check, verification = "d1", apitest.ParityDefaultBranchCheck
				handler, database, served = testserver.ResultsGitHubServed(t, map[string]bool{parityRepo: true}, nil, "main", func(string, string) (int, string) { held(); return http.StatusOK, "diverged" })
			} else {
				handler, database, served, github = testserver.ReadThroughGitHub(t, parityRepo)
			}
			clock := standingResultsClock(served)
			issue := testserver.IssueInRepository(t, handler, "CAN", parityRepo, "Cancel prefetch")
			apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", verification)
			commits, _ := latencyResults(t, handler, issue.Key, check, 17)
			testserver.AwaitBackgroundWrites(t, served)
			if github != nil {
				github.Answers(func(string, string) string { held(); return `[]` })
			}
			before := apitest.ParityStored(t, database)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			request := apitest.NewDispatchRequest(t, http.MethodGet, "/api/v1/issues/"+issue.Key+"/results", nil, "alice").WithContext(ctx)
			response := make(chan *httptest.ResponseRecorder, 1)
			go func() { answer := httptest.NewRecorder(); handler.ServeHTTP(answer, request); response <- answer }()
			for range 8 {
				testwait.Receive(t, "eight independent fetches to arrive together", arrived)
			}
			cancel()
			free()
			testwait.Receive(t, "the cancelled results read to return", response)
			if got := apitest.ParityStored(t, database); got != before {
				t.Errorf("cancelled read changed stored answers\nbefore %s\nafter %s", before, got)
			}
			for _, sha := range commits {
				if api.ServerCommitPullsForTest(served).Refuses(parityRepo, sha, clock.Now()) {
					t.Errorf("cancelled unapplied fetch claimed %s", sha)
				}
			}
		})
	}
}

func TestConcurrentResultsReadsShareTheProcessBound(t *testing.T) {
	t.Parallel()
	handler, _, served, github := testserver.ReadThroughGitHub(t, parityRepo)
	standingResultsClock(served)
	var issues, commits []string
	for index := range 12 {
		issue := testserver.IssueInRepository(t, handler, fmt.Sprintf("QB%c", 'A'+index), parityRepo, "Queued results")
		apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", parityBeforeMergeCheck)
		sha := fmt.Sprintf("%040x", 0x900+index)
		response := testserver.RecordResult(t, handler, issue.Key, apitest.ResultBody("k1", "pass", sha, nil))
		if response.Code != http.StatusCreated {
			t.Fatalf("record: %s", response.Body.String())
		}
		issues, commits = append(issues, issue.Key), append(commits, sha)
	}
	testserver.AwaitBackgroundWrites(t, served)
	hold, arrived, free := heldFetches(t)
	calls := &latencyCalls{counts: map[string]int{}}
	github.Answers(func(_, sha string) string {
		defer calls.Begin(sha)()
		hold()
		return `[]`
	})
	responses := make(chan *httptest.ResponseRecorder, len(issues))
	start := func(issue string, ctx context.Context, answers chan<- *httptest.ResponseRecorder) {
		request := apitest.NewDispatchRequest(t, http.MethodGet, "/api/v1/issues/"+issue+"/results", nil, "alice").WithContext(ctx)
		go func() { answer := httptest.NewRecorder(); handler.ServeHTTP(answer, request); answers <- answer }()
	}
	for _, issue := range issues[:8] {
		start(issue, t.Context(), responses)
	}
	for range 8 {
		testwait.Receive(t, "eight admitted reads to reach GitHub", arrived)
	}
	cancelled := make(chan *httptest.ResponseRecorder, 1)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	start(issues[8], ctx, cancelled)
	for _, issue := range issues[9:] {
		start(issue, t.Context(), responses)
	}
	testwait.Span(t, 500*time.Millisecond, "the fake sees only requests that reached GitHub, not reads queued on the process slot channel; an incorrectly admitted read needs a network trip to reveal itself, and network I/O cannot run in a synctest bubble")
	if got := calls.maximum(); got != 8 {
		t.Errorf("simultaneous results fetches = %d, want exactly 8", got)
	}
	cancel()
	testwait.Receive(t, "a cancelled queued read to return while all slots remain held", cancelled)
	if api.ServerCommitPullsForTest(served).Refuses(parityRepo, commits[8], api.ServerResultsNowForTest(served)) {
		t.Error("the cancelled queued read took a commit claim")
	}
	free()
	for range len(issues) - 1 {
		response := testwait.Receive(t, "every queued results read to finish", responses)
		if response.Code != http.StatusOK {
			t.Errorf("results status=%d body=%s", response.Code, response.Body.String())
		}
	}
	calls.exact(t, append(slices.Clone(commits[:8]), commits[9:]...))
	if got := calls.maximum(); got != 8 {
		t.Errorf("peak fetches = %d, want exactly 8", got)
	}
}
