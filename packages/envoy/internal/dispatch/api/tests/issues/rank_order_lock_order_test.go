//go:build testhooks

package issues_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// advisorystore.Order puts owner-lock/project before issue-rank, and every earlier release's create
// takes them in that order. A write that waits for a project owner lock while it holds issue-rank
// closes a cycle with such a create, so no write may wait so.
func TestNoWriteWaitsForAProjectOwnerWhileItHoldsIssueRank(t *testing.T) {
	t.Parallel()
	for _, write := range []struct {
		name   string
		status int
		send   func(t *testing.T, handler http.Handler, first, second string) *httptest.ResponseRecorder
	}{
		{"create", http.StatusCreated, func(t *testing.T, handler http.Handler, _, _ string) *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
				"project": "TEST", "title": "Created while the project is held", "force": true,
			}, "alice")
		}},
		{"board-move", http.StatusOK, func(t *testing.T, handler http.Handler, first, second string) *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+second, map[string]any{
				"rank": map[string]string{"before": first},
			}, "alice")
		}},
	} {
		t.Run(write.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			handler, database := testserver.NewTestHandlerWithStore(t)
			first, second := rankOrderIssues(t, handler)
			hold := holdProjectOwner(t, database.Pool)
			if err := <-hold.taken; err != nil {
				t.Fatalf("hold the owner lock of TEST: %v", err)
			}
			answered := make(chan *httptest.ResponseRecorder, 1)
			go func() { answered <- write.send(t, handler, first, second) }()
			apitest.WaitForDatabaseLocks(t, hold.tx, 1)
			if rankKeyHeld(t, database.Pool, "TEST") {
				t.Errorf("the %s waits for the owner lock of TEST while it holds issue-rank of TEST", write.name)
			}
			if err := hold.tx.Commit(ctx); err != nil {
				t.Fatalf("release the owner lock of TEST: %v", err)
			}
			if response := apitest.AwaitResponse(t, answered); response.Code != write.status {
				t.Fatalf("the %s after the hold: status=%d body=%.400s, want %d", write.name, response.Code, response.Body.String(), write.status)
			}
		})
	}
}

// A board move that finds a project owner lock held three times answers the board's busy refusal
// and changes nothing.
func TestABoardMoveThatFindsTheProjectHeldThreeTimesAnswersRankContended(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	handler, database := testserver.NewTestHandlerWithStore(t)
	first, second := rankOrderIssues(t, handler)
	rankBefore := issueRank(t, handler, second)
	hold := holdProjectOwner(t, database.Pool)
	if err := <-hold.taken; err != nil {
		t.Fatalf("hold the owner lock of TEST: %v", err)
	}
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		answered <- apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+second, map[string]any{
			"rank": map[string]string{"before": first},
		}, "alice")
	}()
	// Each refused attempt waits for the lock outside its transaction. A hold queued behind that
	// wait takes the lock when the wait lets it go, before the next attempt tries it.
	for range 2 {
		apitest.WaitForDatabaseLocks(t, hold.tx, 1)
		next := holdProjectOwner(t, database.Pool)
		apitest.WaitForDatabaseLocks(t, hold.tx, 2)
		if err := hold.tx.Commit(ctx); err != nil {
			t.Fatalf("release the owner lock of TEST: %v", err)
		}
		if err := <-next.taken; err != nil {
			t.Fatalf("hold the owner lock of TEST again: %v", err)
		}
		hold = next
	}
	response := apitest.AwaitResponse(t, answered)
	if code, _ := testserver.RefusalOf(t, response); response.Code != http.StatusConflict || code != "RANK_CONTENDED" {
		t.Fatalf("the board move after three refused tries: %d %.400s, want 409 RANK_CONTENDED", response.Code, response.Body.String())
	}
	if err := hold.tx.Commit(ctx); err != nil {
		t.Fatalf("release the owner lock of TEST: %v", err)
	}
	if rank := issueRank(t, handler, second); rank != rankBefore {
		t.Fatalf("the refused board move changed the rank of %s from %q to %q", second, rankBefore, rank)
	}
}

// advisorystore.Order puts owner-lock/issue before owner-lock/project, and an /api/v1 read mark
// takes them in that order. A close that publishes rank orders takes the owner lock of each
// dependent it notifies before the project owner locks.
func TestACloseTakesItsDependentsOwnersBeforeTheProjectOwners(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	handler, database := testserver.NewTestHandlerWithStore(t)
	blocker, dependent := rankOrderIssues(t, handler)
	if response := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+dependent, map[string]any{
		"blocked_by": []string{blocker},
	}, "alice"); response.Code != http.StatusOK {
		t.Fatalf("block %s on %s: status=%d body=%.400s", dependent, blocker, response.Code, response.Body.String())
	}
	hold, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the hold: %v", err)
	}
	defer func() { _ = hold.Rollback(ctx) }()
	if err := store.LockOwners(ctx, hold, store.IssueOwner(dependent)); err != nil {
		t.Fatalf("hold the owner lock of %s: %v", dependent, err)
	}
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		answered <- apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+blocker, map[string]any{
			"status": "done",
		}, "alice")
	}()
	apitest.WaitForDatabaseLocks(t, hold, 1)
	if projectOwnerHeld(t, database.Pool, "TEST") {
		t.Errorf("the close of %s waits for the owner lock of its dependent %s while it holds the owner lock of TEST", blocker, dependent)
	}
	if err := hold.Commit(ctx); err != nil {
		t.Fatalf("release the owner lock of %s: %v", dependent, err)
	}
	if response := apitest.AwaitResponse(t, answered); response.Code != http.StatusOK {
		t.Fatalf("the close after the hold: status=%d body=%.400s, want 200", response.Code, response.Body.String())
	}
}

func rankOrderIssues(t *testing.T, handler http.Handler) (string, string) {
	t.Helper()
	if response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": "TEST", "name": "Test project",
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project: status=%d body=%s", response.Code, response.Body.String())
	}
	keys := make([]string, 0, 2)
	for _, title := range []string{"First", "Second"} {
		response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
			"project": "TEST", "title": title, "force": true,
		}, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("create %s: status=%d body=%s", title, response.Code, response.Body.String())
		}
		keys = append(keys, apitest.DecodeBody[model.Issue](t, response).Key)
	}
	return keys[0], keys[1]
}

func issueRank(t *testing.T, handler http.Handler, key string) string {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+key, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read %s: status=%d body=%s", key, response.Code, response.Body.String())
	}
	return apitest.DecodeBody[struct {
		Rank string `json:"rank"`
	}](t, response).Rank
}

type projectHold struct {
	tx    pgx.Tx
	taken chan error
}

// holdProjectOwner takes the owner lock of TEST in a transaction of the test, in a goroutine, so
// that the hold can queue behind another holder.
func holdProjectOwner(t *testing.T, pool *store.Pool) projectHold {
	t.Helper()
	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin a hold: %v", err)
	}
	t.Cleanup(func() { _ = tx.Rollback(ctx) })
	hold := projectHold{tx: tx, taken: make(chan error, 1)}
	go func() { hold.taken <- store.LockOwners(ctx, tx, store.ProjectOwner("TEST")) }()
	return hold
}

// rankKeyHeld says whether another transaction holds the issue-rank key of the project.
func rankKeyHeld(t *testing.T, pool *store.Pool, project string) bool {
	t.Helper()
	ctx := context.Background()
	probe, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the probe: %v", err)
	}
	defer func() { _ = probe.Rollback(ctx) }()
	var taken bool
	if err := probe.QueryRow(ctx, `select pg_try_advisory_xact_lock(hashtext('issue-rank:' || $1))`, project).Scan(&taken); err != nil {
		t.Fatalf("try issue-rank of %s: %v", project, err)
	}
	return !taken
}

// projectOwnerHeld says whether another transaction holds the owner lock of the project.
func projectOwnerHeld(t *testing.T, pool *store.Pool, project string) bool {
	t.Helper()
	ctx := context.Background()
	probe, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the probe: %v", err)
	}
	defer func() { _ = probe.Rollback(ctx) }()
	taken, err := store.TryLockOwners(ctx, probe, store.ProjectOwner(project))
	if err != nil {
		t.Fatalf("try the owner lock of %s: %v", project, err)
	}
	return len(taken) == 0
}
