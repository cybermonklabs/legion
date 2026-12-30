//go:build testhooks

package routes_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/horizontest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/poolguard"
)

type snapshotBoundaryValue struct{}

type delayedSnapshotGrants struct {
	entered  chan struct{}
	release  chan struct{}
	spent    atomic.Int64
	installs atomic.Int64
}

func (h *delayedSnapshotGrants) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if ctx.Value(snapshotBoundaryValue{}) == "boundary" && apitest.IsViewerResolve(data.SQL) {
		opened := time.Now()
		h.entered <- struct{}{}
		select {
		case <-h.release:
		case <-ctx.Done():
		}
		h.spent.Add(int64(time.Since(opened)))
	}
	return ctx
}

func (*delayedSnapshotGrants) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (h *delayedSnapshotGrants) TraceBatchStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	for _, query := range data.Batch.QueuedQueries {
		if apitest.IsViewerResolve(query.SQL) {
			return h.TraceQueryStart(ctx, conn, pgx.TraceQueryStartData{SQL: query.SQL})
		}
		if ctx.Value(snapshotBoundaryValue{}) == "boundary" && strings.HasPrefix(query.SQL, "select set_config('dispatch.viewer_sees', $1") {
			opened := time.Now()
			delay := time.NewTimer(20 * time.Millisecond)
			<-delay.C
			h.spent.Add(int64(time.Since(opened)))
			h.installs.Add(1)
		}
	}
	return ctx
}

func (*delayedSnapshotGrants) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (*delayedSnapshotGrants) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

func TestConcurrentSnapshotBoundariesKeepTheirContextsAndAccessTiming(t *testing.T) {
	t.Parallel()
	hook := &delayedSnapshotGrants{entered: make(chan struct{}, 2), release: make(chan struct{})}
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{Tracer: hook})
	apitest.SeedSnapshotReader(t, rig.Database)
	visible := rig.Issue(t, apitest.BrokerTestProject, "concurrent public", nil)
	revoked := rig.Issue(t, apitest.PrivateTestProject, "concurrent revoked", nil)
	served := api.NewServerForTest(core.ServerFieldsForTest{Deps: rig.Deps})
	api.ServerDepsForTest(served).Store = apitest.SnapshotRequestStore(t, rig.Database)
	api.ServerDepsForTest(served).System = rig.Database
	logged, logger := apitest.ServerLog()
	var parent context.Context
	var first pgx.Tx
	var firstViewer *core.LazyViewerForTest
	handler := accesslog.HandlerFuncOn("/snapshot-boundary", func(w http.ResponseWriter, r *http.Request) {
		ctx := core.WithRequestViewerForTest(api.ServerRequestContextForTest(served, r.Context()), model.BrowserActor(apitest.SnapshotReader))
		if _, err := api.ServerRequestViewerForTest(served, ctx); err != nil {
			t.Fatal(err)
		}
		parent = ctx
		ctx = context.WithValue(ctx, snapshotBoundaryValue{}, "boundary")
		type result struct {
			tx  pgx.Tx
			err error
		}
		results := make(chan result, 2)
		for range 2 {
			go func() {
				tx, err := api.ServerDepsForTest(served).Store.Pool.BeginTx(poolguard.ForConcurrentWorker(ctx), pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
				results <- result{tx: tx, err: err}
			}()
		}
		for range 2 {
			select {
			case <-hook.entered:
			case failed := <-results:
				t.Fatalf("snapshot returned before the grant barrier: %v", failed.err)
			case <-t.Context().Done():
				t.Fatal("concurrent boundaries did not both resolve")
			}
		}
		delay := time.NewTimer(20 * time.Millisecond)
		defer delay.Stop()
		<-delay.C
		close(hook.release)
		var snapshots [2]pgx.Tx
		for index := range snapshots {
			read := <-results
			snapshots[index] = read.tx
			if read.err != nil {
				t.Fatal(read.err)
			}
		}
		first = snapshots[0]
		t.Cleanup(func() { _ = first.Rollback(context.WithoutCancel(ctx)) })
		defer snapshots[1].Rollback(context.WithoutCancel(ctx))
		var prior *core.LazyViewerForTest
		for _, tx := range snapshots {
			later := context.WithValue(ctx, snapshotBoundaryValue{}, "later")
			readCtx, viewer, err := core.SnapshotViewerOfForTest(later, tx)
			if err != nil {
				t.Fatal(err)
			}
			lazy, _ := readCtx.Value(core.RequestViewerKeyForTest{}).(*core.LazyViewerForTest)
			if lazy == nil || lazy == prior || lazy == parent.Value(core.RequestViewerKeyForTest{}) || !slices.Contains(viewer.Sees, apitest.PrivateTestProject) {
				t.Fatalf("independent snapshot viewer was not fresh: %+v", viewer)
			}
			if readCtx.Value(snapshotBoundaryValue{}) != "later" || readCtx.Done() != later.Done() {
				t.Fatal("snapshot replaced a later context value or cancellation")
			}
			if prior == nil {
				firstViewer = lazy
			}
			prior = lazy
		}
		w.WriteHeader(http.StatusNoContent)
	}, nil, logger, nil)
	request := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/snapshot-boundary", nil)
	handler.ServeHTTP(httptest.NewRecorder(), request)
	defer first.Rollback(context.WithoutCancel(parent))
	line := apitest.OneAccessLogLine(t, logged, 0)
	text, found := horizontest.Field(line, "access_check_ns")
	measured, err := strconv.ParseInt(text, 10, 64)
	if installs := hook.installs.Load(); installs != 2 {
		t.Fatalf("the two snapshots set the caller's rights %d times in a statement of their own, want 2", installs)
	}
	if !found || err != nil || measured < hook.spent.Load() {
		t.Fatalf("access-check timing omitted a delay of a snapshot's grant read or of setting its rights (%s): %s", time.Duration(hook.spent.Load()), line)
	}
	apitest.TakeProjectFromTheReader(t, rig.Database, rig.Deps.Events, apitest.PrivateTestProject)
	ctx := poolguard.ForConcurrentWorker(parent)
	next, err := api.ServerDepsForTest(served).Store.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatal(err)
	}
	defer next.Rollback(context.WithoutCancel(ctx))
	readCtx, viewer, err := core.SnapshotViewerOfForTest(ctx, next)
	if err != nil || slices.Contains(viewer.Sees, apitest.PrivateTestProject) {
		t.Fatalf("new independent snapshot = %+v, %v", viewer, err)
	}
	if got := apitest.SnapshotIssueKeys(t, readCtx, next, visible, revoked); !slices.Equal(got, []string{visible}) {
		t.Fatalf("new snapshot read %v", got)
	}
	if got := apitest.SnapshotIssueKeys(t, parent, first, visible, revoked); len(got) != 2 || !slices.Contains(core.LazyViewerViewerForTest(firstViewer).Sees, apitest.PrivateTestProject) {
		t.Fatalf("later boundary replaced an earlier snapshot: %v, %+v", got, core.LazyViewerViewerForTest(firstViewer))
	}
}

func TestRequestSnapshotBoundaryAbortsOnGrantAndSettingsFailures(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	requests := apitest.SnapshotRequestStore(t, rig.Database)
	served := api.NewServerForTest(core.ServerFieldsForTest{Deps: rig.Deps})
	api.ServerDepsForTest(served).Store, api.ServerDepsForTest(served).System = requests, rig.Database
	for _, failure := range []string{"grants", "settings", "canceled"} {
		t.Run(failure, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			ctx = core.WithRequestViewerForTest(api.ServerRequestContextForTest(served, ctx), model.BrowserActor(apitest.BrokerTestPerson))
			if _, err := api.ServerRequestViewerForTest(served, ctx); err != nil {
				t.Fatal(err)
			}
			var opened pgx.Tx
			var grantErr error
			ctx = store.WithTransactionViewerSource(ctx, func(ctx context.Context, tx pgx.Tx, options pgx.TxOptions) (context.Context, *store.PreparedViewer, error) {
				opened = tx
				if failure == "grants" {
					ctx = store.WithOwnerRules(ctx, "GET /failed-grants", nil)
				}
				readCtx, viewer, err := api.ServerTransactionViewerForTest(served, ctx, tx, options)
				if failure == "grants" {
					grantErr = err
				}
				if err != nil {
					return readCtx, viewer, err
				}
				if failure == "settings" {
					_, _ = tx.Exec(ctx, `select 1/0`)
				}
				if failure == "canceled" {
					cancel()
				}
				return readCtx, viewer, nil
			})
			tx, err := requests.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
			if err == nil || tx != nil || opened == nil {
				t.Fatalf("failed boundary returned tx=%v err=%v, callback tx=%v", tx, err, opened)
			}
			if failure == "grants" && (!errors.Is(err, store.ErrOwnerRuleNotDeclared) || !errors.Is(err, grantErr)) {
				t.Fatalf("grant read error lost: %v", err)
			}
			if _, err := opened.Exec(context.WithoutCancel(ctx), `select title from issues`); !errors.Is(err, pgx.ErrTxClosed) {
				t.Fatalf("failed boundary left transaction usable: %v", err)
			}
		})
	}
}

func TestSnapshotFallbackOverwritesAllSettingsAndKeepsCancellation(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	apitest.SeedSnapshotReader(t, rig.Database)
	apitest.TakeProjectFromTheReader(t, rig.Database, rig.Deps.Events, apitest.PrivateTestProject)
	ctx, cancel := context.WithCancel(t.Context())
	ctx = context.WithValue(core.WithRequestViewerForTest(ctx, model.BrowserActor(apitest.SnapshotReader)), snapshotBoundaryValue{}, "fallback")
	tx, err := rig.Database.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	defer cancel()
	if err := store.SetViewer(ctx, tx, store.Viewer{Sees: []string{apitest.PrivateTestProject}, Person: "stale", Session: "stale", HeldTo: "stale"}); err != nil {
		t.Fatal(err)
	}
	readCtx, viewer, err := core.SnapshotViewerOfForTest(ctx, tx)
	if err != nil || slices.Contains(viewer.Sees, apitest.PrivateTestProject) {
		t.Fatalf("fallback viewer = %+v, %v", viewer, err)
	}
	if readCtx.Value(snapshotBoundaryValue{}) != "fallback" {
		t.Fatal("fallback dropped caller value")
	}
	var settings string
	if err := tx.QueryRow(ctx, `select concat_ws('|', current_setting('dispatch.viewer_sees'), current_setting('dispatch.viewer_person'), current_setting('dispatch.viewer_session'), current_setting('dispatch.viewer_project'), current_setting('dispatch.viewer_open'))`).Scan(&settings); err != nil {
		t.Fatal(err)
	}
	if want := apitest.BrokerTestProject + "|" + apitest.SnapshotReader + "|||true"; settings != want {
		t.Fatalf("fallback settings=%q, want %q", settings, want)
	}
	cancel()
	if !errors.Is(readCtx.Err(), context.Canceled) {
		t.Fatalf("fallback lost cancellation: %v", readCtx.Err())
	}
	if _, _, err := core.SnapshotViewerOfForTest(context.Background(), tx); err == nil || !strings.Contains(err.Error(), "caller") {
		t.Fatalf("viewerless fallback did not fail closed: %v", err)
	}
}
