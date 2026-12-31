//go:build testhooks

package access_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/cipherfake"
	"github.com/sjawhar/envoy/cipherwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

type credentialRequestPage struct {
	Items     []cipherwire.PendingEntry `json:"items"`
	Total     *int                      `json:"total"`
	Limit     int                       `json:"limit"`
	NextAfter *string                   `json:"next_after"`
}

func pendingRequests(approver string, pending, expired int) []cipherfake.PendingRow {
	made := time.Date(2026, time.December, 1, 12, 0, 0, 0, time.UTC)
	rows := make([]cipherfake.PendingRow, 0, pending+expired)
	for index := range pending + expired {
		state := "pending"
		if index >= pending {
			state = "expired"
		}
		rows = append(rows, cipherfake.PendingRow{Approver: approver, PendingEntry: cipherwire.PendingEntry{
			RecordID: fmt.Sprintf("record-%d", index), State: state, RequestedAt: made.Add(-time.Duration(index) * time.Minute),
		}})
	}
	return rows
}

func credentialRequestHandler(t *testing.T, broker http.Handler) http.Handler {
	t.Helper()
	server := httptest.NewServer(broker)
	testcleanup.Add(t, server.Close)
	return testserver.NewCredentialTestHandler(t, server.URL)
}

func TestCredentialRequestsAreReadPageByPageAndCountedApart(t *testing.T) {
	t.Parallel()
	broker := cipherfake.New()
	broker.SetPending(append(pendingRequests("alice", 4, 1), pendingRequests("bob", 1, 0)...)...)
	handler := credentialRequestHandler(t, broker)

	var pages [][]string
	target := "/api/v2/credential-requests?limit=2"
	for target != "" {
		require.Less(t, len(pages), 5, "the list never ends")
		response := apitest.WantStatus(t, target, apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, "alice"), http.StatusOK)
		page := apitest.DecodeBody[credentialRequestPage](t, response)
		require.Nil(t, page.Total)
		require.Equal(t, 2, page.Limit)
		ids := []string{}
		for _, item := range page.Items {
			ids = append(ids, item.RecordID)
		}
		pages = append(pages, ids)
		target = ""
		if page.NextAfter != nil {
			target = "/api/v2/credential-requests?after=" + *page.NextAfter + "&limit=2"
			require.Equal(t, "<"+target+`>; rel="next"`, response.Header().Get("Link"))
		} else {
			require.Empty(t, response.Header().Get("Link"))
		}
	}
	require.Equal(t, [][]string{{"record-0", "record-1"}, {"record-2", "record-3"}, {"record-4"}}, pages)

	count := "/api/v2/credential-requests/waiting-count"
	counted := apitest.WantStatus(t, count, apitest.DispatchRequest(t, handler, http.MethodGet, count, nil, "alice"), http.StatusOK)
	require.JSONEq(t, `{"count": 4, "oldest_requested_at": "2026-12-01T11:57:00Z"}`, counted.Body.String())
}

func TestAPlaceThatNoPageGaveIsRefusedUnderTheBrokersCode(t *testing.T) {
	t.Parallel()
	handler := credentialRequestHandler(t, cipherfake.New())
	target := "/api/v2/credential-requests?after=no-such-place"
	refused := apitest.WantStatus(t, target, apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, "alice"), http.StatusBadRequest)
	require.Contains(t, refused.Body.String(), `"code":"PAGE_INVALID"`)
}

// A broker from before pages answers every read with the whole list.
func TestABrokerThatKnowsNoPagesAnswersItsWholeList(t *testing.T) {
	t.Parallel()
	fake := cipherfake.New()
	fake.SetPending(pendingRequests("alice", 3, 0)...)
	handler := credentialRequestHandler(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		query := r.URL.Query()
		query.Del("limit")
		r.URL.RawQuery = query.Encode()
		fake.ServeHTTP(w, r)
	}))
	target := "/api/v2/credential-requests?limit=2"
	page := apitest.DecodeBody[credentialRequestPage](t, apitest.WantStatus(t, target, apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, "alice"), http.StatusOK))
	require.Len(t, page.Items, 3)
	require.Nil(t, page.NextAfter)
}
