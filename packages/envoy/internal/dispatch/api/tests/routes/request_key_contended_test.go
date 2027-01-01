//go:build testhooks

package routes_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

// TestAContendedStatusWriteRunsAgainUnderItsKey sends the status write of
// TestStatusWriteRefusesAParentThatMovesAtEveryAttempt under an Idempotency-Key. Its parent moves at
// every lock attempt, so it is refused with 409 PARENT_CONTENDED and applies nothing. That refusal
// asks the caller to read the issue and retry, and the Legion daemon retries under the same key, so
// the retry under that key, once the parent stands still, must run again and apply rather than be
// answered with the stored refusal.
func TestAContendedStatusWriteRunsAgainUnderItsKey(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour})
	keys := apitest.CreateListedIssues(t, handler, "CORE", 4)
	first, second, third, child := keys[0], keys[1], keys[2], keys[3]
	apitest.RequireOwnerLockOrder(t, database, first, second, third, child)
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, `update issues set parent_key = $1 where key = $2`, first, child); err != nil {
		t.Fatal(err)
	}
	childGate, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer childGate.Rollback(ctx)
	if err := store.LockOwner(ctx, childGate, store.IssueOwner(child)); err != nil {
		t.Fatal(err)
	}
	idempotencyKey := "contended-" + child
	write := func() *httptest.ResponseRecorder {
		return apitest.KeyedRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+child, map[string]string{"status": "todo"}, "alice", idempotencyKey)
	}
	responses := make(chan *httptest.ResponseRecorder, 1)
	go func() { responses <- write() }()
	apitest.WaitForDatabaseLocks(t, childGate, 1)
	parentGate, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer parentGate.Rollback(ctx)
	if err := store.LockOwner(ctx, parentGate, store.IssueOwner(second)); err != nil {
		t.Fatal(err)
	}
	if _, err := childGate.Exec(ctx, `update issues set parent_key = $1 where key = $2`, second, child); err != nil {
		t.Fatal(err)
	}
	if err := childGate.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	apitest.WaitForDatabaseLocks(t, parentGate, 1)
	if _, err := parentGate.Exec(ctx, `update issues set parent_key = $1 where key = $2`, third, child); err != nil {
		t.Fatal(err)
	}
	if err := parentGate.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	refused := apitest.AwaitResponse(t, responses)
	if refused.Code != http.StatusConflict || apitest.RefusalCode(refused.Body.Bytes()) != apicode.ParentContended.V1Name() || apitest.Replayed(refused) {
		t.Fatalf("a keyed status write whose parent moved at every attempt: HTTP %d replayed=%v %s, want 409 PARENT_CONTENDED",
			refused.Code, apitest.Replayed(refused), refused.Body)
	}
	retried := write()
	if retried.Code != http.StatusOK || apitest.Replayed(retried) {
		t.Fatalf("the retry under the same key once the parent stood still: HTTP %d replayed=%v %s, want the write run again",
			retried.Code, apitest.Replayed(retried), retried.Body)
	}
	issue := apitest.DecodeBody[model.Issue](t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+child, nil, "alice"))
	if issue.Status != "todo" || issue.Parent == nil || *issue.Parent != third {
		t.Fatalf("after the retry %s stands %s under %v, want todo under %s", child, issue.Status, issue.Parent, third)
	}
}

// TestAnIssueChangedRefusalIsStillKeptUnderItsKey is the pair of the retries that run again: only
// PARENT_CONTENDED is left out of a key's store. A 409 ISSUE_CHANGED under a key is answered again
// from the stored copy and marked replayed.
func TestAnIssueChangedRefusalIsStillKeptUnderItsKey(t *testing.T) {
	t.Parallel()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour})
	key := apitest.CreateListedIssues(t, handler, "CORE", 1)[0]
	if moved := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+key, map[string]any{"labels_add": []string{"seen"}}, "alice"); moved.Code != http.StatusOK {
		t.Fatalf("move %s past its first sequence: HTTP %d %s", key, moved.Code, moved.Body)
	}
	stale := func() *httptest.ResponseRecorder {
		return apitest.KeyedRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+key,
			map[string]any{"labels_add": []string{"probe"}, "expected_sequence": 1}, "alice", "stale-"+key)
	}
	first := stale()
	if first.Code != http.StatusConflict || apitest.RefusalCode(first.Body.Bytes()) != apicode.IssueChanged.V1Name() || apitest.Replayed(first) {
		t.Fatalf("a stale keyed write to %s: HTTP %d replayed=%v %s, want 409 ISSUE_CHANGED run fresh",
			key, first.Code, apitest.Replayed(first), first.Body)
	}
	again := stale()
	if again.Code != http.StatusConflict || apitest.RefusalCode(again.Body.Bytes()) != apicode.IssueChanged.V1Name() || !apitest.Replayed(again) {
		t.Fatalf("the same stale write to %s under the same key: HTTP %d replayed=%v %s, want the stored 409 ISSUE_CHANGED",
			key, again.Code, apitest.Replayed(again), again.Body)
	}
}
