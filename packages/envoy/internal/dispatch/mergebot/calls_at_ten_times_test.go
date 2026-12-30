package mergebot_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotgithub"
	"github.com/sjawhar/envoy/internal/githubtest"
)

const (
	openPulls = 1707
	sweepApp  = 42
)

type sweepCalls struct {
	mu            sync.Mutex
	rest, graphQL map[string]int
}

func (c *sweepCalls) RoundTrip(request *http.Request) (*http.Response, error) {
	response, err := http.DefaultTransport.RoundTrip(request)
	signedByTheApp := strings.HasPrefix(request.Header.Get("Authorization"), "Bearer eyJ")
	if signedByTheApp || err == nil && response.StatusCode == http.StatusNotModified {
		return response, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	counts := c.rest
	if githubtest.Path(request.URL.Path) == "/graphql" {
		counts = c.graphQL
	}
	counts[githubrate.CallerOf(request.Context())]++
	return response, err
}

func (c *sweepCalls) total() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	total := 0
	for _, counts := range []map[string]int{c.rest, c.graphQL} {
		for _, calls := range counts {
			total += calls
		}
	}
	return total
}

type listedHeads struct {
	*landingGitHub
	reads mergebotgithub.Reads
}

func (g listedHeads) OpenPullRequests(ctx context.Context, repo string) ([]mergebot.HeadCheck, error) {
	return g.reads.OpenPullRequests(ctx, repo)
}

func (g listedHeads) MergeBotCheck(ctx context.Context, repo, head string) (string, error) {
	return g.reads.MergeBotCheck(ctx, repo, head)
}

func (g listedHeads) PullRequest(ctx context.Context, repo string, number int) (mergebot.PullRequestState, error) {
	return g.reads.PullRequest(ctx, repo, number)
}

func openPullRequestPage(t *testing.T, w http.ResponseWriter, r *http.Request, open int) {
	t.Helper()
	var asked struct {
		Variables struct {
			Cursor *string `json:"cursor"`
		} `json:"variables"`
	}
	if err := json.NewDecoder(r.Body).Decode(&asked); err != nil {
		t.Error(err)
	}
	start := 0
	if asked.Variables.Cursor != nil {
		var err error
		if start, err = strconv.Atoi(*asked.Variables.Cursor); err != nil {
			t.Errorf("the list asked for the cursor %q", *asked.Variables.Cursor)
		}
	}
	end := min(start+100, open)
	nodes := make([]any, 0, end-start)
	for n := start + 1; n <= end; n++ {
		head := fmt.Sprintf("head-%d", n)
		nodes = append(nodes, map[string]any{"number": n, "headRefOid": head, "commits": map[string]any{"nodes": []any{map[string]any{
			"commit": map[string]any{"oid": head, "checkSuites": map[string]any{"pageInfo": map[string]any{"hasNextPage": false}, "nodes": []any{map[string]any{
				"app": map[string]any{"databaseId": sweepApp}, "commit": map[string]any{"oid": head},
				"checkRuns": map[string]any{"pageInfo": map[string]any{"hasNextPage": false}, "nodes": []any{
					map[string]any{"databaseId": n, "name": "merge-bot", "conclusion": "FAILURE"}}}}}}}}}}})
	}
	if err := json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"repository": map[string]any{"pullRequests": map[string]any{
		"nodes": nodes, "pageInfo": map[string]any{"hasNextPage": end < open, "endCursor": strconv.Itoa(end)}}}}}); err != nil {
		t.Error(err)
	}
}

func TestTheMergeBotsFirstSweepCallsAtTenTimes(t *testing.T) {
	t.Parallel()
	for _, open := range []int{openPulls, 10 * openPulls} {
		t.Run(fmt.Sprintf("%d open", open), func(t *testing.T) {
			t.Parallel()
			base := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/repos/" + stagingRepo + "/installation":
					_, _ = fmt.Fprint(w, `{"id":7,"permissions":{"checks":"write","contents":"write","pull_requests":"write","metadata":"read"}}`)
				case "/repos/" + stagingRepo:
					_, _ = fmt.Fprintf(w, `{"id":11,"full_name":%q}`, stagingRepo)
				case "/app/installations/7/access_tokens":
					w.WriteHeader(http.StatusCreated)
					_ = json.NewEncoder(w).Encode(map[string]any{"token": "sweep-token", "expires_at": time.Now().Add(time.Hour),
						"repositories": []map[string]any{{"id": 11, "full_name": stagingRepo}}})
				case "/graphql":
					openPullRequestPage(t, w, r, open)
				default:
					t.Errorf("the sweep asked %s %s", r.Method, r.URL)
					http.NotFound(w, r)
				}
			}})
			calls := &sweepCalls{rest: map[string]int{}, graphQL: map[string]int{}}
			_, pem := githubtest.Key(t)
			client, err := githubapp.New(&auth.AppConfig{ClientID: "Iv1.first-sweep", ID: sweepApp, PEM: pem}, base,
				githubapp.WithHTTPClient(&http.Client{Transport: calls}))
			if err != nil {
				t.Fatal(err)
			}
			r := newStagingRig(t)
			g := wireLandingGitHub(r)
			r.b.StagingGitHub = listedHeads{landingGitHub: g, reads: mergebotgithub.New(client)}
			r.b.Modes[stagingRepo] = mergebot.Drain("calls")
			r.step(t)
			line, err := json.Marshal(struct {
				Caller  string `json:"caller"`
				Unit    string `json:"unit"`
				Open    int    `json:"open"`
				REST    int    `json:"rest"`
				GraphQL int    `json:"graphql"`
			}{mergebot.GitHubCaller, "event", open, calls.rest[mergebot.GitHubCaller], calls.graphQL[mergebot.GitHubCaller]})
			if err != nil {
				t.Fatal(err)
			}
			t.Logf("%s", line)
			swept := calls.total()
			if want := (open + 99) / 100; calls.graphQL[mergebot.GitHubCaller] != want || swept != want+calls.rest[mergebot.GitHubCaller] {
				t.Errorf("the first sweep of %d open pull requests made %v GraphQL and %v REST calls, want %d list pages of the merge bot", open, calls.graphQL, calls.rest, want)
			}
			if r.step(t); calls.total() != swept {
				t.Errorf("the step after the first sweep made %d more calls, so the first did not end the sweep", calls.total()-swept)
			}
			if len(g.calls) != 0 {
				t.Errorf("the sweep wrote %v over heads with no success", g.calls)
			}
		})
	}
}

func logBotCalls(t *testing.T, rest int) {
	t.Helper()
	line, err := json.Marshal(map[string]any{"caller": mergebot.GitHubCaller, "unit": "event", "open": 0, "rest": rest, "graphql": 0})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("%s", line)
}

func TestAHeadsOwnCICallsAtTenTimes(t *testing.T) {
	t.Parallel()
	const heads = 30
	w := newOwnCIPaidWorld(t)
	for number := 1; number <= heads; number++ {
		id, head := int64(1000+number), ownCIHeadOf(number)
		w.finished(ownCIRunEnded(id, 1, head, "success", time.Hour), ciJobs(1, head, "success", id+7, passedSteps...))
	}
	for process, want := range []int{2 * heads, 0} {
		reads := w.startProcess(t)
		for number := 1; number <= heads; number++ {
			if got := reads.OwnCI(t.Context(), ownCIRepo, number, ownCIHeadOf(number), "main"); got.State != mergebot.OwnCIPassed {
				t.Errorf("process %d reads #%d's own ci as %+v, want passed", process+1, number, got)
			}
		}
		_, lists := w.take("runs")
		_, jobs := w.take("jobs")
		if lists+jobs != want {
			t.Errorf("process %d paid %d run lists and %d job lists for %d heads, want %d together", process+1, lists, jobs, heads, want)
		}
		if process == 0 {
			logBotCalls(t, (lists+jobs)/heads)
		}
	}
}

func TestACheckBeforeAStagingCallsAtTenTimes(t *testing.T) {
	t.Parallel()
	const callsAMember = 3
	r := newStagingCheckRig(t)
	r.pend(t, "an input that the window has not decided on")
	r.wantStep(t, "the first refused start", callsAMember*len(r.group.Members))
	r.wantStep(t, "a later refused start", 0)
	logBotCalls(t, callsAMember)
}
