//go:build testhooks

package issues_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

type heldSeedDocs struct {
	docs.API
	reached, resume chan struct{}
}

func (held heldSeedDocs) SeedText(ctx context.Context, artifact, markdown string, actor model.Actor) (docs.Stored, error) {
	held.reached <- struct{}{}
	<-held.resume
	return held.API.SeedText(ctx, artifact, markdown, actor)
}

func takeFreeProjectRow(t *testing.T, tx pgx.Tx, project, when string) {
	t.Helper()
	if _, err := tx.Exec(testwait.Context(t), `select 1 from projects where key = $1 for no key update nowait`, project); err != nil {
		t.Errorf("%s, another write takes the row of %s, as a feed to its controller does: %v", when, project, err)
	}
}

func beginFeed(t *testing.T, database *store.Store) pgx.Tx {
	t.Helper()
	tx, err := database.Pool.Begin(testwait.Context(t))
	if err != nil {
		t.Fatalf("begin the other write: %v", err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	return tx
}

func TestANewIssueKeepsItsProjectsRowFreeWhileItWorksOnItsSpec(t *testing.T) {
	t.Parallel()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	apitest.CreateTestProject(t, handler, "TEAM")
	apitest.PublishControllers(t, database, "TEAM")
	since := newestEventID(t, database)
	deps := api.ServerDepsForTest(served)
	held := heldSeedDocs{API: deps.Docs, reached: make(chan struct{}, 1), resume: make(chan struct{})}
	deps.Docs = held

	answered := apitest.ServeRequest(t, handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": "TEAM", "title": "A new issue", "spec": "# Plan\n\nThe work.\n"}, "alice")
	testwait.Receive(t, "the new issue to work on its spec", held.reached)
	other := beginFeed(t, database)
	var written []string
	if err := other.QueryRow(t.Context(), `select coalesce(array_agg(query), '{}') from pg_stat_activity
		where datname = current_database() and backend_xid is not null and state like 'idle in transaction%'`).Scan(&written); err != nil {
		t.Fatalf("read the transactions that have an id: %v", err)
	}
	if len(written) > 0 {
		t.Errorf("while the new issue works on its spec, a transaction has an id after %q, want none", written)
	}
	takeFreeProjectRow(t, other, "TEAM", "while the new issue works on its spec")
	if err := other.Rollback(t.Context()); err != nil {
		t.Fatalf("end the other write: %v", err)
	}
	close(held.resume)
	apitest.RequireTaken(t, "the new issue", apitest.AwaitResponse(t, answered), http.StatusCreated)
	if feeds := feedsSince(t, database, since)["TEAM"]; len(feeds) == 0 {
		t.Error("the new issue told TEAM's controller nothing, so it never needed the project's row")
	}
}

func TestANewIssueWaitsForItsBlockersProjectWithoutItsOwnProjectsRow(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	apitest.CreateTestProject(t, handler, "ABOVE", "TEAM")
	apitest.PublishControllers(t, database, "ABOVE", "TEAM")
	for _, title := range []string{"An issue", "The blocker"} {
		apitest.RequireTaken(t, "create an issue of ABOVE", apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues",
			map[string]any{"project": "ABOVE", "title": title, "priority": 2}, "alice"), http.StatusCreated)
	}
	since := newestEventID(t, database)
	other := beginFeed(t, database)
	takeFreeProjectRow(t, other, "ABOVE", "before the new issue")

	var answered <-chan *httptest.ResponseRecorder = apitest.ServeRequest(t, handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": "TEAM", "title": "A new issue", "priority": 1, "blocked_by": []string{"ABOVE-2"}}, "alice")
	testwait.Until(t, "the new issue to wait for the row of ABOVE", func() (int, bool) {
		waiting, err := storetest.CountLockWaits(t.Context(), database, "%")
		if err != nil {
			t.Fatal(err)
		}
		return waiting, waiting == 1
	})
	takeFreeProjectRow(t, other, "TEAM", "while the new issue waits for the row of ABOVE")
	if err := other.Commit(t.Context()); err != nil {
		t.Fatalf("commit the other write: %v", err)
	}
	apitest.RequireTaken(t, "the new issue", apitest.AwaitResponse(t, answered), http.StatusCreated)
	if feeds := feedsSince(t, database, since)["TEAM"]; len(feeds) == 0 {
		t.Error("the new issue told TEAM's controller nothing, so it never needed the row of TEAM")
	}
}
