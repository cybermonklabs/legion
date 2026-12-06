package delivery_test

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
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
	snapshot, err := delivery.NewAttributor(refs.Renames{}).LoadWindowSnapshot(t.Context(), h.Store.Pool, mergewindowtest.Repo, h.Clock.Now())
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
	if len(local.Approvals) != 1 || local.Approvals[0].ReviewID != 2 || local.Approvals[0].Proof != (mergewindow.Readiness{}) {
		t.Fatalf("selected layer's raw approval = %+v, want stored review ID 2 and no derived proof", local.Approvals)
	}
	h.Approve(2, localHead)
	fresh, err := delivery.NewAttributor(refs.Renames{}).LoadWindowSnapshot(t.Context(), h.Store.Pool, mergewindowtest.Repo, h.Clock.Now())
	if err != nil {
		t.Fatal(err)
	}
	if got := fresh.PullRequests[1].Approvals; len(got) != 1 || got[0].ReviewID != 3 || got[0].Commit != localHead {
		t.Fatalf("fresh approval at the same head = %+v, want stored review ID 3", got)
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
	snapshot, err := delivery.NewAttributor(refs.Renames{}).LoadWindowSnapshot(t.Context(), h.Store.Pool, mergewindowtest.Repo, h.Clock.Now())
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
	snapshot, err := delivery.NewAttributor(refs.Renames{}).LoadWindowSnapshot(t.Context(), h.Store.Pool, mergewindowtest.Repo, h.Clock.Now())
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
	// The loader keeps raw facts only. These clean-commit fixtures need no conflict-merge
	// independence check; supply their proofs before exercising the pure verdict engine.
	for i := range snapshot.PullRequests {
		for j := range snapshot.PullRequests[i].Approvals {
			snapshot.PullRequests[i].Approvals[j].Proof = mergewindow.Readiness{Ready: true}
		}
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
