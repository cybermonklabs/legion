package githubapp

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/githubrate/githubratetest"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
)

// windowRig is two Dispatch processes, A and B, each a client with a rate Counter of its own, on
// one database through a pool each, calling one GitHub whose installation 7 has two REST windows:
// GitHub sends /repos/acme/web/issues/... to X, which is at its limit and resets in 30 minutes, and
// /repos/acme/web/pulls/... to Y, which has budget and resets in 50 minutes.
type windowRig struct {
	fake           *limitGitHub
	windows        *githubratetest.RateWindows
	database       *store.Store
	a, b           *Client
	tokenA, tokenB string
	x, y           time.Time
}

func newWindowRig(t *testing.T) *windowRig {
	t.Helper()
	now := time.Now().Truncate(time.Second)
	r := &windowRig{fake: startLimitGitHub(t), x: now.Add(30 * time.Minute), y: now.Add(50 * time.Minute)}
	r.windows = githubratetest.NewRateWindows(func(request *http.Request) string {
		switch {
		case strings.HasPrefix(request.URL.Path, "/repos/acme/web/issues/"):
			return "X"
		case strings.HasPrefix(request.URL.Path, "/repos/acme/web/pulls/"):
			return "Y"
		}
		return ""
	}, nil, map[string]githubratetest.RateWindow{
		"X": {Used: 15000, Limit: 15000, Reset: r.x},
		"Y": {Used: 100, Limit: 15000, Reset: r.y},
	})
	r.fake.mu.Lock()
	r.fake.windows = r.windows
	r.fake.mu.Unlock()
	r.database = storetest.Open(t)
	r.a = r.fake.newClient(t, WithLimits(ratelimit.New(r.database.Pool)), WithRateCounter(githubrate.NewCounter()))
	r.b = r.fake.newClient(t, WithLimits(ratelimit.New(storetest.SecondProcess(t, r.database).Pool)), WithRateCounter(githubrate.NewCounter()))
	var err error
	if r.tokenA, err = r.a.RepositoryToken(t.Context(), "acme", "web"); err != nil {
		t.Fatalf("A's token: %v", err)
	}
	if r.tokenB, err = r.b.RepositoryToken(t.Context(), "acme", "web"); err != nil {
		t.Fatalf("B's token: %v", err)
	}
	return r
}

// sent requires process name's read of path through client with token to reach GitHub and be
// answered status.
func (r *windowRig) sent(t *testing.T, name string, client *Client, token, path string, status int) {
	t.Helper()
	_, got, _, err := client.Read(t.Context(), token, path)
	if err != nil || got != status {
		t.Fatalf("%s's read of %s: status %d, err %v; want GitHub's %d", name, path, got, err, status)
	}
}

// held requires process name's read of path to be held, sent nowhere, under scope.
func (r *windowRig) held(t *testing.T, name string, client *Client, token, path, scope string) {
	t.Helper()
	_, _, _, err := client.Read(t.Context(), token, path)
	limited, ok := AsRateLimit(err)
	if !ok || !limited.Held || limited.Wait <= 0 || limited.Scope != scope {
		t.Fatalf("%s's read of %s: err %v; want a held limit on %s, nothing sent", name, path, err, scope)
	}
}

// refusals requires the stand-in's window name to have refused want calls.
func (r *windowRig) refusals(t *testing.T, name string, want int) {
	t.Helper()
	if got := r.windows.Refusals(name); got != want {
		t.Fatalf("window %s refused %d calls, want %d", name, got, want)
	}
}

// reads is every read of acme/web GitHub got under an installation token, in order.
func (r *windowRig) reads() []string {
	r.fake.mu.Lock()
	defer r.fake.mu.Unlock()
	var reads []string
	for _, request := range r.fake.requests {
		line, token, _ := strings.Cut(request, " Bearer ")
		path, ok := strings.CutPrefix(line, "GET /repos/acme/web/")
		if ok && strings.HasPrefix(token, "ghs_") && path != "installation" {
			reads = append(reads, path)
		}
	}
	return reads
}

// inForce is installation 7's rows of github_rate_limits in force, by scope, with each one's end.
func (r *windowRig) inForce(t *testing.T) map[string]time.Time {
	t.Helper()
	rows, err := r.database.Pool.Query(context.Background(), `
		select scope, until from github_rate_limits
		where until > now() and (scope = 'installation:7' or starts_with(scope, 'installation:7/'))
	`)
	if err != nil {
		t.Fatalf("read installation 7's limits in force: %v", err)
	}
	defer rows.Close()
	limits := map[string]time.Time{}
	for rows.Next() {
		var scope string
		var until time.Time
		if err := rows.Scan(&scope, &until); err != nil {
			t.Fatal(err)
		}
		limits[scope] = until
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return limits
}

// throughIssuesSix runs acceptance 4's steps: A meets X's refusal on issues/1, and its later
// issues read is held while its pulls read is sent; B, whose own memory knows no issues route
// yet, sends its issues read once, is refused, and holds the next.
func (r *windowRig) throughIssuesSix(t *testing.T) {
	t.Helper()
	xScope := WindowScope(InstallationScope(7), githubrate.Core, r.x)
	r.sent(t, "A", r.a, r.tokenA, "/repos/acme/web/pulls/1", http.StatusOK)
	r.sent(t, "A", r.a, r.tokenA, "/repos/acme/web/issues/1", http.StatusForbidden)
	r.refusals(t, "X", 1)
	r.held(t, "A", r.a, r.tokenA, "/repos/acme/web/issues/2", xScope)
	r.refusals(t, "X", 1)
	r.sent(t, "A", r.a, r.tokenA, "/repos/acme/web/pulls/3", http.StatusOK)
	r.sent(t, "B", r.b, r.tokenB, "/repos/acme/web/pulls/4", http.StatusOK)
	r.sent(t, "B", r.b, r.tokenB, "/repos/acme/web/issues/5", http.StatusForbidden)
	r.refusals(t, "X", 2)
	r.held(t, "B", r.b, r.tokenB, "/repos/acme/web/issues/6", xScope)
	r.refusals(t, "X", 2)
}

// A refusal on one window holds only the routes whose last answer named that window, in every
// process, and nothing else (I3, I4): GitHub's primary refusal on X, which names X's resource and
// reset, is recorded under X's window scope alone, until X's reset; a route whose last answer named
// X is held in either process; a route on Y goes on in both. B, whose own memory had not met the
// issues route, sends it once, meets the refusal itself, and holds it from then on.
func TestARefusalOnOneWindowHoldsOnlyTheRoutesItAnswered(t *testing.T) {
	r := newWindowRig(t)
	r.throughIssuesSix(t)

	xScope := WindowScope(InstallationScope(7), githubrate.Core, r.x)
	limits := r.inForce(t)
	until, ok := limits[xScope]
	if len(limits) != 1 || !ok {
		t.Fatalf("installation 7's limits in force: %v; want X's window alone, %s", limits, xScope)
	}
	if gap := until.Sub(r.x).Abs(); gap > 2*time.Second {
		t.Fatalf("X's hold ends at %s, %s from X's reset %s; want within 2 s", until.UTC().Format(time.RFC3339), gap, r.x.UTC().Format(time.RFC3339))
	}
	if got, want := strings.Join(r.reads(), ","), "pulls/1,issues/1,pulls/3,pulls/4,issues/5"; got != want {
		t.Fatalf("GitHub got the reads %s under the installation's tokens, want %s", got, want)
	}
}

// A refusal on Y after one on X holds both windows' routes: two window rows, each holding its own
// routes, in every process whose last answer on a route named that window. B holds its pulls read
// by its own memory of pulls/4, though GitHub never refused B on Y.
func TestARefusalOnTheSecondWindowHoldsBoth(t *testing.T) {
	r := newWindowRig(t)
	r.throughIssuesSix(t)
	xScope := WindowScope(InstallationScope(7), githubrate.Core, r.x)
	yScope := WindowScope(InstallationScope(7), githubrate.Core, r.y)

	r.windows.Set("Y", githubratetest.RateWindow{Used: 15000, Limit: 15000, Reset: r.y})
	r.sent(t, "A", r.a, r.tokenA, "/repos/acme/web/pulls/7", http.StatusForbidden)
	r.refusals(t, "Y", 1)
	r.held(t, "A", r.a, r.tokenA, "/repos/acme/web/pulls/8", yScope)
	r.held(t, "A", r.a, r.tokenA, "/repos/acme/web/issues/9", xScope)
	r.held(t, "B", r.b, r.tokenB, "/repos/acme/web/pulls/10", yScope)
	r.refusals(t, "Y", 1)

	limits := r.inForce(t)
	_, holdsX := limits[xScope]
	_, holdsY := limits[yScope]
	if len(limits) != 2 || !holdsX || !holdsY {
		t.Fatalf("installation 7's limits in force: %v; want X's and Y's windows, %s and %s", limits, xScope, yScope)
	}
}

// A refusal that names no window still holds the whole installation in every process, as it did
// before windows (I3): GitHub's refusal with no X-RateLimit-Resource and no reset, and a secondary
// limit that happens to meet a spent counter, whose body names the secondary limit though it
// names a resource and a reset. In each row the other process's read on another route is held
// under installation:7, and no row holds a window scope.
func TestARefusalThatNamesNoWindowStillHoldsTheInstallation(t *testing.T) {
	for _, row := range []struct {
		name   string
		answer func(http.ResponseWriter)
	}{
		{"a refusal with no resource and no reset", nil},
		{"a secondary limit that names a resource and a reset", func(w http.ResponseWriter) {
			w.Header().Set("X-RateLimit-Resource", githubrate.Core)
			w.Header().Set("X-RateLimit-Remaining", "0")
			w.Header().Set("X-RateLimit-Used", "15000")
			w.Header().Set("X-RateLimit-Limit", "15000")
			w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(time.Now().Add(time.Hour).Unix(), 10))
			githubtest.WriteSecondaryLimit(w, "")
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			fake := startLimitGitHub(t)
			database := storetest.Open(t)
			a := fake.newClient(t, WithLimits(ratelimit.New(database.Pool)), WithRateCounter(githubrate.NewCounter()))
			b := fake.newClient(t, WithLimits(ratelimit.New(storetest.SecondProcess(t, database).Pool)), WithRateCounter(githubrate.NewCounter()))
			ctx := t.Context()
			tokenA, err := a.RepositoryToken(ctx, "acme", "web")
			if err != nil {
				t.Fatalf("A's token: %v", err)
			}
			tokenB, err := b.RepositoryToken(ctx, "acme", "web")
			if err != nil {
				t.Fatalf("B's token: %v", err)
			}
			fake.mu.Lock()
			fake.limitAnswer = row.answer
			fake.mu.Unlock()
			fake.limit("/repos/acme/web/issues/1")
			if _, status, _, err := a.Read(ctx, tokenA, "/repos/acme/web/issues/1"); err != nil || status != http.StatusForbidden {
				t.Fatalf("A's refused read: status %d, %v; want GitHub's 403", status, err)
			}
			_, _, _, err = b.Read(ctx, tokenB, "/repos/acme/web/pulls/2")
			if limited, ok := AsRateLimit(err); !ok || !limited.Held || limited.Scope != InstallationScope(7) {
				t.Fatalf("B's read of pulls/2: err %v; want held under %s", err, InstallationScope(7))
			}
			if got := fake.count("/repos/acme/web/pulls/2"); got != 0 {
				t.Fatalf("GitHub got B's pulls/2 %d times, want none", got)
			}
			var windows int
			if err := database.Pool.QueryRow(ctx, `select count(*) from github_rate_limits where position('/' in scope) > 0`).Scan(&windows); err != nil {
				t.Fatal(err)
			}
			if windows != 0 {
				t.Fatalf("github_rate_limits holds %d window rows, want none", windows)
			}
		})
	}
}

// A REST window's refusal holds no GraphQL query: GitHub charges a query to its own counter, which
// a REST window's refusal did not spend (I5). The installation's own scope holds a query only
// through a row whose scope is exactly installation:7: a secondary limit, or a refusal that named
// no window.
func TestACoreWindowRefusalHoldsNoGraphQLQuery(t *testing.T) {
	r := newWindowRig(t)
	ctx := t.Context()
	r.sent(t, "A", r.a, r.tokenA, "/repos/acme/web/issues/1", http.StatusForbidden)
	if _, ok := r.inForce(t)[WindowScope(InstallationScope(7), githubrate.Core, r.x)]; !ok {
		t.Fatalf("X's refusal recorded no window row: %v", r.inForce(t))
	}
	if _, status, _, err := r.a.GraphQL(ctx, r.tokenA, "query{viewer{login}}", nil); err != nil || status != http.StatusOK {
		t.Fatalf("A's query inside X's window hold: status %d, %v; want it sent and answered", status, err)
	}
	if got := r.fake.count("POST /graphql"); got != 1 {
		t.Fatalf("GitHub got %d queries, want A's one", got)
	}
	if err := ratelimit.New(r.database.Pool).Record(ctx, InstallationScope(7), time.Minute); err != nil {
		t.Fatalf("record a limit that named no window: %v", err)
	}
	_, _, _, err := r.a.GraphQL(ctx, r.tokenA, "query{viewer{login}}", nil)
	if limited, ok := AsRateLimit(err); !ok || !limited.Held || limited.Scope != InstallationScope(7) {
		t.Fatalf("A's query inside the installation's own limit: err %v; want held under %s", err, InstallationScope(7))
	}
	if got := r.fake.count("POST /graphql"); got != 1 {
		t.Fatalf("GitHub got %d queries, want A's first alone", got)
	}
}

// A refusal names a window only where it is GitHub's primary limit of one: a 403 or 429, no requests
// remaining, a resource that a window scope can carry, and a reset in epoch seconds, with no
// secondary-limit wording. X-RateLimit-Used is not needed. Every other refusal holds the
// installation, as it did before windows.
func TestPrimaryWindowNamesOnlyAReadableWindow(t *testing.T) {
	reset := time.Now().Add(30 * time.Minute).Truncate(time.Second).UTC()
	headers := func(resource, remaining, epoch string) http.Header {
		header := http.Header{}
		header.Set("X-RateLimit-Resource", resource)
		header.Set("X-RateLimit-Remaining", remaining)
		header.Set("X-RateLimit-Reset", epoch)
		return header
	}
	epoch := strconv.FormatInt(reset.Unix(), 10)
	primary := []byte(`{"message":"API rate limit exceeded for installation ID 7."}`)
	for _, row := range []struct {
		name   string
		status int
		header http.Header
		body   []byte
		window bool
	}{
		{"GitHub's primary refusal, with no X-RateLimit-Used", http.StatusForbidden, headers("core", "0", epoch), primary, true},
		{"a 429 primary refusal", http.StatusTooManyRequests, headers("core", "0", epoch), primary, true},
		{"a resource holding a slash", http.StatusForbidden, headers("core/x", "0", epoch), primary, false},
		{"no resource", http.StatusForbidden, headers("", "0", epoch), primary, false},
		{"no reset", http.StatusForbidden, headers("core", "0", ""), primary, false},
		{"a reset of 0", http.StatusForbidden, headers("core", "0", "0"), primary, false},
		{"requests remaining", http.StatusForbidden, headers("core", "12", epoch), primary, false},
		{"a secondary limit", http.StatusForbidden, headers("core", "0", epoch), []byte(`{"message":"You have exceeded a secondary rate limit."}`), false},
		{"a 500", http.StatusInternalServerError, headers("core", "0", epoch), primary, false},
	} {
		resource, at, ok := primaryWindow(row.status, row.header, row.body)
		if row.window && (!ok || resource != "core" || !at.Equal(reset)) {
			t.Errorf("%s: primaryWindow = %q, %s, %t; want core, %s, true", row.name, resource, at, ok, reset)
		}
		if !row.window && ok {
			t.Errorf("%s: primaryWindow = %q, %s, true; want no window", row.name, resource, at)
		}
	}
}

// rowsLimits is a ledger that holds the rows a test sets, in force for an hour, and records nothing.
type rowsLimits struct {
	Limits
	rows []string
}

func (l *rowsLimits) Held(_ context.Context, scope string) ([]ratelimit.Limit, error) {
	var held []ratelimit.Limit
	for _, row := range l.rows {
		if row == scope || strings.HasPrefix(row, scope+"/") {
			held = append(held, ratelimit.Limit{Scope: row, Until: time.Now().Add(time.Hour), Wait: time.Hour})
		}
	}
	return held, nil
}

// A refusal is recorded under its own answer's window, the resource and the reset GitHub named in
// it, not under the reset the Counter last held for that window; and a window's row holds a route
// whose last answer named the same resource and a reset within ResetDrift of the row's, inclusive,
// and no other route.
func TestARefusalIsRecordedUnderItsOwnResetAndHoldsWithinTheDrift(t *testing.T) {
	t.Run("the refusal's own reset", func(t *testing.T) {
		fake := startLimitGitHub(t)
		reset := time.Now().Add(30 * time.Minute).Truncate(time.Second)
		windows := githubratetest.NewRateWindows(func(*http.Request) string { return "X" }, nil,
			map[string]githubratetest.RateWindow{"X": {Used: 100, Limit: 15000, Reset: reset}})
		fake.mu.Lock()
		fake.windows = windows
		fake.mu.Unlock()
		database := storetest.Open(t)
		client := fake.newClient(t, WithLimits(ratelimit.New(database.Pool)), WithRateCounter(githubrate.NewCounter()))
		token, err := client.RepositoryToken(t.Context(), "acme", "web")
		if err != nil {
			t.Fatal(err)
		}
		if _, status, _, err := client.Read(t.Context(), token, "/repos/acme/web/issues/1"); err != nil || status != http.StatusOK {
			t.Fatalf("the first read: %d, %v", status, err)
		}
		drifted := reset.Add(90 * time.Second)
		windows.Set("X", githubratetest.RateWindow{Used: 15000, Limit: 15000, Reset: drifted})
		if _, status, _, err := client.Read(t.Context(), token, "/repos/acme/web/issues/2"); err != nil || status != http.StatusForbidden {
			t.Fatalf("the refused read: %d, %v; want GitHub's 403", status, err)
		}
		want := WindowScope(InstallationScope(7), githubrate.Core, drifted)
		var scope string
		if err := database.Pool.QueryRow(t.Context(), `select scope from github_rate_limits where until > now()`).Scan(&scope); err != nil || scope != want {
			t.Fatalf("the refusal was recorded under %q (%v), want its own answer's window %s", scope, err, want)
		}
		_, _, _, err = client.Read(t.Context(), token, "/repos/acme/web/issues/3")
		if limited, ok := AsRateLimit(err); !ok || !limited.Held || limited.Scope != want {
			t.Fatalf("the route's next read: %v; want held under %s", err, want)
		}
	})
	t.Run("the drift and the resource", func(t *testing.T) {
		fake := startLimitGitHub(t)
		reset := time.Now().Add(30 * time.Minute).Truncate(time.Second)
		windows := githubratetest.NewRateWindows(func(*http.Request) string { return "X" }, nil,
			map[string]githubratetest.RateWindow{"X": {Used: 100, Limit: 15000, Reset: reset}})
		fake.mu.Lock()
		fake.windows = windows
		fake.mu.Unlock()
		rows := &rowsLimits{}
		client := fake.newClient(t, WithLimits(rows), WithRateCounter(githubrate.NewCounter()))
		token, err := client.RepositoryToken(t.Context(), "acme", "web")
		if err != nil {
			t.Fatal(err)
		}
		if _, status, _, err := client.Read(t.Context(), token, "/repos/acme/web/issues/1"); err != nil || status != http.StatusOK {
			t.Fatalf("the read that names X: %d, %v", status, err)
		}
		route := githubrate.Route(http.MethodGet, "/repos/acme/web/issues/2")
		for _, row := range []struct {
			name string
			row  string
			held bool
		}{
			{"X's row 300 s later", WindowScope(InstallationScope(7), githubrate.Core, reset.Add(githubrate.ResetDrift)), true},
			{"X's row 300 s earlier", WindowScope(InstallationScope(7), githubrate.Core, reset.Add(-githubrate.ResetDrift)), true},
			{"a row 301 s later", WindowScope(InstallationScope(7), githubrate.Core, reset.Add(githubrate.ResetDrift+time.Second)), false},
			{"another resource's row at X's reset", WindowScope(InstallationScope(7), "search", reset), false},
			{"another installation's row at X's reset", WindowScope(InstallationScope(77), githubrate.Core, reset), false},
		} {
			rows.rows = []string{row.row}
			held := client.heldLimit(t.Context(), InstallationScope(7), route)
			if row.held && (held == nil || held.Scope != row.row) {
				t.Errorf("%s: heldLimit = %v, want held under %s", row.name, held, row.row)
			}
			if !row.held && held != nil {
				t.Errorf("%s: heldLimit = %v, want the route sent", row.name, held)
			}
		}
	})
}
