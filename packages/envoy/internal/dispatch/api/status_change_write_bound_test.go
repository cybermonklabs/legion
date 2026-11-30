package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// An unkeyed status change - a call sent with no Idempotency-Key - ends in a transaction of its own
// on its request's context with the client's cancellation taken off (statusChangeRun.finish, on
// outlivingTheClient's context), which has no Done. That work is still the caller's write, so it
// keeps the caller's mark and its wait for the named issue's owner lock ends at the caller's
// write-request bound, from its request's arrival, and not when the lock's holder lets the lock
// go. Here another writer takes the named issue's owner lock once the call's last step has
// committed and keeps it: the call is answered 503 DOC_SERVICE_UNAVAILABLE while that lock is
// still held, no earlier than the bound, and the comment finish writes on the named issue never
// lands, while what each step committed stands. The call puts the issue back on the backlog, no
// close, so no ask sweep follows it.
//
// The status-change route runs on the request's context marked near its bound
// (docs.CallerRequestSinceForTest), where routeContext would mark it begun now. left is the time
// the call's planning and its two steps have to commit inside the bound before finish waits.
func TestAnUnkeyedStatusChangeThatWaitsOnItsOwnersLockIsAnsweredAtTheWriteRequestBound(t *testing.T) {
	t.Parallel()
	rig := newStatusChangeRig(t, true)
	root := rig.file(t, "Root put back on the backlog", "in_progress", "")
	child := rig.file(t, "Child in work", "in_progress", root)

	const left = 10 * time.Second
	changes := routeServed(t, rig.served, statusChangeRoute, func(handler http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			marked := docs.CallerRequestSinceForTest(store.WithTransactionTracking(r.Context()), docs.WriteRequestBound-left)
			compressAnswers(handler)(w, r.WithContext(marked))
		}
	})

	// The call's steps are the child's and then the root's (the plan's order); once the root's,
	// the last, has committed, another writer takes the root's owner lock and keeps it.
	const lastStep = 1
	holding := make(chan pgx.Tx, 1)
	rig.afterStep(t, func(_ context.Context, step int) {
		if step != lastStep {
			return
		}
		holder, err := rig.database.Pool.Begin(context.Background())
		if err != nil {
			t.Errorf("open the transaction holding %s's owner lock: %v", root, err)
			holding <- nil
			return
		}
		if err := store.LockOwner(context.Background(), holder, store.IssueOwner(root)); err != nil {
			_ = holder.Rollback(context.Background())
			t.Errorf("hold %s's owner lock: %v", root, err)
			holding <- nil
			return
		}
		holding <- holder
	})

	write := statusChangeOf(root, map[string]any{"status": "backlog", "include_children": true})
	request, endRequest := context.WithCancel(context.Background())
	defer endRequest()
	sent := newDispatchRequest(t, write.method, write.path, write.body, "alice").WithContext(request)
	responses := make(chan *httptest.ResponseRecorder, 1)
	marking := time.Now()
	go func() {
		recorder := httptest.NewRecorder()
		changes.ServeHTTP(recorder, sent)
		responses <- recorder
	}()
	holder := testwait.Receive(t, "the call's last step to commit and the root's owner lock to be taken", holding)
	if holder == nil {
		t.FailNow()
	}
	defer holder.Rollback(context.Background())
	if early, answered, _ := storetest.AwaitOwnerLockWaiter(t, rig.database, "the status change's finish", responses); answered {
		t.Fatalf("the status change was answered %d %s before its finish waited on %s's owner lock", early.Code, early.Body.String(), root)
	}
	response := testwait.Receive(t, "the status change's answer while the root's owner lock is still held", responses)
	since := time.Since(marking)
	requireDocServiceUnavailable(t, "an unkeyed status change whose finish waited on its owner's lock past its write-request bound", response)
	if since < left {
		t.Fatalf("the status change was answered %s after its request was marked, before the %s of its write-request bound left then: something other than that bound ended its wait", since, left)
	}
	if err := holder.Rollback(context.Background()); err != nil {
		t.Fatalf("let go of %s's owner lock: %v", root, err)
	}

	// The steps committed before finish began: both issues are on the backlog, and the child has
	// its step's comment. The root has no comment: finish's transaction, the one that waited,
	// rolled back.
	rig.requireIssue(t, root, "backlog", "")
	rig.requireIssue(t, child, "backlog", root)
	requireComments(t, rig.database, []string{root, child}, optionComment(child, fmt.Sprintf(
		"Dispatch moved this issue from `in_progress` to `backlog` with %s, because alice's status change of %s passed `include_children`.", root, root)))
}
