package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/githubapp"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/githubapp/githubapptest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/githubapp/ratelimit"
)

const (
	windowHeavyWidgetsPages = 9
	windowHeavyOtherPages   = 8
	windowHeavyQueries      = windowHeavyWidgetsPages + windowHeavyOtherPages + 2
	windowHeavyTook         = 3500 * time.Millisecond
)

var windowHeavyRepos = []windowPacedRepo{
	{name: "acme/widgets", pages: windowHeavyWidgetsPages, rollback: 360},
	{name: "acme/other", pages: windowHeavyOtherPages, rollback: 360},
}

func TestAHeavyCompletePassWaitsForNoShareOfItsOwn(t *testing.T) {
	t.Parallel()
	heavy := windowPacedPass(t, windowHeavyTook, 0, windowHeavyRepos)
	if heavy.err != nil || heavy.queries != windowHeavyQueries {
		t.Fatalf("after %s, the pass made %d queries and returned %v, want both repositories, %d queries and no error", heavy.took, heavy.queries, heavy.err, windowHeavyQueries)
	}
	if want := windowHeavyQueries * windowHeavyTook; heavy.took != want {
		t.Fatalf("the pass took %s of the reconcile's clock, want %s, its queries' own time", heavy.took, want)
	}
}

func TestAHeavyCompletePassStaysWithinItsBound(t *testing.T) {
	t.Parallel()
	read := windowPacedPass(t, windowHeavyTook, 2*windowHeavyTook, windowHeavyRepos)
	if read.err != nil || read.queries != windowHeavyQueries {
		t.Fatalf("the complete pass made %d queries and returned %v, want %d and no error", read.queries, read.err, windowHeavyQueries)
	}
	if read.took > 204*time.Second {
		t.Fatalf("the complete pass took %s, want at most 204s", read.took)
	}
	control := windowPacedPass(t, windowHeavyTook, 11*windowHeavyTook, windowHeavyRepos)
	if control.took <= windowPassTimeout {
		t.Fatalf("control: the same pass under slot contention took %s, want more than %s", control.took, windowPassTimeout)
	}
	if !errors.Is(control.err, context.DeadlineExceeded) || control.queries >= windowHeavyQueries {
		t.Fatalf("control: the same pass under slot contention made %d queries and returned %v, want its own %s deadline to end it before all %d queries",
			control.queries, control.err, windowPassTimeout, windowHeavyQueries)
	}
}

func TestEachReadinessSweepQueryWaitsItsOwnShare(t *testing.T) {
	t.Parallel()
	pace := &windowReadinessPace{windowPace: newWindowPace(6 * time.Second)}
	r, fake := newReadinessTestReconcileWithClock(t, pace)
	ctx := t.Context()
	fake.pulls = []map[string]any{readinessTestPull("MERGEABLE", "base")}
	if err := r.Pass(ctx); err != nil {
		t.Fatalf("prime the repository with the ordinary pass: %v", err)
	}

	fake.mu.Lock()
	fake.beforeQuery = pace.query
	fake.mu.Unlock()
	queries, _, err := pace.run(func() error {
		return r.sweepGitHubReadiness(ctx)
	})
	if err != nil || queries != 3 || len(pace.waits) != 3 {
		t.Fatalf("the readiness sweep made %d queries, waited %v and returned %v, want the queue, subject list, and candidate batch with no error", queries, pace.waits, err)
	}
	for i, wait := range pace.waits {
		if wait != 14*time.Second {
			t.Fatalf("readiness sweep query %d waited %s, want 14s", i+1, wait)
		}
	}
	if got := readGitHubReadinessTest(t, r); got["head"] != "head-7" || got["conflict"] != "MERGEABLE" {
		t.Fatalf("the paced sweep did not record readiness for head-7: %v", got)
	}
}

func TestTwelveSlowOpenPagesLeaveTimeForTheQueueAndRetainedHeads(t *testing.T) {
	t.Parallel()
	const repo = "acme/widgets"
	read := windowPacedPass(t, 6*time.Second, 5*time.Second, []windowPacedRepo{
		{name: repo, pages: 12, retained: 40},
	})
	if read.err != nil || read.queries != 15 || !read.complete[repo] {
		t.Fatalf("after %s: %d GraphQL queries, complete=%v, err=%v; want 12 open pages, 1 queue read, 2 retained-head reads and a complete repository",
			read.took, read.queries, read.complete[repo], read.err)
	}
	if read.took != 165*time.Second || read.took >= 240*time.Second {
		t.Fatalf("pass took %s; want 165s (90s HTTP and 75s slot wait), below the 240s deadline", read.took)
	}
	t.Logf("complete pass: %d GraphQL queries, %s elapsed (90s HTTP, 75s slot wait)", read.queries, read.took)
}

type windowPacedRepo struct {
	name                      string
	pages, retained, rollback int
}

type windowPacedRead struct {
	queries  int
	took     time.Duration
	complete map[string]bool
	err      error
}

func windowPacedPass(t *testing.T, httpTime, slotWait time.Duration, repos []windowPacedRepo) windowPacedRead {
	t.Helper()
	pool, ctx := deliveryTestPool(t)
	names := make([]string, 0, len(repos))
	lastPage := make(map[string]int, len(repos))
	retained := make(map[string]bool, len(repos))
	for _, repo := range repos {
		names = append(names, repo.name)
		lastPage[repo.name] = repo.pages
		retained[repo.name] = repo.retained > 0
		if _, err := pool.Exec(ctx, `insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state) select $1, n, 'head-' || n, 'branch-' || n, 'main', 'open' from generate_series(1, $2::int) n`, repo.name, repo.retained+repo.rollback); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, `insert into pull_request_window_facts (repo, number, head_sha, github_readiness)
			select $1, n, 'head-' || n, jsonb_build_object('head', 'head-' || n, 'review', 'APPROVED') from generate_series(1, $2::int) n`, repo.name, repo.retained); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, `insert into pull_request_reviews (repo, number, reviewer, review_id, state, commit_sha, submitted_at) select $1, n, 'alice', n, 'APPROVED', 'head-' || n, now() from generate_series(1, $2::int) n`, repo.name, repo.rollback); err != nil {
			t.Fatal(err)
		}
	}
	pace := newWindowPace(httpTime)
	var mu sync.Mutex
	pages := map[string]int{}
	fake := newFakeGitHub(t)
	fake.handle("POST /graphql", func(w http.ResponseWriter, req *http.Request) {
		var body struct {
			Query     string         `json:"query"`
			Variables map[string]any `json:"variables"`
		}
		if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		selection := windowFixtureQuery(t, w, body.Query)
		if selection == nil {
			return
		}
		repositoryFields := selection.at("repository")
		pace.query()
		mu.Lock()
		defer mu.Unlock()
		name := fmt.Sprintf("%v/%v", body.Variables["owner"], body.Variables["name"])
		data := selection.projectObject(map[string]any{"rateLimit": map[string]any{"cost": 1, "remaining": 4999}}, nil)
		switch {
		case strings.Contains(body.Query, "mergeQueue"):
			data["repository"] = repositoryFields.projectObject(map[string]any{"nameWithOwner": name, "defaultBranchRef": map[string]any{"name": "main", "target": map[string]any{"oid": "base"}}, "mergeQueue": nil}, nil)
		case strings.Contains(body.Query, "pullRequests(states:OPEN"):
			pages[name]++
			if !strings.Contains(body.Query, "first:100") || strings.Contains(body.Query, "latestOpinionatedReviews") ||
				strings.Contains(body.Query, "approvalCheck:") || strings.Contains(body.Query, "statusCheckRollup") ||
				strings.Contains(body.Query, "potentialMergeCommit") {
				t.Errorf("ordinary census of %s did not use a shallow list page: %s", name, body.Query)
			}
			data["repository"] = repositoryFields.projectObject(map[string]any{"nameWithOwner": name,
				"pullRequests": map[string]any{"pageInfo": map[string]any{"hasNextPage": pages[name] < lastPage[name], "endCursor": fmt.Sprint(pages[name])}, "nodes": []any{}}}, nil)
		case retained[name] && strings.Contains(body.Query, "pullRequest(number:$n0)"):
			repository := repositoryFields.projectObject(map[string]any{"nameWithOwner": name}, nil)
			for i, n := range windowAliasNumbers(body.Variables) {
				pull := windowTestPull(n, "main")
				alias := fmt.Sprintf("p%d", i)
				if field := repositoryFields.field(alias); field.name == "pullRequest" {
					repository[alias] = field.children.projectObject(pull, nil)
				}
			}
			data["repository"] = repository
		default:
			t.Errorf("unexpected GraphQL read in the ordinary census of %s: %s", name, body.Query)
		}
		mustEncode(t, w, map[string]any{"data": data})
	})
	fake.handle("GET /repos/{owner}/{repo}/rules/branches/main", func(w http.ResponseWriter, _ *http.Request) { mustEncode(t, w, []any{}) })
	limits := windowPacedSlots{Store: ratelimit.New(pool), pace: pace, delay: slotWait}
	client := fake.newHoldingClient(githubapp.WithLimits(limits), githubapptest.WithRateLimitClock(pace))
	r := NewWindowReconcile(pool, client, &windowTestCI{present: true}, names, nil)
	r.clock = pace
	queries, took, err := pace.run(func() error { return r.Pass(ctx) })
	return windowPacedRead{queries: queries, took: took, complete: windowReviewsRead(t, r, names...), err: err}
}

type windowPacedSlots struct {
	*ratelimit.Store
	pace  *windowPace
	delay time.Duration
}

func (s windowPacedSlots) TakeGraphQLSlot(ctx context.Context, installation int64, bulk bool) (func(), error) {
	if !bulk {
		return nil, fmt.Errorf("repository pass requested the targeted GraphQL lane for installation %d", installation)
	}
	if err := s.pace.Sleep(ctx, s.delay); err != nil {
		return nil, err
	}
	return s.Store.TakeGraphQLSlot(ctx, installation, bulk)
}

type windowPace struct {
	*clocktest.Fake
	took    time.Duration
	queries atomic.Int64
}

func newWindowPace(took time.Duration) *windowPace {
	return &windowPace{Fake: clocktest.New(windowTestStart), took: took}
}

func (p *windowPace) query() {
	p.queries.Add(1)
	p.Advance(p.took)
}

func (p *windowPace) Sleep(ctx context.Context, d time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	p.Advance(d)
	return ctx.Err()
}

func (p *windowPace) run(call func() error) (int, time.Duration, error) {
	start, before := p.Now(), p.queries.Load()
	err := call()
	return int(p.queries.Load() - before), p.Now().Sub(start), err
}

type windowReadinessPace struct {
	*windowPace
	waits []time.Duration
}

func (p *windowReadinessPace) Sleep(ctx context.Context, d time.Duration) error {
	p.waits = append(p.waits, d)
	return p.windowPace.Sleep(ctx, d)
}
