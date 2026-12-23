package redeliver_test

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit/ratelimittest"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/internal/dispatch/redeliver"
	"github.com/sjawhar/envoy/internal/githubtest"
)

// installationsGitHub is GitHub's API for the calls an App's installation tokens make: each
// installation's grant and token mint, a read of /repos/acme/web/issues/1 that GitHub refuses
// with its primary limit (no request remaining, the budget resetting in an hour), and a GraphQL
// query it refuses with its secondary limit (its wording, Retry-After 60).
func installationsGitHub(t *testing.T) string {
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
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/web/issues/1":
			w.Header().Set("X-RateLimit-Limit", "5000")
			w.Header().Set("X-RateLimit-Remaining", "0")
			w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(time.Now().Add(time.Hour).Unix(), 10))
			w.Header().Set("X-RateLimit-Resource", "core")
			w.WriteHeader(http.StatusForbidden)
			_, _ = fmt.Fprint(w, `{"message":"API rate limit exceeded for installation ID 7."}`)
		case r.Method == http.MethodPost && r.URL.Path == "/graphql":
			githubtest.WriteSecondaryLimit(w, "60")
		default:
			githubtest.Unexpected(t, w, r)
		}
	}})
}

// Every hold a Dispatch process sets reaches its next github_rate message with why it was set,
// the scope it holds and what it stops, and the row it wrote in github_rate_limits says the same:
// its cause, the process that set it, and when it began, which with the scope is the hold's id.
// The process's clients are built as main builds them, each with the limits every process shares
// and the process's Counter, whose Accumulator the messages are taken from (SetAccumulator, holds
// false: each writer of the shared ledger reports the holds it writes, not the Counter), and the
// sweep reports its own holds through its App's client (githubapp.Client.ReportCallerHold):
//
//   - GitHub refusing a read with installation 7's token with its primary limit holds
//     installation 7's REST calls alone, for primary_limit, in installation 7's message: a hold of
//     each REST rate resource it stops, core, search and code_search, under an id of the scope and
//     the resource (githubapp.Client's report of a REST-only hold);
//   - GitHub refusing a query with installation 8's token with its secondary limit holds
//     installation 8, all of it, for secondary_limit, in installation 8's message, and, as a
//     precaution, the App's GraphQL queries (the graphql resource) for the same cause, in the App's
//     message (githubapp's recordGraphQLLimit);
//   - the webhook redelivery sweep stopping at the floor of the App's budget (holdForBudget) holds
//     the App's webhook redelivery calls alone, for budget_floor, in the App's message;
//   - a hold of twenty seconds that has ended before the next message is still in it;
//   - 50 writes of one live hold of installation 10 for one cause, each moving its end later by
//     the milliseconds between them, are one hold in the next message, under the id of its first
//     start, from that start to the last end.
//
// A hold Dispatch sets stops every call of its scope, its REST calls of one rate resource (a REST
// call's primary limit, which a query on the same token reads past), its GraphQL queries alone (the
// graphql resource), or the sweep's calls alone.
func TestEachHoldCarriesItsCauseScopeAndWhatItStops(t *testing.T) {
	t.Parallel()
	const appID = 4242
	h := newHarnessWithoutClient(t)
	holds := githubrate.NewAccumulator()
	counter := githubrate.NewCounter()
	counter.SetAccumulator(holds, false)
	limits := ratelimit.New(h.database.Pool, ratelimit.SetBy("dispatch-holds/1"))
	app := &auth.AppConfig{ID: appID, ClientID: clientID, PEM: h.pemText}
	calls, err := githubapp.New(app, installationsGitHub(t), githubapp.WithLimits(limits), githubapp.WithRateCounter(counter))
	if err != nil {
		t.Fatalf("the installations' client: %v", err)
	}
	sweeps, err := githubapp.New(app, h.webhook.URL(), githubapp.WithLimits(limits), githubapp.WithRateCounter(counter),
		githubapp.WithRateLimitClock(clocktest.WithNow(clock.Real(), h.clock.Now)))
	if err != nil {
		t.Fatalf("the sweep's client: %v", err)
	}
	ctx := context.Background()

	seven, err := calls.Token(ctx, 7)
	if err != nil {
		t.Fatalf("installation 7's token: %v", err)
	}
	// Read hands GitHub's answer back as data, a limit's too, which the REST transport records.
	if _, status, _, err := calls.Read(ctx, seven, "/repos/acme/web/issues/1"); err != nil || status != http.StatusForbidden {
		t.Fatalf("a read GitHub refused with its primary limit: status %d, %v; want GitHub's 403", status, err)
	}
	eight, err := calls.Token(ctx, 8)
	if err != nil {
		t.Fatalf("installation 8's token: %v", err)
	}
	if _, _, _, err := calls.GraphQL(ctx, eight, "query { viewer { login } }", nil); err == nil {
		t.Fatal("a query GitHub refused with its secondary limit answered no error")
	}

	// GitHub's answers say the App has 5 calls an hour left: the fifth listing page leaves none,
	// under the fifth the sweep leaves to the App's other calls, and the sweep stops there.
	h.webhook.SetRateBudget(5)
	now := h.clock.Now()
	h.deliverEvenly(600, "workflow_job", now.Add(-4*time.Minute), now.Add(-time.Second))
	sweeper := &redeliver.Sweeper{
		GitHub:     sweeps,
		Open:       func(context.Context) (bus.KeyValue, error) { return h.state, nil },
		Limits:     limits,
		ReportHold: sweeps.ReportCallerHold(string(githubreads.WebhookRedelivery)),
		Logger:     slog.New(slog.NewTextHandler(h.logs, nil)),
		Clock:      h.clock,
	}
	if report, err := sweeper.Sweep(ctx, redeliver.Options{}); err != nil || !report.BudgetStop {
		t.Fatalf("the sweep did not stop at the App budget's floor: %+v, %v\n%s", report, err, h.logs)
	}

	appKey := githubrate.AppKey(strconv.Itoa(appID))
	wants := []struct {
		key, scope string
		kind       githubrate.ScopeKind
		id         string
		stops      githubrate.Stops
		stopsName  string
		cause      githubrate.Cause
		// restResources, where a REST call's primary limit holds the scope's REST calls alone, are
		// the rate resources the hold stops, each a hold of its own, stops resource, under the id
		// <scope>/<resource>@<start>.
		restResources []string
	}{
		{"7", githubapp.InstallationScope(7), githubrate.ScopeInstallation, "7", githubrate.StopsResource, "", githubrate.CausePrimaryLimit,
			[]string{githubrate.Core, "search", "code_search"}},
		{"8", githubapp.InstallationScope(8), githubrate.ScopeInstallation, "8", githubrate.StopsAll, "", githubrate.CauseSecondaryLimit, nil},
		{appKey, githubapp.GraphQLScope, githubrate.ScopeApp, strconv.Itoa(appID), githubrate.StopsResource, "graphql", githubrate.CauseSecondaryLimit, nil},
		{appKey, "redelivery", githubrate.ScopeApp, strconv.Itoa(appID), githubrate.StopsCaller, "webhook_redelivery", githubrate.CauseBudgetFloor, nil},
	}
	// Each message is taken once, and each of its holds must be one of the holds of its key's rows.
	taken, rows := map[string][]githubrate.Hold{}, map[string]int{}
	for _, want := range wants {
		if _, ok := taken[want.key]; !ok {
			_, taken[want.key] = holds.Take(want.key)
		}
		rows[want.key] += max(len(want.restResources), 1)
	}
	for key, got := range taken {
		if len(got) != rows[key] {
			t.Errorf("the message of %s carries %d holds, want %d: %+v", key, len(got), rows[key], got)
		}
	}
	for _, want := range wants {
		var until, started time.Time
		var cause, setBy *string
		if err := h.database.Pool.QueryRow(ctx, `select until, started_at, cause, set_by from github_rate_limits where scope = $1`, want.scope).
			Scan(&until, &started, &cause, &setBy); err != nil {
			t.Fatalf("read the row of %s: %v", want.scope, err)
		}
		if cause == nil || *cause != string(want.cause) || setBy == nil || *setBy != "dispatch-holds/1" {
			t.Errorf("the row of %s holds cause %s and set_by %s, want %s set by dispatch-holds/1", want.scope, nullable(cause), nullable(setBy), want.cause)
		}
		// helds names each hold the row holds: its scope and what it stops.
		type held struct{ scope, stopsName string }
		helds := []held{{want.scope, want.stopsName}}
		if want.restResources != nil {
			helds = nil
			for _, resource := range want.restResources {
				helds = append(helds, held{want.scope + "/" + resource, resource})
			}
		}
		for _, one := range helds {
			id := githubrate.HoldID(one.scope, started)
			var got []githubrate.Hold
			for _, hold := range taken[want.key] {
				if hold.HoldID == id {
					got = append(got, hold)
				}
			}
			if len(got) != 1 {
				t.Errorf("the message of %s carries %d holds on %s, want one: %+v", want.key, len(got), one.scope, taken[want.key])
				continue
			}
			hold := got[0]
			if hold.ScopeKind != want.kind || hold.ScopeID != want.id || hold.Stops != want.stops || hold.StopsName != one.stopsName ||
				hold.Cause != want.cause || !hold.Until.Equal(until) || !hold.StartedAt.Equal(started) || hold.Detail == "" {
				t.Errorf("the hold on %s is %+v; want id %s, scope %s %s, stops %s %q, cause %s, from %s until %s, and a line of detail",
					one.scope, hold, id, want.kind, want.id, want.stops, one.stopsName, want.cause,
					started.UTC().Format(time.RFC3339Nano), until.UTC().Format(time.RFC3339Nano))
			}
		}
	}

	// record writes a limit on installation id and reports its hold as the writer of the ledger
	// does (ratelimit.HoldOf; githubapp.Client's own report of each limit it records).
	record := func(id int64, wait time.Duration) {
		t.Helper()
		limit, err := limits.Record(ctx, githubapp.InstallationScope(id), wait, githubrate.CausePrimaryLimit)
		if err != nil {
			t.Fatalf("record a limit on installation %d: %v", id, err)
		}
		key := strconv.FormatInt(id, 10)
		holds.AddHold(key, ratelimit.HoldOf(limit, ratelimit.Held{Key: key, Kind: githubrate.ScopeInstallation, ID: key, Stops: githubrate.StopsAll}, 0))
	}

	// A hold of twenty seconds, set and ended between two messages, is in the next one.
	record(9, 20*time.Second)
	ratelimittest.PassLimits(t, h.database) // the limits are judged by the database's clock
	if _, found, err := limits.InForce(ctx, githubapp.InstallationScope(9)); err != nil || found {
		t.Fatalf("installation 9's limit is still in force after it passed (%t, %v)", found, err)
	}
	if _, got := holds.Take("9"); len(got) != 1 || got[0].Cause != githubrate.CausePrimaryLimit || got[0].ScopeID != "9" {
		t.Fatalf("the message after installation 9's twenty-second hold ended carries %+v, want that hold", got)
	}

	// 50 writes of one live hold for one cause, each a little later than the last, are one hold.
	for range 50 {
		record(10, time.Minute)
	}
	var first, last time.Time
	if err := h.database.Pool.QueryRow(ctx, `select started_at, until from github_rate_limits where scope = $1`, githubapp.InstallationScope(10)).
		Scan(&first, &last); err != nil {
		t.Fatalf("read the row of installation 10: %v", err)
	}
	_, got := holds.Take("10")
	if len(got) != 1 || got[0].HoldID != githubrate.HoldID(githubapp.InstallationScope(10), first) ||
		!got[0].StartedAt.Equal(first) || !got[0].Until.Equal(last) || !last.After(first.Add(time.Minute)) {
		t.Fatalf("installation 10's message after 50 writes of one hold carries %d holds %+v; want one, %s, from %s to the last end %s",
			len(got), got, githubrate.HoldID(githubapp.InstallationScope(10), first), first, last)
	}
}

// The sweep's own back-off is a hold of its own cause on its own calls: GitHub refusing the sweep's
// listing with its secondary limit holds the App, all of it, for secondary_limit (the client's
// record of GitHub's answer under the App's scope), and the sweep's strike of its backoff holds
// the App's webhook_redelivery calls alone for own_backoff, both in the App's message. A dry run
// strikes nothing (PreviewStrike), so it sets no hold of the sweep's: only the client's record of
// GitHub's answer, which is GitHub's whatever the sweep's mode, reaches the App's message. The
// test ends the dry run's hold in the database alone (PassLimits), so the sweep's refusal, which
// comes before the end the dry run's message carried, is that hold to the process: the next
// message carries it again under the id the dry run's message gave it, ending where the row now
// ends.
func TestTheSweepsOwnBackoffHoldsItsCallsAloneForItsOwnCause(t *testing.T) {
	t.Parallel()
	const appID = 4242
	h := newHarnessWithoutClient(t)
	holds := githubrate.NewAccumulator()
	counter := githubrate.NewCounter()
	counter.SetAccumulator(holds, false)
	limits := ratelimit.New(h.database.Pool, ratelimit.SetBy("dispatch-backoff/1"))
	sweeps, err := githubapp.New(&auth.AppConfig{ID: appID, ClientID: clientID, PEM: h.pemText}, h.webhook.URL(),
		githubapp.WithLimits(limits), githubapp.WithRateCounter(counter),
		githubapp.WithRateLimitClock(clocktest.WithNow(clock.Real(), h.clock.Now)))
	if err != nil {
		t.Fatalf("the sweep's client: %v", err)
	}
	sweeper := &redeliver.Sweeper{
		GitHub:     sweeps,
		Open:       func(context.Context) (bus.KeyValue, error) { return h.state, nil },
		Limits:     limits,
		ReportHold: sweeps.ReportCallerHold(string(githubreads.WebhookRedelivery)),
		Logger:     slog.New(slog.NewTextHandler(h.logs, nil)),
		Clock:      h.clock,
	}
	h.webhook.Limit(http.MethodGet, http.StatusForbidden, http.Header{"Retry-After": {"60"}})
	ctx := context.Background()
	appKey := githubrate.AppKey(strconv.Itoa(appID))
	// byScope is the holds the App's message carries, by the scope each holds.
	byScope := func() map[string]githubrate.Hold {
		_, got := holds.Take(appKey)
		held := map[string]githubrate.Hold{}
		for _, hold := range got {
			scope, _, _ := strings.Cut(hold.HoldID, "@")
			if _, twice := held[scope]; twice {
				t.Fatalf("the App's message carries two holds on %s: %+v", scope, got)
			}
			held[scope] = hold
		}
		return held
	}

	if report, err := sweeper.Sweep(ctx, redeliver.Options{DryRun: true}); err != nil || report.RateLimitedUntil.IsZero() {
		t.Fatalf("the dry run GitHub refused was not stopped by the limit: %+v, %v\n%s", report, err, h.logs)
	}
	dry := byScope()
	if hold, found := dry["redelivery"]; found {
		t.Fatalf("the dry run set a hold of the sweep's backoff: %+v", hold)
	}
	if hold, found := dry[githubapp.AppScope]; !found || hold.Cause != githubrate.CauseSecondaryLimit {
		t.Fatalf("the dry run's message carries %+v, want the client's record of GitHub's secondary limit on the App", dry)
	}
	if _, found, err := limits.Get(ctx, "redelivery"); err != nil || found {
		t.Fatalf("the dry run wrote the sweep's backoff (found %t, %v)", found, err)
	}

	ratelimittest.PassLimits(t, h.database) // the limits are judged by the database's clock
	if report, err := sweeper.Sweep(ctx, redeliver.Options{}); err != nil || report.RateLimitedUntil.IsZero() {
		t.Fatalf("the sweep GitHub refused was not stopped by the limit: %+v, %v\n%s", report, err, h.logs)
	}
	held := byScope()
	for _, want := range []struct {
		scope     string
		stops     githubrate.Stops
		stopsName string
		cause     githubrate.Cause
	}{
		{githubapp.AppScope, githubrate.StopsAll, "", githubrate.CauseSecondaryLimit},
		{"redelivery", githubrate.StopsCaller, "webhook_redelivery", githubrate.CauseOwnBackoff},
	} {
		var until, started time.Time
		var cause, setBy *string
		if err := h.database.Pool.QueryRow(ctx, `select until, started_at, cause, set_by from github_rate_limits where scope = $1`, want.scope).
			Scan(&until, &started, &cause, &setBy); err != nil {
			t.Fatalf("read the row of %s: %v", want.scope, err)
		}
		if nullable(cause) != string(want.cause) || nullable(setBy) != "dispatch-backoff/1" {
			t.Errorf("the row of %s holds cause %s set by %s, want %s set by dispatch-backoff/1", want.scope, nullable(cause), nullable(setBy), want.cause)
		}
		hold, found := held[want.scope]
		if !found {
			t.Errorf("the App's message carries no hold on %s: %+v", want.scope, held)
			continue
		}
		wantID := githubrate.HoldID(want.scope, started)
		if want.scope == githubapp.AppScope {
			wantID = dry[githubapp.AppScope].HoldID
		}
		if hold.HoldID != wantID || hold.Until.UnixMilli() != until.UnixMilli() || hold.ScopeKind != githubrate.ScopeApp ||
			hold.ScopeID != strconv.Itoa(appID) || hold.Stops != want.stops || hold.StopsName != want.stopsName || hold.Cause != want.cause || hold.Detail == "" {
			t.Errorf("the hold on %s is %+v; want id %s ending at the row's %v, scope app %d, stops %s %q, cause %s, and a line of detail",
				want.scope, hold, wantID, until, appID, want.stops, want.stopsName, want.cause)
		}
	}
}

// nullable is *s, or null for a null column.
func nullable(s *string) string {
	if s == nil {
		return "null"
	}
	return *s
}
