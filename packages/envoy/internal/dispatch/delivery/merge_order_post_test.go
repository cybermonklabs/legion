package delivery

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// reserve reserves one notice as the window's posting transaction does, and commits.
func reserve(t *testing.T, ctx context.Context, pool *store.Pool, dependent, predecessor, reason string) error {
	t.Helper()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the post: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := ReserveMergeOrderAttention(ctx, tx, []MergeOrderNotice{{Dependent: dependent, Predecessor: predecessor, Reason: reason, Detail: reason + ": check run 801"}}); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the post: %v", err)
	}
	return nil
}

// TestReserveMergeOrderAttentionKeysEachNoticeByItsLinksGeneration: a notice the receipts reserve
// beside their waits' (closed_unmerged, parked, coverage_lost) is one due row keyed by the
// dependent, the predecessor, the merge_after link's generation and the reason, with its detail
// and a message id of its own. The same notice again reserves nothing more and keeps the id; a
// link removed and added again is a new generation with a row of its own; a pair with no
// merge_after link reserves nothing; a reason the receipts do not reserve this way (cancelled,
// which nothing writes, or a wait's own notice) is refused.
func TestReserveMergeOrderAttentionKeysEachNoticeByItsLinksGeneration(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedReceiptIssues(t, ctx, pool, "RCPT-1", "RCPT-2", "RCPT-3")
	made := time.Date(2026, 12, 5, 21, 0, 0, 0, time.UTC)
	linkMergeAfter(t, ctx, pool, "RCPT-1", "RCPT-2", made)
	for _, reason := range []string{MergeAttentionClosedUnmerged, MergeAttentionCoverageLost} {
		if err := reserve(t, ctx, pool, "RCPT-1", "RCPT-2", reason); err != nil {
			t.Fatalf("reserve %s: %v", reason, err)
		}
	}
	if err := reserve(t, ctx, pool, "RCPT-1", "RCPT-3", MergeAttentionParked); err != nil {
		t.Fatalf("reserve a notice with no link: %v", err)
	}
	first := attentionRows(t, ctx, pool)
	want := []attention{
		{Dependent: "RCPT-1", Predecessor: "RCPT-2", Reason: "closed_unmerged", Generation: made},
		{Dependent: "RCPT-1", Predecessor: "RCPT-2", Reason: "coverage_lost", Generation: made},
	}
	if len(first) != len(want) {
		t.Fatalf("the reservations left %+v, want %+v: none for RCPT-3, which RCPT-1 holds no link to", first, want)
	}
	for index, row := range first {
		if row.MessageID == "" {
			t.Fatalf("row %+v reserved no message id", row)
		}
		row.MessageID = ""
		if row != want[index] {
			t.Fatalf("row %d = %+v, want %+v", index, row, want[index])
		}
	}
	var detail string
	if err := pool.QueryRow(ctx, `select detail from merge_order_attention where reason = 'closed_unmerged'`).Scan(&detail); err != nil || detail != "closed_unmerged: check run 801" {
		t.Fatalf("the closed_unmerged row's detail is %q (%v), want the window's words", detail, err)
	}

	if err := reserve(t, ctx, pool, "RCPT-1", "RCPT-2", MergeAttentionClosedUnmerged); err != nil {
		t.Fatalf("reserve closed_unmerged again: %v", err)
	}
	if again := attentionRows(t, ctx, pool); len(again) != len(first) || again[0] != first[0] {
		t.Fatalf("the same notice again left %+v, want the first rows and message ids %+v", again, first)
	}

	unlinkMergeAfter(t, ctx, pool, "RCPT-1", "RCPT-2")
	readded := made.Add(time.Hour)
	linkMergeAfter(t, ctx, pool, "RCPT-1", "RCPT-2", readded)
	if err := reserve(t, ctx, pool, "RCPT-1", "RCPT-2", MergeAttentionClosedUnmerged); err != nil {
		t.Fatalf("reserve closed_unmerged of the new generation: %v", err)
	}
	after := attentionRows(t, ctx, pool)
	if len(after) != len(first)+1 || after[2].Reason != "closed_unmerged" || !after[2].Generation.Equal(readded) {
		t.Fatalf("the link added again left %+v, want one more closed_unmerged row, of generation %s", after, readded)
	}

	for _, reason := range []string{"cancelled", "unreadable", "queued_alias"} {
		if err := reserve(t, ctx, pool, "RCPT-1", "RCPT-2", reason); err == nil || !strings.Contains(err.Error(), reason) {
			t.Fatalf("reserving %s answered %v, want a refusal naming it", reason, err)
		}
	}
	if final := attentionRows(t, ctx, pool); len(final) != len(after) {
		t.Fatalf("the refused reservations left %+v, want %+v", final, after)
	}
}

// TestRecordMergeOrderPostRecordsOnlyTheOrderThePassJudged: a post's receipts and notices
// (RecordMergeOrderPost) are written for an issue whose merge_after links, as the posting
// transaction reads them, name the predecessors the pass judged (OrderSubject.Order), with the
// relation digest read there; an issue whose links changed after the pass read them gets neither,
// and reads no_receipt, since the write that changed them woke the evaluator, whose next pass
// judges them. The issue.merge_wait_changed events are published only when the caller calls what
// the post answers, once its transaction commits.
func TestRecordMergeOrderPostRecordsOnlyTheOrderThePassJudged(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedReceiptIssues(t, ctx, pool, "RCPT-1", "RCPT-2", "RCPT-3", "RCPT-4")
	made := time.Date(2026, 12, 5, 21, 0, 0, 0, time.UTC)
	linkMergeAfter(t, ctx, pool, "RCPT-1", "RCPT-2", made)
	linkMergeAfter(t, ctx, pool, "RCPT-3", "RCPT-2", made)
	linkMergeAfter(t, ctx, pool, "RCPT-3", "RCPT-4", made)
	storeHead(t, ctx, pool, "RCPT-1", 11, receiptHead, "open")
	storeHead(t, ctx, pool, "RCPT-3", 13, receiptHead, "open")
	closed := mergewindow.MergeCompletion{Known: true, Reason: mergewindow.CompletionClosedUnmerged}
	held := func(number int, issue string, after ...string) mergewindow.OrderSubject {
		return mergewindow.OrderSubject{IssueKey: issue, Order: mergewindow.MergeOrder{Known: true, After: after, Project: receiptProject},
			Verdict: mergewindow.PullRequestVerdict{Number: number, Kind: mergewindow.Held,
				Holders: []mergewindow.Holder{{IssueKey: "RCPT-2", Reason: mergewindow.HoldOrderPending}}}}
	}
	// RCPT-3's pass read RCPT-2 alone; RCPT-4 was linked since.
	post := mergewindow.OrderPost{Repo: receiptRepo, Head: receiptHead, CheckRunID: 802, Fingerprint: "fingerprint-802",
		Coverage: mergewindow.Coverage{Enforced: true}, Judged: true,
		Predecessors: []mergewindow.OrderPredecessor{{IssueKey: "RCPT-2", Completion: closed}},
		Subjects:     []mergewindow.OrderSubject{held(11, "RCPT-1", "RCPT-2"), held(13, "RCPT-3", "RCPT-2")}}
	broker := events.NewBroker()
	stream, stop := broker.Subscribe()
	defer stop()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the post: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	publish, err := RecordMergeOrderPost(ctx, tx, broker, post)
	if err != nil {
		t.Fatalf("record the post: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the post: %v", err)
	}
	if len(stream) != 0 {
		t.Fatalf("the post published %d events before its caller asked, want none", len(stream))
	}
	publish()
	if got := len(stream); got != 1 {
		t.Fatalf("the post published %d events, want 1: RCPT-1's issue.merge_wait_changed", got)
	}
	if e := <-stream; e.Type != MergeWaitChangedEventType || e.IssueKey == nil || *e.IssueKey != "RCPT-1" {
		t.Fatalf("the post published %+v, want RCPT-1's %s", e, MergeWaitChangedEventType)
	}

	got := waitsOf(t, ctx, pool, "RCPT-1")
	if got.State != MergeWaitsCurrent || got.CheckRunID != 802 || len(got.Waits) != 1 || got.Waits[0] != (MergeWait{Predecessor: "RCPT-2", Reason: MergeWaitOrderPending}) {
		t.Fatalf("RCPT-1 reads %+v, want current from check run 802, waiting on RCPT-2 order_pending", got)
	}
	requireUnknown(t, waitsOf(t, ctx, pool, "RCPT-3"), "RCPT-3", MergeWaitsNoReceipt)
	rows := attentionRows(t, ctx, pool)
	if len(rows) != 1 || rows[0].Dependent != "RCPT-1" || rows[0].Predecessor != "RCPT-2" || rows[0].Reason != "closed_unmerged" {
		t.Fatalf("the post reserved %+v, want RCPT-1's closed_unmerged on RCPT-2 alone", rows)
	}
}
