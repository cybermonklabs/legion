package delivery

// The merge window's refresh between complete passes (WindowReconcile.Refresh): what a failed,
// fenced or differently spelled read leaves, and that one lane's failure leaves the other to run.

import (
	"context"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cistore"
)

// windowKeyedCI is a fake of the listener's CI record bucket that keys each record as the bucket
// does (cistore.Key), so a read under another spelling of the repository finds nothing.
type windowKeyedCI map[string]cistore.State

func (c windowKeyedCI) Head(_ context.Context, owner, repo, number, sha string) (cistore.State, bool, error) {
	state, ok := c[cistore.Key(owner, repo, number, sha)]
	return state, ok, nil
}

// A writers-only read GitHub refuses leaves the approval it was to confirm unknown, not absent:
// #7's reviews are unread. A refresh does not read #7 again while its reviews are unread, and the
// next complete pass reads them, after which alice's approval counts. Negative control: a refusal
// that marks nothing leaves #7's reviews read and the second refresh reading #7 again.
func TestARefusedWritersOnlyReadLeavesTheReviewsUnread(t *testing.T) {
	t.Parallel()
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
	recordWindowApproval(t, r, "alice", 7, 7)
	fake.mu.Lock()
	fake.pulls, fake.direct[7], fake.directRefused = nil, windowTestPull(7, "main"), true
	fake.mu.Unlock()
	if err := r.Refresh(t.Context()); err == nil {
		t.Fatal("a refused writers-only read returned no error")
	}
	if got := factsRow(t, r, 7); !strings.Contains(got, "reviews") {
		t.Fatalf("#7's facts after a refused read = %s, want its reviews unread", got)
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
