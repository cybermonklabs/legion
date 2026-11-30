package delivery

// The merge window's refresh between complete passes (WindowReconcile.Refresh): what a failed,
// fenced or differently spelled read leaves, and that one lane's failure leaves the other to run.

import (
	"context"
	"log/slog"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/testwait"
)

// windowKeyedCI is a fake of the listener's CI record bucket that keys each record as the bucket
// does (cistore.Key), so a read under another spelling of the repository finds nothing.
type windowKeyedCI map[string]cistore.State

func (c windowKeyedCI) Head(_ context.Context, owner, repo, number, sha string) (cistore.State, bool, error) {
	state, ok := c[cistore.Key(owner, repo, number, sha)]
	return state, ok, nil
}

// A writers-only read GitHub refuses leaves the approval it was to confirm unknown, not absent:
// ReadWindow answers #7 with its reviews unread, and Ready names them rather than finding #7
// approved by no writer. A refresh does not read #7 again while its reviews are unread, and the
// next complete pass reads them, after which alice's approval counts. Negative control: a refusal
// that marks nothing, or a ReadWindow that leaves out a pull request with its reviews unread,
// answers no #7.
func TestARefusedWritersOnlyReadLeavesTheReviewsUnread(t *testing.T) {
	t.Parallel()
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
	recordWindowPayload(t, t.Context(), r.pool, map[string]any{"kind": "pr", "action": "opened", "number": "7", "head_sha": "head-7", "base_ref": "main", "draft": "false"})
	recordWindowApproval(t, r, "alice", 7, 7)
	fake.mu.Lock()
	fake.pulls, fake.direct[7], fake.directRefused = nil, windowTestPull(7, "main"), true
	fake.mu.Unlock()
	if err := r.Refresh(t.Context()); err == nil {
		t.Fatal("a refused writers-only read returned no error")
	}
	p := windowFactsOf(t, r, 7)
	ready := mergewindow.Ready(mergewindow.PullRequest{Number: 7, Head: p.Head.HeadSHA, FactsHead: p.Facts.HeadSHA, Unread: p.Facts.Unread}, []string{"ci-ok"})
	if ready.Ready || ready.Unread != "the reviews of #7" {
		t.Fatalf("Ready(#7) after a refused read = %+v, want not ready with its reviews unread", ready)
	}
	if err := r.Refresh(t.Context()); err != nil {
		t.Fatalf("a refresh with #7's reviews unread: %v", err)
	}
	fake.mu.Lock()
	reads := fake.directReads
	fake.directRefused = false
	fake.mu.Unlock()
	if reads != 1 {
		t.Fatalf("two refreshes made %d direct reads, want 1: #7's reviews were unread for the second", reads)
	}
	if err := r.Pass(t.Context()); err != nil {
		t.Fatalf("Pass: %v", err)
	}
	if got, want := windowReviewLines(t, r), []string{"#7 alice APPROVED"}; !slices.Equal(got, want) {
		t.Fatalf("ReadWindow's reviews after the complete pass = %q, want %q", got, want)
	}
}

// A refused writers-only read leaves #7's reviews unread only until a read answers them, also once
// the approval it was to confirm is gone: alice's approval is dismissed, so the search no longer
// returns #7 and Dispatch holds no approval of it, and the complete pass still reads #7 directly.
// That read answers no opinion, which clears the mark, and ReadWindow then answers no #7, so #7
// holds no conflicting pull request below it as unknown. Negative control: a pass that reads
// directly only the pull requests with an approval or a queue place leaves #7's reviews unread,
// and ReadWindow answers #7.
func TestAnAnsweredReadClearsReviewsAWithdrawnApprovalLeftUnread(t *testing.T) {
	t.Parallel()
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
	recordWindowPayload(t, t.Context(), r.pool, map[string]any{"kind": "pr", "action": "opened", "number": "7", "head_sha": "head-7", "base_ref": "main", "draft": "false"})
	recordWindowApproval(t, r, "alice", 7, 7)
	fake.mu.Lock()
	fake.pulls, fake.directRefused = nil, true
	fake.mu.Unlock()
	if err := r.Refresh(t.Context()); err == nil {
		t.Fatal("a refused writers-only read returned no error")
	}
	if _, err := RecordWindowEnvelope(t.Context(), r.pool, []string{"acme/widgets"}, `{"kind":"review","action":"dismissed","repo":"acme/widgets","number":"7","head_sha":"head-7","author":"alice","review_id":"7","state":"dismissed","commit_id":"head-7","submitted_at":"2026-01-01T00:07:00Z"}`); err != nil {
		t.Fatal(err)
	}
	if p := windowFactsOf(t, r, 7); p.Facts == nil || !slices.Contains(p.Facts.Unread, mergewindow.UnreadReviews) {
		t.Fatalf("#7's facts after the refused read and the dismissal = %+v, want its reviews unread", p.Facts)
	}
	withdrawn := windowTestPull(7, "main")
	withdrawn["latestOpinionatedReviews"] = map[string]any{"pageInfo": map[string]any{"hasNextPage": false}, "nodes": []any{}}
	fake.mu.Lock()
	fake.direct[7], fake.directRefused = withdrawn, false
	fake.mu.Unlock()
	if err := r.Pass(t.Context()); err != nil {
		t.Fatalf("Pass: %v", err)
	}
	read, err := ReadWindow(t.Context(), r.pool, "acme/widgets")
	if err != nil {
		t.Fatalf("ReadWindow: %v", err)
	}
	if i := slices.IndexFunc(read.PullRequests, func(p WindowPullRequest) bool { return p.Head.Number == 7 }); i >= 0 {
		t.Fatalf("ReadWindow after the complete pass answered #7 with facts %+v, want no #7: a direct read answered it with no opinion", read.PullRequests[i].Facts)
	}
}

// A complete pass due while another session holds the reconcile's lease, as a sibling replica's
// refresh holds it, stays owed: once the lease is free this process makes the pass, rather than
// leaving the period with none. The sibling is a second database session holding the lease's
// advisory lock, by its two keys (duty's lease namespace and the name's hashtext). Negative
// control: a Run that moved past the tick when its pass was refused would make no pass until the
// next period, five minutes on, and the wait below, which gives up after a minute, would end first.
func TestAPassDueWhileASiblingHoldsTheLeaseStillRuns(t *testing.T) {
	t.Parallel()
	r, _ := newWindowTestReconcile(t, &windowTestCI{present: true})
	var buffer lockedBuffer
	r.logger = slog.New(slog.NewJSONHandler(&buffer, nil))
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	sibling, err := pgx.ConnectConfig(ctx, r.pool.Config().ConnConfig)
	if err != nil {
		t.Fatal(err)
	}
	defer sibling.Close(context.Background())
	const leaseNamespace = int32(0x4C4F4F50)
	if _, err := sibling.Exec(ctx, `select pg_advisory_lock($1, hashtext($2))`, leaseNamespace, windowReconcileLease); err != nil {
		t.Fatal(err)
	}
	leases, err := r.pool.Leases()
	if err != nil {
		t.Fatal(err)
	}
	lease, err := leases.For(windowReconcileLease)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { defer close(done); r.Run(ctx, lease, nil) }()
	defer func() { cancel(); <-done }()
	testwait.Until(t, "a refused attempt at the boot pass", func() (bool, bool) {
		for _, record := range loggedRecords(&buffer) {
			if record["msg"] == "dispatch duty: leased pass skipped" {
				return true, true
			}
		}
		return false, false
	})
	passes := func() int {
		var n int
		if err := r.pool.QueryRow(ctx, `select count(*) from merge_window_repositories`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if n := passes(); n != 0 {
		t.Fatalf("%d repositories read while the sibling held the lease, want none", n)
	}
	if _, err := sibling.Exec(ctx, `select pg_advisory_unlock($1, hashtext($2))`, leaseNamespace, windowReconcileLease); err != nil {
		t.Fatal(err)
	}
	testwait.Eventually(t, "the owed pass once the sibling let the lease go", func() bool { return passes() > 0 })
}

// An event that reaches #7's facts row while the writers-only read of its approval is in flight
// fences that read off, so it writes nothing. While the approval is unconfirmed and its reviews
// read, the read asks for another refresh (MergeWindowRefreshChannel), and that refresh confirms
// the approval. Negative control: a fenced read that asks for nothing leaves no notification.
func TestAFencedWritersOnlyReadAsksForAnotherRefresh(t *testing.T) {
	t.Parallel()
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
	refresh := listenConn(t, t.Context(), r.pool, MergeWindowRefreshChannel)
	recordWindowApproval(t, r, "alice", 7, 7)
	if nextNotification(t, t.Context(), refresh, 2*time.Second) == nil {
		t.Fatal("the approval woke no refresh")
	}
	fake.mu.Lock()
	fake.pulls, fake.direct[7] = nil, windowTestPull(7, "main")
	fake.beforeDirect = sync.OnceFunc(func() {
		if _, err := RecordWindowEnvelope(t.Context(), r.pool, []string{"acme/widgets"}, `{"kind":"pr","action":"labeled","repo":"acme/widgets","number":"7","head_sha":"head-7","base_ref":"main"}`); err != nil {
			t.Error(err)
		}
	})
	fake.mu.Unlock()
	if err := r.Refresh(t.Context()); err != nil {
		t.Fatalf("Refresh: %v", err)
	}
	if got := windowReviewLines(t, r); len(got) != 0 {
		t.Fatalf("ReadWindow's reviews after a fenced read = %q, want none", got)
	}
	if nextNotification(t, t.Context(), refresh, 2*time.Second) == nil {
		t.Fatal("a fenced writers-only read asked for no other refresh")
	}
	if err := r.Refresh(t.Context()); err != nil {
		t.Fatalf("Refresh: %v", err)
	}
	if got, want := windowReviewLines(t, r), []string{"#7 alice APPROVED"}; !slices.Equal(got, want) {
		t.Fatalf("ReadWindow's reviews after the second refresh = %q, want %q", got, want)
	}
}

// A refresh reads a head's CI record under the repository's name as the direct read's own answer
// spells it, which can differ in case from the setting's lower-cased one. On a process that has
// made no complete pass, since another replica served every period, the record of Acme/Widgets#7
// at head-7 is found and #7's checks are read. Negative control: a key built from the setting's
// acme/widgets finds no record and leaves #7's checks unread.
func TestARefreshReadsTheCIRecordUnderGitHubsSpelling(t *testing.T) {
	t.Parallel()
	record := cistore.State{Owner: "Acme", Repo: "Widgets", Number: "7", SHA: "head-7", Generation: 1,
		Checks: map[string]cistore.Check{"ci-ok": {Name: "ci-ok", CheckRunID: 1, Status: "completed", Conclusion: "success"}}}
	r, fake := newWindowTestReconcile(t, windowKeyedCI{cistore.Key("Acme", "Widgets", "7", "head-7"): record})
	recordWindowApproval(t, r, "alice", 7, 7)
	fake.mu.Lock()
	fake.spelling, fake.pulls, fake.direct[7] = "Acme/Widgets", nil, windowTestPull(7, "main")
	fake.mu.Unlock()
	if err := r.Refresh(t.Context()); err != nil {
		t.Fatalf("Refresh: %v", err)
	}
	if got, want := factsRow(t, r, 7), "head=head-7 queued=false failed=[] checks=head-7 unread=[]"; got != want {
		t.Fatalf("#7's facts after the refresh = %s, want %s", got, want)
	}
}

// One lane's failure leaves the other to run: a refresh whose queue read GitHub refuses still
// reads the approval an event left due, and alice's approval counts.
func TestARefusedQueueReadLeavesTheApprovalReadToRun(t *testing.T) {
	t.Parallel()
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
	recordWindowApproval(t, r, "alice", 7, 7)
	if _, err := RecordWindowEnvelope(t.Context(), r.pool, []string{"acme/widgets"}, `{"kind":"pr","action":"enqueued","repo":"acme/widgets","number":"7","head_sha":"head-7"}`); err != nil {
		t.Fatal(err)
	}
	fake.mu.Lock()
	fake.pulls, fake.direct[7], fake.queueRefused = nil, windowTestPull(7, "main"), true
	fake.mu.Unlock()
	if err := r.Refresh(t.Context()); err == nil {
		t.Fatal("a refresh whose queue read GitHub refused returned no error")
	}
	if got, want := windowReviewLines(t, r), []string{"#7 alice APPROVED"}; !slices.Equal(got, want) {
		t.Fatalf("ReadWindow's reviews after the refresh = %q, want %q", got, want)
	}
}
