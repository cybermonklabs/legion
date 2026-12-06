package delivery_test

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestWindowSnapshotConsumesSelectedLayer(t *testing.T) {
	h := mergewindowtest.NewHarness(t, storetest.Open(t))
	h.Issue("ACME-1", "ACME", 3, "A")
	h.Issue("ACME-2", "ACME", 1, "B")
	base := h.Origin.SHA("main")
	localHead := h.Commit(base, "local layer", map[string]string{"s.txt": "local\n"})
	h.OpenFrom(1, "ACME-1", base, "shared", "main", "")
	h.OpenFrom(2, "ACME-2", localHead, "shared", "main", mergewindowtest.Repo)
	h.Approve(1, base)
	h.Settle(1, base)
	h.Approve(2, localHead)
	h.Settle(2, localHead)
	snapshot, err := delivery.LoadWindowSnapshot(t.Context(), h.Store.Pool, mergewindowtest.Repo, h.Clock.Now())
	if err != nil {
		t.Fatal(err)
	}
	if len(snapshot.PullRequests) != 2 {
		t.Fatalf("snapshot = %+v", snapshot)
	}
	unknown, local := snapshot.PullRequests[0], snapshot.PullRequests[1]
	if unknown.HeadRef != "" || local.HeadRef != "shared" {
		t.Fatalf("adapter independently selected a different branch: %+v", snapshot.PullRequests)
	}
	if !local.Rank.Known || local.Rank.IssueKey != "ACME-2" || local.Rank.Priority == nil || *local.Rank.Priority != 1 {
		t.Fatalf("selected layer's issue basis = %+v", local.Rank)
	}
}

// relationRefused opens a snapshot transaction and refuses its read of the merge order relation,
// the one statement that names issue_links' kind merge_after, as a read that failed.
type relationRefused struct {
	pgx.Tx
	begin   func(context.Context, pgx.TxOptions) (pgx.Tx, error)
	refused int
}

func (q *relationRefused) BeginTx(ctx context.Context, options pgx.TxOptions) (pgx.Tx, error) {
	tx, err := q.begin(ctx, options)
	if err != nil {
		return nil, err
	}
	q.Tx = tx
	return q, nil
}

func (q *relationRefused) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	if strings.Contains(sql, "merge_after") {
		q.refused++
		return nil, errors.New("the relation read was refused")
	}
	return q.Tx.Query(ctx, sql, args...)
}

// TestLoadWindowSnapshotCarriesTheMergeOrder: the snapshot carries the merge order of the issue of
// each pull request and of every issue the relation reaches from them, a predecessor and a
// dependent with no pull request here included, and the completion of each predecessor. A failed
// read of the relation sets OrderUnread, leaves both maps empty and still loads the window.
// Negative control: a LoadWindowSnapshot that reads no merge order carries neither map, and one
// that fails on a failed relation read loads no window.
func TestLoadWindowSnapshotCarriesTheMergeOrder(t *testing.T) {
	t.Parallel()
	h := mergewindowtest.NewHarness(t, storetest.Open(t))
	ctx := t.Context()
	for _, key := range []string{"ACME-1", "ACME-2", "ACME-3", "ACME-4"} {
		h.Issue(key, "ACME", 2, key)
	}
	base := h.Origin.SHA("main")
	for _, n := range []int{1, 4} {
		h.Open(n, "ACME-"+strconv.Itoa(n), base, "branch-"+strconv.Itoa(n), "main")
		h.Approve(n, base)
		h.Settle(n, base)
	}
	// ACME-1 waits for ACME-2, whose work merged and which is done, and ACME-3, which has no pull
	// request, waits for ACME-1.
	for _, link := range [][2]string{{"ACME-1", "ACME-2"}, {"ACME-3", "ACME-1"}} {
		if _, err := h.Store.Pool.Exec(ctx, `insert into issue_links (issue_key, kind, target_key) values ($1, 'merge_after', $2)`, link[0], link[1]); err != nil {
			t.Fatalf("link %s merge_after %s: %v", link[0], link[1], err)
		}
	}
	if _, err := h.Store.Pool.Exec(ctx, `update issues set status = 'done' where key = 'ACME-2'`); err != nil {
		t.Fatal(err)
	}
	issue := "ACME-2"
	if err := delivery.UpsertPullRequestHead(ctx, h.Store.Pool, nil, delivery.PullRequestHead{
		Repo: mergewindowtest.Repo, Number: 20, HeadSHA: strings.Repeat("2", 40), HeadRef: "two", BaseRef: "main",
		State: "merged", IssueKey: &issue, AttributionSource: "branch", AttributionComplete: true, Title: "ACME-2: the work",
	}); err != nil {
		t.Fatalf("store ACME-2's merged pull request: %v", err)
	}

	snapshot, err := delivery.LoadWindowSnapshot(ctx, h.Store.Pool, mergewindowtest.Repo, h.Clock.Now())
	if err != nil {
		t.Fatal(err)
	}
	if len(snapshot.PullRequests) != 2 {
		t.Fatalf("the snapshot holds %+v, want #1 and #4", snapshot.PullRequests)
	}
	wantOrders := map[string]mergewindow.MergeOrder{
		"ACME-1": {Known: true, After: []string{"ACME-2"}, Project: "ACME"},
		"ACME-2": {Known: true, Project: "ACME"},
		"ACME-3": {Known: true, After: []string{"ACME-1"}, Project: "ACME"},
		"ACME-4": {Known: true, Project: "ACME"},
	}
	wantCompletions := map[string]mergewindow.MergeCompletion{
		"ACME-1": {Known: true, Reason: mergewindow.CompletionNotMerged},
		"ACME-2": {Known: true, Complete: true},
	}
	if !reflect.DeepEqual(snapshot.MergeOrders, wantOrders) || !reflect.DeepEqual(snapshot.MergeCompletions, wantCompletions) || snapshot.OrderUnread != "" {
		t.Fatalf("the snapshot's merge order is %+v, completions %+v, unread %q; want %+v, %+v and none",
			snapshot.MergeOrders, snapshot.MergeCompletions, snapshot.OrderUnread, wantOrders, wantCompletions)
	}
	if snapshot.Coverage != (mergewindow.Coverage{}) || snapshot.Peers != nil {
		t.Fatalf("the snapshot carries coverage %+v and peers %+v, want neither: the evaluator fills them", snapshot.Coverage, snapshot.Peers)
	}

	refused := &relationRefused{begin: h.Store.Pool.BeginTx}
	snapshot, err = delivery.LoadWindowSnapshot(ctx, refused, mergewindowtest.Repo, h.Clock.Now())
	if err != nil {
		t.Fatalf("a refused relation read failed the load: %v", err)
	}
	if refused.refused == 0 {
		t.Fatal("the load read no merge order relation, so none was refused")
	}
	if len(snapshot.PullRequests) != 2 || snapshot.OrderUnread != mergewindow.MergeOrderNotRead || snapshot.MergeOrders != nil || snapshot.MergeCompletions != nil {
		t.Fatalf("after a refused relation read the snapshot holds %d pull requests, unread %q, orders %+v and completions %+v; want 2, %q and neither map",
			len(snapshot.PullRequests), snapshot.OrderUnread, snapshot.MergeOrders, snapshot.MergeCompletions, mergewindow.MergeOrderNotRead)
	}
}

// Negative control: a loader that drops pull_request_window_facts.queue_head gives QueueHead "".
func TestWindowSnapshotCarriesTheQueueHead(t *testing.T) {
	h := mergewindowtest.NewHarness(t, storetest.Open(t))
	h.Issue("ACME-1", "ACME", 1, "A")
	base := h.Origin.SHA("main")
	headA := h.Commit(base, "head A", map[string]string{"s.txt": "a\n"})
	headB := h.Commit(headA, "head B", map[string]string{"s.txt": "b\n"})
	h.Open(1, "ACME-1", headA, "b1", "main")
	h.Enqueue(1)
	// Deliver a push to headB with no queue read since, so the head row moves while the queue fact
	// still records the head the last queue read found queued.
	h.Deliver(map[string]any{
		"kind": "pr", "action": "synchronize", "number": "1",
		"head_sha": headB, "head_ref": "b1", "base_ref": "main",
		"draft": "false", "issue_key": "ACME-1", "title": "feat: pull request 1",
		"head_repo": mergewindowtest.Repo,
	})
	snapshot, err := delivery.LoadWindowSnapshot(t.Context(), h.Store.Pool, mergewindowtest.Repo, h.Clock.Now())
	if err != nil {
		t.Fatal(err)
	}
	if len(snapshot.PullRequests) != 1 {
		t.Fatalf("snapshot = %+v", snapshot)
	}
	pr := snapshot.PullRequests[0]
	if pr.Head != headB || pr.QueueHead != headA || !slices.Contains(pr.Unread, mergewindow.UnreadQueue) {
		t.Fatalf("pr = %+v; want Head=%s QueueHead=%s Unread containing %q", pr, headB, headA, mergewindow.UnreadQueue)
	}
}

// TestTheSnapshotHoldsAPullRequestWithAPendingQueueMove proves that ReadWindow answers a pull
// request whose queue move no read has answered, though no writer approved it: #2's enqueued
// event leaves its queue place unread, so the evaluator asks the ready #1 and #3 about it at any
// rank, and #1, whose change conflicts with #2's, gets no new success while #3 passes.
// Negative control: with windowSubject keeping only an approved, queued or reviews-unread pull
// request, #2 is not in the snapshot, Needed asks nothing about it, and #1 passes.
func TestTheSnapshotHoldsAPullRequestWithAPendingQueueMove(t *testing.T) {
	h := mergewindowtest.NewHarness(t, storetest.Open(t))
	h.Issue("ACME-1", "ACME", 1, "A")
	h.Issue("ACME-2", "ACME", 3, "A")
	h.Issue("ACME-3", "ACME", 1, "B")
	base := h.Origin.SHA("main")
	head1 := h.Commit(base, "head 1", map[string]string{"s.txt": "one\n"})
	head2 := h.Commit(base, "head 2", map[string]string{"s.txt": "two\n"})
	head3 := h.Commit(base, "head 3", map[string]string{"t.txt": "three\n"})
	h.Open(1, "ACME-1", head1, "b1", "main")
	h.Approve(1, head1)
	h.Settle(1, head1)
	h.Open(3, "ACME-3", head3, "b3", "main")
	h.Approve(3, head3)
	h.Settle(3, head3)
	h.Open(2, "ACME-2", head2, "b2", "main")
	// GitHub queues #2 and sends its enqueued event. Deliver records the event and drives no
	// refresh (Enqueue, TryQueue, Push and Approve do), and nothing after it reads the queue, so
	// the move stays pending: queue_request set and queued false.
	h.GitHub.Edit(2, func(p *mergewindowtest.Pull) { p.Queued = true })
	h.Deliver(map[string]any{
		"kind": "pr", "action": "enqueued", "number": "2",
		"head_sha": head2, "head_ref": "b2", "base_ref": "main",
		"draft": "false", "issue_key": "ACME-2", "title": "feat: pull request 2",
		"head_repo": mergewindowtest.Repo,
	})
	snapshot, err := delivery.LoadWindowSnapshot(t.Context(), h.Store.Pool, mergewindowtest.Repo, h.Clock.Now())
	if err != nil {
		t.Fatal(err)
	}
	at := slices.IndexFunc(snapshot.PullRequests, func(p mergewindow.PullRequest) bool { return p.Number == 2 })
	if at < 0 {
		t.Fatalf("#2 is not in the snapshot: %+v", snapshot.PullRequests)
	}
	if pr := snapshot.PullRequests[at]; pr.Queued || len(pr.Approvals) != 0 || !slices.Contains(pr.Unread, mergewindow.UnreadQueue) {
		t.Fatalf("#2 = %+v; want Queued false, no approvals and Unread containing %q", pr, mergewindow.UnreadQueue)
	}
	needed := mergewindow.Needed(snapshot)
	conflicting := conflicts.Question{Head: head1, Protected: head2}
	for _, want := range []conflicts.Question{conflicting, {Head: head3, Protected: head2}} {
		if !slices.Contains(needed, want) {
			t.Fatalf("Needed = %+v; want it to ask %+v", needed, want)
		}
	}
	answers := mergewindow.Answers{}
	for _, q := range needed {
		answer := conflicts.Answer{Question: q, Verdict: conflicts.VerdictClean, Files: []string{}, Method: conflicts.MethodVersion}
		if q == conflicting {
			answer.Verdict, answer.Files = conflicts.VerdictConflict, []string{"s.txt"}
		}
		answers[mergewindow.ConflictKey{Base: snapshot.BaseSHA, Below: q.Below, Head: q.Head, Protected: q.Protected}] = answer
	}
	verdicts := mergewindow.Evaluate(snapshot, answers).Heads
	for _, want := range []mergewindow.HeadVerdict{
		{Head: head1, Conclusion: "failure", Title: "Not judged: the state of #2"},
		{Head: head3, Conclusion: "success", Title: "No ready pull request of higher delivery rank conflicts with #3"},
	} {
		k := slices.IndexFunc(verdicts, func(v mergewindow.HeadVerdict) bool { return v.Head == want.Head })
		if k < 0 || verdicts[k].Conclusion != want.Conclusion || verdicts[k].Title != want.Title {
			t.Fatalf("verdicts = %+v; want %s at %s titled %q", verdicts, want.Conclusion, want.Head, want.Title)
		}
	}
}
