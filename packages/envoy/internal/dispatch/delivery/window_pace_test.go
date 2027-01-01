package delivery

import (
	"context"
	"encoding/json"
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

const windowHeavyTook = 2700 * time.Millisecond

func TestAHeavyCompletePassWaitsForNoShareOfItsOwn(t *testing.T) {
	t.Parallel()
	heavy := windowPacedPass(t, windowHeavyTook, 0, []windowPacedRepo{
		{name: "acme/widgets", pages: 9, retained: 360},
		{name: "acme/other", pages: 8, retained: 360},
	})
	if heavy.err != nil || heavy.queries != 55 {
		t.Fatalf("after %s, the pass made %d queries and returned %v, want both repositories, 55 queries and no error", heavy.took, heavy.queries, heavy.err)
	}
	if want := 55 * windowHeavyTook; heavy.took != want {
		t.Fatalf("the pass took %s of the reconcile's clock, want %s, its queries' own time", heavy.took, want)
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
	name            string
	pages, retained int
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
	for _, repo := range repos {
		names = append(names, repo.name)
		lastPage[repo.name] = repo.pages
		if _, err := pool.Exec(ctx, `insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state) select $1, n, 'head-' || n, 'branch-' || n, 'main', 'open' from generate_series(1, $2::int) n`, repo.name, repo.retained); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, `insert into pull_request_reviews (repo, number, reviewer, review_id, state, commit_sha, submitted_at) select $1, n, 'alice', n, 'APPROVED', 'head-' || n, now() from generate_series(1, $2::int) n`, repo.name, repo.retained); err != nil {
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
			data["repository"] = repositoryFields.projectObject(map[string]any{"nameWithOwner": name,
				"pullRequests": map[string]any{"pageInfo": map[string]any{"hasNextPage": pages[name] < lastPage[name], "endCursor": fmt.Sprint(pages[name])}, "nodes": []any{}}}, nil)
		default:
			repository := repositoryFields.projectObject(map[string]any{"nameWithOwner": name}, nil)
			for i, n := range windowAliasNumbers(body.Variables) {
				pull := windowTestPull(n, "main")
				pull["latestOpinionatedReviews"] = map[string]any{"nodes": []any{}, "pageInfo": map[string]any{"hasNextPage": false}}
				alias := fmt.Sprintf("p%d", i)
				if field := repositoryFields.field(alias); field.name == "pullRequest" {
					repository[alias] = field.children.projectObject(pull, nil)
				}
			}
			data["repository"] = repository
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
