package delivery

// The merge window reconcile's GraphQL time: its queries wait for room in the App's shared GraphQL
// time (githubapp.GraphQLTime) and for no share of the reconcile's own.

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
)

// windowHeavyTook is the fake-clock duration of each query in windowHeavyPass: 11.1 s per 9 queries.
const windowHeavyTook = 11100 * time.Millisecond / 9

// A heavy complete pass waits for no share of the reconcile's own after its queries: its 55
// queries of windowHeavyTook take 55 × windowHeavyTook of the reconcile's clock and nothing more,
// about 68 s of the 4-minute pass. Fails at the commit before this change: each query is followed
// by a wait of twice its time on that clock, which nothing here moves past, so the pass never
// returns.
func TestAHeavyCompletePassWaitsForNoShareOfItsOwn(t *testing.T) {
	t.Parallel()
	heavy := windowHeavyPass(t)
	if heavy.err != nil || heavy.queries != 55 {
		t.Fatalf("the pass made %d queries and returned %v, want 55 and no error", heavy.queries, heavy.err)
	}
	if want := 55 * windowHeavyTook; heavy.took != want {
		t.Fatalf("the pass took %s of the reconcile's clock, want %s, its queries' own time", heavy.took, want)
	}
}

// windowHeavyRead is what windowHeavyPass answers of its pass: the queries it made, its time on
// the reconcile's clock, and what Pass returned.
type windowHeavyRead struct {
	queries int
	took    time.Duration
	err     error
}

// windowHeavyPass runs a heavy complete pass on a fake clock its queries move (windowPace): each
// query takes windowHeavyTook, over 9 list pages of one repository and 8 of the other, 36 pages of
// direct reads of 720 retained approvals, and the two queue reads, 55 queries in all, and the
// pass's own deadline (windowPassTimeout) runs on the same clock.
func windowHeavyPass(t *testing.T) windowHeavyRead {
	t.Helper()
	pool, ctx := deliveryTestPool(t)
	for _, repo := range []string{"acme/widgets", "acme/other"} {
		if _, err := pool.Exec(ctx, `insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state) select $1, n, 'head-' || n, 'branch-' || n, 'main', 'open' from generate_series(1, 360) n`, repo); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, `insert into pull_request_reviews (repo, number, reviewer, review_id, state, commit_sha, submitted_at) select $1, n, 'alice', n, 'APPROVED', 'head-' || n, now() from generate_series(1, 360) n`, repo); err != nil {
			t.Fatal(err)
		}
	}
	pace := newWindowPace(windowHeavyTook)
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
			last := 9
			if name == "acme/other" {
				last = 8
			}
			data["repository"] = map[string]any{"nameWithOwner": name,
				"pullRequests": map[string]any{"pageInfo": map[string]any{"hasNextPage": pages[name] < last, "endCursor": fmt.Sprint(pages[name])}, "nodes": []any{}}}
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
	r := NewWindowReconcile(pool, fake.newHoldingClient(), &windowTestCI{present: true}, []string{"acme/widgets", "acme/other"}, nil)
	r.clock = pace.clock
	queries, took, err := pace.run(func() error { return r.Pass(ctx) })
	return windowHeavyRead{queries: queries, took: took, err: err}
}

// windowPace is the GraphQL time of a reconcile whose clock is a fake only its queries move
// (WindowReconcile.clock), which stands at windowTestStart until then. The row's fake GitHub calls
// query as it begins to answer each query, which moves the fake by took, that query's time; run
// runs a Pass or a Refresh and answers the queries it made and its time on the fake. The
// reconcile's GitHub client ends each call only at the test's give-up
// (githubtest.RequestDeadlineAtTheGiveUp: windowHeavyPass's newHoldingClient, a row's
// newWindowTestReconcile).
type windowPace struct {
	clock   *clocktest.Fake
	took    time.Duration
	queries atomic.Int64
}

// newWindowPace is a pace whose queries each take took, on a fake clock at windowTestStart.
func newWindowPace(took time.Duration) *windowPace {
	return &windowPace{clock: clocktest.New(windowTestStart), took: took}
}

// query is the fake GitHub's part of one query, made as it begins to answer it: it counts the
// query and moves the fake by its time.
func (p *windowPace) query() {
	p.queries.Add(1)
	p.clock.Advance(p.took)
}

// run runs call, a Pass or a Refresh of the reconcile, and answers the queries it made, its time on
// the fake, and what it returned.
func (p *windowPace) run(call func() error) (int, time.Duration, error) {
	start, before := p.clock.Now(), p.queries.Load()
	err := call()
	return int(p.queries.Load() - before), p.clock.Now().Sub(start), err
}
