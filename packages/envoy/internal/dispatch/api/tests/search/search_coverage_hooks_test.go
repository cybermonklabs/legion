//go:build testhooks

package search_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/embedqueue"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// The route answers a coverage read Postgres ended at its bound 503 SEARCH_COVERAGE_TIMEOUT,
// naming that bound, and frees what it held: the pool's connection is back and the statement no
// longer runs in the database. The bound is shortened to 100 ms
// (embedqueue.ShortenCoverageBoundForTest), and search_coverage_counts, the base rows the read
// sums, is locked in another connection, so the read waits however fast it would run, and the
// bound is what ends it: the answer's code, which the route gives a statement Postgres ended at
// its statement_timeout alone, says so.
//
// The freed state is read from pg_stat_activity: the backends of this test's database that
// another backend blocks (pg_blocking_pids), but for the reader's own. The lock's holder, idle in
// its transaction, blocks and is not blocked, and nothing but a reader of search_coverage_counts
// waits on it, so the count is 0 once the bound has ended the coverage read. The control that a
// count of 0 means the statement ended, and not that the read cannot see it, is a statement of the
// test's own: it reads search_coverage_counts behind the same lock, on no bound at all, and the
// read must count it as blocked before the test cancels it. The control has no clock of its own,
// so no wait for it races the product's bound.
//
//nolint:paralleltest // it shortens embedqueue's coverage statement timeout for the whole process (embedqueue.ShortenCoverageBoundForTest).
func TestSearchCoverageRefusesAtItsBound(t *testing.T) {
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Embedder: &apitest.FakeEmbedder{}})
	ctx := context.Background()
	const bound = 100 * time.Millisecond
	testcleanup.Add(t, embedqueue.ShortenCoverageBoundForTest(bound))
	apitest.HoldLock(t, database, "lock table search_coverage_counts in access exclusive mode")
	blocked := func() int {
		t.Helper()
		var count int
		if err := database.Pool.QueryRow(ctx, `
			select count(*) from pg_stat_activity
			where pid <> pg_backend_pid() and cardinality(pg_blocking_pids(pid)) > 0
			  and datname = current_database()`).Scan(&count); err != nil {
			t.Fatalf("read pg_stat_activity: %v", err)
		}
		return count
	}
	if count := blocked(); count != 0 {
		t.Fatalf("%d backends of the test's database wait on a lock before the request, want none", count)
	}
	acquired := database.Pool.Stat().AcquiredConns()

	control, cancelControl := context.WithCancel(ctx)
	controlEnded := make(chan error, 1)
	go func() {
		_, err := database.Pool.Exec(control, `select count(*) from search_coverage_counts`)
		controlEnded <- err
	}()
	testwait.Until(t, "pg_stat_activity to show the control's own read of search_coverage_counts blocked by the lock (the backends blocked)", func() (int, bool) {
		count := blocked()
		return count, count == 1
	})
	cancelControl()
	if err := testwait.Receive(t, "the cancelled control statement to end", controlEnded); err == nil {
		t.Fatal("control: the read of search_coverage_counts behind the lock answered, want it ended by its cancel")
	}
	testwait.Until(t, "pg_stat_activity to show no backend blocked once the control was cancelled (the backends blocked)", func() (int, bool) {
		count := blocked()
		return count, count == 0
	})

	answered := make(chan *httptest.ResponseRecorder, 1)
	request := httptest.NewRequest(http.MethodGet, "/api/v1/search/coverage", nil)
	request.Header.Set("X-Dispatch-User", "alice")
	go func() {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		answered <- response
	}()
	got := testwait.Receive(t, fmt.Sprintf("the route's answer, with its statement bound to %s", bound), answered)

	if got.Code != http.StatusServiceUnavailable {
		t.Fatalf("coverage past its bound: status=%d body=%s, want 503", got.Code, got.Body.String())
	}
	if want := "did not finish within its " + bound.String() + " bound, so its counts are unknown: this is not a count of zero"; apitest.DecodeBody[apitest.RefusalAnswer](t, got).Code != "SEARCH_COVERAGE_TIMEOUT" ||
		!strings.Contains(got.Body.String(), want) {
		t.Errorf("coverage past its bound answered %s, want the code SEARCH_COVERAGE_TIMEOUT and an error naming the %s bound and saying its counts are unknown (%q)",
			got.Body.String(), bound, want)
	}
	type freed struct {
		conns      int32
		statements int
	}
	testwait.Until(t, fmt.Sprintf("the pool to hold the %d acquired connections it held before the request and no backend to be blocked: the bound frees the coverage statement's backend (acquired connections, blocked backends)", acquired), func() (freed, bool) {
		now := freed{conns: database.Pool.Stat().AcquiredConns(), statements: blocked()}
		return now, now.conns == acquired && now.statements == 0
	})
}
