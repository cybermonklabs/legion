//go:build testhooks

package issues_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func assertSnapshotSettings(t *testing.T, ctx context.Context, tx pgx.Tx, sees, person, session, project string, open bool) {
	t.Helper()
	var role, gotSees, gotPerson, gotSession, gotProject string
	var gotOpen bool
	if err := tx.QueryRow(ctx, `select current_user,
		current_setting('dispatch.viewer_sees'), current_setting('dispatch.viewer_person'),
		current_setting('dispatch.viewer_session'), current_setting('dispatch.viewer_project'),
		current_setting('dispatch.viewer_open')::boolean`).Scan(&role, &gotSees, &gotPerson, &gotSession, &gotProject, &gotOpen); err != nil {
		t.Fatalf("read snapshot role and settings: %v", err)
	}
	if role != store.RequestRole || gotSees != sees || gotPerson != person || gotSession != session || gotProject != project || gotOpen != open {
		t.Fatalf("snapshot role/settings = %q %q %q %q %q %t, want %q %q %q %q %q %t", role, gotSees, gotPerson, gotSession, gotProject, gotOpen, store.RequestRole, sees, person, session, project, open)
	}
}

func TestASecondHeldProjectIsReadByTheNextAdmittedRead(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	apitest.SeedSnapshotReader(t, rig.Database)
	public := rig.Issue(t, apitest.BrokerTestProject, "of the first held project", nil)
	private := rig.Issue(t, apitest.PrivateTestProject, "of the second held project", nil)
	rig.MakePrivate(t)
	served := api.NewServerForTest(core.ServerFieldsForTest{Deps: rig.Deps})
	api.ServerDepsForTest(served).Store = apitest.SnapshotRequestStore(t, rig.Database)
	api.ServerDepsForTest(served).System = rig.Database
	ctx := core.WithRequestViewerForTest(api.ServerRequestContextForTest(served, t.Context()), model.BrowserActor(apitest.SnapshotReader))
	viewer, err := api.ServerRequestViewerForTest(served, ctx)
	if err != nil {
		t.Fatal(err)
	}
	viewer.Sees = nil
	for _, hold := range []struct{ project, want string }{{apitest.BrokerTestProject, public}, {apitest.PrivateTestProject, private}} {
		api.HoldListedProjectForTest(ctx, viewer, hold.project)
		rows, err := api.ServerDepsForTest(served).Store.Pool.Query(core.WithAdmittedReadsForTest(ctx), `select key from issues where key = any($1)`, []string{public, private})
		if err != nil {
			t.Fatal(err)
		}
		if got, err := pgx.CollectRows(rows, pgx.RowTo[string]); err != nil || !slices.Equal(got, []string{hold.want}) {
			t.Errorf("while the request holds %s, an admitted read finds %v (%v), want %s", hold.project, got, err, hold.want)
		}
	}
}

func TestSnapshotRefreshInstallsFreshRLSViewer(t *testing.T) {
	t.Parallel()
	hook := &testserver.AfterTheViewerRead{}
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{Tracer: hook})
	apitest.SeedSnapshotReader(t, rig.Database)
	visible := rig.Issue(t, apitest.BrokerTestProject, "still public", nil)
	revoked := rig.Issue(t, apitest.PrivateTestProject, "revoked", nil)
	served := api.NewServerForTest(core.ServerFieldsForTest{Deps: rig.Deps})
	api.ServerDepsForTest(served).Store = apitest.SnapshotRequestStore(t, rig.Database)
	api.ServerDepsForTest(served).System = rig.Database
	caller := model.Actor{
		Kind: "session", ID: "snapshot-listed-session", Owner: new(apitest.SnapshotReader), Project: new(apitest.PrivateTestProject),
		Credential: &model.Credential{Session: "snapshot-listed-session", Projects: []string{apitest.PrivateTestProject}},
	}
	ctx := core.WithRequestViewerForTest(api.ServerRequestContextForTest(served, t.Context()), caller)
	gate, err := api.ServerRequestViewerForTest(served, ctx)
	if err != nil || !slices.Contains(gate.Sees, apitest.PrivateTestProject) {
		t.Fatalf("gate did not see the project: %+v, %v", gate, err)
	}
	api.HoldListedProjectForTest(ctx, gate, apitest.PrivateTestProject)
	apitest.TakeProjectFromTheReader(t, rig.Database, rig.Deps.Events, apitest.PrivateTestProject)
	before := hook.Reads.Load()
	tx, err := api.ServerDepsForTest(served).Store.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	readCtx, viewer, err := core.SnapshotViewerOfForTest(ctx, tx)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err = core.SnapshotViewerOfForTest(ctx, tx); err != nil {
		t.Fatal(err)
	}
	if got := apitest.SnapshotIssueKeys(t, readCtx, tx, visible, revoked); !slices.Equal(got, []string{visible}) {
		t.Fatalf("unfiltered snapshot read = %v, want only %s", got, visible)
	}
	if slices.Contains(viewer.Sees, apitest.PrivateTestProject) {
		t.Fatalf("snapshot kept revoked project: %+v", viewer)
	}
	carried := core.ViewerFromForTest(readCtx)
	if slices.Contains(carried.Sees, apitest.PrivateTestProject) {
		t.Fatalf("snapshot carried listed write hold: %+v", carried)
	}
	assertSnapshotSettings(t, readCtx, tx, apitest.BrokerTestProject, apitest.SnapshotReader, "snapshot-listed-session", apitest.PrivateTestProject, true)
	if reads := hook.Reads.Load() - before; reads != 1 {
		t.Fatalf("one snapshot and repeated explicit safeguards resolved %d times, want once", reads)
	}
	listedCtx := core.WithRequestViewerForTest(api.ServerRequestContextForTest(served, t.Context()), caller)
	raw, err := api.ServerRequestViewerForTest(served, listedCtx)
	if err != nil {
		t.Fatal(err)
	}
	api.HoldListedProjectForTest(listedCtx, raw, apitest.PrivateTestProject)
	if held := core.ViewerFromForTest(listedCtx); !slices.Contains(held.Sees, apitest.PrivateTestProject) {
		t.Fatal("fixture did not install the admitted write-only hold")
	}
	for _, read := range []struct {
		name string
		ctx  context.Context
		want []string
	}{
		{"an ordinary read beside the hold", listedCtx, []string{visible}},
		{"a decision read of the admitted write", core.WithAdmittedReadsForTest(listedCtx), []string{visible, revoked}},
		{"a decision read with no write admitted", core.WithAdmittedReadsForTest(core.WithRequestViewerForTest(api.ServerRequestContextForTest(served, t.Context()), caller)), []string{visible}},
	} {
		rows, err := api.ServerDepsForTest(served).Store.Pool.Query(read.ctx, `select key from issues where key=any($1) order by key`, []string{visible, revoked})
		if err != nil {
			t.Fatal(err)
		}
		got, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if slices.Sort(read.want); err != nil || !slices.Equal(got, read.want) {
			t.Fatalf("%s = %v (%v), want %v", read.name, got, err, read.want)
		}
	}
	writeTx, err := api.ServerDepsForTest(served).Store.Pool.Begin(listedCtx)
	if err != nil {
		t.Fatal(err)
	}
	if got := apitest.SnapshotIssueKeys(t, listedCtx, writeTx, visible, revoked); len(got) != 2 {
		t.Fatalf("admitted read-committed write lost its listed hold: %v", got)
	}
	if err := writeTx.Rollback(listedCtx); err != nil {
		t.Fatal(err)
	}
	readTx, err := api.ServerDepsForTest(served).Store.Pool.BeginTx(core.WithAdmittedReadsForTest(listedCtx), pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatal(err)
	}
	defer readTx.Rollback(context.WithoutCancel(listedCtx))
	if got := apitest.SnapshotIssueKeys(t, listedCtx, readTx, visible, revoked); !slices.Equal(got, []string{visible}) {
		t.Fatalf("repeatable-read carried an admitted write hold: %v", got)
	}
	assertSnapshotSettings(t, listedCtx, readTx, apitest.BrokerTestProject, apitest.SnapshotReader, "snapshot-listed-session", apitest.PrivateTestProject, true)
}

func TestEveryRequestRepeatableReadSnapshotRefreshesItsViewer(t *testing.T) {
	t.Parallel()
	hook := &testserver.AfterTheViewerRead{}
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{Tracer: hook})
	apitest.SeedSnapshotReader(t, rig.Database)
	visible := rig.Issue(t, apitest.BrokerTestProject, "public boundary control", nil)
	revoked := rig.Issue(t, apitest.PrivateTestProject, "hidden boundary row", nil)
	served := api.NewServerForTest(core.ServerFieldsForTest{Deps: rig.Deps})
	api.ServerDepsForTest(served).Store = apitest.SnapshotRequestStore(t, rig.Database)
	api.ServerDepsForTest(served).System = rig.Database
	ctx := core.WithRequestViewerForTest(api.ServerRequestContextForTest(served, t.Context()), model.BrowserActor(apitest.SnapshotReader))
	before := hook.Reads.Load()
	for range 3 {
		if _, err := api.ServerRequestViewerForTest(served, ctx); err != nil {
			t.Fatal(err)
		}
		var count int
		if err := api.ServerDepsForTest(served).Store.Pool.QueryRow(ctx, `select count(*) from issues where key=any($1)`, []string{visible, revoked}).Scan(&count); err != nil || count != 2 {
			t.Fatalf("ordinary read = %d, %v", count, err)
		}
	}
	if got := hook.Reads.Load() - before; got != 1 {
		t.Fatalf("ordinary work resolved %d times, want once", got)
	}
	apitest.TakeProjectFromTheReader(t, rig.Database, rig.Deps.Events, apitest.PrivateTestProject)
	for range 2 {
		tx, err := api.ServerDepsForTest(served).Store.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
		if err != nil {
			t.Fatal(err)
		}
		got := apitest.SnapshotIssueKeys(t, ctx, tx, visible, revoked)
		if !slices.Equal(got, []string{visible}) {
			_ = tx.Rollback(context.WithoutCancel(ctx))
			t.Fatalf("unlisted caller without explicit refresh read %v, want only %s", got, visible)
		}
		assertSnapshotSettings(t, ctx, tx, apitest.BrokerTestProject, apitest.SnapshotReader, "", "", true)
		if err := tx.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if got := hook.Reads.Load() - before; got != 3 {
		t.Fatalf("one ordinary resolution plus two snapshots resolved %d times, want 3", got)
	}
}

func TestIssueTreeSnapshotExcludesRevokedAccess(t *testing.T) {
	t.Parallel()
	hook := &testserver.AfterTheViewerRead{}
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{Tracer: hook})
	apitest.SeedSnapshotReader(t, rig.Database)
	root := rig.Issue(t, apitest.BrokerTestProject, "public root", nil)
	visible := rig.Issue(t, apitest.BrokerTestProject, "public child", map[string]any{"parent": root})
	revoked := rig.Issue(t, apitest.PrivateTestProject, "revoked child", map[string]any{"parent": root})
	testserver.AwaitBackgroundWrites(t, rig.Served)
	hook.Act = func() { apitest.TakeProjectFromTheReader(t, rig.Database, rig.Deps.Events, apitest.PrivateTestProject) }
	hook.Armed.Store(true)
	response := httptest.NewRecorder()
	rig.Handler.ServeHTTP(response, apitest.NewDispatchRequest(t, http.MethodGet, "/api/v2/issues/"+root+"/tree?kind=issue", nil, apitest.SnapshotReader))
	if response.Code != http.StatusOK || !hook.Ran.Load() {
		t.Fatalf("tree status=%d body=%s; revocation ran=%t", response.Code, response.Body.String(), hook.Ran.Load())
	}
	if body := response.Body.String(); strings.Contains(body, revoked) || strings.Contains(body, "revoked child") || !strings.Contains(body, visible) {
		t.Fatalf("tree did not keep only its public child: %s", body)
	}
}
