//go:build testhooks

package issues_test

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func atStatement(ctx context.Context, stops func(pgx.TraceQueryStartData) bool, act func()) context.Context {
	done := false
	return context.WithValue(ctx, apitest.StatementCounterHookKey{}, func(query pgx.TraceQueryStartData) {
		if !done && stops(query) {
			done = true
			act()
		}
	})
}

func afterTheAdmissionJudged(key string) func(pgx.TraceQueryStartData) bool {
	judged := false
	return func(query pgx.TraceQueryStartData) bool {
		if judged {
			return true
		}
		judged = strings.Contains(query.SQL, "select issue_unmet_blockers(") && len(query.Args) == 1 && query.Args[0] == key
		return false
	}
}

// TestACheckedAdmissionAndADeliveryWriteDoNotWaitOnEachOther: the admission judges its blockers in
// one statement, so a delivery write beside it commits as if after it, and neither waits.
func TestACheckedAdmissionAndADeliveryWriteDoNotWaitOnEachOther(t *testing.T) {
	rig, worker := newDeliveryRig(t)
	blocker := rig.Issue.Key
	rig.SetPlan(t, map[string]any{"id": "work", "role": "implementer"})
	reportTaskPull(t, rig, "work", uuid.NewString(), worker, 40)
	storeDeliveryHead(t, rig, blocker, 40, "main", "merged")
	apitest.SeedExec(t, rig.Database, "leave the delivered blocker open", `update issues set status = 'in_progress' where key = $1`, blocker)
	requireDeliveryCounts(t, rig.Database, "with the planned merge protected", blocker, 1, 1, 0)
	second, waiter := newDeliveryWaiter(t, rig, blocker), newDeliveryWaiter(t, rig, blocker)
	other := testserver.NewRule7Issue(t, rig, "An issue that no admission reads")
	openHead := func(number int, issue string) delivery.PullRequestHead {
		return apitest.WithTestPullIDs(delivery.PullRequestHead{
			Repo: apitest.ProtectedDeliveryRepo, Number: number, HeadSHA: apitest.DeliveryHeadSHA(number), HeadRef: "legion/more",
			BaseRef: "main", State: "open", IssueKey: &issue, AttributionSource: "title", AttributionComplete: true,
		})
	}

	t.Run("an admission beside an open delivery write of another issue", func(t *testing.T) {
		sequence := readIssueSequence(t, rig.Database, second)
		admitter, admitterPID := testserver.OneConnectionHandler(t, *api.ServerDepsForTest(rig.Served))
		writer, writerPID := apitest.OneConnectionStoreOn(t, rig.Database.Pool.Config())
		answered := make(chan *httptest.ResponseRecorder, 1)
		request := checkedAdmissionRequest(t, rig, second, sequence)
		var admitted *httptest.ResponseRecorder
		ctx := atStatement(t.Context(), func(query pgx.TraceQueryStartData) bool { return strings.Contains(query.SQL, "pull_request_heads") }, func() {
			go func() {
				response := httptest.NewRecorder()
				admitter.ServeHTTP(response, request)
				answered <- response
			}()
			var early bool
			if admitted, early = storetest.WaitForQueuedBehindBackend(t, rig.Database, writerPID, admitterPID, answered); !early {
				t.Error("the admission waits for a delivery write of an issue that it does not read")
			}
		})
		if err := delivery.UpsertPullRequestHead(ctx, writer.Pool, nil, openHead(42, other)); err != nil {
			t.Fatal(err)
		}
		if admitted == nil {
			admitted = testwait.Receive(t, "the admission's answer", answered)
		}
		apitest.RequireAdmitted(t, "the admission beside the open delivery write", admitted, sequence)
	})

	t.Run("a delivery write of a blocker beside an open admission", func(t *testing.T) {
		testserver.RequireListedEligibility(t, rig.Handler, "before another pull request opens", waiter, true, []string{})
		sequence := readIssueSequence(t, rig.Database, waiter)
		admitter, admitterPID := testserver.OneConnectionHandler(t, *api.ServerDepsForTest(rig.Served))
		writer, writerPID := apitest.OneConnectionStoreOn(t, rig.Database.Pool.Config())
		stored := make(chan error, 1)
		var sent, early bool
		var writeErr error
		request := checkedAdmissionRequest(t, rig, waiter, sequence)
		admitted := httptest.NewRecorder()
		admitter.ServeHTTP(admitted, request.WithContext(atStatement(request.Context(), afterTheAdmissionJudged(waiter), func() {
			sent = true
			go func() { stored <- delivery.UpsertPullRequestHead(t.Context(), writer.Pool, nil, openHead(41, blocker)) }()
			writeErr, early = storetest.WaitForQueuedBehindBackend(t, rig.Database, admitterPID, writerPID, stored)
			if !early {
				var state string
				if err := rig.Database.Pool.QueryRow(t.Context(), `select jsonb_build_object('query', (select query from pg_stat_activity where pid = $1), 'last', (select query from pg_stat_activity where pid = $2),
					'waits', (select jsonb_agg(jsonb_build_object('type', l.locktype, 'rel', l.relation::regclass::text, 'mode', l.mode, 'class', l.classid::bigint, 'obj', l.objid::bigint, 'xid', l.transactionid::text, 'sub', l.objsubid)) from pg_locks l where l.pid = $1 and not l.granted),
					'holds', (select jsonb_agg(jsonb_build_object('type', l.locktype, 'mode', l.mode, 'class', l.classid::bigint, 'obj', l.objid::bigint, 'sub', l.objsubid)) from pg_locks l where l.pid = $2 and l.locktype = 'advisory'))::text`, writerPID, admitterPID).Scan(&state); err != nil {
					t.Error(err)
				}
				t.Errorf("DEBUG %s", state)
			}
		})))
		if !sent {
			t.Fatalf("the admission answered %d %s and ran no statement after its read of the blockers", admitted.Code, admitted.Body)
		}
		if !early {
			t.Error("the delivery write waits for the open admission")
			writeErr = testwait.Receive(t, "the delivery write", stored)
		}
		if writeErr != nil {
			t.Fatalf("store the open pull request of %s: %v", blocker, writeErr)
		}
		apitest.RequireAdmitted(t, "the admission that read the open blocker as delivered", admitted, sequence)
		requireDeliveryCounts(t, rig.Database, "after the open, unbound pull request was stored", blocker, 1, 1, 1)
		testserver.RequireListedEligibility(t, rig.Handler, "after the new pull request holds the wait", waiter, false, []string{blocker})
	})
}
