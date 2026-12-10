package delivery

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A copy read in the locking statement, or before that statement, takes its snapshot before the
// lock wait. A revision committed during that wait must instead be read by the next statement.
func TestTheWindowReadsTheCopyAfterWaitingForItsChecksRow(t *testing.T) {
	t.Parallel()
	r := windowCopyReconcile(t)
	pool, ctx := r.pool, t.Context()
	storeOldWindowChecksRow(t, ctx, pool, "head-7", oldWindowChecksRow(t))
	head := cievidence.Head{Owner: "acme", Repo: "widgets", SHA: "head-7"}
	seedCIRevision(t, ctx, pool, ciTestRevision(head, 1,
		[]cievidence.CheckRun{windowCopyRun(100, cievidence.RunInProgress, "", 1)}))
	oldWriter, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	release := sync.OnceFunc(func() { _ = oldWriter.Rollback(context.WithoutCancel(ctx)) })
	t.Cleanup(release)
	if _, err := oldWriter.Exec(ctx, `select from pull_request_window_checks
		where repo = 'acme/widgets' and number = 7 and head_sha = 'head-7' for update`); err != nil {
		t.Fatal(err)
	}
	counter := &storetest.StatementCounter{}
	tracer := &windowChecksQueryPID{QueryTracer: counter, sql: lockWindowChecksStatement, pid: make(chan uint32, 1)}
	r.pool = storetest.Traced(t, pool, tracer, nil)
	repo, err := settingRepo("acme/widgets")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- r.readChecks(ctx, repo, 7, "head-7", &windowPassCost{}) }()
	pid := testwait.Receive(t, "the reconcile's backend at the checks-row lock", tracer.pid)
	if err, early := storetest.WaitForQueuedBehind(t, oldWriter, pid, done); early {
		t.Fatalf("the reconcile answered before waiting for the old writer: %v", err)
	}
	// This writes only the copy, not the window, so it does not need the old writer's row lock.
	seedCIRevision(t, ctx, pool, ciTestRevision(head, 2,
		[]cievidence.CheckRun{windowCopyRun(100, cievidence.RunCompleted, cievidence.ConclusionFailure, 2)}))
	if err := oldWriter.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the reconcile after the old writer's commit", done); err != nil {
		t.Fatal(err)
	}
	assertWindowCopyRow(t, ctx, pool, "head-7", "ci-ok#100=failure", "failed=[ci-ok legacy] passed=[] running=[]", false)
}

func TestAnUnreadableStoredWindowRowRollsBackItsArrival(t *testing.T) {
	t.Parallel()
	for _, arrival := range []string{"head", "revision"} {
		t.Run(arrival, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			head := ciTestHead(7404)
			if _, err := pool.Exec(ctx, `insert into pull_request_window_checks
				(repo, number, head_sha, settlement, failed_checks)
				values ('acme/widgets', 7, $1, '{"check_runs":false}', '{}')`, head.SHA); err != nil {
				t.Fatal(err)
			}
			rev := ciTestRevision(head, 1, []cievidence.CheckRun{
				windowCopyRun(404, cievidence.RunCompleted, cievidence.ConclusionFailure, 1),
			})
			if arrival == "head" {
				seedCIRevision(t, ctx, pool, rev)
				in := windowCopyIntake(t, pool)
				_, err := in.recordPullRequestHead(ctx, windowCopyHeadPayload(head.SHA), 7)
				if !errors.Is(err, ErrHeadNotStored) || !strings.Contains(err.Error(), "decode the window checks") {
					t.Fatalf("the failed head arrival answered %v, want ErrHeadNotStored with the decode error", err)
				}
				var stored bool
				if err := pool.QueryRow(ctx, `select exists (select from pull_request_heads
					where repo = 'acme/widgets' and number = 7)`).Scan(&stored); err != nil {
					t.Fatal(err)
				}
				if stored {
					t.Error("a failed window decode committed the head row")
				}
			} else {
				if err := UpsertPullRequestHead(ctx, pool, nil, PullRequestHead{Repo: "acme/widgets", Number: 7,
					HeadSHA: head.SHA, State: "open"}); err != nil {
					t.Fatal(err)
				}
				_, err := windowCopyConsumer(pool).Apply(ctx, ciHeadRevisionOf(refs.Renames{}, rev, ciTestStart))
				if err == nil || !strings.Contains(err.Error(), "decode the window checks") {
					t.Fatalf("the failed revision arrival answered %v, want the decode error", err)
				}
				copied, err := (CopiedCIRecords{}).Head(ctx, pool, ciKeyOf(head))
				if err != nil {
					t.Fatal(err)
				}
				if copied.Known || copied.Held {
					t.Errorf("a failed window decode committed copied evidence: %+v", copied)
				}
			}
			var kind string
			if err := pool.QueryRow(ctx, `select jsonb_typeof(settlement->'check_runs') from pull_request_window_checks
				where repo = 'acme/widgets' and number = 7 and head_sha = $1`, head.SHA).Scan(&kind); err != nil {
				t.Fatal(err)
			}
			if kind != "boolean" {
				t.Fatalf("the failed arrival replaced the malformed held row with %q", kind)
			}
		})
	}
}
