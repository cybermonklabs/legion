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

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit/ratelimittest"
)

// The fake GitHub takes 2.7 seconds per query. Both repositories need 55 queries. The old
// post-query pause spends another 5.4 seconds per query and ends the pass during the second
// repository's open-pull-request read. The fake advances through any sleep.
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

// Twelve slow list pages leave time for the queue and both batches of retained heads, even
// when each query waits for its bulk GraphQL slot. The former 2× post-response sleep would
// spend 345 seconds on this fixture and leave the pass incomplete.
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

// windowPacedPass runs the real repository pass and records its publication on the same
// clock that measures the GitHub round trips and the slot waits before them.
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
		pace.query()
		mu.Lock()
		defer mu.Unlock()
		name := fmt.Sprintf("%v/%v", body.Variables["owner"], body.Variables["name"])
		data := map[string]any{"rateLimit": map[string]any{"cost": 1, "remaining": 4999}}
		switch {
		case strings.Contains(body.Query, "mergeQueue"):
			data["repository"] = map[string]any{"nameWithOwner": name, "defaultBranchRef": map[string]any{"name": "main", "target": map[string]any{"oid": "base"}}, "mergeQueue": nil}
		case strings.Contains(body.Query, "pullRequests(states:OPEN"):
			pages[name]++
			data["repository"] = map[string]any{"nameWithOwner": name,
				"pullRequests": map[string]any{"pageInfo": map[string]any{"hasNextPage": pages[name] < lastPage[name], "endCursor": fmt.Sprint(pages[name])}, "nodes": []any{}}}
		default:
			repository := map[string]any{"nameWithOwner": name}
			for i, n := range windowAliasNumbers(body.Variables) {
				pull := windowTestPull(n, "main")
				pull["latestOpinionatedReviews"] = map[string]any{"nodes": []any{}, "pageInfo": map[string]any{"hasNextPage": false}}
				repository[fmt.Sprintf("p%d", i)] = windowWritersPull(body.Query, pull, nil)
			}
			data["repository"] = repository
		}
		mustEncode(t, w, map[string]any{"data": data})
	})
	fake.handle("GET /repos/{owner}/{repo}/rules/branches/main", func(w http.ResponseWriter, _ *http.Request) { mustEncode(t, w, []any{}) })
	limits := windowPacedSlots{Store: ratelimit.New(pool, ratelimittest.Lanes(t, pool)), pace: pace, delay: slotWait}
	client := fake.newHoldingClient(githubapp.WithLimits(limits), githubapp.WithRateLimitClock(pace))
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

// windowPace measures a reconcile on a fake clock. Each response from the fake GitHub and any
// reconcile sleep advance the clock. The client's requests end only at the test's give-up.
type windowPace struct {
	*clocktest.Fake
	took    time.Duration
	queries atomic.Int64
}

// newWindowPace is a pace whose queries each take took, on a fake clock at windowTestStart.
func newWindowPace(took time.Duration) *windowPace {
	return &windowPace{Fake: clocktest.New(windowTestStart), took: took}
}

// query is the fake GitHub's part of one query, made as it begins to answer it: it counts the
// query and moves the fake by its time.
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

// run runs call, a Pass or a Refresh of the reconcile, and answers the queries it made, its time on
// the fake, and what it returned.
func (p *windowPace) run(call func() error) (int, time.Duration, error) {
	start, before := p.Now(), p.queries.Load()
	err := call()
	return int(p.queries.Load() - before), p.Now().Sub(start), err
}
