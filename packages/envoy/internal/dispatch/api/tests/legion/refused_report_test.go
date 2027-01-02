//go:build testhooks

package legion_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/connwait"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

type beforeQueryRow struct {
	store.Conn
	before func(query string)
}

func (c beforeQueryRow) QueryRow(ctx context.Context, query string, args ...any) pgx.Row {
	c.before(query)
	return c.Conn.QueryRow(ctx, query, args...)
}

func TestARunReportRefusedAfterItsClaimAnswersBeforeItsKeyIsFreed(t *testing.T) {
	t.Parallel()
	const decisionRead, readAfterTheClaim = "from workflow_run_report_refusals where key_owner", 2
	var decisionReads atomic.Int32
	held := make(chan func(), 1)
	source, shared := storetest.Open(t), 10+store.LivePoolSize+store.IndexBuildConnections
	var bounded *store.Store
	bounded, err := store.Open(testwait.Context(t), source.Pool.Config().ConnString(),
		store.WithConnectionWaits(connwait.Bounds{First: 200 * time.Millisecond, Later: 400 * time.Millisecond}),
		store.WithPoolSizes(store.PoolSizes{Shared: &shared}),
		store.WithDecorator(func(conn store.Conn) store.Conn {
			return beforeQueryRow{conn, func(query string) {
				if strings.Contains(query, decisionRead) && decisionReads.Add(1) == readAfterTheClaim {
					held <- storetest.HoldConnections(t, bounded.Pool, 0)
				}
			}}
		}))
	if err != nil {
		t.Fatalf("open the store that bounds a request's waits: %v", err)
	}
	testcleanup.Add(t, bounded.Pool.Close)
	bounded.FileSearch = source.FileSearch
	rig, _ := newFenceRowsRig(t, testserver.TestServerOptions{Store: bounded})
	launched := rig.reportsLaunched(t, false)
	send := func() *http.Response {
		t.Helper()
		report := rig.reportsForwarded(t, launched, 2, "a-report-refused-after-its-claim")
		served := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			rig.Handler.ServeHTTP(w, report.WithContext(r.Context()))
		}))
		testcleanup.Add(t, served.Close)
		sent, err := http.NewRequestWithContext(testwait.Context(t), http.MethodPut, served.URL, nil)
		if err != nil {
			t.Fatal(err)
		}
		response, err := http.DefaultClient.Do(sent)
		if err != nil {
			t.Fatalf("the report got no answer: %v", err)
		}
		testcleanup.Add(t, func() { _ = response.Body.Close() })
		return response
	}
	began := time.Now()
	refused := send()
	took := time.Since(began)
	apitest.RequireTryAgain(t, "the report whose wait after its claim was refused", refused, apicode.DatabaseBusy)
	release := testwait.Receive(t, "the connections that the report waited for", held)
	release()
	t.Logf("the refusal took %s", took)
	apitest.AwaitFreedKeys(t, rig.Database, "the key of the refused report to be free")
	if again := send(); again.StatusCode != http.StatusOK {
		t.Errorf("the report sent again once its key was free: status=%d, want 200", again.StatusCode)
	}
}
