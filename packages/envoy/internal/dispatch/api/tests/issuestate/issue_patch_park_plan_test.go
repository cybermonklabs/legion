//go:build testhooks

package issuestate_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues/issuekit"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

// TestAParkIsPlannedAsAStopOnlyFromAStatusThatIsNotParked is the review of 6d5fd2c4: a status write
// planned every move into a parked status as a stop, backlog to icebox among them, so it took the
// dependency locks and locked the issue's open descendants for a stop stopCauseOf never makes: a
// move between two parked statuses is no stop. The plan reads the status the issue stands in before
// any lock. For each pair of statuses it plans a stop exactly when stopCauseOf, reading the issue
// under the locks, stops the issue on that move; a stop the plan misses is refused 409
// PARENT_CONTENDED there (TestAParkPlannedFromAParkedStatusIsRefusedWhenItsIssueLeftTheParkedStatuses).
// A status the plan could not read is planned as a stop wherever the write parks.
func TestAParkIsPlannedAsAStopOnlyFromAStatusThatIsNotParked(t *testing.T) {
	t.Parallel()
	for _, prior := range model.IssueStatuses {
		for _, status := range model.IssueStatuses {
			_, stops := issuekit.StopCauseOfForTest(model.Issue{Status: prior}, model.Issue{Status: status}, false)
			if got := issuekit.ParkPlansStopForTest(prior, status); got != stops {
				t.Errorf("a status write from %s to %s plans a stop, and so takes the dependency locks: %t; stopCauseOf stops it: %t",
					prior, status, got, stops)
			}
		}
	}
	for _, row := range []struct {
		prior, status string
		want          bool
	}{
		{"backlog", "icebox", false},
		{"icebox", "backlog", false},
		{"triage", "backlog", false},
		{"todo", "backlog", true},
		{"in_progress", "icebox", true},
		{"done", "backlog", true},
		{"", "backlog", true},
		{"", "todo", false},
	} {
		if got := issuekit.ParkPlansStopForTest(row.prior, row.status); got != row.want {
			t.Errorf("a status write from %q to %s plans a stop: %t, want %t", row.prior, row.status, got, row.want)
		}
	}
}

// TestAParkPlannedFromAParkedStatusIsRefusedWhenItsIssueLeftTheParkedStatuses: a move to icebox that
// reads its issue in backlog plans no stop and holds no dependency lock. If the issue moves to todo
// before the write locks it, the write would stop it, holding neither the dependency locks nor its
// recipients' owners. It is refused with 409 PARENT_CONTENDED and changes nothing; its retry reads
// the issue in todo, plans the stop and parks it.
func TestAParkPlannedFromAParkedStatusIsRefusedWhenItsIssueLeftTheParkedStatuses(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour})
	key := apitest.CreateListedIssues(t, handler, "CORE", 1)[0]
	apitest.SetIssueStatus(t, handler, key, "backlog")
	ctx := t.Context()
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
	if err := store.LockOwner(ctx, holder, store.IssueOwner(key)); err != nil {
		t.Fatalf("hold the owner of %s: %v", key, err)
	}
	writer, pid := testserver.OneConnectionHandler(t, deps)
	request := apitest.NewDispatchRequest(t, http.MethodPatch, "/api/v1/issues/"+key, map[string]any{"status": "icebox"}, "alice")
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		response := httptest.NewRecorder()
		writer.ServeHTTP(response, request)
		answered <- response
	}()
	if response, early := storetest.WaitForQueuedBehind(t, holder, pid, answered); early {
		t.Fatalf("the write answered %d %s before it waited on the owner of %s", response.Code, response.Body.String(), key)
	}
	if _, err := holder.Exec(ctx, `update issues set status = 'todo' where key = $1`, key); err != nil {
		t.Fatalf("move %s to todo while the write waits: %v", key, err)
	}
	if err := holder.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	refused := apitest.AwaitResponse(t, answered)
	if refused.Code != http.StatusConflict || apitest.RefusalCode(refused.Body.Bytes()) != apicode.ParentContended.V1Name() ||
		!strings.Contains(refused.Body.String(), "so its stop was not locked") {
		t.Fatalf("the unplanned stop of %s: HTTP %d %s, want 409 PARENT_CONTENDED naming the unlocked stop", key, refused.Code, refused.Body)
	}
	if got := apitest.ReadIssue(t, handler, key, "alice").Status; got != "todo" {
		t.Fatalf("the refused park left %s in %s, want todo", key, got)
	}
	apitest.SetIssueStatus(t, handler, key, "icebox")
	if got := apitest.ReadIssue(t, handler, key, "alice").Status; got != "icebox" {
		t.Fatalf("the retried park left %s in %s, want icebox", key, got)
	}
}
