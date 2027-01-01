//go:build testhooks

package issues_test

import (
	"context"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestANewIssueThatFeedsAControllerWaitsForItsProjectsRowWithoutTheProject(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	apitest.CreateTestProject(t, handler, "TEAM")
	apitest.PublishControllers(t, database, "TEAM")
	since := newestEventID(t, database)
	holder, err := database.Pool.Begin(testwait.Context(t))
	if err != nil {
		t.Fatalf("begin the other write: %v", err)
	}
	t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
	if _, err := holder.Exec(t.Context(), `select 1 from projects where key = 'TEAM' for no key update`); err != nil {
		t.Fatalf("lock TEAM's row as a feed to it does: %v", err)
	}

	answered := apitest.ServeRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{"project": "TEAM", "title": "A new issue"}, "alice")
	testwait.Until(t, "the new issue to wait for the row with no connection", func() (int64, bool) {
		waiting := database.Pool.WritersInMemoryForTest()
		return int64(waiting), waiting == 1
	})
	if err := store.LockOwner(testwait.Context(t), holder, store.ProjectOwner("TEAM")); err != nil {
		t.Fatalf("the holder of the row takes the project, which the waiting create must not keep: %v", err)
	}
	if err := holder.Commit(t.Context()); err != nil {
		t.Fatalf("commit the other write: %v", err)
	}
	apitest.RequireTaken(t, "the new issue", apitest.AwaitResponse(t, answered), http.StatusCreated)
	if feeds := feedsSince(t, database, since)["TEAM"]; len(feeds) == 0 {
		t.Error("the new issue told TEAM's controller nothing, so it never needed the row that it waited for")
	}
}
