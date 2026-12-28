package githubapp

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit/ratelimittest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
)

// reportingProcess is one Dispatch process as its github_rate messages see it: its share of the
// limits every process shares (a ratelimit.Store on a pool of its own, naming the process in each
// row it writes), the Accumulator its messages are taken from, given to its Counter as main gives
// it (SetAccumulator, holds false: the Store reports Dispatch's holds), and its client, built with
// both, as main builds every client of the process.
type reportingProcess struct {
	limits *ratelimit.Store
	holds  *githubrate.Accumulator
	client *Client
}

func newReportingProcess(t *testing.T, fake *limitGitHub, database *store.Store, name string) reportingProcess {
	t.Helper()
	limits := ratelimit.New(database.Pool, ratelimit.SetBy(name))
	holds := githubrate.NewAccumulator()
	counter := githubrate.NewCounter()
	counter.SetAccumulator(holds, false)
	return reportingProcess{limits: limits, holds: holds, client: fake.newClient(t, WithLimits(limits), WithRateCounter(counter))}
}

// A hold is reported once, by the process that set it. Two Dispatch processes share one row of
// github_rate_limits per scope; process A meets GitHub's primary limit on installation 7 and
// writes the row, and process B, which only reads it before its own call under installation 7
// and so sends GitHub nothing, reports nothing: a hold every reader reported would read as many
// holds as there are processes. When both write the one live row, at different moments and to
// different ends, their reports name one hold: its id is the scope and the row's start
// (githubrate.HoldID, github_rate_limits.started_at), which every write of the hold's cause keeps
// while it lasts, and each report carries the row's latest end. B's later end makes B the row's
// setter; A's shorter write after it leaves B's end, cause and process.
func TestTwoDispatchProcessesReadingOneHoldReportOneHold(t *testing.T) {
	fake := startLimitGitHub(t)
	database := storetest.Open(t)
	a := newReportingProcess(t, fake, database, "dispatch-a/1")
	b := newReportingProcess(t, fake, storetest.SecondProcess(t, database), "dispatch-b/1")
	ctx := context.Background()
	tokenA, err := a.client.Token(ctx, 7)
	if err != nil {
		t.Fatalf("A's token of installation 7: %v", err)
	}
	tokenB, err := b.client.Token(ctx, 7)
	if err != nil {
		t.Fatalf("B's token of installation 7: %v", err)
	}

	fake.limit("/repos/acme/web/issues/1")
	// Read hands GitHub's answer back as data, a limit's too, which the REST transport records.
	if _, status, _, err := a.client.Read(ctx, tokenA, "/repos/acme/web/issues/1"); err != nil || status != http.StatusForbidden {
		t.Fatalf("A's read GitHub refused with its primary limit: status %d, %v; want GitHub's 403", status, err)
	}
	sent := fake.count()
	_, _, _, err = b.client.Read(ctx, tokenB, "/repos/acme/web/issues/2")
	requireHeld(t, err, "B's read under installation 7 inside the hold A set")
	if got := fake.count(); got != sent {
		t.Fatalf("GitHub got %d requests from B inside A's hold, want none", got-sent)
	}

	_, fromA := a.holds.Take("7")
	_, fromB := b.holds.Take("7")
	if len(fromA) == 0 {
		t.Fatalf("A, which set the hold, reported no hold of installation 7")
	}
	if len(fromB) != 0 {
		t.Fatalf("B, which only read the hold, reported %d holds of installation 7, want none: %+v", len(fromB), fromB)
	}
	for _, key := range []string{githubrate.AppKey("Iv1.limits"), githubrate.None} {
		if _, held := b.holds.Take(key); len(held) != 0 {
			t.Fatalf("B reported holds under %s: %+v", key, held)
		}
	}
	row := func() (until, started time.Time, cause, setBy string) {
		t.Helper()
		var c, s *string
		if err := database.Pool.QueryRow(ctx, `select until, started_at, cause, set_by from github_rate_limits where scope = $1`,
			InstallationScope(7)).Scan(&until, &started, &c, &s); err != nil {
			t.Fatalf("read the row of installation 7: %v", err)
		}
		return until, started, deref(c), deref(s)
	}
	until, started, cause, setBy := row()
	if cause != string(githubrate.CausePrimaryLimit) || setBy != "dispatch-a/1" {
		t.Fatalf("the row of installation 7 holds cause %s and set_by %s, want primary_limit set by dispatch-a/1", cause, setBy)
	}
	restResources := []string{githubrate.Core, "search", "code_search"}
	wantRESTOnlyHolds(t, fromA, InstallationScope(7), "7", started, until, githubrate.CausePrimaryLimit, restResources)

	// B meets the same limit later, with more of a wait than A recorded: its client's record of
	// GitHub's answer (recordRESTLimit) moves the end and keeps the hold's start, so B reports A's
	// hold with the later end.
	b.client.recordRESTLimit(ctx, InstallationScope(7), &RateLimitError{Wait: 2 * time.Hour}, true)
	later, _, cause, setBy := row()
	_, fromB = b.holds.Take("7")
	if !later.After(until) {
		t.Fatalf("B's later write left the row's end at %s, want it after A's %s", later, until)
	}
	wantRESTOnlyHolds(t, fromB, InstallationScope(7), "7", started, later, githubrate.CausePrimaryLimit, restResources)
	if cause != string(githubrate.CausePrimaryLimit) || setBy != "dispatch-b/1" {
		t.Fatalf("after B's later write the row holds cause %s set by %s, want primary_limit set by dispatch-b/1", cause, setBy)
	}
	// A meets it again with less of a wait left: its client's write leaves B's end and names the
	// same hold.
	a.client.recordRESTLimit(ctx, InstallationScope(7), &RateLimitError{Wait: time.Minute}, true)
	_, fromA = a.holds.Take("7")
	wantRESTOnlyHolds(t, fromA, InstallationScope(7), "7", started, later, githubrate.CausePrimaryLimit, restResources)
	if _, _, cause, setBy := row(); cause != string(githubrate.CausePrimaryLimit) || setBy != "dispatch-b/1" {
		t.Fatalf("after A's shorter write the row holds cause %s set by %s, want B's: primary_limit set by dispatch-b/1", cause, setBy)
	}
}

// deref is *s, or "<null>" for a null column.
func deref(s *string) string {
	if s == nil {
		return "<null>"
	}
	return *s
}

// Each scope a client records a limit under is named for the github_rate message that carries the
// hold (heldScope): the message's scope, the hold's own scope, and what the hold stops. An App's
// own scope and the App's GraphQL scope are the App's, by the id the Counter counts its calls
// under (its numeric id, else its client ID); an installation's scopes are the installation's; a
// user's are that user's, carried in the process's none message. A GraphQL scope holds that one
// rate resource; every other holds every call of its scope. A scope another client records, or
// one the client never writes, is not its to name.
func TestEachLimitScopeIsNamedForTheMessageThatCarriesItsHold(t *testing.T) {
	_, pemText := githubtest.Key(t)
	primary, err := New(&auth.AppConfig{ID: 4242, ClientID: "Iv1.limits", PEM: pemText}, "")
	if err != nil {
		t.Fatalf("the primary App's client: %v", err)
	}
	unnumbered, err := New(&auth.AppConfig{ClientID: "Iv1.e2e", PEM: pemText}, "")
	if err != nil {
		t.Fatalf("the client of an App with no numeric id: %v", err)
	}
	cancel, err := NewCancelClient(&auth.AppConfig{ID: 5151, ClientID: "Iv1.cancel", PEM: pemText}, "")
	if err != nil {
		t.Fatalf("the cancel App's client: %v", err)
	}
	app := func(id string, stops githubrate.Stops, name string) ratelimit.Held {
		return ratelimit.Held{Key: githubrate.AppKey(id), Kind: githubrate.ScopeApp, ID: id, Stops: stops, StopsName: name}
	}
	installation := func(id string, stops githubrate.Stops, name string) ratelimit.Held {
		return ratelimit.Held{Key: id, Kind: githubrate.ScopeInstallation, ID: id, Stops: stops, StopsName: name}
	}
	user := func(id string, stops githubrate.Stops, name string) ratelimit.Held {
		return ratelimit.Held{Key: githubrate.None, Kind: githubrate.ScopeUser, ID: id, Stops: stops, StopsName: name}
	}
	for _, row := range []struct {
		client *Client
		scope  string
		want   ratelimit.Held
		found  bool
	}{
		{primary, AppScope, app("4242", githubrate.StopsAll, ""), true},
		{primary, GraphQLScope, app("4242", githubrate.StopsResource, githubrate.GraphQL), true},
		{primary, InstallationScope(7), installation("7", githubrate.StopsAll, ""), true},
		{primary, GraphQLInstallationScope(7), installation("7", githubrate.StopsResource, githubrate.GraphQL), true},
		{primary, UserScope(9), user("9", githubrate.StopsAll, ""), true},
		{primary, GraphQLUserScope(9), user("9", githubrate.StopsResource, githubrate.GraphQL), true},
		{primary, AppIDScope(5151), ratelimit.Held{}, false},
		{primary, "redelivery", ratelimit.Held{}, false},
		{unnumbered, AppScope, app("Iv1.e2e", githubrate.StopsAll, ""), true},
		{cancel.client, AppIDScope(5151), app("5151", githubrate.StopsAll, ""), true},
		{cancel.client, InstallationScope(7), installation("7", githubrate.StopsAll, ""), true},
		{cancel.client, AppScope, ratelimit.Held{}, false},
		{cancel.client, GraphQLScope, ratelimit.Held{}, false},
	} {
		got, found := row.client.heldScope(row.scope)
		if found != row.found || got != row.want {
			t.Errorf("the client of App %s names %s %+v (found %t), want %+v (found %t)", row.client.rateApp, row.scope, got, found, row.want, row.found)
		}
	}
}

// causeGitHub is GitHub's API for one row of TestEachAnswerIsHeldForTheCauseGitHubNamed: each
// installation's grant and token mint, and answer for every read of a repository's issue and every
// GraphQL query.
func causeGitHub(t *testing.T, answer http.HandlerFunc) string {
	t.Helper()
	return githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		id, _, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/app/installations/"), "/")
		switch {
		case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/app/installations/") && strings.HasSuffix(r.URL.Path, "/access_tokens"):
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"token": "ghs_installation_" + id, "expires_at": time.Now().Add(time.Hour)})
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/app/installations/"):
			number, _ := strconv.ParseInt(id, 10, 64)
			_ = json.NewEncoder(w).Encode(map[string]any{"id": number, "permissions": map[string]string{"contents": "read", "metadata": "read"}})
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/repos/acme/web/issues/"), r.Method == http.MethodPost && r.URL.Path == "/graphql":
			answer(w, r)
		default:
			githubtest.Unexpected(t, w, r)
		}
	}})
}

// Each limit GitHub answers is held for the cause GitHub's answer names, in the row of
// github_rate_limits and in the hold the process reports: a hold that ends at the reset of an
// answer with no request remaining is GitHub's primary limit, and GitHub's secondary-limit
// wording, or a Retry-After or 429 with requests remaining, is its secondary limit (the shared
// hold rule, githubrate.HoldOf), for a REST read (restAnswer.primary) and for a GraphQL query
// alike (recordGraphQLLimit). A REST read's primary limit holds the installation's REST calls
// alone, not its queries, which read past it (Limits.SharedWait): its hold stops each REST rate
// resource the REST transport refuses a call of under it, core, search and code_search, each a hold
// of its own. A query's primary limit, its RATE_LIMITED entry, holds the GraphQL
// points of the installation whose token met it; a query's secondary limit met with a token that
// names no installation holds the App's GraphQL scope, which every query reads.
//
// A REST read GitHub refuses for a permission, with a Retry-After, is held as a secondary limit for
// that Retry-After, the wait GitHub asked for. The row is a control: it is held the same before
// githubapp took the shared hold rule (githubrate.HoldOf) and after, and the named revert,
// githubapp-holds-by-classifylimit-own-reading, holds it too, so a change to the rule that loses
// it fails here.
func TestEachAnswerIsHeldForTheCauseGitHubNamed(t *testing.T) {
	const notMinted = "ghs_not_minted_here"
	reset := strconv.FormatInt(time.Now().Add(time.Hour).Unix(), 10)
	app := githubrate.AppKey("4242")
	for _, row := range []struct {
		name string
		// answer is GitHub's answer to the call; graphQL is whether the call is a query, and
		// minted whether it is made with installation 7's token rather than one this client did
		// not mint.
		answer          http.HandlerFunc
		graphQL, minted bool
		scope, key      string
		kind            githubrate.ScopeKind
		id              string
		stops           githubrate.Stops
		stopsName       string
		restResources   []string
		cause           githubrate.Cause
		// wait, where set, is the wait the row of github_rate_limits was recorded with.
		wait time.Duration
	}{{
		name: "a REST read with no request remaining",
		answer: func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("X-RateLimit-Remaining", "0")
			w.Header().Set("X-RateLimit-Reset", reset)
			w.WriteHeader(http.StatusForbidden)
			_, _ = fmt.Fprint(w, `{"message":"API rate limit exceeded for installation ID 7."}`)
		},
		minted: true, scope: InstallationScope(7), key: "7", kind: githubrate.ScopeInstallation, id: "7",
		restResources: []string{githubrate.Core, "search", "code_search"}, cause: githubrate.CausePrimaryLimit,
	}, {
		name:   "a REST read GitHub answers with its secondary-limit wording and a Retry-After",
		answer: func(w http.ResponseWriter, _ *http.Request) { githubtest.WriteSecondaryLimit(w, "60") },
		minted: true, scope: InstallationScope(7), key: "7", kind: githubrate.ScopeInstallation, id: "7",
		stops: githubrate.StopsAll, cause: githubrate.CauseSecondaryLimit,
	}, {
		name: "a REST read GitHub answers 429 with a Retry-After and requests remaining",
		answer: func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Retry-After", "60")
			w.Header().Set("X-RateLimit-Remaining", "4000")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = fmt.Fprint(w, `{"message":"Too many requests"}`)
		},
		minted: true, scope: InstallationScope(7), key: "7", kind: githubrate.ScopeInstallation, id: "7",
		stops: githubrate.StopsAll, cause: githubrate.CauseSecondaryLimit,
	}, {
		name: "a REST read GitHub refuses for a permission, with a Retry-After",
		answer: func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Retry-After", "120")
			w.WriteHeader(http.StatusForbidden)
			_, _ = fmt.Fprint(w, `{"message":"Resource not accessible by integration"}`)
		},
		minted: true, scope: InstallationScope(7), key: "7", kind: githubrate.ScopeInstallation, id: "7",
		stops: githubrate.StopsAll, cause: githubrate.CauseSecondaryLimit, wait: 120 * time.Second,
	}, {
		name: "a query GitHub answers RATE_LIMITED",
		answer: func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("X-RateLimit-Remaining", "0")
			w.Header().Set("X-RateLimit-Reset", reset)
			_, _ = fmt.Fprint(w, `{"data":null,"errors":[{"type":"RATE_LIMITED","message":"API rate limit exceeded for installation"}]}`)
		},
		graphQL: true, minted: true, scope: GraphQLInstallationScope(7), key: "7", kind: githubrate.ScopeInstallation, id: "7",
		stops: githubrate.StopsResource, stopsName: githubrate.GraphQL, cause: githubrate.CausePrimaryLimit,
	}, {
		name: "a query GitHub answers RATE_LIMITED with no exhausted header",
		answer: func(w http.ResponseWriter, _ *http.Request) {
			_, _ = fmt.Fprint(w, `{"data":null,"errors":[{"type":"RATE_LIMITED","message":"API rate limit exceeded for installation"}]}`)
		},
		graphQL: true, minted: true, scope: GraphQLInstallationScope(7), key: "7", kind: githubrate.ScopeInstallation, id: "7",
		stops: githubrate.StopsResource, stopsName: githubrate.GraphQL, cause: githubrate.CausePrimaryLimit,
	}, {
		name:    "a query with a token no installation names, GitHub answers with its secondary limit",
		answer:  func(w http.ResponseWriter, _ *http.Request) { githubtest.WriteSecondaryLimit(w, "60") },
		graphQL: true, scope: GraphQLScope, key: app, kind: githubrate.ScopeApp, id: "4242",
		stops: githubrate.StopsResource, stopsName: githubrate.GraphQL, cause: githubrate.CauseSecondaryLimit,
	}} {
		t.Run(row.name, func(t *testing.T) {
			database := storetest.Open(t)
			limits := ratelimit.New(database.Pool, ratelimit.SetBy("dispatch-causes/1"))
			holds := githubrate.NewAccumulator()
			counter := githubrate.NewCounter()
			counter.SetAccumulator(holds, false)
			_, pemText := githubtest.Key(t)
			client, err := New(&auth.AppConfig{ID: 4242, ClientID: "Iv1.causes", PEM: pemText}, causeGitHub(t, row.answer),
				WithLimits(limits), WithRateCounter(counter))
			if err != nil {
				t.Fatalf("new client: %v", err)
			}
			ctx := context.Background()
			token := notMinted
			if row.minted {
				if token, err = client.Token(ctx, 7); err != nil {
					t.Fatalf("installation 7's token: %v", err)
				}
			}
			if row.graphQL {
				_, _, _, err = client.GraphQL(ctx, token, "query { viewer { login } }", nil)
			} else {
				_, _, _, err = client.Read(ctx, token, "/repos/acme/web/issues/1")
			}
			if limited, ok := AsRateLimit(err); err != nil && (!ok || limited.Held) {
				t.Fatalf("the limited call: %v, want GitHub's own answer", err)
			}

			var until, started time.Time
			var cause, setBy *string
			if err := database.Pool.QueryRow(ctx, `select until, started_at, cause, set_by from github_rate_limits where scope = $1`, row.scope).Scan(&until, &started, &cause, &setBy); err != nil {
				t.Fatalf("read the row of %s: %v", row.scope, err)
			}
			if deref(cause) != string(row.cause) || deref(setBy) != "dispatch-causes/1" {
				t.Errorf("the row of %s holds cause %s set by %s, want %s set by dispatch-causes/1", row.scope, deref(cause), deref(setBy), row.cause)
			}
			if row.wait > 0 {
				if wait := ratelimittest.RecordedWait(t, database, row.scope); wait != row.wait {
					t.Errorf("the row of %s was recorded with a wait of %s, want %s", row.scope, wait, row.wait)
				}
			}
			_, got := holds.Take(row.key)
			if row.restResources != nil {
				wantRESTOnlyHolds(t, got, row.scope, row.id, started, until, row.cause, row.restResources)
				return
			}
			if len(got) != 1 {
				t.Fatalf("the message of %s carries %d holds, want the one on %s: %+v", row.key, len(got), row.scope, got)
			}
			if hold := got[0]; hold.HoldID != githubrate.HoldID(row.scope, started) || !hold.Until.Equal(until) || hold.ScopeKind != row.kind ||
				hold.ScopeID != row.id || hold.Stops != row.stops || hold.StopsName != row.stopsName || hold.Cause != row.cause {
				t.Errorf("the hold on %s is %+v; want id %s until %s, scope %s %s, stops %s %q, cause %s",
					row.scope, hold, githubrate.HoldID(row.scope, started), until, row.kind, row.id, row.stops, row.stopsName, row.cause)
			}
		})
	}
}

// A REST-only hold (ratelimit.Limit's RESTOnly: a REST call's primary limit that holds past the
// hold of every transport) is reported for the calls it stops alone, each REST rate resource a
// hold of its own under an id of the scope and the resource: on an installation, its REST calls of
// each rate resource the REST transport counts a refused call under (restResource), core, search
// and code_search; on a user and on an App's own scope, their core calls, which are all the REST
// calls an App's JWT signs.
func TestARESTOnlyHoldIsReportedForTheCallsItStops(t *testing.T) {
	_, pemText := githubtest.Key(t)
	started := time.Now().UTC().Truncate(time.Millisecond)
	until := started.Add(time.Hour)
	resource := func(scope, kind, id, name string) githubrate.Hold {
		return githubrate.Hold{HoldID: githubrate.HoldID(scope+"/"+name, started), ScopeKind: githubrate.ScopeKind(kind), ScopeID: id,
			Stops: githubrate.StopsResource, StopsName: name, StartedAt: started, Until: until, Cause: githubrate.CausePrimaryLimit}
	}
	for _, row := range []struct {
		scope, key string
		want       []githubrate.Hold
	}{{
		scope: InstallationScope(7), key: "7",
		want: []githubrate.Hold{
			resource(InstallationScope(7), "installation", "7", githubrate.Core),
			resource(InstallationScope(7), "installation", "7", "search"),
			resource(InstallationScope(7), "installation", "7", "code_search"),
		},
	}, {
		scope: UserScope(9), key: githubrate.None,
		want: []githubrate.Hold{resource(UserScope(9), "user", "9", githubrate.Core)},
	}, {
		scope: AppScope, key: githubrate.AppKey("4242"),
		want: []githubrate.Hold{resource(AppScope, "app", "4242", githubrate.Core)},
	}} {
		holds := githubrate.NewAccumulator()
		counter := githubrate.NewCounter()
		counter.SetAccumulator(holds, false)
		client, err := New(&auth.AppConfig{ID: 4242, ClientID: "Iv1.restonly", PEM: pemText}, "", WithRateCounter(counter))
		if err != nil {
			t.Fatalf("new client: %v", err)
		}
		client.reportHold(ratelimit.Limit{Scope: row.scope, Until: until, StartedAt: started, Cause: githubrate.CausePrimaryLimit, RESTOnly: true}, 0)
		_, got := holds.Take(row.key)
		byID := map[string]githubrate.Hold{}
		for _, hold := range got {
			hold.Detail = ""
			byID[hold.HoldID] = hold
		}
		if len(got) != len(row.want) {
			t.Errorf("the REST-only hold on %s is reported as %+v, want %+v", row.scope, got, row.want)
			continue
		}
		for _, want := range row.want {
			if hold, ok := byID[want.HoldID]; !ok || !reflect.DeepEqual(hold, want) {
				t.Errorf("the REST-only hold on %s reports %+v (found %t), want %+v", row.scope, hold, ok, want)
			}
		}
	}
}

// Two holds of one App scope that start in one millisecond have two ids: the REST-only hold of a
// REST call's primary limit and the hold of every transport that a REST call's secondary limit set
// beside it. The first stops the App's core calls and names that resource in its id; the second
// stops every call of the scope.
func TestTwoHoldsOfOneAppScopeThatStartInOneMillisecondHaveTwoIDs(t *testing.T) {
	_, pemText := githubtest.Key(t)
	started := time.Now().UTC().Truncate(time.Millisecond)
	holds := githubrate.NewAccumulator()
	counter := githubrate.NewCounter()
	counter.SetAccumulator(holds, false)
	client, err := New(&auth.AppConfig{ID: 4242, ClientID: "Iv1.appholds", PEM: pemText}, "", WithRateCounter(counter))
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	client.reportHold(ratelimit.Limit{Scope: AppScope, Until: started.Add(time.Hour), StartedAt: started, Cause: githubrate.CausePrimaryLimit, RESTOnly: true}, 0)
	client.reportHold(ratelimit.Limit{Scope: AppScope, Until: started.Add(time.Minute), StartedAt: started, Cause: githubrate.CauseSecondaryLimit}, 0)
	_, got := holds.Take(githubrate.AppKey("4242"))
	ids := map[string]bool{}
	for _, hold := range got {
		ids[hold.HoldID] = true
	}
	if len(got) != 2 || len(ids) != 2 {
		t.Fatalf("the App's REST-only hold and its hold of every transport, both started at %s, are reported as %+v; want two holds with two ids", started, got)
	}
}

func wantRESTOnlyHolds(t *testing.T, got []githubrate.Hold, scope, id string, started, until time.Time, cause githubrate.Cause, resources []string) {
	t.Helper()
	byName := map[string]githubrate.Hold{}
	for _, hold := range got {
		byName[hold.StopsName] = hold
	}
	if len(got) != len(resources) || len(byName) != len(resources) {
		t.Fatalf("the REST-only hold on %s is reported as %+v, want one hold for each of %v", scope, got, resources)
	}
	for _, resource := range resources {
		hold, ok := byName[resource]
		wantID := githubrate.HoldID(scope+"/"+resource, started)
		if !ok || hold.HoldID != wantID || hold.ScopeKind != githubrate.ScopeInstallation || hold.ScopeID != id ||
			hold.Stops != githubrate.StopsResource || !hold.StartedAt.Equal(started) || !hold.Until.Equal(until) || hold.Cause != cause {
			t.Errorf("the REST-only hold on %s for %s is %+v (found %t); want id %s, installation %s, stops resource %s from %s until %s, cause %s",
				scope, resource, hold, ok, wantID, id, resource, started, until, cause)
		}
	}
}

// A call the shared ledger's hold refused before it was sent is counted in the process's next
// github_rate message, and there alone: under its installation, or under its App for a call the
// App's JWT signs, by its caller kind, as status class refused, never error, which is a call
// GitHub did not answer, and under the rate resource it would have spent: core for a REST call,
// search for a search, graphql for a query. GitHub was asked nothing, so the recorder behind
// envoy_dispatch_github_requests_total is told nothing. Each place the client refuses a call is a
// row: a REST read and a REST search under its installation's hold, a query under its
// installation's hold (send), a query under its installation's GraphQL hold, which the query
// reads before it is sent, and an App call under the App's hold.
func TestACallRefusedUnderAHoldIsCountedInItsMessageAlone(t *testing.T) {
	fake := startLimitGitHub(t)
	database := storetest.Open(t)
	limits := ratelimit.New(database.Pool)
	holds := githubrate.NewAccumulator()
	counter := githubrate.NewCounter()
	counter.SetAccumulator(holds, false)
	var recorded atomic.Int64
	counter.SetRecorder(func(githubrate.Call) { recorded.Add(1) })
	client := fake.newClient(t, WithLimits(limits), WithRateCounter(counter))
	ctx := context.Background()
	seven, err := client.Token(ctx, 7)
	if err != nil {
		t.Fatalf("installation 7's token: %v", err)
	}
	eight, err := client.Token(ctx, 8)
	if err != nil {
		t.Fatalf("installation 8's token: %v", err)
	}
	for _, scope := range []string{InstallationScope(7), GraphQLInstallationScope(8), AppScope} {
		if _, err := limits.Record(ctx, scope, time.Hour, githubrate.CausePrimaryLimit); err != nil {
			t.Fatalf("hold %s: %v", scope, err)
		}
	}
	app := githubrate.AppKey("Iv1.limits")
	keys := []string{"7", "8", app, githubrate.None}
	for _, key := range keys {
		holds.Take(key) // the mints' own calls, and the holds just set
	}
	sent, told := fake.count(), recorded.Load()

	const query = "query { viewer { login } }"
	for _, row := range []struct {
		name, caller string
		call         func(context.Context) error
	}{
		{"a REST read under installation 7's hold", "api", func(ctx context.Context) error {
			_, _, _, err := client.Read(ctx, seven, "/repos/acme/web/issues/2")
			return err
		}},
		{"a REST search under installation 7's hold", "api", func(ctx context.Context) error {
			_, _, _, err := client.Read(ctx, seven, "/search/issues?q=repo%3Aacme%2Fweb")
			return err
		}},
		{"a query under installation 7's hold", "ci_reconcile", func(ctx context.Context) error {
			_, _, _, err := client.GraphQL(ctx, seven, query, nil)
			return err
		}},
		{"a query under installation 8's GraphQL hold", "merge_window", func(ctx context.Context) error {
			_, _, _, err := client.GraphQL(ctx, eight, query, nil)
			return err
		}},
		{"an App call under the App's hold", "rate_reading", func(ctx context.Context) error {
			_, err := client.ListInstallations(ctx)
			return err
		}},
	} {
		requireHeld(t, row.call(githubrate.WithCaller(ctx, row.caller)), row.name)
	}
	if got := fake.count(); got != sent {
		t.Fatalf("GitHub got %d requests inside the holds, want none", got-sent)
	}
	if got := recorded.Load(); got != told {
		t.Errorf("the recorder was told of %d refused calls, want none: GitHub was asked nothing", got-told)
	}
	refused := func(resource string) githubrate.CallCount {
		return githubrate.CallCount{Resource: resource, StatusClass: githubrate.StatusRefused, Count: 1}
	}
	for key, want := range map[string]map[string][]githubrate.CallCount{
		"7":             {"api": {refused(githubrate.Core), refused("search")}, "ci_reconcile": {refused(githubrate.GraphQL)}},
		"8":             {"merge_window": {refused(githubrate.GraphQL)}},
		app:             {"rate_reading": {refused(githubrate.Core)}},
		githubrate.None: {},
	} {
		callers, _ := holds.Take(key)
		got := map[string][]githubrate.CallCount{}
		for _, caller := range callers {
			if len(caller.Calls) > 0 {
				got[caller.Caller] = caller.Calls
			}
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("the message of %s counts %+v, want %+v", key, got, want)
		}
	}
}
