package mergewindow_test

import (
	"context"
	"reflect"
	"slices"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// The receipts and notices of the evaluator's posts (dispatch://INFRA-7889/artifact/plan-md,
// "Receipts and notices (from #6373)"), on the harness over a database.

// receiptHarness is the harness with the merge order's receipts recorded as cmd/dispatch records
// them (Evaluator.Receipts calling delivery.RecordMergeOrderPost), each issue.merge_wait_changed
// published through broker, and the repository's coverage enforced while enforced holds, stale
// otherwise.
type receiptHarness struct {
	*mergewindowtest.Harness
	broker   *events.Broker
	enforced atomic.Bool
	w        *writes
}

func newReceiptHarness(t *testing.T) *receiptHarness {
	t.Helper()
	h := &receiptHarness{Harness: mergewindowtest.NewHarness(t, storetest.Open(t)), broker: events.NewBroker()}
	h.w = &writes{h: h.Harness}
	h.enforced.Store(true)
	load := h.Evaluator.Load
	h.Evaluator.Load = func(ctx context.Context, repo string, now time.Time) (mergewindow.Snapshot, error) {
		s, err := load(ctx, repo, now)
		s.Coverage = mergewindow.Coverage{Enforced: true}
		if !h.enforced.Load() {
			s.Coverage = mergewindow.Coverage{Reason: mergewindow.CoverageStale}
		}
		return s, err
	}
	h.Evaluator.Receipts = func(ctx context.Context, tx pgx.Tx, post mergewindow.OrderPost) (func(), error) {
		return delivery.RecordMergeOrderPost(ctx, tx, h.broker, post)
	}
	return h
}

// exec runs statement on the harness's database.
func (h *receiptHarness) exec(t *testing.T, statement string, args ...any) {
	t.Helper()
	if _, err := h.Store.Pool.Exec(t.Context(), statement, args...); err != nil {
		t.Fatalf("%s: %v", statement, err)
	}
}

// mergeAfter writes dependent's merge_after link to predecessor.
func (h *receiptHarness) mergeAfter(t *testing.T, dependent, predecessor string) {
	t.Helper()
	h.exec(t, `insert into issue_links (issue_key, kind, target_key) values ($1, 'merge_after', $2)`, dependent, predecessor)
}

// ready opens pull request n of issue on main, its change to file, approves it at its head and
// settles its checks clean, so it is ready; it answers the head.
func (h *receiptHarness) ready(t *testing.T, n int, issue, file string) string {
	t.Helper()
	head := h.Commit(h.Origin.SHA("main"), issue+" edits "+file, map[string]string{file: issue + "\n"})
	h.Open(n, issue, head, "b"+strconv.Itoa(n), "main")
	h.Approve(n, head)
	h.Settle(n, head)
	return head
}

// waitsOf is ReadIssueMergeWaits' answer for issue, as the issue's Legion read and the project
// route read it.
func (h *receiptHarness) waitsOf(t *testing.T, issue string) delivery.IssueMergeWaits {
	t.Helper()
	read, err := delivery.ReadIssueMergeWaits(t.Context(), h.Store.Pool, []string{issue})
	if err != nil {
		t.Fatalf("read the merge waits of %s: %v", issue, err)
	}
	return read[issue]
}

// requireReceipt fails the test unless issue reads current at head with exactly waits and rank.
func (h *receiptHarness) requireReceipt(t *testing.T, issue, head string, waits []delivery.MergeWait, rank *delivery.InheritedRank) {
	t.Helper()
	got := h.waitsOf(t, issue)
	if got.State != delivery.MergeWaitsCurrent || got.HeadSHA != head || got.Repo != mergewindowtest.Repo {
		t.Fatalf("%s reads %+v, want a current receipt at %s@%s", issue, got, mergewindowtest.Repo, head)
	}
	if waits == nil {
		waits = []delivery.MergeWait{}
	}
	if !reflect.DeepEqual(got.Waits, waits) || !reflect.DeepEqual(got.InheritedRank, rank) {
		t.Fatalf("%s reads waits %+v and inherited rank %+v, want %+v and %+v", issue, got.Waits, got.InheritedRank, waits, rank)
	}
}

// noticeRow is one merge_order_attention row: its key, but for the generation, and the message id
// it reserved.
type noticeRow struct{ dependent, predecessor, reason, message string }

// notices reads every merge_order_attention row, in key order.
func (h *receiptHarness) notices(t *testing.T) []noticeRow {
	t.Helper()
	rows, err := h.Store.Pool.Query(t.Context(), `
		select dependent, predecessor, reason, message_id::text from merge_order_attention
		order by dependent, predecessor, relation_created_at, reason`)
	if err != nil {
		t.Fatalf("read the merge order notices: %v", err)
	}
	found, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (noticeRow, error) {
		var n noticeRow
		return n, row.Scan(&n.dependent, &n.predecessor, &n.reason, &n.message)
	})
	if err != nil {
		t.Fatalf("read the merge order notices: %v", err)
	}
	return found
}

// requireNotices fails the test unless the merge_order_attention rows are want, each as
// "<dependent> <predecessor> <reason>", in key order.
func (h *receiptHarness) requireNotices(t *testing.T, step string, want ...string) []noticeRow {
	t.Helper()
	rows := h.notices(t)
	got := make([]string, len(rows))
	for k, n := range rows {
		got[k] = n.dependent + " " + n.predecessor + " " + n.reason
	}
	if !slices.Equal(got, want) {
		t.Fatalf("%s: merge_order_attention holds %q, want %q", step, got, want)
	}
	return rows
}

// restart is another release's evaluator over the same database, which finds each posted run of
// the repository unconfirmed, as a crash before its confirmation leaves it, so its first pass
// judges every head again and posts each one anew, recording each post's receipts again.
func (h *receiptHarness) restart(t *testing.T) {
	t.Helper()
	h.exec(t, `update merge_window_verdicts set confirmed = false where repo = $1`, mergewindowtest.Repo)
	h.Evaluator = replica(h.Evaluator)
	h.Evaluator.Build = "a restarted release"
	h.Pass()
	if len(h.w.since()) == 0 {
		t.Fatal("the restarted evaluator posted nothing, so no post recorded its receipts again")
	}
}

// TestEvaluatorRecordsMergeOrderReceipts: each post of the evaluator records, in the transaction
// that records the posted verdict, what that verdict says of the merge order, in #6373's receipt
// (delivery.ReadIssueMergeWaits reads it current at the head, in its wait shape and reasons), and
// reserves the notices the window finds in #6373's outbox, one row for each key across a second
// pass of the same input and a restart that posts each head again.
//   - held: ACME-3 (P0) merges after ACME-2 (P1), which merges after ACME-1 (P3), each ready at a
//     head of its own under enforced coverage. ACME-2's receipt waits on ACME-1, order_pending, and
//     carries the rank it inherits from ACME-3, which ACME-1's carries too, with no wait, and an
//     issue.merge_wait_changed is published once the post commits. Once the coverage is lost, the
//     waits stay order_pending, and each link reserves one coverage_lost row.
//   - queued alias: ACME-2 (merge_after ACME-3, not merged) shares its head with ACME-1's queued
//     pull request: its receipt waits on ACME-3, queued_alias, which reserves its notice.
//   - closed unmerged and parked: ACME-2 merges after ACME-1, closed without a merge, and ACME-3,
//     parked: each reserves one row of its reason.
//
// Negative control: a confirmPublication that does not call Receipts records no receipt, and the
// held row reads ACME-2 unknown, no_receipt.
func TestEvaluatorRecordsMergeOrderReceipts(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	t.Run("held", func(t *testing.T) {
		t.Parallel()
		h := newReceiptHarness(t)
		h.Issue("ACME-1", "ACME", 3, "M")
		h.Issue("ACME-2", "ACME", 1, "M")
		h.Issue("ACME-3", "ACME", 0, "M")
		a := h.ready(t, 1, "ACME-1", "a.txt")
		b := h.ready(t, 2, "ACME-2", "b.txt")
		c := h.ready(t, 3, "ACME-3", "c.txt")
		h.mergeAfter(t, "ACME-2", "ACME-1")
		h.mergeAfter(t, "ACME-3", "ACME-2")
		published, stop := h.broker.Subscribe()
		defer stop()
		h.Pass()
		h.w.require(t, "the chain under enforced coverage", create(a, "success", freeTitle(1)),
			create(b, "failure", "Held by ACME-1 (merge order) #1"), create(c, "failure", "Held by ACME-2 (merge order) #2"))

		lent := &delivery.InheritedRank{Ranks: []string{"P0, ACME-3"}, LentBy: []string{"ACME-3"}}
		h.requireReceipt(t, "ACME-2", b, []delivery.MergeWait{{Predecessor: "ACME-1", Reason: delivery.MergeWaitOrderPending}}, lent)
		h.requireReceipt(t, "ACME-3", c, []delivery.MergeWait{{Predecessor: "ACME-2", Reason: delivery.MergeWaitOrderPending}}, nil)
		h.requireReceipt(t, "ACME-1", a, nil, lent)
		h.requireNotices(t, "the chain under enforced coverage")
		changed := map[string]bool{}
		for len(published) > 0 {
			if e := <-published; e.Type == delivery.MergeWaitChangedEventType && e.IssueKey != nil {
				changed[*e.IssueKey] = true
			}
		}
		if want := map[string]bool{"ACME-1": true, "ACME-2": true, "ACME-3": true}; !reflect.DeepEqual(changed, want) {
			t.Fatalf("the pass published %s on %v once its posts committed, want %v", delivery.MergeWaitChangedEventType, changed, want)
		}

		h.enforced.Store(false)
		h.Pass()
		h.w.require(t, "the coverage lost", create(b, "failure", "Not judged: merge order not enforced (stale)"),
			create(c, "failure", "Not judged: merge order not enforced (stale)"))
		h.requireReceipt(t, "ACME-2", b, []delivery.MergeWait{{Predecessor: "ACME-1", Reason: delivery.MergeWaitOrderPending}}, lent)
		lost := h.requireNotices(t, "the coverage lost", "ACME-2 ACME-1 coverage_lost", "ACME-3 ACME-2 coverage_lost")

		h.Pass()
		h.w.require(t, "a second pass of the same input")
		h.restart(t)
		if again := h.notices(t); !reflect.DeepEqual(again, lost) {
			t.Fatalf("a second pass and a restart left %+v, want the rows and message ids %+v", again, lost)
		}
		h.requireReceipt(t, "ACME-2", b, []delivery.MergeWait{{Predecessor: "ACME-1", Reason: delivery.MergeWaitOrderPending}}, lent)
	})
	t.Run("queued alias", func(t *testing.T) {
		t.Parallel()
		h := newReceiptHarness(t)
		h.Issue("ACME-1", "ACME", 2, "M")
		h.Issue("ACME-2", "ACME", 2, "N")
		h.Issue("ACME-3", "ACME", 2, "O")
		p := h.ready(t, 1, "ACME-1", "p.txt")
		h.Open(2, "ACME-2", p, "b2", "main")
		h.Approve(2, p)
		h.Settle(2, p)
		h.mergeAfter(t, "ACME-2", "ACME-3")
		h.Enqueue(1)
		h.Pass()
		h.requireReceipt(t, "ACME-2", p, []delivery.MergeWait{{Predecessor: "ACME-3", Reason: delivery.MergeWaitQueuedAlias}}, nil)
		h.requireNotices(t, "a queued alias", "ACME-2 ACME-3 queued_alias")
	})
	t.Run("closed unmerged and parked", func(t *testing.T) {
		t.Parallel()
		h := newReceiptHarness(t)
		h.Issue("ACME-1", "ACME", 2, "M")
		h.Issue("ACME-2", "ACME", 2, "N")
		h.Issue("ACME-3", "ACME", 2, "O")
		h.exec(t, `update issues set status = 'done' where key = 'ACME-1'`)
		h.exec(t, `update issues set status = 'backlog' where key = 'ACME-3'`)
		b := h.ready(t, 2, "ACME-2", "b.txt")
		h.mergeAfter(t, "ACME-2", "ACME-1")
		h.mergeAfter(t, "ACME-2", "ACME-3")
		h.Pass()
		h.w.require(t, "two predecessors that will not merge", create(b, "failure", "Held by ACME-1 (merge order), ACME-3 (merge order)"))
		h.requireReceipt(t, "ACME-2", b, []delivery.MergeWait{
			{Predecessor: "ACME-1", Reason: delivery.MergeWaitOrderPending}, {Predecessor: "ACME-3", Reason: delivery.MergeWaitOrderPending},
		}, nil)
		reserved := h.requireNotices(t, "two predecessors that will not merge", "ACME-2 ACME-1 closed_unmerged", "ACME-2 ACME-3 parked")

		h.Pass()
		h.w.require(t, "a second pass of the same input")
		h.restart(t)
		if again := h.notices(t); !reflect.DeepEqual(again, reserved) {
			t.Fatalf("a second pass and a restart left %+v, want the rows and message ids %+v", again, reserved)
		}
	})
}
