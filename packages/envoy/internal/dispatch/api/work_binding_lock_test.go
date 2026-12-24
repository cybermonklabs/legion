package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/engineevent"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestDroppingADeliveryBindingLocksTheCarrierBeforeTheRepository(t *testing.T) {
	t.Parallel()
	rig, caller, owner, revision := newWorkLedgerRig(t)
	ctx := t.Context()
	const repo = "acme/widgets"
	if _, err := rig.database.Pool.Exec(ctx, `update projects set default_repo=$1 where key='WORK'`, repo); err != nil {
		t.Fatal(err)
	}
	carrier := createdIssue(t, "create the carrier", createIssueUnder(t, rig.handler, "WORK", "Carrier", "", nil)).Key
	if err := rig.deps.Attributor.UpsertPullRequestHead(ctx, rig.database.Pool, rig.deps.Events, delivery.PullRequestHead{
		Repo: repo, Number: 31, HeadSHA: strings.Repeat("a", 40), BaseRef: "main", State: "merged", IssueKey: &carrier,
		AttributionSource: "branch", AttributionComplete: true, MergeCommitSHA: strings.Repeat("b", 40),
	}); err != nil {
		t.Fatal(err)
	}
	path := "/api/v2/issues/" + owner + "/work-record/delivery-set"
	set := deliverySetWire(revision, "repository")
	set["pull_requests"] = []engineevent.EngineDeliveryPullRequest{{Repo: repo, Number: 31, TaskID: "ship", CarrierIssue: carrier}}
	requireTaken(t, "bind the carrier's merge to this issue", rig.serve(caller.presenting(t, http.MethodPut, path, "architect", set)), http.StatusOK)
	var bound string
	if err := rig.database.Pool.QueryRow(ctx, `select issue_key from work_pr_finalized where repo=$1 and number=31`, repo).Scan(&bound); err != nil || bound != owner {
		t.Fatalf("fixture did not transfer receipt to %s: %s (%v)", owner, bound, err)
	}
	holder, err := rig.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(ctx)
	if err := store.LockOwner(ctx, holder, store.IssueOwner(carrier)); err != nil {
		t.Fatal(err)
	}
	drop := deliverySetWire(revision, "repository")
	drop["expected_record_revision"] = 1
	request := caller.presenting(t, http.MethodPut, path, "architect", drop)
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() { done <- rig.serve(request) }()
	joined := false
	defer func() {
		_ = holder.Rollback(ctx)
		if !joined {
			testwait.Receive(t, "delivery write after lock release", done)
		}
	}()
	testwait.Until(t, "binding release queues behind the carrier's owner lock", func() (bool, bool) {
		select {
		case response := <-done:
			joined = true
			t.Fatalf("receipt moved without taking the carrier's owner lock: HTTP %d %s", response.Code, response.Body)
		default:
		}
		queued, err := storetest.LockWaiters(ctx, holder)
		if err != nil {
			t.Fatal(err)
		}
		return queued > 0, queued > 0
	})
	var repositoryFree bool
	if err := holder.QueryRow(ctx, `select pg_try_advisory_xact_lock(hashtextextended('repository-protected-bases:' || $1,0))`, repo).Scan(&repositoryFree); err != nil || !repositoryFree {
		t.Fatalf("binding took the repository before the carrier's owner lock: %t (%v)", repositoryFree, err)
	}
	if err := holder.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	response := testwait.Receive(t, "release the binding", done)
	joined = true
	requireTaken(t, "drop the delivery binding", response, http.StatusOK)
	if err := rig.database.Pool.QueryRow(ctx, `select issue_key from work_pr_finalized where repo=$1 and number=31`, repo).Scan(&bound); err != nil || bound != carrier {
		t.Fatalf("receipt did not return to %s: %s (%v)", carrier, bound, err)
	}
}
