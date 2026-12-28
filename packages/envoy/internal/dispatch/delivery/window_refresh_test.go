package delivery

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/pglisten"
	"github.com/sjawhar/envoy/internal/testwait"
)

type windowKeyedCI map[string]cievents.Head

func windowCIKey(repo, sha string) string { return strings.ToLower(repo) + "@" + sha }

func (c windowKeyedCI) Read(_ context.Context, repo, sha string) (cievents.Head, error) {
	return c[windowCIKey(repo, sha)], nil
}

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
	ready := mergewindow.Ready(mergewindow.PullRequest{Number: 7, Head: p.Head.HeadSHA, FactsHead: p.Facts.HeadSHA, Unread: p.Facts.Unread}, []string{"ci-ok"}, mergewindow.ApprovalCheck{})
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
	fake.pulls, fake.direct[7], fake.directRefused = []map[string]any{withdrawn}, withdrawn, false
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

// If this test fails because it is brittle, delete it.
func TestAPassDueWhileASiblingHoldsTheLeaseStillRuns(t *testing.T) {
	t.Parallel()
	r, _ := newWindowTestReconcile(t, &windowTestCI{present: true})
	var buffer lockedBuffer
	r.logger = slog.New(slog.NewJSONHandler(&buffer, nil))
	release := holdWindowLeaseElsewhere(t, r, windowReconcileLease)
	run := startWindowRun(t, r, nil)
	retry := run.next(t, "the loop's wait after its refused boot attempt")
	if !retry.Before(windowTestSecondDue) {
		t.Fatalf("after the refused boot attempt the loop waits until %s, the next period's due %s: the pass the lease refused is not owed", retry, windowTestSecondDue)
	}
	if !loggedMessage(loggedRecords(&buffer), "dispatch duty: leased pass skipped") {
		t.Fatal("the boot attempt wrote no skip line: the sibling's lease refused no pass")
	}
	if n := windowPassesRead(t, r); n != 0 {
		t.Fatalf("%d repositories read while the sibling held the lease, want none", n)
	}
	release()
	run.clock.Set(retry)
	run.next(t, "the loop's wait after its retry once the sibling let the lease go")
	if n := windowPassesRead(t, r); n == 0 {
		t.Fatal("no repository read at the retry once the sibling let the lease go: the owed pass did not run")
	}
}

func TestAFencedWritersOnlyReadAsksForAnotherRefresh(t *testing.T) {
	t.Parallel()
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
	refresh := listenConn(t, t.Context(), r.pool, MergeWindowRefreshChannel)
	recordWindowApproval(t, r, "alice", 7, 7)
	nextNotification(t, refresh, "the refresh the approval wakes")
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
	nextNotification(t, refresh, "the other refresh a fenced writers-only read asks for")
	if err := r.Refresh(t.Context()); err != nil {
		t.Fatalf("Refresh: %v", err)
	}
	if got, want := windowReviewLines(t, r), []string{"#7 alice APPROVED"}; !slices.Equal(got, want) {
		t.Fatalf("ReadWindow's reviews after the second refresh = %q, want %q", got, want)
	}
}

// A refresh reads a head's CI record of a repository GitHub's answer spells in another case than
// the setting: Dispatch's record holds a head under the repository's name without case
// (cievents.Read), and the window keys its rows by the setting's spelling. On a process that has
// made no complete pass, since another replica served every period, the record of GitHub's
// Acme/Widgets at head-7 is found and #7's checks are written beside its facts, under
// acme/widgets. Negative control: checks written under GitHub's Acme/Widgets are none of #7's
// facts row's, which leaves #7's checks unread.
func TestARefreshReadsTheCIRecordUnderGitHubsSpelling(t *testing.T) {
	t.Parallel()
	record := windowRecord(1, windowRecordRun{"ci-ok", 1, "success"})
	r, fake := newWindowTestReconcile(t, windowKeyedCI{windowCIKey("Acme/Widgets", "head-7"): record})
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

func windowReviewsUnread(t *testing.T, r *WindowReconcile, repo string, number int) bool {
	t.Helper()
	var unread bool
	if err := r.pool.QueryRow(t.Context(), `
		select $3 = any(unread) from pull_request_window_facts where repo = $1 and number = $2`,
		repo, number, mergewindow.UnreadReviews).Scan(&unread); err != nil {
		t.Fatalf("the facts row of %s#%d: %v", repo, number, err)
	}
	return unread
}

func TestARateLimitedQueueReadLeavesUnreachedApprovalsUnread(t *testing.T) {
	t.Parallel()
	repos := []string{"acme/widgets", "acme/gadgets"}
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true}, repos...)
	seedWindowHead(t, t.Context(), r.pool, "acme/gadgets", 8, "main")
	recordWindowApproval(t, r, "alice", 7, 7)
	for _, payload := range []string{
		`{"kind":"pr","action":"enqueued","repo":"acme/widgets","number":"7","head_sha":"head-7"}`,
		`{"kind":"review","action":"submitted","repo":"acme/gadgets","number":"8","head_sha":"head-8","author":"bob","review_id":"8","state":"approved","commit_id":"head-8","submitted_at":"2026-01-01T00:08:00Z"}`,
	} {
		if _, err := RecordWindowEnvelope(t.Context(), r.pool, repos, payload); err != nil {
			t.Fatal(err)
		}
	}
	fake.mu.Lock()
	fake.pulls, fake.direct[7], fake.direct[8], fake.queueRateLimited = nil, windowTestPull(7, "main"), windowTestPull(8, "main"), true
	fake.mu.Unlock()
	if err := r.Refresh(t.Context()); err == nil {
		t.Fatal("a refresh whose queue read GitHub rate-limited returned no error")
	}
	if got, want := windowReviewLines(t, r), []string{"#7 alice APPROVED"}; !slices.Equal(got, want) {
		t.Fatalf("ReadWindow's reviews after the rate-limited queue read = %q, want %q", got, want)
	}
	if !windowReviewsUnread(t, r, "acme/gadgets", 8) {
		t.Fatal("the rate limit left acme/gadgets#8's unread approval absent, not unknown")
	}
	fake.mu.Lock()
	reads := fake.directReads
	fake.mu.Unlock()
	if reads != 1 {
		t.Fatalf("the refresh made %d direct reads, want 1: acme/gadgets#8 is left for the complete pass", reads)
	}
}

func TestAStoppedDirectReadLeavesEveryApprovalItDidNotWriteUnread(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		stop    func(*windowTestGitHub)
		written int
		reads   int
	}{
		{"a refused batch", func(fake *windowTestGitHub) { fake.directRefused = true }, 0, 2},
		{"a rate limit after #20 is written", func(fake *windowTestGitHub) { fake.restRateLimited = true }, 20, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
			for number := 20; number <= 40; number++ {
				recordWindowApproval(t, r, "alice", number, number)
			}
			fake.mu.Lock()
			fake.pulls = nil
			for number := 20; number <= 40; number++ {
				fake.direct[number] = windowTestPull(number, "main")
			}
			row.stop(fake)
			fake.mu.Unlock()
			if err := r.Refresh(t.Context()); err == nil {
				t.Fatal("a stopped direct read returned no error")
			}
			var absent []int
			for number := 20; number <= 40; number++ {
				if number != row.written && !windowReviewsUnread(t, r, "acme/widgets", number) {
					absent = append(absent, number)
				}
			}
			if len(absent) != 0 {
				t.Fatalf("the stopped read left unconfirmed approvals absent, not unknown: %v", absent)
			}
			if row.written != 0 {
				var verified bool
				if err := r.pool.QueryRow(t.Context(), `
					select write_access from pull_request_reviews where repo = 'acme/widgets' and number = $1 and reviewer = 'alice'`,
					row.written).Scan(&verified); err != nil || !verified || windowReviewsUnread(t, r, "acme/widgets", row.written) {
					t.Fatalf("#%d after its writers-only read was written: write access %t (%v), reviews unread %t; want a writer's approval and no unread reviews",
						row.written, verified, err, windowReviewsUnread(t, r, "acme/widgets", row.written))
				}
			}
			fake.mu.Lock()
			reads := fake.directReads
			fake.mu.Unlock()
			if reads != row.reads {
				t.Fatalf("the refresh made %d direct reads, want %d", reads, row.reads)
			}
		})
	}
}

func TestAFencedNullDirectReadAsksForAnotherRefresh(t *testing.T) {
	t.Parallel()
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
	refresh := listenConn(t, t.Context(), r.pool, MergeWindowRefreshChannel)
	recordWindowApproval(t, r, "alice", 7, 7)
	nextNotification(t, refresh, "the refresh the approval wakes")
	fake.mu.Lock()
	fake.pulls = nil
	fake.beforeDirect = sync.OnceFunc(func() {
		if _, err := RecordWindowEnvelope(t.Context(), r.pool, []string{"acme/widgets"}, `{"kind":"pr","action":"labeled","repo":"acme/widgets","number":"7","head_sha":"head-7","base_ref":"main"}`); err != nil {
			t.Error(err)
		}
	})
	fake.mu.Unlock()
	if err := r.Refresh(t.Context()); err != nil {
		t.Fatalf("Refresh: %v", err)
	}
	if windowReviewsUnread(t, r, "acme/widgets", 7) {
		t.Fatal("a null direct read marked #7 over the event that reached #7 after the read began")
	}
	nextNotification(t, refresh, "the other refresh a fenced null direct read asks for")
	if err := r.Refresh(t.Context()); err != nil {
		t.Fatalf("Refresh: %v", err)
	}
	if !windowReviewsUnread(t, r, "acme/widgets", 7) {
		t.Fatal("an unfenced null direct read left #7's reviews read")
	}
	if notification := notifiedBeforeMarker(t, t.Context(), r.pool, refresh, MergeWindowRefreshChannel); notification != nil {
		t.Fatalf("an unfenced null direct read asked for another refresh: %q", notification.Payload)
	}
	if err := r.Refresh(t.Context()); err != nil {
		t.Fatalf("Refresh: %v", err)
	}
	fake.mu.Lock()
	reads := fake.directReads
	fake.mu.Unlock()
	if reads != 2 {
		t.Fatalf("three refreshes made %d direct reads, want 2: #7's reviews were unread for the third", reads)
	}
}

func windowReconcileLeaseOf(t *testing.T, r *WindowReconcile) duty.Leases {
	t.Helper()
	leases, err := r.pool.Leases()
	if err != nil {
		t.Fatal(err)
	}
	lease, err := leases.For(windowReconcileLease)
	if err != nil {
		t.Fatal(err)
	}
	return lease
}

func windowPassesRead(t *testing.T, r *WindowReconcile) int {
	t.Helper()
	var n int
	if err := r.pool.QueryRow(t.Context(), `select count(*) from merge_window_repositories`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

type windowRunLoop struct {
	clock *clocktest.Fake
	waits testwait.Stream[time.Time]
}

func startWindowRun(t *testing.T, r *WindowReconcile, wake <-chan struct{}) *windowRunLoop {
	t.Helper()
	return startWindowRunEvery(t, r, wake, 0)
}

func startWindowRunEvery(t *testing.T, r *WindowReconcile, wake <-chan struct{}, interval time.Duration) *windowRunLoop {
	t.Helper()
	leases := windowReconcileLeaseOf(t, r)
	var readinessLeases, sweepLeases duty.Leases
	if len(r.readiness) != 0 {
		callers, err := r.pool.Leases()
		if err != nil {
			t.Fatal(err)
		}
		readinessLeases, err = callers.For(windowReadinessRepairLease)
		if err != nil {
			t.Fatal(err)
		}
		sweepLeases, err = callers.For(windowReadinessSweepLease)
		if err != nil {
			t.Fatal(err)
		}
	}
	run := &windowRunLoop{clock: clocktest.New(windowTestStart)}
	r.clock = run.clock
	r.waiting = func(at time.Time, _ bool) { run.waits.Add(at) }
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		r.Run(ctx, leases, readinessLeases, sweepLeases, wake, interval)
	}()
	t.Cleanup(func() {
		cancel()
		testwait.Receive(t, "Run to return once its context ended", done)
	})
	return run
}

func startWokenWindowRun(t *testing.T, r *WindowReconcile) (*windowRunLoop, time.Time, func() (time.Time, bool)) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	hub := &pglisten.Hub{Owner: "window-refresh-test", Dial: r.pool.Listener}
	wake := hub.Wake(MergeWindowRefreshChannel)
	hubDone := make(chan struct{})
	go func() { defer close(hubDone); hub.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		testwait.Receive(t, "the hub to return once its context ended", hubDone)
	})
	testwait.Receive(t, "the hub's wake once its LISTEN succeeded", wake)
	run := startWindowRun(t, r, wake)
	readAt := func() (time.Time, bool) {
		read, err := ReadWindow(t.Context(), r.pool, "acme/widgets")
		if err != nil {
			t.Fatal(err)
		}
		if read.Repository == nil {
			return time.Time{}, false
		}
		return read.Repository.ReadAt, true
	}
	boot := testwait.Until(t, "the window reconcile's complete pass at its start", readAt)
	if at := run.next(t, "the loop's wait after its boot pass"); !at.Equal(windowTestSecondDue) {
		t.Fatalf("startWokenWindowRun: after its boot pass the loop waits until %s, want the next period's due %s with no wake owed", at, windowTestSecondDue)
	}
	return run, boot, readAt
}

func (run *windowRunLoop) next(t *testing.T, what string) time.Time {
	t.Helper()
	return testwait.Next(t, what, &run.waits, func(at time.Time) bool { return at.After(run.clock.Now()) })
}

func (run *windowRunLoop) nextGap(t *testing.T, what string) time.Time {
	t.Helper()
	return testwait.Next(t, what, &run.waits, func(at time.Time) bool { return at.After(run.clock.Now()) && at.Before(windowTestSecondDue) })
}

// TestAShorterIntervalMovesTheWindowsRepairPassesAlone: with ten seconds between repair passes,
// a wake is still served windowWakeGap after the last attempt, and the slow reconcile keeps its
// hour, where twelve such passes would bring it after two minutes.
func TestAShorterIntervalMovesTheWindowsRepairPassesAlone(t *testing.T) {
	t.Parallel()
	const interval = 10 * time.Second
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
	r.WithEventFeed(caughtUpFeed())
	fake.mu.Lock()
	fake.pulls = []map[string]any{windowTestPull(7, "main")}
	fake.direct[7] = windowTestPull(7, "main")
	fake.mu.Unlock()
	wake := make(chan struct{}, 1)
	run := startWindowRunEvery(t, r, wake, interval)
	due := windowTestStart.Add(interval)
	if at := run.next(t, "the loop's wait after its boot pass"); !at.Equal(due) {
		t.Fatalf("after its boot pass the loop waits until %s, want the next pass's due %s", at, due)
	}
	wake <- struct{}{}
	gap := windowTestStart.Add(windowWakeGap)
	if at := run.next(t, "the loop's wait before the refresh that the wake asks for"); !at.Equal(gap) {
		t.Fatalf("the refresh that a wake asks for comes at %s, want %s, windowWakeGap after the boot pass", at, gap)
	}
	run.clock.Set(gap)
	for pass := range windowColdReadPeriods + 1 {
		if at := run.next(t, "the loop's wait for its next repair pass"); !at.Equal(due) {
			t.Fatalf("after %d repair passes the loop waits until %s, want the next one's due %s", pass, at, due)
		}
		run.clock.Set(due)
		due = due.Add(interval)
	}
	run.next(t, "the loop's wait after its last repair pass")
	if got := windowGitHubReadsOf(fake).lists; got != 1 {
		t.Errorf("the boot pass and %d repair passes %s apart read the whole list %d times, want the boot pass's once", windowColdReadPeriods+1, interval, got)
	}
}

func TestAFailedScheduledPassIsFollowedByARefresh(t *testing.T) {
	t.Parallel()
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
	recordWindowApproval(t, r, "alice", 7, 7)
	fake.mu.Lock()
	fake.failListOf, fake.direct[7] = "acme/widgets", windowTestPull(7, "main")
	fake.mu.Unlock()
	run := startWindowRun(t, r, nil)
	retry := run.next(t, "the loop's wait after its failed boot pass")
	if !retry.Before(windowTestSecondDue) {
		t.Fatalf("after the failed boot pass the loop waits until %s, the next period's due %s: no refresh follows the failed pass", retry, windowTestSecondDue)
	}
	if got := windowReviewLines(t, r); len(got) != 0 {
		t.Fatalf("setup: the failed boot pass read reviews %q, want none: its search failed before #7", got)
	}
	run.clock.Set(retry)
	run.next(t, "the loop's wait after the refresh that follows the failed pass")
	if got, want := windowReviewLines(t, r), []string{"#7 alice APPROVED"}; !slices.Equal(got, want) {
		t.Fatalf("ReadWindow's reviews after the refresh that follows the failed pass = %q, want %q", got, want)
	}
	if n := windowPassesRead(t, r); n != 0 {
		t.Fatalf("%d repositories recorded after a pass that failed its list, want none", n)
	}
}

func TestAPeriodAnotherProcessServedRunsThePendingRefreshWithoutAPass(t *testing.T) {
	t.Parallel()
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
	recordWindowApproval(t, r, "alice", 7, 7)
	fake.mu.Lock()
	fake.pulls, fake.direct[7] = nil, windowTestPull(7, "main")
	fake.mu.Unlock()
	siblingLeases, err := pgxpool.NewWithConfig(t.Context(), r.pool.Config())
	if err != nil {
		t.Fatal(err)
	}
	defer siblingLeases.Close()
	if !duty.Exclusive(t.Context(), r.logger, siblingLeases, windowReconcileLease, windowTestStart, WindowReconcileInterval, func(context.Context) {}) {
		t.Fatal("the sibling served no period")
	}
	run := startWindowRun(t, r, nil)
	at := run.next(t, "the loop's wait after its boot attempt")
	if got, want := windowReviewLines(t, r), []string{"#7 alice APPROVED"}; !slices.Equal(got, want) {
		t.Fatalf("ReadWindow's reviews after the boot attempt in a period another process served, the loop waiting until %s, = %q, want %q: the pending refresh did not run", at, got, want)
	}
	fake.mu.Lock()
	queueReads := fake.queueReads
	fake.mu.Unlock()
	if n := windowPassesRead(t, r); n != 0 || queueReads != 0 {
		t.Fatalf("Run made a pass after another process served its period: %d repositories recorded, %d queue reads", n, queueReads)
	}
}

type windowFirstBackend struct {
	table string
	pids  chan uint32
}

func (b windowFirstBackend) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(data.SQL, b.table) {
		b.handOn(conn)
	}
	return ctx
}

func (windowFirstBackend) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (b windowFirstBackend) TraceBatchStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	if data.Batch != nil && slices.ContainsFunc(data.Batch.QueuedQueries, func(q *pgx.QueuedQuery) bool {
		return strings.Contains(q.SQL, b.table)
	}) {
		b.handOn(conn)
	}
	return ctx
}

func (windowFirstBackend) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (windowFirstBackend) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

func (b windowFirstBackend) handOn(conn *pgx.Conn) {
	select {
	case b.pids <- conn.PgConn().PID():
	default:
	}
}

type windowPauseEventWrite struct {
	beforeWrite func()
}

func (p windowPauseEventWrite) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(data.SQL, "insert into pull_request_window_facts") {
		p.beforeWrite()
	}
	return ctx
}

func (windowPauseEventWrite) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func TestAnEventWrittenAfterAReadStartsSurvivesThatRead(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, payload, wantHead, wantReview string
		waitForRow, holderWrites, wantDraft bool
	}{
		{"synchronize", `{"kind":"pr","action":"synchronize","repo":"acme/widgets","number":"7","head_sha":"head-7b","base_ref":"main"}`, "head-7b", "", false, false, false},
		{"draft event waiting for a write", `{"kind":"pr","action":"converted_to_draft","repo":"acme/widgets","number":"7","head_sha":"head-7b"}`, "head-7b", "", true, true, true},
		{"draft event waiting for a lock only", `{"kind":"pr","action":"converted_to_draft","repo":"acme/widgets","number":"7","head_sha":"head-7b"}`, "head-7b", "", true, false, true},
		{"submitted review", `{"kind":"review","action":"submitted","repo":"acme/widgets","number":"7","head_sha":"head-7","author":"alice","state":"CHANGES_REQUESTED","review_id":"8","commit_id":"head-7","submitted_at":"2025-01-01T00:00:00Z"}`, "head-7", "CHANGES_REQUESTED", false, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, _ := newWindowTestReconcile(t, &windowTestCI{})
			repo, err := settingRepo("acme/widgets")
			if err != nil {
				t.Fatal(err)
			}
			recordWindowPayload(t, t.Context(), r.pool, map[string]any{"kind": "pr", "action": "opened", "number": "7", "head_sha": "head-7", "base_ref": "main"})
			written := make(chan error, 1)
			var started time.Time
			if tc.waitForRow {
				holder, err := r.pool.Begin(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				defer rollbackOnItsOwnContext(t.Context(), holder)
				if _, err := holder.Exec(t.Context(), `select 1 from pull_request_window_facts where repo = $1 and number = 7 for update`, repo.full); err != nil {
					t.Fatal(err)
				}
				backend := windowFirstBackend{table: "pull_request_window_facts", pids: make(chan uint32, 1)}
				p := storetest.Traced(t, r.pool, backend, nil)
				go func() {
					_, err := RecordWindowEnvelope(t.Context(), p, []string{repo.full}, tc.payload)
					written <- err
				}()
				pid := testwait.Receive(t, "the event's backend", backend.pids)
				if err, early := storetest.WaitForQueuedBehind(t, holder, pid, written); early {
					t.Fatalf("the event answered %v before it queued behind the facts row", err)
				}
				started, err = r.windowClock(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				if tc.holderWrites {
					if _, err := holder.Exec(t.Context(), `
						update pull_request_window_facts set head_sha = 'holder-head', draft = false, updated_at = clock_timestamp()
						where repo = $1 and number = 7`, repo.full); err != nil {
						t.Fatal(err)
					}
				}
				if err := holder.Commit(t.Context()); err != nil {
					t.Fatal(err)
				}
			} else {
				entered, release := make(chan struct{}), make(chan struct{})
				resume := sync.OnceFunc(func() { close(release) })
				t.Cleanup(resume)
				p := storetest.Traced(t, r.pool, windowPauseEventWrite{beforeWrite: sync.OnceFunc(func() {
					close(entered)
					<-release
				})}, nil)
				go func() {
					_, err := RecordWindowEnvelope(t.Context(), p, []string{repo.full}, tc.payload)
					written <- err
				}()
				testwait.Receive(t, "event transaction before its first facts write", entered)
				started, err = r.windowClock(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				resume()
			}
			if err := testwait.Receive(t, "committed event", written); err != nil {
				t.Fatal(err)
			}
			_, err = r.writePull(t.Context(), repo, windowGitHubPull{Number: 7, Head: "head-7", BaseRef: "main"}, true, started, nil, false)
			if err != nil {
				t.Fatal(err)
			}
			var head, review string
			var draft bool
			if err := r.pool.QueryRow(t.Context(), `select head_sha, coalesce(draft, false), coalesce((
				select state from pull_request_reviews where repo = $1 and number = 7 and review_id = 8), '')
				from pull_request_window_facts where repo = $1 and number = 7`, repo.full).Scan(&head, &draft, &review); err != nil {
				t.Fatal(err)
			}
			if head != tc.wantHead || draft != tc.wantDraft || review != tc.wantReview {
				t.Fatalf("event state after the overlapping read = (%s, draft=%t, %q), want (%s, draft=%t, %q)",
					head, draft, review, tc.wantHead, tc.wantDraft, tc.wantReview)
			}
		})
	}
}

func TestAMarkAnEventFencesWhileItWaitsOnTheRowAsksForOneRefresh(t *testing.T) {
	t.Parallel()
	confirmed := func(t *testing.T, r *WindowReconcile) {
		t.Helper()
		recordWindowPayload(t, t.Context(), r.pool, map[string]any{"kind": "pr", "action": "opened", "number": "7", "head_sha": "head-7", "base_ref": "main", "draft": "false"})
		seedWriterApproval(t, t.Context(), r.pool, 7, "alice", "head-7")
	}
	for _, row := range []struct {
		name                    string
		seed                    func(t *testing.T, r *WindowReconcile)
		held                    bool
		touch                   bool
		wakes                   int
		factsRow, reviewsUnread bool
	}{
		{"an unconfirmed approval", func(t *testing.T, r *WindowReconcile) {
			recordWindowApproval(t, r, "alice", 7, 7)
		}, true, true, 1, true, false},
		{"a confirmed approval", confirmed, true, false, 0, true, false},
		{"reviews already unread", func(t *testing.T, r *WindowReconcile) {
			recordWindowApproval(t, r, "alice", 7, 7)
			repo, err := settingRepo("acme/widgets")
			if err != nil {
				t.Fatal(err)
			}
			if err := r.markReviewsUnread(t.Context(), repo, &windowPassCost{}, "the read of page 2 of its reviews failed", 7); err != nil {
				t.Fatal(err)
			}
		}, true, true, 0, true, true},
		{"no facts row", func(t *testing.T, r *WindowReconcile) {
			recordWindowApproval(t, r, "alice", 7, 7)
			if _, err := r.pool.Exec(t.Context(), `delete from pull_request_window_facts where repo = 'acme/widgets' and number = 7`); err != nil {
				t.Fatal(err)
			}
		}, false, false, 0, false, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r, _ := newWindowTestReconcile(t, &windowTestCI{present: true})
			row.seed(t, r)
			events := r.pool
			repo, err := settingRepo("acme/widgets")
			if err != nil {
				t.Fatal(err)
			}
			started, err := r.windowClock(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			olderThanTheRead := func() bool {
				t.Helper()
				var older bool
				if err := events.QueryRow(t.Context(), `
					select updated_at < $2 from pull_request_window_facts where repo = 'acme/widgets' and number = $1`, 7, started).Scan(&older); err != nil {
					t.Fatalf("#7's facts row: %v", err)
				}
				return older
			}
			refresh := listenConn(t, t.Context(), events, MergeWindowRefreshChannel)
			backend := windowFirstBackend{table: "pull_request_window_facts", pids: make(chan uint32, 1)}
			r.pool = storetest.Traced(t, events, backend, nil)
			marked := make(chan error, 1)
			mark := func() {
				_, err := r.markUnread(t.Context(), repo, 7, started, "GitHub answered NOT_FOUND: Could not resolve to a PullRequest with the number of 7.", mergewindow.UnreadState, mergewindow.UnreadReviews)
				marked <- err
			}
			if !row.held {
				mark()
			} else {
				if !olderThanTheRead() {
					t.Fatal("setup: #7's row is not older than the read")
				}
				held, release, committed := make(chan pgx.Tx, 1), make(chan struct{}), make(chan error, 1)
				releaseEvent := sync.OnceFunc(func() { close(release) })
				t.Cleanup(releaseEvent)
				go func() {
					_, err := writeWindowFacts(t.Context(), events, "acme/widgets", 7, "head-7", row.touch, func(tx pgx.Tx) (bool, error) {
						if !row.touch {
							if _, err := tx.Exec(t.Context(), `
								with stamp as materialized (select clock_timestamp() as written_at)
								update pull_request_window_facts f
								set updated_at = stamp.written_at
								from stamp where f.repo = 'acme/widgets' and f.number = 7`); err != nil {
								return false, err
							}
						}
						held <- tx
						<-release
						return true, nil
					})
					committed <- err
				}()
				holder := testwait.Receive(t, "the event's open transaction on #7's row", held)
				go mark()
				pid := testwait.Receive(t, "the mark's backend", backend.pids)
				if err, early := storetest.WaitForQueuedBehind(t, holder, pid, marked); early {
					t.Fatalf("the mark answered %v before it queued behind the event's row lock", err)
				}
				releaseEvent()
				if err := testwait.Receive(t, "the event's commit", committed); err != nil {
					t.Fatalf("the event: %v", err)
				}
			}
			if err := testwait.Receive(t, "the mark", marked); err != nil {
				t.Fatalf("markUnread: %v", err)
			}
			if row.held && olderThanTheRead() {
				t.Fatal("setup: the event's version of #7's row is not newer than the read")
			}
			var wakes []string
			for _, wake := range notificationsBeforeMarker(t, t.Context(), events, refresh, MergeWindowRefreshChannel) {
				wakes = append(wakes, wake.Payload)
			}
			if len(wakes) != row.wakes || slices.ContainsFunc(wakes, func(payload string) bool { return payload != "acme/widgets" }) {
				t.Fatalf("the mark asked for refreshes %q, want %d of acme/widgets", wakes, row.wakes)
			}
			var factsRow, reviewsUnread bool
			if err := events.QueryRow(t.Context(), `
				select count(*) > 0, coalesce(bool_or($2 = any(unread)), false)
				from pull_request_window_facts where repo = 'acme/widgets' and number = $1`, 7, mergewindow.UnreadReviews).Scan(&factsRow, &reviewsUnread); err != nil {
				t.Fatal(err)
			}
			if factsRow != row.factsRow || reviewsUnread != row.reviewsUnread {
				t.Fatalf("#7 after the mark: facts row %t, reviews unread %t; want %t, %t", factsRow, reviewsUnread, row.factsRow, row.reviewsUnread)
			}
		})
	}
}

type windowDueQueryFault struct {
	repo  string
	fault func(context.Context) context.Context
	mu    sync.Mutex
	asked []string
}

func (f *windowDueQueryFault) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if !strings.Contains(data.SQL, "queue_retry_at > clock_timestamp()") || len(data.Args) == 0 {
		return ctx
	}
	repo, _ := data.Args[0].(string)
	f.mu.Lock()
	f.asked = append(f.asked, repo)
	f.mu.Unlock()
	if repo != f.repo {
		return ctx
	}
	return f.fault(ctx)
}

func (*windowDueQueryFault) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (f *windowDueQueryFault) repositories() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.asked)
}

func windowTwoRepositoryApprovals(t *testing.T) (*WindowReconcile, *windowTestGitHub) {
	t.Helper()
	repos := []string{"acme/widgets", "acme/gadgets"}
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true}, repos...)
	seedWindowHead(t, t.Context(), r.pool, "acme/gadgets", 8, "main")
	recordWindowApproval(t, r, "alice", 7, 7)
	if _, err := RecordWindowEnvelope(t.Context(), r.pool, repos, `{"kind":"review","action":"submitted","repo":"acme/gadgets","number":"8","head_sha":"head-8","author":"alice","review_id":"8","state":"approved","commit_id":"head-8","submitted_at":"2026-01-01T00:08:00Z"}`); err != nil {
		t.Fatal(err)
	}
	fake.mu.Lock()
	fake.pulls, fake.direct[7], fake.direct[8] = nil, windowTestPull(7, "main"), windowTestPull(8, "main")
	fake.mu.Unlock()
	return r, fake
}

func windowWriterApproved(t *testing.T, r *WindowReconcile, repo string, number int, reviewer string) bool {
	t.Helper()
	var approved bool
	if err := r.pool.QueryRow(t.Context(), `
		select exists (select from pull_request_reviews
			where repo = $1 and number = $2 and reviewer = $3 and state = 'APPROVED' and write_access)`,
		repo, number, reviewer).Scan(&approved); err != nil {
		t.Fatal(err)
	}
	return approved
}

func TestAFailedDueQueryMarksItsRepositorysApprovalsUnreadAndGoesOn(t *testing.T) {
	t.Parallel()
	r, fake := windowTwoRepositoryApprovals(t)
	injected := errors.New("an injected failure of acme/widgets' due query")
	fault := &windowDueQueryFault{repo: "acme/widgets", fault: func(ctx context.Context) context.Context {
		failed, cancel := context.WithCancelCause(ctx)
		cancel(injected)
		return failed
	}}
	r.pool = storetest.Traced(t, r.pool, fault, nil)
	if err := r.Refresh(t.Context()); err == nil {
		t.Fatal("a refresh whose due query failed returned no error")
	}
	if got, want := fault.repositories(), []string{"acme/widgets", "acme/gadgets"}; !slices.Equal(got, want) {
		t.Fatalf("the refresh asked the due queries of %q, want %q", got, want)
	}
	if !windowReviewsUnread(t, r, "acme/widgets", 7) {
		t.Fatal("the failed due query left acme/widgets#7's unconfirmed approval absent, not unknown")
	}
	if !windowWriterApproved(t, r, "acme/gadgets", 8, "alice") || windowReviewsUnread(t, r, "acme/gadgets", 8) {
		t.Fatal("after acme/widgets' due query failed, the refresh did not read acme/gadgets#8's approval")
	}
	fake.mu.Lock()
	reads := fake.directReads
	fake.mu.Unlock()
	if reads != 1 {
		t.Fatalf("the refresh made %d direct reads, want 1, of acme/gadgets", reads)
	}
}

func TestARefreshEndedAtItsDueQueryMarksThisAndLaterRepositoriesApprovalsUnread(t *testing.T) {
	t.Parallel()
	r, fake := windowTwoRepositoryApprovals(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	fault := &windowDueQueryFault{repo: "acme/widgets", fault: func(query context.Context) context.Context {
		cancel()
		return query
	}}
	r.pool = storetest.Traced(t, r.pool, fault, nil)
	if err := r.Refresh(ctx); err == nil {
		t.Fatal("a refresh whose context ended at its due query returned no error")
	}
	if got, want := fault.repositories(), []string{"acme/widgets"}; !slices.Equal(got, want) {
		t.Fatalf("the refresh asked the due queries of %q, want %q: it stops where its context ends", got, want)
	}
	for _, at := range []struct {
		repo   string
		number int
	}{{"acme/widgets", 7}, {"acme/gadgets", 8}} {
		if !windowReviewsUnread(t, r, at.repo, at.number) {
			t.Errorf("the refresh that ended at acme/widgets' due query left %s#%d's unconfirmed approval absent, not unknown", at.repo, at.number)
		}
	}
	fake.mu.Lock()
	reads := fake.directReads
	fake.mu.Unlock()
	if reads != 0 {
		t.Fatalf("the ended refresh made %d direct reads, want none", reads)
	}
}
