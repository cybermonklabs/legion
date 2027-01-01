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
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/checkkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/auth"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/goroutinetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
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

func latencyResults(t *testing.T, handler http.Handler, issue, check string, count int) ([]string, []string) {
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

func TestAResultsReadStoresAPullRequestOnceHoweverManyCommitsNameIt(t *testing.T) {
	t.Parallel()
	standIn := testserver.NewReadThroughStandIn(t, parityRepo)
	statements := &apitest.StatementCounter{}
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		App: &auth.AppConfig{ClientID: "Iv1.test", PEM: standIn.Pem}, GithubAPIBase: standIn.Upstream, Tracer: statements,
	})
	issue, commits, ids := cutShortIssue(t, handler, served, "NAMED")
	standIn.Fake.Answers(func(repo, sha string) string {
		same := strings.Trim(apitest.OpenPullAt(97, issue)(repo, apitest.NewHeadCommit), "[]")
		moving := strings.Trim(apitest.OpenPullAt(98, issue)(repo, apitest.StrayCommit), "[]")
		if slices.Index(commits, sha) >= len(commits)/2 {
			moving = strings.Trim(apitest.OpenPullAt(98, issue)(repo, apitest.IntegrationCommit), "[]")
			moving = strings.ReplaceAll(moving, "2026-11-05T07:15:08Z", "2026-11-05T07:15:09Z")
		}
		return "[" + same + "," + moving + "]"
	})

	since := statements.Mark()
	read := apitest.ReadResults(t, handler, issue)
	for _, write := range []struct {
		what, sql string
		want      int
	}{
		{"writes of pull requests 97 and 98, the second at two heads", "insert into pull_request_heads as stored", 3},
		{"records of an answered commit", "insert into commit_pull_reads", len(commits)},
		{"sweeps of the ended holds", "delete from commit_pull_reads where (repo, sha) in", 1},
	} {
		if sent := statements.Containing(since, write.sql); sent != write.want {
			t.Errorf("the read of %d commits sent %d %s, want %d", len(commits), sent, write.what, write.want)
		}
	}
	assertLatencyResults(t, read, "k1", ids, model.CommitOtherCommit)
	var head string
	if err := database.Pool.QueryRow(t.Context(), `select head_sha from pull_request_heads where repo = $1 and number = 98`, parityRepo).Scan(&head); err != nil {
		t.Fatal(err)
	}
	if head != apitest.IntegrationCommit {
		t.Errorf("pull request 98 is stored at %s, want its newer head %s", head, apitest.IntegrationCommit)
	}
}

func TestCancelledResultsPrefetchLeavesNoClaimsOrStoredAnswers(t *testing.T) {
	t.Parallel()
	for _, branch := range []bool{false, true} {
		t.Run(fmt.Sprintf("branch=%t", branch), func(t *testing.T) {
			t.Parallel()
			held, arrived, free := heldFetches(t)
			var handler http.Handler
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
			atOnce := checkkit.CommitPullReadConcurrencyForTest
			if branch {
				atOnce = 8
			}
			for range atOnce {
				testwait.Receive(t, fmt.Sprintf("%d independent fetches to arrive together", atOnce), arrived)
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
	start := func(issue string, ctx context.Context, answers chan<- *httptest.ResponseRecorder) uint64 {
		request := apitest.NewDispatchRequest(t, http.MethodGet, "/api/v1/issues/"+issue+"/results", nil, "alice").WithContext(ctx)
		reading := make(chan uint64, 1)
		go func() {
			reading <- goroutinetest.ID()
			answer := httptest.NewRecorder()
			handler.ServeHTTP(answer, request)
			answers <- answer
		}()
		return <-reading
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
	queued := []uint64{start(issues[8], ctx, cancelled)}
	for _, issue := range issues[9:] {
		queued = append(queued, start(issue, t.Context(), responses))
	}
	for _, id := range queued {
		apitest.AwaitParked(t, "a results read past the eight that hold the slots", id, "select", "(*resultsReadLimit).Take", func() string {
			if most := calls.maximum(); most > 8 {
				return fmt.Sprintf("%d results fetches ran at once, want exactly 8", most)
			}
			return ""
		})
	}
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

func TestConcurrentWriterResultsReadsShareCommitPullFetch(t *testing.T) {
	t.Parallel()
	for _, scenario := range []string{"both writers finish", "follower cancels", "anonymous caller is refused"} {
		t.Run(scenario, func(t *testing.T) {
			t.Parallel()
			handler, _, served, github := testserver.ReadThroughGitHub(t, parityRepo)
			standingResultsClock(served)
			issue := testserver.IssueInRepository(t, handler, "JOIN", parityRepo, "Overlapping writer reads")
			owner := "/api/v1/issues/" + issue.Key
			verification := apitest.UploadDocument(t, handler, owner, "verification.md", parityBeforeMergeCheck)
			commits, ids := latencyResults(t, handler, issue.Key, "k1", 1)
			testserver.AwaitBackgroundWrites(t, served)

			hold, arrived, free := heldFetches(t)
			calls := &latencyCalls{counts: map[string]int{}}
			github.Answers(func(repo, sha string) string {
				defer calls.Begin(repo + "@" + sha)()
				hold()
				return `[]`
			})
			followerQueued := make(chan struct{})
			queued := sync.OnceFunc(func() { close(followerQueued) })
			served.Hooks.ResultsLearningWait = func(ctx context.Context, key string) {
				if ctx.Value(raceReadKey{}) == raceB && key == issue.Key {
					queued()
				}
			}
			followerCheckedHolds := make(chan struct{})
			checkedHolds := sync.OnceFunc(func() { close(followerCheckedHolds) })
			*api.ServerStoredHeadsReadContextForTest(served) = func(ctx context.Context, repo, sha string) context.Context {
				if ctx.Value(raceReadKey{}) == raceB && repo == parityRepo && sha == commits[0] {
					checkedHolds()
				}
				return ctx
			}

			start := func(ctx context.Context, login string) <-chan *httptest.ResponseRecorder {
				request := apitest.NewDispatchRequest(t, http.MethodGet, owner+"/results", nil, login).WithContext(ctx)
				result := make(chan *httptest.ResponseRecorder, 1)
				go func() {
					response := httptest.NewRecorder()
					handler.ServeHTTP(response, request)
					result <- response
				}()
				return result
			}
			checkResult := func(who string, response *httptest.ResponseRecorder) {
				t.Helper()
				if response.Code != http.StatusOK {
					t.Fatalf("%s status=%d body=%s, want 200", who, response.Code, response.Body)
				}
				read := apitest.DecodeBody[apitest.IssueResults](t, response)
				if read.Issue != issue.Key || read.VerificationArtifactID != verification.Artifact.ID {
					t.Fatalf("%s results identity = %s/%s, want %s/%s", who, read.Issue, read.VerificationArtifactID, issue.Key, verification.Artifact.ID)
				}
				assertLatencyResults(t, read, "k1", ids, model.CommitOtherCommit)
			}

			leader := start(raceRead(t.Context(), raceA), "alice")
			testwait.Receive(t, "the first writer's commit-pulls request to reach GitHub", arrived)
			var completedFollower *httptest.ResponseRecorder
			if scenario == "anonymous caller is refused" {
				refused := testwait.Receive(t, "the anonymous caller to be refused while GitHub is held", start(t.Context(), ""))
				if refused.Code != http.StatusUnauthorized {
					t.Fatalf("anonymous status=%d body=%s, want 401", refused.Code, refused.Body)
				}
			} else {
				ctx, cancel := context.WithCancel(raceRead(t.Context(), raceB))
				defer cancel()
				follower := start(ctx, "alice")
				waiting := testwait.Context(t)
				select {
				case <-followerQueued:
					if got := served.ResultsReadSlotsUsedForTest(); got != 1 {
						t.Errorf("the queued writer occupies a Results slot: %d in use, want only the first writer's slot", got)
					}
				case <-followerCheckedHolds:
				case response := <-follower:
					t.Fatalf("the second writer finished while GitHub was held: status=%d body=%s", response.Code, response.Body)
				case <-waiting.Done():
					t.Fatalf("the second writer reached neither the discovery queue nor the commit lookup: %v", waiting.Err())
				}
				if scenario == "follower cancels" {
					cancel()
					testwait.Receive(t, "the cancelled follower to finish while GitHub is held", follower)
				} else {
					free()
					completedFollower = testwait.Receive(t, "the second writer to finish", follower)
				}
			}
			free()
			completedLeader := testwait.Receive(t, "the first writer to finish", leader)
			calls.exact(t, []string{parityRepo + "@" + commits[0]})
			checkResult("the first writer", completedLeader)
			if completedFollower != nil {
				checkResult("the second writer", completedFollower)
			}
		})
	}
}
