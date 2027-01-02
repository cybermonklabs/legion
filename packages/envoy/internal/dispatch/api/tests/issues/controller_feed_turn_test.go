//go:build testhooks

package issues_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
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
	stored, err := held.API.SeedText(ctx, artifact, markdown, actor)
	held.reached <- struct{}{}
	<-held.resume
	return stored, err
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
	resume := sync.OnceFunc(func() { close(held.resume) })
	defer resume()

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
	resume()
	apitest.RequireTaken(t, "the new issue", apitest.AwaitResponse(t, answered), http.StatusCreated)
	if feeds := feedsSince(t, database, since)["TEAM"]; len(feeds) == 0 {
		t.Error("the new issue told TEAM's controller nothing, so it never needed the project's row")
	}
}

func TestAnIssueWriteDoesNotWaitForTheRowOfAnotherProjectWhoseOrderItMoves(t *testing.T) {
	t.Parallel()
	for _, write := range []struct {
		name, method, path string
		body               map[string]any
		want               int
	}{
		{"a new issue", http.MethodPost, "/api/v1/issues", map[string]any{"project": "TEAM", "title": "A new issue", "blocked_by": []string{"ABOVE-2"}}, http.StatusCreated},
		{"a priority and a blocker", http.MethodPatch, "/api/v1/issues/TEAM-1", map[string]any{"priority": 1, "blocked_by": []string{"ABOVE-1", "ABOVE-2"}}, http.StatusOK},
		{"a close", http.MethodPatch, "/api/v1/issues/TEAM-1", map[string]any{"status": "done"}, http.StatusOK},
	} {
		t.Run(write.name, func(t *testing.T) {
			t.Parallel()
			handler, database := testserver.NewTestHandlerWithStore(t)
			apitest.CreateTestProject(t, handler, "ABOVE", "TEAM")
			apitest.PublishControllers(t, database, "ABOVE", "TEAM")
			for _, planted := range []map[string]any{
				{"project": "ABOVE", "title": "An issue", "priority": 2},
				{"project": "ABOVE", "title": "A second issue", "priority": 2},
				{"project": "TEAM", "title": "A blocked issue", "priority": 2, "blocked_by": []string{"ABOVE-1"}},
			} {
				apitest.RequireTaken(t, "create an issue", apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", planted, "alice"), http.StatusCreated)
			}
			apitest.SeedExec(t, database, "put the issues of ABOVE in its order", `update issues set status = 'todo' where project_key = 'ABOVE'`)
			testserver.PublishRankOrders(t, database)
			since := newestEventID(t, database)
			other := beginFeed(t, database)
			takeFreeProjectRow(t, other, "ABOVE", "before the write")

			var answered <-chan *httptest.ResponseRecorder = apitest.ServeRequest(t, handler, write.method, write.path, write.body, "alice")
			apitest.RequireTaken(t, write.name+", while another write holds the row of ABOVE", apitest.AwaitResponse(t, answered), write.want)
			if err := other.Commit(t.Context()); err != nil {
				t.Fatalf("commit the other write: %v", err)
			}
			testserver.PublishRankOrders(t, database)
			if feeds := feedsSince(t, database, since)["TEAM"]; len(feeds) == 0 {
				t.Error("the write told TEAM's controller nothing, so it never needed the row of TEAM")
			}
			var moved int
			if err := database.Pool.QueryRow(t.Context(), `select count(*) from events where id > $1 and type = 'project.updated' and project_key = 'ABOVE'`, since).Scan(&moved); err != nil {
				t.Fatalf("count ABOVE's events: %v", err)
			}
			if moved == 0 {
				t.Error("the write moved nothing in ABOVE's order, so no write of it concerned ABOVE")
			}
		})
	}
}

func TestAWriteThatFeedsTwoControllersTakesTheirProjectsInTheOrderOfTheKeys(t *testing.T) {
	t.Parallel()
	for _, write := range []struct {
		name, method, path string
		body               map[string]any
	}{
		{"a close with a priority", http.MethodPatch, "/api/v1/issues/TEAM-1", map[string]any{"status": "done", "priority": 1}},
		{"a state of done for an issue and its child", http.MethodPut, apitest.IssueStatePath("ABOVE-2"), map[string]any{"state": "done", "include_children": true}},
	} {
		t.Run(write.name, func(t *testing.T) {
			t.Parallel()
			handler, database := testserver.NewTestHandlerWithStore(t)
			apitest.CreateTestProject(t, handler, "ABOVE", "TEAM")
			apitest.PublishControllers(t, database, "ABOVE", "TEAM")
			for _, planted := range []map[string]any{
				{"project": "TEAM", "title": "A parent", "priority": 2},
				{"project": "ABOVE", "title": "Its child in the project before it", "parent": "TEAM-1"},
				{"project": "ABOVE", "title": "Another parent", "priority": 2},
				{"project": "TEAM", "title": "Its child in the project after it", "parent": "ABOVE-2"},
			} {
				apitest.RequireTaken(t, "create an issue", apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", planted, "alice"), http.StatusCreated)
			}
			since := newestEventID(t, database)
			other := beginFeed(t, database)
			takeFreeProjectRow(t, other, "ABOVE", "before the write")

			answered := apitest.ServeRequest(t, handler, write.method, write.path, write.body, "alice")
			awaitWaiting(t, database, write.name+" to wait for the row of ABOVE", 1)
			takeFreeProjectRow(t, other, "TEAM", "while the write waits for the row of ABOVE")
			if err := other.Commit(t.Context()); err != nil {
				t.Fatalf("commit the other write: %v", err)
			}
			apitest.RequireTaken(t, write.name, apitest.AwaitResponse(t, answered), http.StatusOK)
			for _, project := range []string{"ABOVE", "TEAM"} {
				if feeds := feedsSince(t, database, since)[project]; len(feeds) == 0 {
					t.Errorf("the write told the controller of %s nothing, so it never needed that row", project)
				}
			}
		})
	}
}

func awaitWaiting(t *testing.T, database *store.Store, what string, want int) (atLock int) {
	t.Helper()
	testwait.Until(t, what, func() (string, bool) {
		var err error
		if atLock, err = storetest.CountLockWaits(t.Context(), database, "%"); err != nil {
			t.Fatalf("count the waits at a lock: %v", err)
		}
		inMemory := database.Pool.WritersInMemoryForTest()
		return fmt.Sprintf("%d wait at a lock and %d in memory", atLock, inMemory), atLock+inMemory >= want
	})
	return atLock
}

func holdFeedRow(t *testing.T, database *store.Store, project string, owners ...store.Owner) pgx.Tx {
	t.Helper()
	holder := beginFeed(t, database)
	if err := store.LockOwners(t.Context(), holder, owners...); err != nil {
		t.Fatalf("lock the owners of the other write: %v", err)
	}
	if _, err := holder.Exec(t.Context(), `select 1 from projects where key = $1 for no key update`, project); err != nil {
		t.Fatalf("lock %s as a feed to it does: %v", project, err)
	}
	return holder
}

func TestAWriteThatFeedsAControllerWaitsForItsProjectWithoutItsIssue(t *testing.T) {
	t.Parallel()
	const issue, child = "TEAM-1", "TEAM-2"
	const elsewhere, below = "SECRET-1", "TEAM-3"
	for _, write := range []struct {
		name, method, path string
		body               map[string]any
		want               int
		keeps              []store.Owner
	}{
		{"a priority", http.MethodPatch, "/api/v1/issues/" + issue, map[string]any{"priority": 1}, http.StatusOK,
			[]store.Owner{store.IssueOwner(issue)}},
		{"the priorities it serves", http.MethodPatch, "/api/v1/issues/" + issue, map[string]any{"advances": []string{"board"}, "advances_revision": 0}, http.StatusOK,
			[]store.Owner{store.IssueOwner(issue)}},
		{"a parent", http.MethodPatch, "/api/v1/issues/" + child, map[string]any{"parent": nil}, http.StatusOK,
			[]store.Owner{store.IssueOwner(child)}},
		{"a close through the state route", http.MethodPut, "/api/v2/issues/" + child + "/state", map[string]any{"state": "done"}, http.StatusOK,
			[]store.Owner{store.IssueOwner(child)}},
		{"a parent through the state route", http.MethodPut, "/api/v2/issues/" + child + "/state", map[string]any{"parent": nil}, http.StatusOK,
			[]store.Owner{store.IssueOwner(child)}},
		{"a priority above an issue of the project", http.MethodPatch, "/api/v1/issues/" + elsewhere, map[string]any{"priority": 1}, http.StatusOK,
			[]store.Owner{store.IssueOwner(elsewhere)}},
	} {
		t.Run(write.name, func(t *testing.T) {
			t.Parallel()
			handler, database := testserver.NewTestHandlerWithStore(t)
			apitest.CreateTestProject(t, handler, "SECRET", "TEAM")
			apitest.PublishControllers(t, database, "SECRET", "TEAM")
			apitest.CreateTestPriority(t, handler, map[string]any{"id": "board", "title": "The board"}, "alice")
			for _, planted := range []struct {
				key    string
				fields map[string]any
			}{
				{issue, map[string]any{"project": "TEAM", "title": "An issue", "priority": 2}},
				{child, map[string]any{"project": "TEAM", "title": "A child", "parent": issue}},
				{elsewhere, map[string]any{"project": "SECRET", "title": "An issue of another project", "priority": 2}},
				{below, map[string]any{"project": "TEAM", "title": "A child of another project's issue", "parent": elsewhere}},
			} {
				created := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", planted.fields, "alice")
				apitest.RequireTaken(t, "create "+planted.key, created, http.StatusCreated)
				if key := apitest.DecodeBody[model.Issue](t, created).Key; key != planted.key {
					t.Fatalf("the new issue is %s, want %s", key, planted.key)
				}
			}
			since := newestEventID(t, database)
			holder := holdFeedRow(t, database, "TEAM")

			answered := apitest.ServeRequest(t, handler, write.method, write.path, write.body, "alice")
			awaitWaiting(t, database, write.name+" to wait for the project", 1)
			for _, owner := range write.keeps {
				if err := store.LockOwner(testwait.Context(t), holder, owner); err != nil {
					t.Fatalf("the holder of the project takes %s, which the waiting write must not keep: %v", owner.LockKey(), err)
				}
			}
			if err := holder.Commit(t.Context()); err != nil {
				t.Fatalf("commit the other write: %v", err)
			}
			apitest.RequireTaken(t, write.name, apitest.AwaitResponse(t, answered), write.want)
			if feeds := feedsSince(t, database, since)["TEAM"]; len(feeds) == 0 {
				t.Error("the write told TEAM's controller nothing, so it never needed the row it waited for")
			}
		})
	}
}

func TestAPriorityWriteWaitsForAControllersProjectWithoutItsPriority(t *testing.T) {
	t.Parallel()
	for _, write := range []struct {
		name, method string
		body         map[string]any
		want         int
	}{
		{"a rename", http.MethodPatch, map[string]any{"title": "The board of today"}, http.StatusOK},
		{"a move", http.MethodPatch, map[string]any{"rank": map[string]any{"before": "first"}}, http.StatusOK},
		{"a deletion", http.MethodDelete, nil, http.StatusNoContent},
	} {
		t.Run(write.name, func(t *testing.T) {
			t.Parallel()
			handler, database := testserver.NewTestHandlerWithStore(t)
			apitest.CreateTestProject(t, handler, "TEAM")
			apitest.PublishControllers(t, database, "TEAM")
			for _, id := range []string{"first", "board"} {
				apitest.CreateTestPriority(t, handler, map[string]any{"id": id, "title": id}, "alice")
			}
			apitest.RequireTaken(t, "create an issue that serves the priority", apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues",
				map[string]any{"project": "TEAM", "title": "An issue", "advances": []string{"board"}}, "alice"), http.StatusCreated)
			since := newestEventID(t, database)
			elsewhere := storetest.SecondProcess(t, database)
			holder := holdFeedRow(t, elsewhere, "TEAM")

			before := apitest.Acquires(database)
			answered := apitest.ServeRequest(t, handler, write.method, "/api/v2/priorities/board", write.body, "alice")
			testwait.Until(t, write.name+" to wait for the project", func() (string, bool) {
				atLock, err := storetest.CountLockWaits(t.Context(), elsewhere, "%")
				if err != nil {
					t.Fatalf("count the waits at a lock: %v", err)
				}
				taken := apitest.Acquires(database) - before
				return fmt.Sprintf("%d wait at a lock, and the server took a connection %d times", atLock, taken), atLock > 0 || taken >= 20
			})
			if _, err := holder.Exec(testwait.Context(t), `select 1 from priority_nodes where id = 'board' for update`); err != nil {
				t.Fatalf("the holder of the project takes the priority, which the waiting write must not keep: %v", err)
			}
			if err := holder.Commit(t.Context()); err != nil {
				t.Fatalf("commit the other write: %v", err)
			}
			apitest.RequireTaken(t, write.name, apitest.AwaitResponse(t, answered), write.want)
			if feeds := feedsSince(t, database, since)["TEAM"]; len(feeds) == 0 {
				t.Error("the write told TEAM's controller nothing, so it never needed the row it waited for")
			}
		})
	}
}

func TestManyClosesThatWaitForTheirProjectUseFewConnections(t *testing.T) {
	t.Parallel()
	const closes, places = 20, 8
	for _, other := range []struct {
		name   string
		owners []store.Owner
	}{
		{"behind a create", []store.Owner{store.ProjectOwner("TEAM")}},
		{"behind a feed from another project", nil},
	} {
		t.Run(other.name, func(t *testing.T) {
			t.Parallel()
			handler, database := testserver.NewTestHandlerWithStore(t)
			apitest.CreateTestProject(t, handler, "TEAM")
			apitest.PublishControllers(t, database, "TEAM")
			issues := make([]string, closes)
			for i := range issues {
				created := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues",
					map[string]any{"project": "TEAM", "title": fmt.Sprintf("Issue %d", i)}, "alice")
				apitest.RequireTaken(t, "create an issue", created, http.StatusCreated)
				issues[i] = apitest.DecodeBody[model.Issue](t, created).Key
			}
			holder := holdFeedRow(t, database, "TEAM", other.owners...)

			answers := make([]<-chan *httptest.ResponseRecorder, closes)
			for i, issue := range issues {
				answers[i] = apitest.ServeRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue, map[string]any{"status": "done"}, "alice")
			}
			if atLock := awaitWaiting(t, database, "each close to wait for the project", closes); atLock > places {
				t.Errorf("%d closes wait at a lock with a connection, want %d at most", atLock, places)
			}
			if err := holder.Commit(t.Context()); err != nil {
				t.Fatalf("commit the other write: %v", err)
			}
			for i, answer := range answers {
				apitest.RequireTaken(t, "the close of "+issues[i], apitest.AwaitResponse(t, answer), http.StatusOK)
			}
		})
	}
}
