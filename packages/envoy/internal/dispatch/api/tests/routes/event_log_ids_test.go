//go:build testhooks

package routes_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

func eventLogIDs(t *testing.T, response *httptest.ResponseRecorder) []int64 {
	t.Helper()
	if response.Code != http.StatusOK {
		t.Fatalf("GET /api/v2/events: status=%d body=%s", response.Code, response.Body.String())
	}
	var ids []int64
	for _, row := range apitest.DecodeBody[core.LogPageForTest[apitest.EventLogRow]](t, response).Items {
		ids = append(ids, row.ID)
	}
	return ids
}

func TestTheLogKeepsTheEventsThatIDsNamesAndLeavesOutAnUnknownOne(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	first := testserver.CreatePlainIssue(t, handler, "TEST")
	second := testserver.CreatePlainIssue(t, handler, "OTHER")
	eventOf := func(issue string) int64 {
		t.Helper()
		var id int64
		if err := database.Pool.QueryRow(t.Context(), `select min(id) from events where issue_key = $1`, issue).Scan(&id); err != nil {
			t.Fatalf("read the first event of %s: %v", issue, err)
		}
		return id
	}
	low, high := eventOf(first), eventOf(second)
	unknown := apitest.LastEventID(t, database) + 1000
	read := func(query string) []int64 {
		t.Helper()
		return eventLogIDs(t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/events"+query, nil, "alice"))
	}
	if got := read(fmt.Sprintf("?ids=%d,%d,%d", unknown, high, low)); !slices.Equal(got, []int64{low, high}) {
		t.Fatalf("ids=%d,%d,%d answered %v, want %v: the two written events in id order, and no unknown one", unknown, high, low, got, []int64{low, high})
	}
	if got := read(fmt.Sprintf("?ids=%d,%d&before=%d", low, high, high)); !slices.Equal(got, []int64{low}) {
		t.Fatalf("ids with before=%d answered %v, want only %d", high, got, low)
	}
	if got := read(fmt.Sprintf("?ids=%d", unknown)); len(got) != 0 {
		t.Fatalf("an unknown id answered %v, want no event", got)
	}
	over := make([]string, core.MaxEventIDsForTest+1)
	for index := range over {
		over[index] = fmt.Sprint(low)
	}
	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/events?ids="+strings.Join(over, ","), nil, "alice")
	apitest.RequireRefused(t, response, http.StatusBadRequest, apicode.CapExceeded.Name())
}

func TestAnIDsReadOfTheLogDoesNotWaitForAnOpenWrite(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Now())
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Clock: fake})
	first := testserver.CreatePlainIssue(t, handler, "TEST")
	second := testserver.CreatePlainIssue(t, handler, "OTHER")
	low, high, commitLow := apitest.AppendOutOfOrder(t, database, deps.Events, first, second)
	target := fmt.Sprintf("/api/v2/events?ids=%d,%d", low, high)
	answered := make(chan *httptest.ResponseRecorder, 1)
	started := time.Now()
	go func() { answered <- apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, "alice") }()
	select {
	case response := <-answered:
		if got := eventLogIDs(t, response); !slices.Equal(got, []int64{high}) {
			t.Fatalf("while event %d is still open, %s answered %v, want only the committed event %d", low, target, got, high)
		}
		t.Logf("%s answered event %d in %s while the write of event %d stayed open, with the clock stopped", target, high, time.Since(started), low)
	case <-time.After(10 * time.Second):
		t.Fatalf("%s gave no answer in 10 s while the write of event %d stayed open: an ids read waited on the log's horizon", target, low)
	}
	commitLow()
	if got := eventLogIDs(t, apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, "alice")); !slices.Equal(got, []int64{low, high}) {
		t.Fatalf("after event %d committed, %s answered %v, want both", low, target, got)
	}
}
