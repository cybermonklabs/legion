package githubapp

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit/ratelimittest"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
)

func TestEachGitHubLimitAnswerIsClassifiedAndWaitedAsGitHubAsks(t *testing.T) {
	for _, row := range []struct {
		name string
		wait time.Duration
	}{
		{"primary-403", 90 * time.Second},
		{"primary-429", 90 * time.Second},
		{"secondary-60", time.Minute},
		{"secondary-7200", 2 * time.Hour},
		{"secondary-http-date", 2 * time.Minute},
		{"abuse-403", time.Minute},
		{"plain-403", 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			status, header, body := githubtest.ReadHTTPFixture(t, "rate-limit-"+row.name+".txt")
			now, err := http.ParseTime(header.Get("Date"))
			if err != nil {
				t.Fatal(err)
			}
			var requests atomic.Int32
			base := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				if r.Method != http.MethodPost || r.URL.Path != "/app/hook/deliveries/7/attempts" {
					t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
					w.WriteHeader(http.StatusNotFound)
					return
				}
				for key, values := range header {
					w.Header()[key] = values
				}
				w.WriteHeader(status)
				_, _ = w.Write(body)
			}})
			database := storetest.Open(t)
			_, pem := githubtest.Key(t)
			client, err := New(&auth.AppConfig{ClientID: "Iv1.limits", PEM: pem}, base,
				WithLimits(ratelimit.New(database.Pool)), WithRateLimitClock(clocktest.New(now)))
			if err != nil {
				t.Fatal(err)
			}
			ctx := context.Background()
			err = client.Redeliver(ctx, 7)
			limited, ok := AsRateLimit(err)
			if row.wait == 0 {
				if ok || err == nil || !strings.Contains(err.Error(), "Resource not accessible by integration") {
					t.Fatalf("plain 403: got %v, want the refusal and no rate limit", err)
				}
				var rows int
				if err := database.Pool.QueryRow(ctx, `select count(*) from github_rate_limits`).Scan(&rows); err != nil || rows != 0 {
					t.Fatalf("plain 403 left %d rows in github_rate_limits, error = %v; want none", rows, err)
				}
				return
			}
			if !ok || limited.Held || limited.Status != status || limited.Wait != row.wait {
				t.Fatalf("first redelivery: got %v, want GitHub's %d rate limit with a wait of %s", err, status, row.wait)
			}
			if wait := ratelimittest.RecordedWait(t, database, AppScope); wait != row.wait {
				t.Fatalf("github_rate_limits recorded %s, want %s", wait, row.wait)
			}
			ratelimittest.HoldLimits(t, database, stagedAhead, AppScope)
			requireHeld(t, client.Redeliver(ctx, 7), "second redelivery")
			if got := requests.Load(); got != 1 {
				t.Fatalf("GitHub received %d requests under the hold, want only the first", got)
			}
		})
	}
}

// answerHold is a hold of an answer: its kind and its wait, NoLimit and 0 for none.
type answerHold struct {
	kind githubrate.LimitKind
	wait time.Duration
}

// queryHold is what the GraphQL reading (GraphQLRateLimit) makes of an answer to a query: no limit,
// or a limit of the kind it tells its caller to record. queryUnread is a row the test does not read
// as a query's answer.
type queryHold int

const (
	queryUnread queryHold = iota
	queryNone
	queryPrimary
	querySecondary
)

// Each answer GitHub gives is held by Dispatch as the shared hold rule holds it (githubrate.HoldOf,
// with its header and wording floors), the rule the rate counter holds by, and by nothing of
// githubapp's own: not by a classifier of its own, and not by a list of the statuses whose answers
// it reads. Each row is one answer at a fixed now, its reset ten minutes ahead where it names one,
// with the hold Dispatch took of it before (today, hard-coded) and the hold the rule gives (want).
// The hold is read three ways:
//
//   - githubapp.RateLimit, the clocked reading every caller of CheckResponse and of a raw read
//     takes (rateLimitAt): a limit, or none, and its wait;
//   - the REST transport (readRESTAnswer), through a raw read with installation 7's token: the
//     hold it writes to the ledger every process shares, a hold of the installation's REST calls
//     alone (RecordRESTPrimary) for a primary limit or of all its calls (Record) for a secondary
//     one, its scope and its wait, and the cause it notes on the caller's attempt (githubreads);
//   - for a 403, the GraphQL reading (GraphQLRateLimit): a limit, or none, its wait, and whether
//     the query's caller records it as a secondary limit.
//
// The control, per row: where Dispatch held an answer before, it holds it now, at least as long.
// No hold gets shorter: the rule holds until the latest end it reads.
//
// The rows whose hold changes fail on the code before githubapp took the rule, and so does the
// named revert: githubapp-holds-by-classifylimit-own-reading (classifyLimitAt and pacingLimit back
// on githubrate.ClassifyLimit, and readRESTAnswer back on its 403/429 gate). They are a 404 and a
// 422 with a Retry-After, a 404 and a 422 with no request remaining and a reset, a 422 with
// GitHub's secondary wording (held now, none before); a 403 or a 429 with no request remaining and
// no reset (secondary now, a primary limit before); and a 403 with no request remaining, a reset
// and a shorter Retry-After (held until the reset now, the Retry-After before). A 403 or a 429 with
// no request remaining, a reset and GitHub's secondary or abuse wording is the secondary limit until
// the reset, as before (githubrate.WordedKind): its hold holds every transport, not the REST calls
// alone, and the GraphQL reading records it as secondary wherever in its bytes the wording is, in a
// body that is no JSON too, unless no message carries the wording and an error is typed
// RATE_LIMITED, as on main. No row holds as primary what Dispatch held as secondary before.
func TestEachAnswerIsHeldAsTheSharedHoldRuleHoldsIt(t *testing.T) {
	now := time.Date(2026, time.March, 1, 12, 0, 0, 0, time.UTC)
	reset := strconv.FormatInt(now.Add(10*time.Minute).Unix(), 10)
	headers := func(pairs ...string) http.Header {
		header := http.Header{}
		for i := 0; i+1 < len(pairs); i += 2 {
			header.Set(pairs[i], pairs[i+1])
		}
		return header
	}
	const (
		primaryMessage   = `{"message":"API rate limit exceeded for installation ID 7."}`
		permission       = `{"message":"Resource not accessible by integration"}`
		secondaryMessage = `{"message":"You have exceeded a secondary rate limit. Please wait a few minutes before you try again."}`
		validation       = `{"message":"Validation Failed","errors":[{"resource":"Issue","code":"invalid","field":"title"}]}`
	)
	none := answerHold{}
	primary := func(wait time.Duration) answerHold { return answerHold{githubrate.PrimaryLimit, wait} }
	secondary := func(wait time.Duration) answerHold { return answerHold{githubrate.SecondaryLimit, wait} }
	_, pemText := githubtest.Key(t)
	for _, row := range []struct {
		name        string
		status      int
		header      http.Header
		body        string
		today, want answerHold
		query       queryHold
	}{
		{"a permission 403 with a Retry-After", http.StatusForbidden, headers("Retry-After", "120"), permission,
			secondary(2 * time.Minute), secondary(2 * time.Minute), querySecondary},
		{"a 403 GitHub's primary message names, with no header", http.StatusForbidden, nil, primaryMessage,
			secondary(time.Minute), secondary(time.Minute), querySecondary},
		{"a 429 with nothing but its status", http.StatusTooManyRequests, nil, `no`,
			secondary(time.Minute), secondary(time.Minute), queryUnread},
		{"a 401 with a Retry-After", http.StatusUnauthorized, headers("Retry-After", "120"), `{"message":"Bad credentials"}`,
			none, none, queryUnread},
		{"a 404 with a Retry-After", http.StatusNotFound, headers("Retry-After", "120"), `{"message":"Not Found"}`,
			none, secondary(2 * time.Minute), queryUnread},
		{"a 403 with no request remaining and no reset", http.StatusForbidden, headers("X-RateLimit-Remaining", "0"), primaryMessage,
			primary(time.Minute), secondary(time.Minute), querySecondary},
		{"a 403 with no request remaining and a reset", http.StatusForbidden, headers("X-RateLimit-Remaining", "0", "X-RateLimit-Reset", reset), primaryMessage,
			primary(10 * time.Minute), primary(10 * time.Minute), queryPrimary},
		{"a permission 403 with no request remaining and a reset", http.StatusForbidden, headers("X-RateLimit-Remaining", "0", "X-RateLimit-Reset", reset), permission,
			primary(10 * time.Minute), primary(10 * time.Minute), queryPrimary},
		{"a 403 with no request remaining, a reset and GitHub's secondary wording", http.StatusForbidden,
			headers("X-RateLimit-Remaining", "0", "X-RateLimit-Reset", reset), secondaryMessage,
			secondary(10 * time.Minute), secondary(10 * time.Minute), querySecondary},
		{"a 403 with no request remaining, a reset and GitHub's secondary wording in a body that is no JSON", http.StatusForbidden,
			headers("X-RateLimit-Remaining", "0", "X-RateLimit-Reset", reset), `You have exceeded a secondary rate limit.`,
			secondary(10 * time.Minute), secondary(10 * time.Minute), querySecondary},
		{"a 403 whose message names a repository's rate limit", http.StatusForbidden, nil, `{"message":"Repository rate limit reached for this integration"}`,
			secondary(time.Minute), secondary(time.Minute), querySecondary},
		{"a 403 GitHub answers for a blocked repository", http.StatusForbidden, nil, `{"message":"Repository access blocked"}`,
			none, none, queryNone},
		{"a 403 naming an admin right the App lacks", http.StatusForbidden, nil, `{"message":"Must have admin rights to Repository."}`,
			none, none, queryNone},
		{"a 403 with GitHub's secondary wording, a Retry-After and requests remaining", http.StatusForbidden,
			headers("Retry-After", "120", "X-RateLimit-Remaining", "4000"), secondaryMessage,
			secondary(2 * time.Minute), secondary(2 * time.Minute), querySecondary},
		{"a 403 with no request remaining, a reset and a shorter Retry-After", http.StatusForbidden,
			headers("X-RateLimit-Remaining", "0", "X-RateLimit-Reset", reset, "Retry-After", "30"), primaryMessage,
			primary(30 * time.Second), primary(10 * time.Minute), queryPrimary},
		{"a 404 with no request remaining and a reset", http.StatusNotFound, headers("X-RateLimit-Remaining", "0", "X-RateLimit-Reset", reset), `{"message":"Not Found"}`,
			none, primary(10 * time.Minute), queryUnread},
		{"a 401 with no request remaining and a reset", http.StatusUnauthorized, headers("X-RateLimit-Remaining", "0", "X-RateLimit-Reset", reset), `{"message":"Bad credentials"}`,
			none, none, queryUnread},
		{"a permission 403 whose errors name RATE_LIMITED, with a Retry-After", http.StatusForbidden, headers("Retry-After", "120"),
			`{"message":"Resource not accessible by integration","errors":[{"type":"RATE_LIMITED","message":"API rate limit exceeded for installation ID 7."}]}`,
			secondary(2 * time.Minute), secondary(2 * time.Minute), queryPrimary},
		{"a 422 of a validation failure", http.StatusUnprocessableEntity, nil, validation,
			none, none, queryUnread},
		{"a 422 of a validation failure with a Retry-After", http.StatusUnprocessableEntity, headers("Retry-After", "120"), validation,
			none, secondary(2 * time.Minute), queryUnread},
		{"a 200 with no request remaining and a reset", http.StatusOK, headers("X-RateLimit-Remaining", "0", "X-RateLimit-Reset", reset), `{"number":1}`,
			none, none, queryUnread},
		{"a permission 403 with no request remaining and no reset", http.StatusForbidden, headers("X-RateLimit-Remaining", "0"), permission,
			primary(time.Minute), secondary(time.Minute), querySecondary},
		{"a permission 403 with a Retry-After no reader can read", http.StatusForbidden, headers("Retry-After", "soon"), permission,
			secondary(time.Minute), secondary(time.Minute), querySecondary},
		{"a permission 403 whose body mentions a rate limit outside its message", http.StatusForbidden, nil,
			`{"message":"Resource not accessible by integration","detail":"not a rate limit"}`,
			secondary(time.Minute), secondary(time.Minute), querySecondary},
		{"a permission 403 whose errors carry GitHub's abuse wording", http.StatusForbidden, nil,
			`{"message":"Resource not accessible by integration","errors":[{"message":"You have triggered an abuse detection mechanism."}]}`,
			secondary(time.Minute), secondary(time.Minute), querySecondary},
		{"a 429 with no request remaining and an hour's Retry-After", http.StatusTooManyRequests,
			headers("X-RateLimit-Remaining", "0", "Retry-After", "3600"), primaryMessage,
			primary(time.Hour), secondary(time.Hour), queryUnread},
		{"a 429 with no request remaining and a reset", http.StatusTooManyRequests,
			headers("X-RateLimit-Remaining", "0", "X-RateLimit-Reset", reset), primaryMessage,
			primary(10 * time.Minute), primary(10 * time.Minute), queryUnread},
		{"a 429 with no request remaining, a reset and GitHub's secondary wording", http.StatusTooManyRequests,
			headers("X-RateLimit-Remaining", "0", "X-RateLimit-Reset", reset), secondaryMessage,
			secondary(10 * time.Minute), secondary(10 * time.Minute), queryUnread},
		{"a 403 with no request remaining and an hour's Retry-After", http.StatusForbidden,
			headers("X-RateLimit-Remaining", "0", "Retry-After", "3600"), `{"message":"API rate limit exceeded"}`,
			primary(time.Hour), secondary(time.Hour), querySecondary},
		{"a 422 with GitHub's secondary wording", http.StatusUnprocessableEntity, nil, secondaryMessage,
			none, secondary(time.Minute), queryUnread},
		{"a 422 of a validation failure with no request remaining and a reset", http.StatusUnprocessableEntity,
			headers("X-RateLimit-Remaining", "0", "X-RateLimit-Reset", reset), validation,
			none, primary(10 * time.Minute), queryUnread},
		{"a 422 naming a commit GitHub does not have", http.StatusUnprocessableEntity, nil, `{"message":"No commit found for SHA: 0123456789abcdef"}`,
			none, none, queryUnread},
		{"a 403 with GitHub's hyphenated secondary wording, a later Retry-After, no request remaining and a reset", http.StatusForbidden,
			headers("Retry-After", "900", "X-RateLimit-Remaining", "0", "X-RateLimit-Reset", reset),
			`{"message":"You have exceeded a secondary rate-limit. Please wait a few minutes before you try again."}`,
			secondary(15 * time.Minute), secondary(15 * time.Minute), querySecondary},
		{"a 403 with GitHub's abuse wording, no request remaining and a reset", http.StatusForbidden,
			headers("X-RateLimit-Remaining", "0", "X-RateLimit-Reset", reset),
			`{"message":"You have triggered an abuse detection mechanism. Please wait a few minutes before you try again."}`,
			secondary(10 * time.Minute), secondary(10 * time.Minute), querySecondary},
		{"a permission 403 with an empty Retry-After", http.StatusForbidden, headers("Retry-After", ""), permission,
			none, none, queryNone},
		{"a 403 GitHub's primary message names, with requests remaining", http.StatusForbidden,
			headers("X-RateLimit-Remaining", "4999", "X-RateLimit-Reset", reset), primaryMessage,
			secondary(time.Minute), secondary(time.Minute), querySecondary},
	} {
		t.Run(row.name, func(t *testing.T) {
			held := row.want.kind != githubrate.NoLimit
			limited := rateLimitAt(row.status, row.header, []byte(row.body), now)
			if row.today.kind != githubrate.NoLimit && (limited == nil || limited.Wait < row.today.wait) {
				t.Errorf("RateLimit reads %v; want a hold at least as long as the %s Dispatch held before", limited, row.today.wait)
			}
			if row.today.kind == githubrate.SecondaryLimit && row.want.kind != githubrate.SecondaryLimit {
				t.Errorf("the row wants %s where Dispatch held every transport before (%s)", describeHold(row.want), describeHold(row.today))
			}
			if (limited != nil) != held || limited != nil && limited.Wait != row.want.wait {
				t.Errorf("RateLimit reads %v; want %s", limited, describeHold(row.want))
			}

			limits := &writtenLimits{}
			base := causeGitHub(t, func(w http.ResponseWriter, _ *http.Request) {
				for name, values := range row.header {
					w.Header()[name] = values
				}
				w.WriteHeader(row.status)
				_, _ = io.WriteString(w, row.body)
			})
			client, err := New(&auth.AppConfig{ID: 4242, ClientID: "Iv1.holdrule", PEM: pemText}, base,
				WithLimits(limits), WithRateLimitClock(clocktest.New(now)))
			if err != nil {
				t.Fatalf("new client: %v", err)
			}
			token, err := client.Token(context.Background(), 7)
			if err != nil {
				t.Fatalf("installation 7's token: %v", err)
			}
			ctx, attempt := githubreads.Begin(context.Background(), githubreads.CIReconcile)
			if _, status, _, err := client.Read(ctx, token, "/repos/acme/web/issues/1"); err != nil || status != row.status {
				t.Fatalf("the read: status %d, %v; want GitHub's %d handed back as data", status, err, row.status)
			}
			var want []limitWrite
			if held {
				want = []limitWrite{{restOnly: row.want.kind == githubrate.PrimaryLimit, scope: InstallationScope(7), wait: row.want.wait}}
			}
			if got := limits.taken(); !slices.Equal(got, want) {
				t.Errorf("the REST transport wrote %+v to the ledger; want %+v (%s)", got, want, describeHold(row.want))
			}
			_, _, cause := attempt.Outcome()
			noted := fmt.Sprintf("rate-limited by GitHub (status %d), next request in %s", row.status, row.want.wait)
			if held && !strings.Contains(cause, noted) || !held && strings.Contains(cause, "rate-limited by GitHub") {
				t.Errorf("the read's attempt notes %q; want %s", cause, describeHold(row.want))
			}

			if row.query == queryUnread {
				return
			}
			queried, secondaryQuery := graphQLRateLimitAt(row.status, row.header, []byte(row.body), now)
			if row.today.kind != githubrate.NoLimit && (queried == nil || queried.Wait < row.today.wait) {
				t.Errorf("GraphQLRateLimit reads %v; want a hold at least as long as the %s Dispatch held before", queried, row.today.wait)
			}
			switch {
			case row.query == queryNone && queried != nil:
				t.Errorf("GraphQLRateLimit reads %v; want no limit", queried)
			case row.query != queryNone && (queried == nil || queried.Wait != row.want.wait || secondaryQuery != (row.query == querySecondary)):
				t.Errorf("GraphQLRateLimit reads %v, secondary %t; want a wait of %s, secondary %t", queried, secondaryQuery, row.want.wait, row.query == querySecondary)
			}
		})
	}
}

// A call that reads GitHub's answer for itself is refused as a rate limit (*RateLimitError) only
// when the shared refusal rule (githubrate.ReadBody) reads the answer as a refusal for a rate. An
// answer the rule reads as no rate refusal -- a 404, or a 403 of one of GitHub's non-rate
// messages, whatever its Retry-After or X-RateLimit headers say -- is handed back as GitHub's own
// status, and the hold the shared hold rule (githubrate.HoldOf) reads in its headers is still
// recorded under the call's scope, so the next call there waits. CheckResponse reads a raw answer
// the same way.
func TestACallIsRefusedAsARateLimitOnlyWhenTheRuleReadsARateRefusal(t *testing.T) {
	now := time.Date(2026, time.March, 1, 12, 0, 0, 0, time.UTC)
	reset := strconv.FormatInt(now.Add(10*time.Minute).Unix(), 10)
	const (
		notFound         = `{"message":"Not Found","documentation_url":"https://docs.github.com/rest"}`
		permission       = `{"message":"Resource not accessible by integration","documentation_url":"https://docs.github.com/rest"}`
		secondaryMessage = `{"message":"You have exceeded a secondary rate limit. Please wait a few minutes before you try again."}`
		validation       = `{"message":"Validation Failed","errors":[{"resource":"Issue","code":"invalid","field":"title"}]}`
	)
	retryAfter := http.Header{"Retry-After": {"120"}}
	_, pemText := githubtest.Key(t)
	for _, row := range []struct {
		name    string
		status  int
		header  http.Header
		body    string
		limited bool // the call and CheckResponse return a *RateLimitError, not GitHub's status
	}{
		{"a 404 with Retry-After 120", http.StatusNotFound, retryAfter, notFound, false},
		{"a permission 403 with Retry-After 120", http.StatusForbidden, retryAfter, permission, false},
		{"a permission 403 with no request remaining and a reset", http.StatusForbidden,
			http.Header{"X-Ratelimit-Remaining": {"0"}, "X-Ratelimit-Reset": {reset}}, permission, false},
		{"a secondary-limit 403 with Retry-After 120", http.StatusForbidden, retryAfter, secondaryMessage, true},
		{"a 429 with Retry-After 120", http.StatusTooManyRequests, retryAfter, `{"message":"Too Many Requests"}`, true},
		{"a validation 422 with Retry-After 120", http.StatusUnprocessableEntity, retryAfter, validation, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			var reads atomic.Int32
			base := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.Path != "/repos/acme/web/installation" {
					githubtest.Unexpected(t, w, r)
					return
				}
				reads.Add(1)
				for name, values := range row.header {
					w.Header()[name] = values
				}
				w.Header().Set("Content-Type", "application/json; charset=utf-8")
				w.WriteHeader(row.status)
				_, _ = io.WriteString(w, row.body)
			}})
			limits := &writtenLimits{}
			client, err := New(&auth.AppConfig{ID: 4242, ClientID: "Iv1.refusal", PEM: pemText}, base,
				WithLimits(limits), WithRateLimitClock(clocktest.New(now)))
			if err != nil {
				t.Fatalf("new client: %v", err)
			}
			installed, err := client.Installed(context.Background(), "acme", "web")
			limited, isLimit := AsRateLimit(err)
			var refused *StatusError
			switch {
			case row.limited && (!isLimit || limited.Status != row.status):
				t.Errorf("Installed: %t, %v; want a rate limit of status %d", installed, err, row.status)
			case !row.limited && isLimit:
				t.Errorf("Installed: a rate limit %v; want GitHub's %d handed back", limited, row.status)
			case !row.limited && row.status == http.StatusNotFound && (installed || err != nil):
				t.Errorf("Installed: %t, %v; want false, nil: GitHub's 404 says the App is not installed", installed, err)
			case !row.limited && row.status != http.StatusNotFound && (!errors.As(err, &refused) || refused.Status != row.status):
				t.Errorf("Installed: %t, %v; want GitHub's %d as a *StatusError", installed, err, row.status)
			}
			if n := reads.Load(); n != 1 {
				t.Errorf("GitHub was asked %d times; want 1", n)
			}
			var held []limitWrite
			for _, written := range limits.taken() {
				if written.scope == client.appScope {
					held = append(held, written)
				}
			}
			if len(held) != 1 || held[0].wait <= 0 {
				t.Errorf("holds written under %s: %+v; want one, the hold of GitHub's headers, so the next call waits", client.appScope, held)
			}

			checked := CheckResponse(row.status, row.header, []byte(row.body))
			_, checkedLimit := AsRateLimit(checked)
			var checkedStatus *StatusError
			if row.limited && !checkedLimit || !row.limited && (!errors.As(checked, &checkedStatus) || checkedStatus.Status != row.status) {
				t.Errorf("CheckResponse: %v; want a rate limit %t, else GitHub's %d as a *StatusError", checked, row.limited, row.status)
			}
		})
	}
}

func describeHold(hold answerHold) string {
	switch hold.kind {
	case githubrate.PrimaryLimit:
		return fmt.Sprintf("a primary limit of %s", hold.wait)
	case githubrate.SecondaryLimit:
		return fmt.Sprintf("a secondary limit of %s", hold.wait)
	default:
		return "no limit"
	}
}

// writtenLimits is a ledger every process shares (Limits) that holds nothing and keeps each write
// of a limit GitHub answered, in order: Record, a hold of every call of its scope, or
// RecordRESTPrimary, a hold of its REST calls alone (restOnly), each with its scope and its wait.
// A strike is kept as a write under its scope prefixed "strike ", which no row expects.
type writtenLimits struct {
	mu     sync.Mutex
	writes []limitWrite
}

type limitWrite struct {
	restOnly bool
	scope    string
	wait     time.Duration
}

func (l *writtenLimits) Wait(context.Context, string) (time.Duration, time.Time, error) {
	return 0, time.Time{}, nil
}

func (l *writtenLimits) SharedWait(context.Context, string) (time.Duration, time.Time, error) {
	return 0, time.Time{}, nil
}

func (l *writtenLimits) Record(_ context.Context, scope string, wait time.Duration, _ ratelimit.Cause) (ratelimit.Limit, error) {
	return l.write(limitWrite{scope: scope, wait: wait}), nil
}

func (l *writtenLimits) RecordRESTPrimary(_ context.Context, scope string, wait time.Duration, _ ratelimit.Cause) (ratelimit.Limit, error) {
	return l.write(limitWrite{restOnly: true, scope: scope, wait: wait}), nil
}

func (l *writtenLimits) Strike(_ context.Context, scope string, wait time.Duration, _ ratelimit.Cause) (ratelimit.Limit, error) {
	return l.write(limitWrite{scope: "strike " + scope, wait: wait}), nil
}

func (l *writtenLimits) write(written limitWrite) ratelimit.Limit {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.writes = append(l.writes, written)
	return ratelimit.Limit{Scope: written.scope, Wait: written.wait, RESTOnly: written.restOnly}
}

func (l *writtenLimits) taken() []limitWrite {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.writes)
}
