package githubapp_test

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/githubtest"
)

const deliveriesClientID = "Iv1.deliveries"

func newDeliveriesClient(t *testing.T) (*githubapp.Client, *githubtest.Webhook) {
	t.Helper()
	key, pemText := githubtest.Key(t)
	webhook := githubtest.NewWebhook(t, &key.PublicKey, deliveriesClientID, nil)
	client, err := githubapp.New(&auth.AppConfig{ClientID: deliveriesClientID, PEM: pemText}, webhook.URL())
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	return client, webhook
}

// A page holds every attempt whatever its status, newest first, and names the link of the page
// after it, which reads the next hundred; the last page names none.
func TestDeliveryPageReadsOnePageNewestFirstAndTheLinkOfTheNext(t *testing.T) {
	client, webhook := newDeliveriesClient(t)
	base := time.Date(2026, 9, 26, 4, 0, 0, 0, time.UTC)
	for i := range 250 {
		code := http.StatusOK
		if i%2 == 1 {
			code = http.StatusServiceUnavailable
		}
		webhook.Record(githubtest.Attempt{GUID: fmt.Sprintf("guid-%04d", i), Event: "check_run"}, "created", 42, code, base.Add(time.Duration(i)*time.Second))
	}

	var ids []int64
	var sizes []int
	link := ""
	for {
		page, err := client.DeliveryPage(context.Background(), "", link)
		if err != nil {
			t.Fatalf("delivery page %q: %v", link, err)
		}
		sizes = append(sizes, len(page.Attempts))
		for i, delivery := range page.Attempts {
			ids = append(ids, delivery.ID)
			wantStatus := "OK"
			if delivery.StatusCode != http.StatusOK {
				wantStatus = "Invalid HTTP Response: 503"
			}
			if delivery.Status != wantStatus || delivery.Event != "check_run" || delivery.Action != "created" || delivery.RepositoryID != 42 {
				t.Fatalf("delivery %d decoded as %+v", i, delivery)
			}
		}
		if page.Next == "" {
			break
		}
		link = page.Next
	}

	var want []int64
	log := webhook.Log()
	for i := len(log) - 1; i >= 0; i-- {
		want = append(want, log[i].ID)
	}
	if !slices.Equal(sizes, []int{100, 100, 50}) || !slices.Equal(ids, want) {
		t.Fatalf("read pages of %v attempts, want 100, 100 and 50, every attempt newest first", sizes)
	}
	if webhook.Listings() != 3 {
		t.Fatalf("the pages cost %d listing requests, want 3", webhook.Listings())
	}
}

// A listing of status asks GitHub for the attempts of that status alone (its status query
// parameter), and the link of the next page keeps the filter, so every page of it is the same
// listing: here 250 attempts alternate OK and 503, with one 404 and one that got no HTTP answer
// (status code 0), and the failure listing reads 126 failed attempts in two pages, the 0 in
// neither, and the success listing 125 OK ones.
func TestADeliveryPageOfAStatusListsThatStatusAloneOnEveryPage(t *testing.T) {
	client, webhook := newDeliveriesClient(t)
	base := time.Date(2026, 9, 26, 4, 0, 0, 0, time.UTC)
	for i := range 250 {
		code := http.StatusOK
		if i%2 == 1 {
			code = http.StatusServiceUnavailable
		}
		webhook.Record(githubtest.Attempt{GUID: fmt.Sprintf("guid-%04d", i), Event: "check_run"}, "created", 42, code, base.Add(time.Duration(i)*time.Second))
	}
	webhook.Record(githubtest.Attempt{GUID: "guid-not-found", Event: "check_run"}, "created", 42, http.StatusNotFound, base.Add(time.Hour))
	webhook.Record(githubtest.Attempt{GUID: "guid-no-answer", Event: "check_run"}, "created", 42, 0, base.Add(time.Hour))

	for _, listing := range []struct {
		status githubapp.DeliveryStatus
		sizes  []int
		within func(code int) bool
	}{
		{githubapp.Failures, []int{100, 26}, func(code int) bool { return code >= 400 && code <= 599 }},
		{githubapp.Successes, []int{100, 25}, func(code int) bool { return code >= 200 && code <= 399 }},
	} {
		var sizes []int
		link := ""
		for {
			page, err := client.DeliveryPage(context.Background(), listing.status, link)
			if err != nil {
				t.Fatalf("%s page %q: %v", listing.status, link, err)
			}
			sizes = append(sizes, len(page.Attempts))
			for _, delivery := range page.Attempts {
				if !listing.within(delivery.StatusCode) {
					t.Fatalf("the %s listing returned an attempt of status code %d", listing.status, delivery.StatusCode)
				}
			}
			if page.Next == "" {
				break
			}
			if !strings.Contains(page.Next, "status="+string(listing.status)) {
				t.Fatalf("the %s listing's next link %q names no status filter", listing.status, page.Next)
			}
			link = page.Next
		}
		if !slices.Equal(sizes, listing.sizes) {
			t.Fatalf("the %s listing read pages of %v attempts, want %v", listing.status, sizes, listing.sizes)
		}
	}
}

// A page link is read in its own listing: GitHub's cursor belongs to the listing that named it, so
// the link's status filter, or its lack of one, wins over the status the caller passes. A link a
// listing of every status named, as an older build's sweep keeps in its progress, reads every
// status even when the caller asks for failures: here 150 attempts alternate OK and 503, and the
// second page of the listing of every status, read with Failures, holds 50 attempts, 25 of them
// OK, and names no status filter.
func TestAPageLinkIsReadInItsOwnListing(t *testing.T) {
	client, webhook := newDeliveriesClient(t)
	base := time.Date(2026, 9, 26, 4, 0, 0, 0, time.UTC)
	for i := range 150 {
		code := http.StatusOK
		if i%2 == 1 {
			code = http.StatusServiceUnavailable
		}
		webhook.Record(githubtest.Attempt{GUID: fmt.Sprintf("guid-%04d", i), Event: "check_run"}, "created", 42, code, base.Add(time.Duration(i)*time.Second))
	}
	first, err := client.DeliveryPage(context.Background(), "", "")
	if err != nil {
		t.Fatalf("the first page of every status: %v", err)
	}
	if first.Next == "" || strings.Contains(first.Next, "status=") {
		t.Fatalf("the listing of every status named the next page %q, want a link with no status filter", first.Next)
	}
	second, err := client.DeliveryPage(context.Background(), githubapp.Failures, first.Next)
	if err != nil {
		t.Fatalf("the second page read with Failures: %v", err)
	}
	ok := 0
	for _, attempt := range second.Attempts {
		if attempt.StatusCode == http.StatusOK {
			ok++
		}
	}
	if len(second.Attempts) != 50 || ok != 25 {
		t.Fatalf("the link's page read %d attempts, %d of them OK, want 50 and 25: the link of a listing of every status is read in that listing", len(second.Attempts), ok)
	}
}

// A page link is read with the App's JWT, and a caller may have kept it since a page named it, so
// the client takes only a link to the deliveries listing at its own API origin that names a
// cursor: any other is refused, naming the link, before a request is sent. A link with no cursor
// would read the first page again. GitHub's refusal of a link it does read is a
// *githubapp.StatusError, which a caller tells from a failure of the network by its status.
func TestDeliveryPageFollowsOnlyALinkToTheListingAtItsOwnOrigin(t *testing.T) {
	client, webhook := newDeliveriesClient(t)
	for _, link := range []string{
		"https://api.github.invalid/app/hook/deliveries?per_page=100&cursor=v1_1",
		webhook.URL() + "/repos/acme/web/hooks/7/deliveries?per_page=100&cursor=v1_1",
		webhook.URL() + "/app/hook/deliveries/5/attempts",
		"::not a link",
		webhook.URL() + "/app/hook/deliveries?per_page=100",
		webhook.URL() + "/app/hook/deliveries?per_page=100&cursor=v1_1&status=pending",
	} {
		if _, err := client.DeliveryPage(context.Background(), "", link); !errors.Is(err, githubapp.ErrPageLink) {
			t.Errorf("delivery page %q: got %v, want ErrPageLink", link, err)
		}
	}
	if got := webhook.Listings(); got != 0 {
		t.Fatalf("the refused links sent %d listing requests, want none", got)
	}

	webhook.FailListingAfter(0, http.StatusUnprocessableEntity)
	_, err := client.DeliveryPage(context.Background(), "", webhook.URL()+"/app/hook/deliveries?per_page=100&cursor=v1_1")
	var refused *githubapp.StatusError
	if !errors.As(err, &refused) || refused.Status != http.StatusUnprocessableEntity {
		t.Fatalf("a link GitHub answered 422: got %v, want a *githubapp.StatusError of status 422", err)
	}
}

// A redelivery request answered 202 succeeds; any other status is an error naming it.
func TestRedeliverRequestsTheAttemptAndReportsARefusal(t *testing.T) {
	client, webhook := newDeliveriesClient(t)
	now := time.Now()
	accepted := webhook.Record(githubtest.Attempt{GUID: "guid-accepted", Event: "pull_request_review"}, "submitted", 7, http.StatusServiceUnavailable, now)
	refused := webhook.Record(githubtest.Attempt{GUID: "guid-refused", Event: "pull_request_review"}, "submitted", 7, http.StatusServiceUnavailable, now)
	webhook.Refuse(refused.ID, http.StatusUnprocessableEntity)

	if err := client.Redeliver(context.Background(), accepted.ID); err != nil {
		t.Fatalf("redeliver an accepted attempt: %v", err)
	}
	err := client.Redeliver(context.Background(), refused.ID)
	if err == nil || !strings.Contains(err.Error(), "422") {
		t.Fatalf("redeliver a refused attempt: got %v, want an error naming 422", err)
	}
	if got, want := webhook.Requests(), []int64{accepted.ID, refused.ID}; !slices.Equal(got, want) {
		t.Fatalf("redelivery requests %v, want %v", got, want)
	}
}

// A client with no App key cannot sign the JWT these endpoints require.
func TestDeliveriesWithoutAnAppKeyAreErrNoAppKey(t *testing.T) {
	var client *githubapp.Client
	if _, err := client.DeliveryPage(context.Background(), "", ""); !errors.Is(err, githubapp.ErrNoAppKey) {
		t.Fatalf("list without a key: got %v, want ErrNoAppKey", err)
	}
	if err := client.Redeliver(context.Background(), 1); !errors.Is(err, githubapp.ErrNoAppKey) {
		t.Fatalf("redeliver without a key: got %v, want ErrNoAppKey", err)
	}
}

// A GraphQL answer is a rate limit by GitHub's own envelope and headers, and by nothing a
// repository's own data can carry. GitHub's data is the names people give their check runs and
// their pull requests: a 200 whose data holds "secondary rate limit" is a page of a repository
// that has a check of that name, and a pass that read it as a limit would stop at that page
// every pass, never move its cursor past it, and leave every head behind it unreconciled. The
// same wording in an `errors` entry is GitHub speaking, and is the limit.
//
// Which of GitHub's two limits an answer is decides the scope it is recorded under
// (Client.GraphQL), so each case says that too: a spent GraphQL budget is primary, and the
// limits GitHub shares between REST and GraphQL are secondary.
func TestGraphQLRateLimitReadsTheEnvelopeAndNeverTheData(t *testing.T) {
	dataNamed := func(name string) string {
		return `{"data":{"repository":{"pullRequests":{"nodes":[{"number":7,"commits":{"nodes":[{"commit":` +
			`{"oid":"abc","checkSuites":{"pageInfo":{"hasNextPage":false},"nodes":[{"databaseId":1,"checkRuns":` +
			`{"pageInfo":{"hasNextPage":false},"nodes":[{"databaseId":2,"name":` + name + `}]}}]}}}]}}]}}}}`
	}
	// The reset is whole seconds, and the reading judges it against the moment it is read at, which
	// the row fixes a quarter of a second past a whole second (GraphQLRateLimitAt): a reset case's
	// wait is the reset less that moment, to the nanosecond.
	now := time.Date(2026, 11, 14, 12, 0, 0, 250_000_000, time.UTC)
	resetAt := time.Unix(now.Add(90*time.Second).Unix(), 0)
	reset := strconv.FormatInt(resetAt.Unix(), 10)
	fromReset := resetAt.Sub(now)
	cases := []struct {
		name      string
		status    int
		header    http.Header
		body      string
		limited   bool
		secondary bool
		// wait is the limit's wait: GitHub's own, or for a case read from the reset (fromReset)
		// the reset less the moment the row reads it at.
		wait time.Duration
	}{{
		name:   "a check run named for the limit is a repository's data",
		status: http.StatusOK,
		body:   dataNamed(`"You have exceeded a secondary rate limit"`),
	}, {
		name:   "a check run named for the error type is a repository's data",
		status: http.StatusOK,
		body:   dataNamed(`"RATE_LIMITED"`),
	}, {
		name:   "a good answer",
		status: http.StatusOK,
		body:   dataNamed(`"ci-ok"`),
	}, {
		name:      "the secondary wording in an errors entry",
		status:    http.StatusOK,
		body:      `{"data":null,"errors":[{"message":"You have exceeded a secondary rate limit. Please wait a few minutes before you try again."}]}`,
		limited:   true,
		secondary: true,
		wait:      time.Minute,
	}, {
		name:    "an errors entry of type RATE_LIMITED",
		status:  http.StatusOK,
		header:  http.Header{"X-Ratelimit-Remaining": {"0"}, "X-Ratelimit-Reset": {reset}},
		body:    `{"data":null,"errors":[{"type":"RATE_LIMITED","message":"API rate limit exceeded for installation"}]}`,
		limited: true,
		wait:    fromReset,
	}, {
		name:    "the request that spent the last point",
		status:  http.StatusOK,
		header:  http.Header{"X-Ratelimit-Remaining": {"0"}, "X-Ratelimit-Reset": {reset}},
		body:    dataNamed(`"ci-ok"`),
		limited: true,
		wait:    fromReset,
	}, {
		name:      "a retry-after at 200",
		status:    http.StatusOK,
		header:    http.Header{"Retry-After": {"60"}},
		body:      dataNamed(`"ci-ok"`),
		limited:   true,
		secondary: true,
		wait:      time.Minute,
	}, {
		name:    "a 403 with no requests remaining",
		status:  http.StatusForbidden,
		header:  http.Header{"X-Ratelimit-Remaining": {"0"}, "X-Ratelimit-Reset": {reset}},
		body:    `{"data":null,"errors":[{"type":"RATE_LIMITED","message":"API rate limit exceeded for installation"}]}`,
		limited: true,
		wait:    fromReset,
	}, {
		name:      "a 403 with the secondary wording alone",
		status:    http.StatusForbidden,
		body:      `{"data":null,"errors":[{"message":"You have exceeded a secondary rate limit"}]}`,
		limited:   true,
		secondary: true,
		wait:      time.Minute,
	}, {
		// GitHub answers a secondary limit at 403 with its REST-shaped body, whose top-level
		// message carries the wording and whose `errors` carry nothing, and its documentation
		// says the retry-after may be absent. Read as the installation's spent GraphQL budget,
		// which holds only that installation's queries, such an answer would leave the
		// installation's REST reads going inside a limit GitHub shares with them, which is what
		// it warns may get an integration banned.
		name:      "a 403 whose body's own message carries the wording, with no retry-after",
		status:    http.StatusForbidden,
		body:      `{"message":"You have exceeded a secondary rate limit. Please wait a few minutes before you try again.","documentation_url":"https://docs.github.com/rest/overview/rate-limits-for-the-rest-api"}`,
		limited:   true,
		secondary: true,
		wait:      time.Minute,
	}, {
		name:      "a 403 with a retry-after",
		status:    http.StatusForbidden,
		header:    http.Header{"Retry-After": {"30"}},
		body:      `{"message":"You have exceeded a secondary rate limit"}`,
		limited:   true,
		secondary: true,
		wait:      30 * time.Second,
	}, {
		name:   "a 403 refusing the query",
		status: http.StatusForbidden,
		body:   `{"data":null,"errors":[{"type":"FORBIDDEN","message":"Resource not accessible by integration"}]}`,
	}, {
		name:      "a 429",
		status:    http.StatusTooManyRequests,
		header:    http.Header{"Retry-After": {"60"}},
		body:      `{"message":"You have exceeded a secondary rate limit"}`,
		limited:   true,
		secondary: true,
		wait:      time.Minute,
	}, {
		// The three answers below are limits githubrate.ClassifyLimit reads as secondary, as the
		// counter does, so a reading of its own here would record them under another scope.
		name:      "a 403 naming an abuse detection mechanism, with requests left",
		status:    http.StatusForbidden,
		header:    http.Header{"X-Ratelimit-Remaining": {"4999"}},
		body:      `{"message":"You have triggered an abuse detection mechanism. Please wait a few minutes before you try again."}`,
		limited:   true,
		secondary: true,
		wait:      time.Minute,
	}, {
		name:      "a 403 with the hyphenated secondary wording, with requests left",
		status:    http.StatusForbidden,
		header:    http.Header{"X-Ratelimit-Remaining": {"4999"}},
		body:      `{"message":"You have exceeded a secondary rate-limit."}`,
		limited:   true,
		secondary: true,
		wait:      time.Minute,
	}, {
		name:      "a 403 naming a rate limit, with requests left",
		status:    http.StatusForbidden,
		header:    http.Header{"X-Ratelimit-Remaining": {"4999"}},
		body:      `{"message":"API rate limit exceeded for installation ID 1."}`,
		limited:   true,
		secondary: true,
		wait:      time.Minute,
	}, {
		// GitHub's secondary wording outranks a RATE_LIMITED entry beside it, as it does in the
		// classifier and in the same body at 200.
		name:      "a 403 with a RATE_LIMITED entry and the secondary wording",
		status:    http.StatusForbidden,
		body:      `{"data":null,"errors":[{"type":"RATE_LIMITED","message":"API rate limit exceeded for installation"},{"message":"You have exceeded a secondary rate limit"}]}`,
		limited:   true,
		secondary: true,
		wait:      time.Minute,
	}, {
		// The classifier reads this body as a secondary limit, since requests remain; the entry
		// says the GraphQL budget is spent, which only the GraphQL reader can read.
		name:    "a 403 whose only entry is RATE_LIMITED, with requests left",
		status:  http.StatusForbidden,
		header:  http.Header{"X-Ratelimit-Remaining": {"4999"}},
		body:    `{"data":null,"errors":[{"type":"RATE_LIMITED","message":"API rate limit exceeded for installation"}]}`,
		limited: true,
		wait:    time.Minute,
	}, {
		// The envelope reader takes GitHub's wording through githubrate.NamesSecondaryLimit, so each
		// phrase of it counts where the classifier reads nothing, at 200, and above a RATE_LIMITED
		// entry at 403.
		name:      "a 200 whose errors entry names an abuse detection mechanism",
		status:    http.StatusOK,
		body:      `{"data":null,"errors":[{"message":"You have triggered an abuse detection mechanism. Please wait a few minutes before you try again."}]}`,
		limited:   true,
		secondary: true,
		wait:      time.Minute,
	}, {
		name:      "a 403 with a RATE_LIMITED entry and the hyphenated secondary wording",
		status:    http.StatusForbidden,
		body:      `{"data":null,"errors":[{"type":"RATE_LIMITED","message":"API rate limit exceeded for installation"},{"message":"You have exceeded a secondary rate-limit"}]}`,
		limited:   true,
		secondary: true,
		wait:      time.Minute,
	}}
	for _, want := range cases {
		t.Run(want.name, func(t *testing.T) {
			header := want.header
			if header == nil {
				header = http.Header{}
			}
			limited, secondary := githubapp.GraphQLRateLimitAt(want.status, header, []byte(want.body), now)
			if (limited != nil) != want.limited {
				t.Fatalf("the answer read as limited = %v (%v), want %v", limited != nil, limited, want.limited)
			}
			// GraphQLRateLimit is the same reading at time.Now, so it reads the answer as the
			// reading at the row's moment does, whatever wait it asks for.
			if wrapped, wrappedSecondary := githubapp.GraphQLRateLimit(want.status, header, []byte(want.body)); (wrapped != nil) != (limited != nil) || wrappedSecondary != secondary {
				t.Errorf("GraphQLRateLimit read the answer as limited = %v and secondary = %v, want %v and %v, as the reading at the row's moment does", wrapped != nil, wrappedSecondary, limited != nil, secondary)
			}
			if limited == nil {
				return
			}
			if secondary != want.secondary {
				t.Errorf("the limit read as secondary = %v, want %v: the scope it is recorded under is which of the two it is", secondary, want.secondary)
			}
			if limited.Wait != want.wait {
				t.Errorf("the limit asks for %s, want %s: GitHub's own, or the reset %s less the moment %s it is read at", limited.Wait, want.wait, resetAt, now)
			}
		})
	}
}

// The text of an answer its reader takes as a failure carries GitHub's body at every status but a
// 2xx, where it ends at the status: a 2xx body is the data the request asked for -- a token the
// mint answers 200 rather than 201 with, a private repository's pull requests -- and a loop notes
// the text as the cause GET /healthz serves with no credential. StatusError's text is StatusText's.
// A refusal keeps its body, and an answer with no body ends at the status at any status.
func TestTheTextOfA2xxAnswerLeavesItsBodyOut(t *testing.T) {
	const marker = "ghs_an-installation-token-4324"
	data := `{"token":"` + marker + `","expires_at":"2026-11-18T06:00:00Z"}`
	rows := []struct {
		name string
		text string
		want string
	}{
		{name: "StatusText of a 200 with data", text: githubapp.StatusText(http.StatusOK, data), want: "status 200"},
		{name: "StatusText of a 201 with data, as bytes", text: githubapp.StatusText(http.StatusCreated, []byte(data)), want: "status 201"},
		{name: "StatusText of a 204 with a body", text: githubapp.StatusText(http.StatusNoContent, data), want: "status 204"},
		{name: "StatusError of a 200 with data", text: (&githubapp.StatusError{Status: http.StatusOK, Body: data}).Error(), want: "status 200"},
		{name: "StatusError of a 202 with data", text: (&githubapp.StatusError{Status: http.StatusAccepted, Body: data}).Error(), want: "status 202"},
		{name: "StatusText of a refusal", text: githubapp.StatusText(http.StatusNotFound, `{"message":"Not Found"}`), want: `status 404: {"message":"Not Found"}`},
		{name: "StatusError of a failure", text: (&githubapp.StatusError{Status: http.StatusInternalServerError, Body: `{"message":"Server Error"}`}).Error(), want: `status 500: {"message":"Server Error"}`},
		{name: "StatusText of a refusal with no body", text: githubapp.StatusText(http.StatusConflict, ""), want: "status 409"},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			if row.text != row.want || strings.Contains(row.text, marker) {
				t.Fatalf("the text reads %q, want %q, which carries no 2xx answer's data", row.text, row.want)
			}
		})
	}
}

// GitHub's stated waits keep their full duration. Counts beyond time.Duration saturate,
// and a negative Retry-After or an already-passed reset needs no further wait.
func TestRateLimitKeepsEveryWaitGitHubNames(t *testing.T) {
	const rowsToDrive = 7
	// GitHub sends the reset in whole seconds. The wait subtracts the client's time,
	// fixed here a quarter of a second past a whole second, to the nanosecond.
	now := time.Date(2026, 11, 14, 12, 0, 0, 250_000_000, time.UTC)
	exhausted := func(reset string) http.Header {
		return http.Header{"X-Ratelimit-Remaining": {"0"}, "X-Ratelimit-Reset": {reset}}
	}
	resetAt := time.Unix(now.Add(90*time.Second).Unix(), 0)
	rows := []struct {
		name   string
		header http.Header
		want   time.Duration
	}{
		{"a Retry-After of 9999999999 seconds", http.Header{"Retry-After": {"9999999999"}}, time.Duration(math.MaxInt64)},
		{"an X-RateLimit-Reset of math.MaxInt64 with no requests left", exhausted(strconv.FormatInt(math.MaxInt64, 10)), time.Duration(math.MaxInt64)},
		{"a Retry-After of two hours", http.Header{"Retry-After": {"7200"}}, 2 * time.Hour},
		{"a negative Retry-After", http.Header{"Retry-After": {"-30"}}, 0},
		{"an X-RateLimit-Reset an hour past with no requests left", exhausted(strconv.FormatInt(now.Add(-time.Hour).Unix(), 10)), 0},
		{"a Retry-After of 30 seconds", http.Header{"Retry-After": {"30"}}, 30 * time.Second},
		{"an X-RateLimit-Reset 90 seconds out with no requests left", exhausted(strconv.FormatInt(resetAt.Unix(), 10)), resetAt.Sub(now)},
	}
	driven := 0
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			driven++
			limited := githubapp.RateLimitAt(http.StatusTooManyRequests, row.header, nil, now)
			if limited == nil {
				t.Fatal("a 429 read as no rate limit")
			}
			// RateLimit is the same reading at time.Now, so it finds the limit the reading at the
			// row's moment finds, whatever wait it asks for.
			if githubapp.RateLimit(http.StatusTooManyRequests, row.header, nil) == nil {
				t.Error("RateLimit read the 429 as no rate limit, where the reading at the row's moment found one")
			}
			if limited.Wait != row.want {
				t.Errorf("the limit asks for %s, want %s", limited.Wait, row.want)
			}
		})
	}
	if driven < rowsToDrive {
		t.Fatalf("the table drove %d rows, want %d", driven, rowsToDrive)
	}
}
