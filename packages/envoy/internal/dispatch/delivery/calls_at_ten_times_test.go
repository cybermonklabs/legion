package delivery

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/githubtest"
)

const (
	callsRepo      = "acme/widgets"
	openPulls      = 1707
	openPullsInAll = 3500
	headSHAOf      = `lpad(to_hex(n), 40, '0')`

	unreadHeadsAPassPer100000 = 139
)

type gitHubCalls struct{ rest, graphQL int }

type gitHubCallCounts struct {
	mu sync.Mutex
	of map[string]gitHubCalls
}

func (c *gitHubCallCounts) RoundTrip(request *http.Request) (*http.Response, error) {
	response, err := http.DefaultTransport.RoundTrip(request)
	signedByTheApp := strings.HasPrefix(request.Header.Get("Authorization"), "Bearer eyJ")
	if signedByTheApp || err == nil && response.StatusCode == http.StatusNotModified {
		return response, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.of == nil {
		c.of = map[string]gitHubCalls{}
	}
	caller := githubrate.CallerOf(request.Context())
	calls := c.of[caller]
	if githubtest.Path(request.URL.Path) == "/graphql" {
		calls.graphQL++
	} else {
		calls.rest++
	}
	c.of[caller] = calls
	return response, err
}

func (c *gitHubCallCounts) client(fake *fakeGitHub) *githubapp.Client {
	return fake.newHoldingClient(githubapp.WithHTTPClient(&http.Client{Transport: c}))
}

func (c *gitHubCallCounts) log(t *testing.T, unit string, open int, callers ...string) map[string]gitHubCalls {
	t.Helper()
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, caller := range callers {
		line, err := json.Marshal(struct {
			Caller  string `json:"caller"`
			Unit    string `json:"unit"`
			Open    int    `json:"open"`
			REST    int    `json:"rest"`
			GraphQL int    `json:"graphql"`
		}{caller, unit, open, c.of[caller].rest, c.of[caller].graphQL})
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("%s", line)
	}
	for caller, calls := range c.of {
		if !slices.Contains(callers, caller) {
			t.Errorf("%s made %d REST and %d GraphQL calls, and the test prints no line for it", caller, calls.rest, calls.graphQL)
		}
	}
	return maps.Clone(c.of)
}

func atTenTimes(t *testing.T, count func(t *testing.T, open int)) {
	t.Helper()
	atSizes(t, []int{openPulls, 10 * openPulls}, count)
}

func atTenTimesInAll(t *testing.T, count func(t *testing.T, open int)) {
	t.Helper()
	atSizes(t, []int{openPulls, 10 * openPulls, openPullsInAll, 10 * openPullsInAll}, count)
}

func atSizes(t *testing.T, sizes []int, count func(t *testing.T, open int)) {
	t.Helper()
	for _, open := range sizes {
		t.Run(fmt.Sprintf("%d open", open), func(t *testing.T) {
			t.Parallel()
			count(t, open)
		})
	}
}

func seedHeads(t *testing.T, ctx context.Context, pool *store.Pool, insert string, args ...any) {
	t.Helper()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `set local session_replication_role = replica`); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, insert, args...); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `analyze pull_request_heads`); err != nil {
		t.Fatal(err)
	}
}

func seedOpenHeads(t *testing.T, ctx context.Context, pool *store.Pool, open int) {
	t.Helper()
	seedHeads(t, ctx, pool, `
		insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state)
		select $1, n, 'head-' || n, 'branch-' || n, 'main', 'open' from generate_series(1, $2::integer) n
		on conflict (repo, number) do nothing`, callsRepo, open)
}

func TestTheDeliveryReconcileCallsAtTenTimes(t *testing.T) {
	t.Parallel()
	atTenTimesInAll(t, func(t *testing.T, open int) {
		pool, ctx := deliveryTestPool(t)
		unread := (open*unreadHeadsAPassPer100000 + 99_999) / 100_000
		seedHeads(t, ctx, pool, `
			insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, title, url, attribution_source,
				attribution_complete, attribution_rule, read_inputs_digest, base_sha_head, event_at, checked_at)
			select $1, n, `+headSHAOf+`, 'topic', 'main', 'open', 'the work', 'https://github.com/' || $1 || '/pull/' || n, 'none',
				true, $2, 'digest', `+headSHAOf+`, now() - interval '1 day', case when n <= $3::integer then null else now() end
			from generate_series(1, $4::integer) n`, callsRepo, AttributionRuleVersion, unread, open)
		stale, err := ListStalePullRequestHeads(ctx, pool, PullRequestHeadBatch)
		if err != nil || len(stale) != unread {
			t.Fatalf("a pass has %d heads to read again, %v; want the %d unread ones of %d", len(stale), err, unread, open)
		}
		fake := newFakeGitHub(t)
		fake.handle("GET /repos/acme/widgets/pulls/{number}", func(w http.ResponseWriter, r *http.Request) {
			var n int
			_, _ = fmt.Sscan(r.PathValue("number"), &n)
			mustEncode(t, w, map[string]any{"number": n, "title": "the work", "body": "", "html_url": "https://github.com/acme/widgets/pull/" + r.PathValue("number"),
				"state": "open", "merged": false, "updated_at": time.Now().UTC().Format(time.RFC3339),
				"head": map[string]any{"ref": "topic", "sha": fmt.Sprintf("%040x", n), "repo": map[string]any{"full_name": callsRepo}},
				"base": map[string]any{"ref": "main", "sha": strings.Repeat("b", 40), "repo": map[string]any{"full_name": callsRepo}}})
		})
		fake.handle("GET /repos/acme/widgets/pulls/{number}/commits", func(w http.ResponseWriter, _ *http.Request) {
			mustEncode(t, w, []any{headReadCommit(strings.Repeat("d", 40), "the work")})
		})
		var counts gitHubCallCounts
		NewReconcile(pool, counts.client(fake), events.NewBroker(), NewAttributor()).runOnce(ctx)
		if stale, err := ListStalePullRequestHeads(ctx, pool, PullRequestHeadBatch); err != nil || len(stale) > 0 {
			t.Fatalf("the pass left %d heads unread, %v", len(stale), err)
		}
		counted := counts.log(t, "pass", open, string(githubreads.DeliveryReconcile))
		if calls := counted[string(githubreads.DeliveryReconcile)].rest; calls < len(stale) {
			t.Errorf("a pass read %d heads in %d calls", len(stale), calls)
		}
	})
}

func TestAPushsIntakeCallsAtTenTimes(t *testing.T) {
	t.Parallel()
	const issue = 1
	toPull := func(branch string) map[string]any {
		return map[string]any{
			"action": "synchronize", "number": 1, "before": strings.Repeat("a", 40), "after": strings.Repeat("d", 40),
			"repository": map[string]any{"full_name": callsRepo, "default_branch": "main"},
			"pull_request": map[string]any{
				"id": testPullRequestID(callsRepo, 1), "number": 1, "title": "the work", "body": "",
				"html_url": "https://github.com/acme/widgets/pull/1", "user": map[string]any{"login": "author"},
				"state": "open", "merged": false, "draft": false, "updated_at": time.Now().UTC().Format(time.RFC3339),
				"head": map[string]any{"sha": strings.Repeat("d", 40), "ref": branch, "repo": map[string]any{"full_name": callsRepo}},
				"base": map[string]any{"ref": "main", "sha": strings.Repeat("b", 40), "repo": map[string]any{"full_name": callsRepo, "id": testRepositoryID(callsRepo)}},
			},
		}
	}
	for _, push := range []struct {
		name  string
		event string
		body  map[string]any
		calls int
	}{
		{"to the base", "push", map[string]any{
			"ref": "refs/heads/main", "before": "base", "after": strings.Repeat("c", 40), "forced": false,
			"repository":  map[string]any{"full_name": callsRepo, "default_branch": "main"},
			"head_commit": map[string]any{"message": "the work (#1)"},
		}, 0},
		{"to a pull request", "pull_request", toPull("branch-1"), 1},
		{"to a pull request that names an issue", "pull_request", toPull(fmt.Sprintf("HEAD-%d", issue)), 0},
	} {
		t.Run(push.name, func(t *testing.T) {
			t.Parallel()
			atTenTimes(t, func(t *testing.T, open int) {
				pool, ctx := deliveryTestPool(t)
				seedHeadIssue(t, ctx, pool, issue)
				seedOpenHeads(t, ctx, pool, open)
				if _, err := pool.Exec(ctx, `
					insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
					values ($1, 'main', 'base', '{ci-ok}', now())`, callsRepo); err != nil {
					t.Fatal(err)
				}
				fake := newFakeGitHub(t)
				fake.handle("GET /repos/acme/widgets/pulls/{number}/commits", func(w http.ResponseWriter, _ *http.Request) {
					mustEncode(t, w, []any{headReadCommit(strings.Repeat("d", 40), "the work")})
				})
				fake.handle("GET /repos/acme/widgets/compare/{basehead}", func(w http.ResponseWriter, _ *http.Request) {
					mustEncode(t, w, map[string]any{"total_commits": 1, "commits": []any{headReadCommit(strings.Repeat("d", 40), "the work")}})
				})
				var counts gitHubCallCounts
				intake := newIntake(tuningFor(t), nil, pool, nil, counts.client(fake), events.NewBroker(), nil, NewAttributor())
				intake.windowRepos = []string{callsRepo}
				envelope := contracts.GithubEnvelope(contracts.GithubEnvelopeInput{Event: push.event, Delivery: "calls-" + push.event, Body: push.body})
				if _, err := intake.route(githubrate.WithCaller(ctx, IntakeCaller), nil, &envelope); err != nil {
					t.Fatal(err)
				}
				if calls := counts.log(t, "event", open, IntakeCaller)[IntakeCaller].rest; calls != push.calls {
					t.Errorf("a push %s made %d calls, want %d", push.name, calls, push.calls)
				}
			})
		})
	}
}
