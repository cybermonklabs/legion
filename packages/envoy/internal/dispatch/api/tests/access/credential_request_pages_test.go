//go:build testhooks

package access_test

import (
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/cipherfake"
	"github.com/sjawhar/envoy/cipherwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/brokercall"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

const myCredentialRequestsPath = "/api/v2/me/credential-requests"

type myCredentialRequests struct {
	Items []cipherwire.PendingEntry `json:"items"`
	Total *int                      `json:"total"`
	Next  *string                   `json:"next"`
}

func (page myCredentialRequests) ids() []string {
	ids := []string{}
	for _, item := range page.Items {
		ids = append(ids, item.RecordID)
	}
	return ids
}

func pendingRequests(approver string, states ...string) []cipherfake.PendingRow {
	made := time.Date(2026, time.December, 1, 12, 0, 0, 0, time.UTC)
	rows := make([]cipherfake.PendingRow, 0, len(states))
	for index, state := range states {
		rows = append(rows, cipherfake.PendingRow{Approver: approver, PendingEntry: cipherwire.PendingEntry{
			RecordID: fmt.Sprintf("%s-%d", approver, index), State: state, RequestedAt: made.Add(-time.Duration(index) * time.Minute),
		}})
	}
	return rows
}

type countedBroker struct {
	*cipherfake.Broker
	mu   sync.Mutex
	sent []string
}

func (b *countedBroker) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	b.mu.Lock()
	b.sent = append(b.sent, r.Method+" "+r.URL.Path)
	b.mu.Unlock()
	b.Broker.ServeHTTP(w, r)
}

func (b *countedBroker) calls() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	sent := b.sent
	b.sent = nil
	return sent
}

func credentialRequestHandler(t *testing.T, broker http.Handler) http.Handler {
	t.Helper()
	server := httptest.NewServer(broker)
	testcleanup.Add(t, server.Close)
	return testserver.NewCredentialTestHandler(t, server.URL)
}

func credentialRequestRig(t *testing.T, rows ...cipherfake.PendingRow) (*countedBroker, http.Handler) {
	t.Helper()
	broker := &countedBroker{Broker: cipherfake.New()}
	broker.SetPending(rows...)
	return broker, credentialRequestHandler(t, broker)
}

func readMyCredentialRequests(t *testing.T, handler http.Handler, target, login string) myCredentialRequests {
	t.Helper()
	response := apitest.WantStatus(t, target, apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, login), http.StatusOK)
	members := apitest.DecodeBody[map[string]any](t, response)
	require.Equal(t, []string{"items", "next", "total"}, slices.Sorted(maps.Keys(members)))
	require.NotNil(t, members["items"])
	return apitest.DecodeBody[myCredentialRequests](t, response)
}

func walkMyCredentialRequests(t *testing.T, broker *countedBroker, handler http.Handler, query, login string) [][]string {
	t.Helper()
	asked, err := url.ParseQuery(query)
	require.NoError(t, err)
	var pages [][]string
	broker.calls()
	for target := myCredentialRequestsPath + "?" + query; ; {
		require.Less(t, len(pages), 10, "the list never ends")
		page := readMyCredentialRequests(t, handler, target, login)
		require.Equal(t, []string{"GET /v1/pending"}, broker.calls(), "a page is one call to the broker")
		require.Nil(t, page.Total)
		pages = append(pages, page.ids())
		if page.Next == nil {
			return pages
		}
		target = *page.Next
		next, err := url.Parse(target)
		require.NoError(t, err)
		kept := next.Query()
		require.NotEmpty(t, kept.Get("page_token"))
		kept.Del("page_token")
		require.Equal(t, asked, kept)
		require.Equal(t, myCredentialRequestsPath, next.Path)
	}
}

func TestMyCredentialRequestsAreReadPageByPage(t *testing.T) {
	t.Parallel()
	broker, handler := credentialRequestRig(t, append(
		pendingRequests("alice", "pending", "expired", "pending", "pending", "expired"), pendingRequests("bob", "pending", "expired")...)...)
	for query, want := range map[string][][]string{
		"limit=2":                                 {{"alice-0", "alice-1"}, {"alice-2", "alice-3"}, {"alice-4"}},
		"limit=2&sort=-requested_at":              {{"alice-0", "alice-1"}, {"alice-2", "alice-3"}, {"alice-4"}},
		"limit=2&sort=requested_at":               {{"alice-4", "alice-3"}, {"alice-2", "alice-1"}, {"alice-0"}},
		"limit=2&state=pending":                   {{"alice-0", "alice-2"}, {"alice-3"}},
		"limit=2&state=expired":                   {{"alice-1", "alice-4"}},
		"limit=1&sort=requested_at&state=expired": {{"alice-4"}, {"alice-1"}},
		"limit=200":                               {{"alice-0", "alice-1", "alice-2", "alice-3", "alice-4"}},
	} {
		require.Equal(t, want, walkMyCredentialRequests(t, broker, handler, query, "alice"), query)
	}
	require.Equal(t, []string{"alice-3"},
		readMyCredentialRequests(t, handler, myCredentialRequestsPath+"?state=pending&sort=requested_at&limit=1", "alice").ids(), "the oldest pending request")
}

func TestAPageWithNoRequestToShowIsTheLast(t *testing.T) {
	t.Parallel()
	rows := pendingRequests(cipherfake.Anyone, "pending", "pending", "pending")
	for index := range rows {
		rows[index].Operator = "bob"
	}
	broker, handler := credentialRequestRig(t, rows...)
	require.Equal(t, [][]string{{}}, walkMyCredentialRequests(t, broker, handler, "limit=2", "alice"))
}

func TestMyCredentialRequestsAreCountedByOneCall(t *testing.T) {
	t.Parallel()
	broker, handler := credentialRequestRig(t, append(
		pendingRequests("alice", "pending", "expired", "pending", "pending", "expired"), pendingRequests("bob", "pending", "expired")...)...)
	for query, want := range map[string]int{"limit=0": 5, "limit=0&state=pending": 3, "limit=0&state=expired": 2} {
		broker.calls()
		target := myCredentialRequestsPath + "?" + query
		counted := apitest.WantStatus(t, target, apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, "alice"), http.StatusOK)
		require.JSONEq(t, fmt.Sprintf(`{"items": [], "total": %d, "next": null}`, want), counted.Body.String(), query)
		require.Equal(t, []string{"GET /v1/pending/count"}, broker.calls(), query)
	}
}

func TestMyCredentialRequestsHoldNoneThatTheBrokerHidesFromTheCaller(t *testing.T) {
	t.Parallel()
	rows := pendingRequests(cipherfake.Anyone, "pending", "pending", "pending", "expired", "pending")
	for index, operator := range []string{"alice", "bob", "bob", "bob", "alice"} {
		rows[index].Operator, rows[index].RecordID = operator, fmt.Sprintf("%s-%d", operator, index)
	}
	broker, handler := credentialRequestRig(t, rows...)
	for login, want := range map[string][]string{"alice": {"alice-0", "alice-4"}, "bob": {"bob-1", "bob-2", "bob-3"}} {
		require.Equal(t, want, slices.Concat(walkMyCredentialRequests(t, broker, handler, "limit=2", login)...))
		counted := readMyCredentialRequests(t, handler, myCredentialRequestsPath+"?limit=0", login)
		require.Equal(t, len(want), *counted.Total)
	}
}

func TestAPageTokenThatNoPageAnsweredIsRefused(t *testing.T) {
	t.Parallel()
	broker, handler := credentialRequestRig(t, pendingRequests("alice", "pending")...)
	for token, calls := range map[string][]string{"no-such-place": {"GET /v1/pending"}, "": nil} {
		broker.calls()
		target := myCredentialRequestsPath + "?page_token=" + token
		refused := apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
		apitest.RequireRefused(t, refused, http.StatusBadRequest, apicode.PageTokenInvalid.Name())
		require.Equal(t, brokercall.FixedMessages[apicode.PageTokenInvalid], apitest.DecodeBody[apitest.RefusalAnswer](t, refused).Error)
		require.Equal(t, calls, broker.calls(), "page_token=%q", token)
	}
}

func TestAMisspeltPageOfMyCredentialRequestsReachesNoBroker(t *testing.T) {
	t.Parallel()
	broker, handler := credentialRequestRig(t)
	broker.calls()
	for _, query := range []string{"limit=201", "limit=-1", "state=approved", "sort=record_id"} {
		apitest.RequireRefused(t, apitest.DispatchRequest(t, handler, http.MethodGet, myCredentialRequestsPath+"?"+query, nil, "alice"),
			http.StatusBadRequest, apicode.InvalidInput.Name())
	}
	require.Empty(t, broker.calls())
}

func TestMyCredentialRequestsAreAskedForInTheCallersCanonicalLogin(t *testing.T) {
	t.Parallel()
	rig := apitest.NewFakeBrokerRig(t)
	handler := testserver.NewCredentialTestHandler(t, rig.Server.URL)
	for query, want := range map[string]string{
		"":         "approver=alice&limit=50&state=pending&state=expired",
		"?limit=0": "approver=alice&state=pending&state=expired",
	} {
		target := myCredentialRequestsPath + query
		apitest.WantStatus(t, target, apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, "Alice"), http.StatusOK)
		require.Equal(t, want, rig.LastQuery, target)
	}
}

func TestAMemberThatTheBrokerAddsReachesNoCaller(t *testing.T) {
	t.Parallel()
	handler := credentialRequestHandler(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"pending": [{"record_id": "r1", "state": "pending", "requested_at": "2026-12-01T12:00:00Z", "added": "private"}], "added": "private"}`))
	}))
	listed := apitest.DispatchRequest(t, handler, http.MethodGet, myCredentialRequestsPath, nil, "alice")
	page := apitest.DecodeBody[myCredentialRequests](t, apitest.WantStatus(t, "the list", listed, http.StatusOK))
	require.Equal(t, []string{"r1"}, page.ids())
	require.NotContains(t, listed.Body.String(), "added")
}

// A release of the broker from before the pages ignores a page's limit and its order, and has no count.
func TestABrokerThatKnowsNoPagesAnswersItsWholeList(t *testing.T) {
	t.Parallel()
	fake := cipherfake.New()
	fake.SetPending(pendingRequests("alice", "pending", "expired", "pending")...)
	handler := credentialRequestHandler(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/pending/count" {
			http.NotFound(w, r)
			return
		}
		query := r.URL.Query()
		query.Del("limit")
		query.Del("sort")
		r.URL.RawQuery = query.Encode()
		fake.ServeHTTP(w, r)
	}))
	for query, want := range map[string][]string{
		"limit=2":                   {"alice-0", "alice-1", "alice-2"},
		"limit=2&sort=requested_at": {"alice-2", "alice-1", "alice-0"},
		"limit=2&state=pending":     {"alice-0", "alice-2"},
	} {
		page := readMyCredentialRequests(t, handler, myCredentialRequestsPath+"?"+query, "alice")
		require.Equal(t, want, page.ids(), query)
		require.Nil(t, page.Next, query)
	}
	for query, want := range map[string]int{"limit=0": 3, "limit=0&state=pending": 2, "limit=0&state=expired": 1} {
		page := readMyCredentialRequests(t, handler, myCredentialRequestsPath+"?"+query, "alice")
		require.Equal(t, &want, page.Total, query)
		require.Empty(t, page.Items, query)
	}
}

func TestARequestWithNoStateOfAnOlderBrokerIsPendingAndOrdered(t *testing.T) {
	t.Parallel()
	handler := credentialRequestHandler(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/pending/count" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(`{"pending": [
			{"record_id": "r2", "requested_at": "2026-12-01T12:00:00Z"},
			{"record_id": "r3", "state": "expired", "requested_at": "2026-12-01T12:00:00Z"},
			{"record_id": "r1", "state": "pending", "requested_at": "2026-12-01T12:00:00Z"}]}`))
	}))
	for query, want := range map[string][]string{"": {"r3", "r2", "r1"}, "?sort=requested_at": {"r1", "r2", "r3"}} {
		require.Equal(t, want, readMyCredentialRequests(t, handler, myCredentialRequestsPath+query, "alice").ids(), "requests of one moment stand by their id: %q", query)
	}
	for query, want := range map[string]int{"?limit=0": 3, "?limit=0&state=pending": 2, "?limit=0&state=expired": 1} {
		require.Equal(t, &want, readMyCredentialRequests(t, handler, myCredentialRequestsPath+query, "alice").Total, query)
	}
}

func TestACountThatTheBrokerRefusesIsNotReadFromTheList(t *testing.T) {
	t.Parallel()
	handler := credentialRequestHandler(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/pending/count" {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"code": "NO_SUCH_APPROVER", "error": "no such approver"}`))
			return
		}
		_, _ = w.Write([]byte(`{"pending": []}`))
	}))
	apitest.RequireRefused(t, apitest.DispatchRequest(t, handler, http.MethodGet, myCredentialRequestsPath+"?limit=0", nil, "alice"),
		http.StatusBadGateway, apicode.AgentSecretsRefusalUndeclared.Name())
}
