package githubapp

import (
	"context"
	"errors"
	"math"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/githubrate/githubratetest"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/limitstate"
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

// throughIssuesSix runs the steps of a window's refusal: A meets X's refusal on issues/1, and its
// later issues read is held while its pulls read is sent; B, whose own memory knows no issues
// route yet, sends its issues read once, is refused, and holds the next.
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
// process, and nothing else: GitHub's primary refusal on X, which names X's resource and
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

// A refusal that names no window still holds the whole installation in every process:
// GitHub's refusal with no X-RateLimit-Resource and no reset, and a secondary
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
// a REST window's refusal did not spend. The installation's own scope holds a query only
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
	row, err := ratelimit.New(r.database.Pool).Record(ctx, InstallationScope(7), time.Minute)
	if err != nil {
		t.Fatalf("record a limit that named no window: %v", err)
	}
	_, _, _, err = r.a.GraphQL(ctx, r.tokenA, "query{viewer{login}}", nil)
	if limited, ok := AsRateLimit(err); !ok || !limited.Held || limited.Scope != InstallationScope(7) || !limited.Until.Equal(row.Until) {
		t.Fatalf("A's query inside the installation's own limit: err %v; want held under %s until %v", err, InstallationScope(7), row.Until)
	}
	if got := r.fake.count("POST /graphql"); got != 1 {
		t.Fatalf("GitHub got %d queries, want A's first alone", got)
	}
}

// A refusal names a child scope only where githubrate.ClassifyLimit reads GitHub's primary limit
// of a call under an installation's scope, and its headers name a window a scope can carry: a
// resource of lower-case letters, digits, '_' and '-', and a positive epoch second as strconv
// writes it. X-RateLimit-Used is not needed. Explicit secondary wording, in each of GitHub's
// spellings, wins over no requests remaining and valid window headers. Every other limit keeps the
// scope it was budgeted under, and an ordinary permission 403 is no limit at all. The scope rule
// leaves the classifier's wait as it is: a Retry-After of two hours, in seconds or as a date, is
// waited whole.
func TestOnlyANamedPrimaryRefusalNamesAWindowScope(t *testing.T) {
	now := time.Now().Truncate(time.Second).UTC()
	reset := now.Add(30 * time.Minute)
	epoch := strconv.FormatInt(reset.Unix(), 10)
	headers := func(resource, remaining, reset string, more ...string) http.Header {
		header := http.Header{}
		header.Set("X-RateLimit-Resource", resource)
		header.Set("X-RateLimit-Remaining", remaining)
		header.Set("X-RateLimit-Reset", reset)
		for i := 0; i+1 < len(more); i += 2 {
			header.Set(more[i], more[i+1])
		}
		return header
	}
	primary := []byte(`{"message":"API rate limit exceeded for installation ID 7."}`)
	installation := InstallationScope(7)
	window := WindowScope(installation, githubrate.Core, reset)
	for _, row := range []struct {
		name   string
		scope  string
		status int
		header http.Header
		body   []byte
		want   string
		wait   time.Duration
	}{
		{"GitHub's primary refusal, with no X-RateLimit-Used", installation, http.StatusForbidden, headers("core", "0", epoch), primary, window, 30 * time.Minute},
		{"a 429 primary refusal", installation, http.StatusTooManyRequests, headers("core", "0", epoch), primary, window, 30 * time.Minute},
		{"a search window", installation, http.StatusForbidden, headers("search", "0", epoch), primary, WindowScope(installation, "search", reset), 30 * time.Minute},
		{"a primary refusal asking two hours in seconds", installation, http.StatusForbidden, headers("core", "0", epoch, "Retry-After", "7200"), primary, window, 2 * time.Hour},
		{"a primary refusal asking two hours by date", installation, http.StatusForbidden, headers("core", "0", epoch, "Retry-After", now.Add(2*time.Hour).Format(http.TimeFormat)), primary, window, 2 * time.Hour},
		{"a resource holding a slash", installation, http.StatusForbidden, headers("core/x", "0", epoch), primary, installation, 30 * time.Minute},
		{"a resource in capitals", installation, http.StatusForbidden, headers("Core", "0", epoch), primary, installation, 30 * time.Minute},
		{"no resource", installation, http.StatusForbidden, headers("", "0", epoch), primary, installation, 30 * time.Minute},
		{"no reset", installation, http.StatusForbidden, headers("core", "0", ""), primary, installation, time.Minute},
		{"a reset of 0", installation, http.StatusForbidden, headers("core", "0", "0"), primary, installation, 0},
		{"a signed reset", installation, http.StatusForbidden, headers("core", "0", "+"+epoch), primary, installation, 30 * time.Minute},
		{"a reset with a leading zero", installation, http.StatusForbidden, headers("core", "0", "0"+epoch), primary, installation, 30 * time.Minute},
		{"a reset past what an int64 holds", installation, http.StatusForbidden, headers("core", "0", "99999999999999999999"), primary, installation, time.Duration(math.MaxInt64)},
		{"secondary wording", installation, http.StatusForbidden, headers("core", "0", epoch), []byte(`{"message":"You have exceeded a secondary rate limit."}`), installation, 30 * time.Minute},
		{"hyphenated secondary wording", installation, http.StatusForbidden, headers("core", "0", epoch), []byte(`{"message":"You have exceeded a secondary rate-limit."}`), installation, 30 * time.Minute},
		{"abuse wording", installation, http.StatusForbidden, headers("core", "0", epoch), []byte(`{"message":"You have triggered an abuse detection mechanism."}`), installation, 30 * time.Minute},
		{"requests remaining and Retry-After", installation, http.StatusForbidden, headers("core", "12", epoch, "Retry-After", "60"), primary, installation, time.Minute},
		{"the App's own refusal", AppScope, http.StatusForbidden, headers("core", "0", epoch), primary, AppScope, 30 * time.Minute},
	} {
		limited := rateLimitAt(row.status, row.header, row.body, now)
		if limited == nil {
			t.Errorf("%s: no limit read", row.name)
			continue
		}
		if got := LimitScope(row.scope, limited); got != row.want {
			t.Errorf("%s: LimitScope = %q, want %q", row.name, got, row.want)
		}
		if limited.Wait != row.wait {
			t.Errorf("%s: the limit waits %s, want %s, GitHub's own wait", row.name, limited.Wait, row.wait)
		}
	}
	permission := rateLimitAt(http.StatusForbidden, headers("core", "4000", epoch), []byte(`{"message":"Resource not accessible by integration"}`), now)
	if permission != nil {
		t.Fatalf("an ordinary permission 403 is read as %v, want no limit", permission)
	}
	if got := LimitScope(installation, errors.New("no limit")); got != installation {
		t.Fatalf("LimitScope of an error that is no limit = %q, want %q", got, installation)
	}
}

// rowsLimits is a ledger that answers every row a test sets to every scope, in the order the test
// sets them, each in force until its end (an hour on where the test names none), so heldRoute
// alone decides which row holds a call; it records nothing.
type rowsLimits struct {
	Limits
	rows []string
	ends map[string]time.Duration
}

func (l *rowsLimits) Held(context.Context, string) ([]limitstate.Limit, error) {
	held := make([]limitstate.Limit, 0, len(l.rows))
	for _, row := range l.rows {
		left := time.Hour
		if end, named := l.ends[row]; named {
			left = end
		}
		held = append(held, limitstate.Limit{Scope: row, Until: time.Now().Add(left), Wait: left})
	}
	return held, nil
}

// A refusal is recorded under its own answer's window, the resource and the reset GitHub named in
// it, not under the reset the Counter last held for that window; and a window's row holds a route
// whose last answer named the same resource and a reset whose window's first reset is the row's,
// within ResetDrift inclusive, and no other route.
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
			held := client.heldRoute(t.Context(), InstallationScope(7), route)
			if row.held && (held == nil || held.Scope != row.row) {
				t.Errorf("%s: heldRoute = %v, want held under %s", row.name, held, row.row)
			}
			if !row.held && held != nil {
				t.Errorf("%s: heldRoute = %v, want the route sent", row.name, held)
			}
		}
		rows.rows = []string{WindowScope(InstallationScope(7), githubrate.Core, reset)}
		if held := client.heldRoute(t.Context(), InstallationScope(7), githubrate.Route(http.MethodGet, "/repos/acme/web/pulls/2")); held != nil {
			t.Errorf("a route no answer named is held by %v, want it sent", held)
		}
	})
}

// Of the rows that apply to a call, the installation's own and each of its windows' that the
// call's route last answered on, the one that ends last names the hold, its scope and its wait,
// whatever order the ledger answers them in; a window's row the route did not answer on applies to
// none of it, however late it ends.
func TestTheRowThatEndsLastNamesTheHold(t *testing.T) {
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
	installation := InstallationScope(7)
	x := WindowScope(installation, githubrate.Core, reset)
	other := WindowScope(installation, githubrate.Core, reset.Add(20*time.Minute))
	for _, row := range []struct {
		name string
		rows []string
		ends map[string]time.Duration
		want string
	}{
		{"the window's row ends after the installation's", []string{installation, x}, map[string]time.Duration{installation: 10 * time.Minute, x: 40 * time.Minute}, x},
		{"the installation's row ends after the window's", []string{x, installation}, map[string]time.Duration{installation: 50 * time.Minute, x: 20 * time.Minute}, installation},
		{"another window's row ends last of all", []string{other, installation, x}, map[string]time.Duration{other: 90 * time.Minute, installation: 10 * time.Minute, x: 40 * time.Minute}, x},
	} {
		rows.rows, rows.ends = row.rows, row.ends
		held := client.heldRoute(t.Context(), installation, route)
		if held == nil || held.Scope != row.want || held.Wait != row.ends[row.want] {
			t.Errorf("%s: heldRoute = %v, want held under %s for %s", row.name, held, row.want, row.ends[row.want])
		}
	}
}

// A call GitHub redirects, as it redirects a renamed repository's path to the repository by its
// id, is one call: the window its final answer names is credited to the route of its first request,
// the route the client checks before its next call, and not to the hop that answered. After X
// refuses the redirected read of issues/1, the read of issues/2 on the old path is held, and GitHub
// gets neither of its hops; credited to the hop's route alone, /repositories/{id}/issues/{id}, the
// old path's route would know no window, and its read would be sent.
func TestARedirectedCallsRefusalHoldsTheRouteItWasAskedOn(t *testing.T) {
	fake := startLimitGitHub(t)
	now := time.Now().Truncate(time.Second)
	x, y := now.Add(30*time.Minute), now.Add(50*time.Minute)
	windows := githubratetest.NewRateWindows(func(request *http.Request) string {
		switch {
		case strings.HasPrefix(request.URL.Path, "/repositories/9/issues/"):
			return "X"
		case strings.HasPrefix(request.URL.Path, renamedRepository):
			return "Y"
		}
		return ""
	}, nil, map[string]githubratetest.RateWindow{
		"X": {Used: 15000, Limit: 15000, Reset: x},
		"Y": {Used: 100, Limit: 15000, Reset: y},
	})
	fake.mu.Lock()
	fake.windows = windows
	fake.mu.Unlock()
	database := storetest.Open(t)
	client := fake.newClient(t, WithLimits(ratelimit.New(database.Pool)), WithRateCounter(githubrate.NewCounter()))
	token, err := client.RepositoryToken(t.Context(), "acme", "web")
	if err != nil {
		t.Fatal(err)
	}
	if _, status, _, err := client.Read(t.Context(), token, "/repos/acme/old/issues/1"); err != nil || status != http.StatusForbidden {
		t.Fatalf("the redirected read of issues/1: %d, %v; want X's 403", status, err)
	}
	if got := fake.count("GET /repositories/9/issues/1"); got != 1 {
		t.Fatalf("control: GitHub got the redirected hop %d times, want once", got)
	}
	xScope := WindowScope(InstallationScope(7), githubrate.Core, x)
	_, _, _, err = client.Read(t.Context(), token, "/repos/acme/old/issues/2")
	if limited, ok := AsRateLimit(err); !ok || !limited.Held || limited.Scope != xScope {
		t.Fatalf("the old path's next read: %v; want held under %s", err, xScope)
	}
	if old, target := fake.count("GET /repos/acme/old/issues/2"), fake.count("GET /repositories/9/issues/2"); old != 0 || target != 0 {
		t.Fatalf("GitHub got the held read's hops %d and %d times, want neither", old, target)
	}
}

// A limit holds GitHub's budgets only where GitHub answered it to the call's credential. A hop off
// the API's origin carries none, since the client strips it there, so a refusal from that hop,
// even one that names a window as GitHub's does, records no hold under any scope, teaches no route,
// and the installation's next call is sent.
func TestARefusalOffTheAPIsOriginHoldsNothing(t *testing.T) {
	fake := startLimitGitHub(t)
	reset := time.Now().Add(30 * time.Minute).Truncate(time.Second)
	var carried []string
	var mu sync.Mutex
	elsewhere := githubtest.Serve(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		carried = append(carried, r.Header.Get("Authorization"))
		mu.Unlock()
		w.Header().Set("X-RateLimit-Resource", githubrate.Core)
		w.Header().Set("X-RateLimit-Remaining", "0")
		w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(reset.Unix(), 10))
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"message":"API rate limit exceeded for installation ID 7."}`))
	}})
	fake.mu.Lock()
	fake.elsewhere = elsewhere.URL
	fake.mu.Unlock()
	database := storetest.Open(t)
	counter := githubrate.NewCounter()
	client := fake.newClient(t, WithLimits(ratelimit.New(database.Pool)), WithRateCounter(counter))
	token, err := client.RepositoryToken(t.Context(), "acme", "web")
	if err != nil {
		t.Fatal(err)
	}
	body, status, header, err := client.ReadLimited(t.Context(), token, movedAway+"issues/1")
	if err != nil || status != http.StatusForbidden || header.Get("X-RateLimit-Resource") != githubrate.Core ||
		string(body) != `{"message":"API rate limit exceeded for installation ID 7."}` {
		t.Fatalf("the read the redirect sent off the origin: %q, %d, %v, %v; want the raw 403 answered there", body, status, header, err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(carried) != 1 || carried[0] != "" {
		t.Fatalf("control: the hop off the origin was sent %d times carrying %q, want once with no credential", len(carried), carried)
	}
	var scopes []string
	rows, err := database.Pool.Query(t.Context(), `select scope from github_rate_limits where until > now() order by scope`)
	if err != nil {
		t.Fatal(err)
	}
	if scopes, err = pgx.CollectRows(rows, pgx.RowTo[string]); err != nil {
		t.Fatal(err)
	}
	if len(scopes) != 0 {
		t.Fatalf("github_rate_limits holds %v, want no row: the refusal was no answer to the installation's credential", scopes)
	}
	if _, _, ok := counter.LastWindow("7", githubrate.Route(http.MethodGet, movedAway+"issues/1")); ok {
		t.Fatal("the hop off the origin taught the route a window")
	}
	if _, status, _, err := client.Read(t.Context(), token, "/repos/acme/web/issues/2"); err != nil || status != http.StatusOK {
		t.Fatalf("the installation's next read: %d, %v; want it sent and answered", status, err)
	}
}

// An answer whose body was not read whole teaches its route no window. The issues route last
// answered on X. GitHub's 403 on Y, with no requests remaining and Y's reset, is then cut short
// before its wording: the cut could have taken a secondary limit's words with it, so the client
// cannot tell a primary refusal on Y from a secondary limit, and its caller gets a read error, not
// the answer. The route's last window stays X even after the conservative installation hold ends.
func TestAnAnswerCutShortTeachesItsRouteNoWindow(t *testing.T) {
	fake := startLimitGitHub(t)
	now := time.Now().Truncate(time.Second)
	x, y := now.Add(30*time.Minute), now.Add(50*time.Minute)
	windows := githubratetest.NewRateWindows(func(*http.Request) string { return "X" }, nil,
		map[string]githubratetest.RateWindow{"X": {Used: 100, Limit: 15000, Reset: x}})
	cut := `{"message":"You have exc`
	fake.mu.Lock()
	fake.windows = windows
	fake.limitPath = "/repos/acme/web/issues/2"
	fake.limitAnswer = func(w http.ResponseWriter) {
		w.Header().Set("X-RateLimit-Resource", githubrate.Core)
		w.Header().Set("X-RateLimit-Limit", "15000")
		w.Header().Set("X-RateLimit-Used", "15000")
		w.Header().Set("X-RateLimit-Remaining", "0")
		w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(y.Unix(), 10))
		w.Header().Set("Content-Length", strconv.Itoa(len(cut)+64))
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(cut))
		w.(http.Flusher).Flush()
		panic(http.ErrAbortHandler)
	}
	fake.mu.Unlock()
	database := storetest.Open(t)
	counter := githubrate.NewCounter()
	limits := ratelimit.New(database.Pool)
	client := fake.newClient(t, WithLimits(limits), WithRateCounter(counter))
	token, err := client.RepositoryToken(t.Context(), "acme", "web")
	if err != nil {
		t.Fatal(err)
	}
	route := githubrate.Route(http.MethodGet, "/repos/acme/web/issues/1")
	if _, status, _, err := client.Read(t.Context(), token, "/repos/acme/web/issues/1"); err != nil || status != http.StatusOK {
		t.Fatalf("the read that names X: %d, %v", status, err)
	}
	if _, _, _, err := client.Read(t.Context(), token, "/repos/acme/web/issues/2"); err == nil {
		t.Fatal("control: the cut-short 403 on Y was read whole, want a read error")
	}
	if resource, reset, ok := counter.LastWindow("7", route); !ok || resource != githubrate.Core || !reset.Equal(x) {
		t.Fatalf("after the cut-short 403 on Y, LastWindow = %q, %s, %t; want core, X's %s", resource, reset, ok, x)
	}
	const installation = "installation:7"
	if _, found, err := limits.InForce(t.Context(), installation); err != nil || !found {
		t.Fatalf("incomplete refusal's installation hold: found %t, err %v", found, err)
	}
	if _, err := database.Pool.Exec(t.Context(), `update github_rate_limits set until = now() where scope = $1`, installation); err != nil {
		t.Fatal(err)
	}
	if _, err := limits.Record(t.Context(), WindowScope(InstallationScope(7), githubrate.Core, y), time.Hour); err != nil {
		t.Fatal(err)
	}
	if _, status, _, err := client.Read(t.Context(), token, "/repos/acme/web/issues/3"); err != nil || status != http.StatusOK {
		t.Fatalf("the route's next read with Y held: %d, %v; want it sent and answered on X", status, err)
	}
}
