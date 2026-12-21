package delivery

// The merge window's refresh between complete passes (WindowReconcile.Refresh): what a failed,
// fenced or differently spelled read leaves, and that one lane's failure leaves the other to run.

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/pglisten"
	"github.com/sjawhar/envoy/internal/testwait"
)

// windowKeyedCI is a fake of the listener's CI record bucket that keys each record as the bucket
// does (cistore.Key), so a read under another spelling of the repository finds nothing.
type windowKeyedCI map[string]cistore.State

func (c windowKeyedCI) Head(_ context.Context, owner, repo, number, sha string) (cistore.State, bool, error) {
	state, ok := c[cistore.Key(owner, repo, number, sha)]
	return state, ok, nil
}

// A complete pass due while another session holds the reconcile's lease, as a sibling replica's
// refresh holds it, stays owed: once the lease is free this process makes the pass, rather than
// leaving the period with none. The sibling is a second database session holding the lease's
// advisory lock, by its two keys (duty's lease namespace and the name's hashtext). Run's loop runs
// on the reconcile's fake clock (startWindowRun), and the row moves it to the retry the loop arms
// after the refused attempt. Negative control: a Run that moved past the tick when its pass was
// refused would arm its timer for the next period, five minutes on, and make no pass before it.
func TestAPassDueWhileASiblingHoldsTheLeaseStillRuns(t *testing.T) {
	t.Parallel()
	r, _ := newWindowTestReconcile(t, &windowTestCI{present: true})
	var buffer lockedBuffer
	r.logger = slog.New(slog.NewJSONHandler(&buffer, nil))
	sibling, err := pgx.ConnectConfig(t.Context(), r.pool.Config().ConnConfig)
	if err != nil {
		t.Fatal(err)
	}
	defer sibling.Close(context.Background())
	const leaseNamespace = int32(0x4C4F4F50)
	if _, err := sibling.Exec(t.Context(), `select pg_advisory_lock($1, hashtext($2))`, leaseNamespace, windowReconcileLease); err != nil {
		t.Fatal(err)
	}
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
	if _, err := sibling.Exec(t.Context(), `select pg_advisory_unlock($1, hashtext($2))`, leaseNamespace, windowReconcileLease); err != nil {
		t.Fatal(err)
	}
	run.clock.Set(retry)
	run.next(t, "the loop's wait after its retry once the sibling let the lease go")
	if n := windowPassesRead(t, r); n == 0 {
		t.Fatal("no repository read at the retry once the sibling let the lease go: the owed pass did not run")
	}
}

// The spelling returned by a direct read, not the configured lowercase name,
// chooses the CI bucket key.
func TestADirectReadUsesGitHubsSpellingForTheCIRecord(t *testing.T) {
	t.Parallel()
	record := cistore.State{Owner: "Acme", Repo: "Widgets", Number: "7", SHA: "head-7", Generation: 1,
		Checks: map[string]cistore.Check{"ci-ok": {Name: "ci-ok", CheckRunID: 1, Status: "completed", Conclusion: "success"}}}
	r, fake := newWindowTestReconcile(t, windowKeyedCI{cistore.Key("Acme", "Widgets", "7", "head-7"): record})
	pull := windowTestPull(7, "main")
	pull["reviewDecision"] = "APPROVED"
	fake.spelling, fake.direct[7] = "Acme/Widgets", pull
	repo, err := settingRepo("acme/widgets")
	if err != nil {
		t.Fatal(err)
	}
	if err := r.readDirect(t.Context(), repo, []int{7}, &windowPassCost{}); err != nil {
		t.Fatal(err)
	}
	if got := windowCurrentChecks(t, t.Context(), r.pool); got != "checks=head-7 failed=[] passed=[ci-ok] running=[] unread=false" {
		t.Fatalf("checks read through repository spelling %q: %s", fake.spelling, got)
	}
}

func oweRefreshQueue(t *testing.T, r *WindowReconcile, repo string, n int) {
	t.Helper()
	payload := fmt.Sprintf(`{"kind":"pr","action":"enqueued","repo":%q,"number":"%d","head_sha":"head-%d"}`, repo, n, n)
	if _, err := RecordWindowEnvelope(t.Context(), r.pool, []string{repo}, payload); err != nil {
		t.Fatal(err)
	}
}

func oweRefreshLink(t *testing.T, r *WindowReconcile, fake *windowTestGitHub, repo string, n int) {
	t.Helper()
	ctx := t.Context()
	seedReadHead(t, ctx, r.pool, repo, n, "open", "")
	url := fmt.Sprintf("https://github.com/%s/pull/%d", repo, n)
	pull := linkTestPull(n, "the work")
	pull["html_url"] = url
	pull["head"].(map[string]any)["repo"] = map[string]any{"full_name": repo}
	fake.mu.Lock()
	fake.rest[n] = pull
	fake.mu.Unlock()
	markLinks(t, ctx, r.pool, NewAttributor().WithMergeWindow([]string{repo}), url)
	if !linkReadOwed(t, ctx, r.pool, repo, n) {
		t.Fatalf("setup: %s#%d has no link read owed", repo, n)
	}
}

func assertRefreshLink(t *testing.T, r *WindowReconcile, fake *windowTestGitHub, repo string, n, wantReads int, wantOwed bool) {
	t.Helper()
	key := fmt.Sprintf("%s#%d", repo, n)
	got := windowRESTReads(fake)[key]
	owed := linkReadOwed(t, t.Context(), r.pool, repo, n)
	if got != wantReads || owed != wantOwed {
		t.Fatalf("%s: REST reads=%d, link owed=%t; want %d, %t", key, got, owed, wantReads, wantOwed)
	}
}

// A queue refusal that is not a rate limit still lets the same refresh repair
// the repository's outstanding issue link.
func TestARefusedQueueReadLeavesTheLinkReadToRun(t *testing.T) {
	t.Parallel()
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
	oweRefreshQueue(t, r, "acme/widgets", 7)
	oweRefreshLink(t, r, fake, "acme/widgets", 20)
	fake.queueRefused = true
	if err := r.Refresh(t.Context()); err == nil {
		t.Fatal("a refresh whose queue read GitHub refused returned no error")
	}
	assertRefreshLink(t, r, fake, "acme/widgets", 20, 1, false)
}

// The first queue rate limit ends that repository's reads before its links.
// Another repository on the same installation defers its queue without a
// second request, and both link debts remain owed.
func TestARateLimitedQueueReadLeavesUnreachedLinksOwed(t *testing.T) {
	t.Parallel()
	repos := []string{"acme/widgets", "acme/gadgets"}
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true}, repos...)
	for i, repo := range repos {
		oweRefreshQueue(t, r, repo, 7+i)
		oweRefreshLink(t, r, fake, repo, 20+i)
	}
	fake.queueRateLimited = true
	if err := r.Refresh(t.Context()); err == nil {
		t.Fatal("a refresh whose queue read GitHub rate-limited returned no error")
	}
	requireOnlyLimit(t, r, "graphql:installation:1")
	if got := fake.queueReads; got != 1 {
		t.Fatalf("sent %d GitHub queue requests, want only the first repository's", got)
	}
	for i, repo := range repos {
		assertRefreshLink(t, r, fake, repo, 20+i, 0, true)
		var deferred bool
		err := r.pool.QueryRow(t.Context(), `select $3 = any(unread) and queue_retry_at > clock_timestamp()
			from pull_request_window_facts where repo = $1 and number = $2`, repo, 7+i, mergewindow.UnreadQueue).Scan(&deferred)
		if err != nil || !deferred {
			t.Fatalf("%s: queue deferred and unread=%t (%v), want true", repo, deferred, err)
		}
	}
}

// A refusal skips its batch but not the next. A rate limit during head repair
// stops both the rest of its batch and the next batch without undoing prior writes.
func TestDirectReadContinuesPastRefusalButStopsAtRateLimit(t *testing.T) {
	t.Parallel()
	for _, rateLimited := range []bool{false, true} {
		t.Run(fmt.Sprintf("rate_limit=%t", rateLimited), func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
			repo, err := settingRepo("acme/widgets")
			if err != nil {
				t.Fatal(err)
			}
			numbers := make([]int, 21)
			for i := range numbers {
				n := 20 + i
				numbers[i] = n
				seedWindowHead(t, ctx, r.pool, repo.full, n, "main")
				recordWindowPayload(t, ctx, r.pool, map[string]any{
					"kind": "pr", "action": "opened", "number": fmt.Sprint(n), "head_sha": fmt.Sprintf("head-%d", n), "base_ref": "main", "draft": "false",
				})
				pull := windowTestPull(n, "main")
				pull["isDraft"] = true
				fake.direct[n] = pull
			}
			if rateLimited {
				fake.direct[21]["baseRefName"] = "retargeted"
				fake.restRateLimited = true
			} else {
				fake.beforeDirect = func() {
					fake.mu.Lock()
					defer fake.mu.Unlock()
					fake.directRefused = fake.directReads == 0
				}
			}
			if err := r.readDirect(ctx, repo, numbers, &windowPassCost{}); err == nil {
				t.Fatal("a direct read with a GitHub error returned no error")
			}
			wantReads := 2
			if rateLimited {
				wantReads = 1
				if got := windowRESTReads(fake)["acme/widgets#21"]; got != 1 {
					t.Fatalf("head repair made %d REST reads of #21, want 1", got)
				}
			}
			if got := fake.directReads; got != wantReads {
				t.Fatalf("made %d direct reads, want %d", got, wantReads)
			}
			for _, n := range numbers {
				var draft bool
				if err := r.pool.QueryRow(ctx, `select draft from pull_request_window_facts
					where repo = $1 and number = $2`, repo.full, n).Scan(&draft); err != nil {
					t.Fatal(err)
				}
				wantDraft := rateLimited && n <= 21 || !rateLimited && n == 40
				if draft != wantDraft {
					t.Errorf("#%d draft=%t, want %t", n, draft, wantDraft)
				}
			}
		})
	}
}

// A null answer cannot mark state unread over a newer event. A null answer
// without that fence marks it unread until a fresh answer for the known head.
func TestAFencedNullDirectReadDoesNotMarkStateUnread(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
	repo, err := settingRepo("acme/widgets")
	if err != nil {
		t.Fatal(err)
	}
	recordWindowPayload(t, ctx, r.pool, map[string]any{
		"kind": "pr", "action": "opened", "number": "7", "head_sha": "head-7", "base_ref": "main", "draft": "false",
	})
	fake.direct[7] = nil
	fake.beforeDirect = sync.OnceFunc(func() {
		if _, err := RecordWindowEnvelope(ctx, r.pool, []string{repo.full}, `{"kind":"pr","action":"converted_to_draft","repo":"acme/widgets","number":"7","head_sha":"head-7"}`); err != nil {
			t.Error(err)
		}
	})
	assertState := func(wantUnread bool) {
		t.Helper()
		if err := r.readDirect(ctx, repo, []int{7}, &windowPassCost{}); err != nil {
			t.Fatal(err)
		}
		var unread bool
		err := r.pool.QueryRow(ctx, `select $1 = any(unread) from pull_request_window_facts
			where repo = 'acme/widgets' and number = 7`, mergewindow.UnreadState).Scan(&unread)
		if err != nil || unread != wantUnread {
			t.Fatalf("after the direct read: state unread=%t (%v), want %t", unread, err, wantUnread)
		}
	}
	assertState(false) // fenced null
	assertState(true)  // unfenced null
	fake.direct[7] = windowTestPull(7, "main")
	assertState(false) // a fresh answer for the known head
}

// windowReconcileLeaseOf is the reconcile lease's own pool, as the server reserves it.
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

// windowPassesRead is how many repositories a complete pass has recorded.
func windowPassesRead(t *testing.T, r *WindowReconcile) int {
	t.Helper()
	var n int
	if err := r.pool.QueryRow(t.Context(), `select count(*) from merge_window_repositories`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// windowRunLoop is a Run of a window reconcile on a fake clock only the row moves
// (WindowReconcile.clock), which stands at windowTestStart as Run begins, so Run's first due is
// that moment. It keeps, in order, each wait Run's woken loop reports it is about to make
// (WindowReconcile.waiting, duty.WokenLoop.Waiting): the moment the loop's one timer is armed for,
// which the loop arms before it reports, so a move of the fake to that moment fires it. A report
// comes once the attempt before it has returned, so what that attempt wrote is in place when the
// row reads the report.
type windowRunLoop struct {
	clock *clocktest.Fake
	waits testwait.Stream[time.Time]
}

// startWindowRun runs r's Run on the reconcile lease's own pool (windowReconcileLeaseOf) and wake,
// on a fake clock at windowTestStart, until the row ends, and returns the run.
func startWindowRun(t *testing.T, r *WindowReconcile, wake <-chan struct{}) *windowRunLoop {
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
		r.Run(ctx, leases, readinessLeases, sweepLeases, wake)
	}()
	t.Cleanup(func() {
		cancel()
		testwait.Receive(t, "Run to return once its context ended", done)
	})
	return run
}

// startWokenWindowRun is startWindowRun woken by a pglisten.Hub on MergeWindowRefreshChannel over
// r's pool, both run until the row ends, for a row whose change notifies that channel. The hub
// signals its wake once its LISTEN succeeds, and nothing notifies the channel before Run starts,
// so the helper takes that signal itself before it starts Run: left to the loop, it would ask for
// a refresh of its own, whose gap a row would take for its change's. It returns once the boot
// pass's complete read is recorded (ReadWindow's Repository.ReadAt) and the loop, its boot
// attempt returned, reports its wait for the next period (windowTestSecondDue); any other wait
// there fails the row. That report alone does not show that no wake is owed, since the loop
// reports a timed wait before it takes a wake already sent (duty.WokenLoop.Waiting). None is:
// the hub's own was taken, and the boot pass of a row that uses this notifies the channel nowhere:
// no queued pull request, queue request or due link read stands at its start. So each
// gap the loop waits after that is one a notification sent after that asks for. It returns the
// run, the boot pass's ReadAt, and a reader of the repository's ReadAt, false while none is
// recorded.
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

// next waits for the loop's next wait for a moment ahead of the fake's present, and returns that
// moment. A wait for a moment the fake has already reached is passed over: its timer fired as it
// was armed, as the boot attempt's does.
func (run *windowRunLoop) next(t *testing.T, what string) time.Time {
	t.Helper()
	return testwait.Next(t, what, &run.waits, func(at time.Time) bool { return at.After(run.clock.Now()) })
}

// nextGap is next for a wait before Run's second due (windowTestSecondDue), a wake's gap or a
// retry: the waits for that due, which the loop reports while no wake is owed, are passed over.
func (run *windowRunLoop) nextGap(t *testing.T, what string) time.Time {
	t.Helper()
	return testwait.Next(t, what, &run.waits, func(at time.Time) bool { return at.After(run.clock.Now()) && at.Before(windowTestSecondDue) })
}

// A failed scheduled pass is followed a gap later by an ordinary refresh,
// even without a wake channel. That refresh must settle a waiting issue link.
func TestAFailedScheduledPassIsFollowedByARefresh(t *testing.T) {
	t.Parallel()
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
	fake.failListOf = "acme/widgets"
	entered, release := make(chan struct{}), make(chan struct{})
	resume := sync.OnceFunc(func() { close(release) })
	defer resume()
	fake.beforeList = sync.OnceFunc(func() {
		close(entered)
		<-release
	})
	run := startWindowRun(t, r, nil)
	// The ordinary pass already tried its linked heads when it reached the list.
	testwait.Receive(t, "the boot pass's list request", entered)
	oweRefreshLink(t, r, fake, "acme/widgets", 20)
	resume()
	retry := run.next(t, "the loop's wait after its failed boot pass")
	if !retry.Before(windowTestSecondDue) {
		t.Fatalf("after the failed boot pass the loop waits until %s, the next period's due %s: no refresh follows the failed pass", retry, windowTestSecondDue)
	}
	assertRefreshLink(t, r, fake, "acme/widgets", 20, 0, true)
	run.clock.Set(retry)
	run.next(t, "the loop's wait after the refresh that follows the failed pass")
	assertRefreshLink(t, r, fake, "acme/widgets", 20, 1, false)
	if n := windowPassesRead(t, r); n != 0 {
		t.Fatalf("%d repositories recorded after a pass that failed its list, want none", n)
	}
}

// A period another process served lets the pending link refresh run at once,
// with no complete pass of this process.
func TestAPeriodAnotherProcessServedRunsThePendingRefreshWithoutAPass(t *testing.T) {
	t.Parallel()
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
	oweRefreshLink(t, r, fake, "acme/widgets", 20)
	siblingLeases, err := pgxpool.NewWithConfig(t.Context(), r.pool.Config())
	if err != nil {
		t.Fatal(err)
	}
	defer siblingLeases.Close()
	if !duty.Exclusive(t.Context(), r.logger, siblingLeases, windowReconcileLease, windowTestStart, WindowReconcileInterval, func(context.Context) {}) {
		t.Fatal("the sibling served no period")
	}
	run := startWindowRun(t, r, nil)
	run.next(t, "the loop's wait after its boot attempt")
	assertRefreshLink(t, r, fake, "acme/widgets", 20, 1, false)
	fake.mu.Lock()
	queueReads := fake.queueReads
	fake.mu.Unlock()
	if n := windowPassesRead(t, r); n != 0 || queueReads != 0 {
		t.Fatalf("Run made a pass after another process served its period: %d repositories recorded, %d queue reads", n, queueReads)
	}
}

// windowFirstBackend hands on pids, once, the backend of the first statement naming table on the
// pool it traces (storetest.Traced): the one connection the call under test waits on.
type windowFirstBackend struct {
	table string
	pids  chan uint32
}

func (b windowFirstBackend) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(data.SQL, b.table) {
		select {
		case b.pids <- conn.PgConn().PID():
		default:
		}
	}
	return ctx
}

func (windowFirstBackend) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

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
			wrote, err := r.writePull(t.Context(), repo, windowGitHubPull{Number: 7, Head: "head-7", BaseRef: "main"}, true, started)
			if err != nil || wrote {
				t.Fatalf("overlapping read wrote=%t, err=%v; want the event to fence it", wrote, err)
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

// markUnread must see the event's committed version even when its SELECT FOR
// UPDATE started before that commit. Neither a fenced mark nor a mark for
// a missing row may write ordinary state or ask for a refresh.
func TestAStateMarkWaitingOnAnEventHonorsTheFence(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name                string
		held, touch, unread bool
	}{
		{"event touches the row", true, true, false},
		{"event writes the row itself", true, false, false},
		{"state already unread", true, true, true},
		{"no facts row", false, false, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			r, _ := newWindowTestReconcile(t, &windowTestCI{present: true})
			events := r.pool
			repo, err := settingRepo("acme/widgets")
			if err != nil {
				t.Fatal(err)
			}
			if row.held {
				payload := map[string]any{
					"kind": "pr", "action": "opened", "number": "7", "head_sha": "head-7", "base_ref": "main",
				}
				if !row.unread {
					payload["draft"] = "false"
				}
				recordWindowPayload(t, ctx, events, payload)
			}
			started, err := r.windowClock(ctx)
			if err != nil {
				t.Fatal(err)
			}
			refresh := listenConn(t, ctx, events, MergeWindowRefreshChannel)
			marked := make(chan error, 1)
			mark := func() {
				changed, err := r.markUnread(ctx, repo, 7, started, "GitHub answered no pull request", mergewindow.UnreadState)
				if err == nil && changed {
					err = errors.New("the stale or missing row was marked unread")
				}
				marked <- err
			}
			if !row.held {
				mark()
			} else {
				backend := windowFirstBackend{table: "pull_request_window_facts", pids: make(chan uint32, 1)}
				r.pool = storetest.Traced(t, events, backend, nil)
				held, release, committed := make(chan pgx.Tx, 1), make(chan struct{}), make(chan error, 1)
				releaseEvent := sync.OnceFunc(func() { close(release) })
				defer releaseEvent()
				go func() {
					_, err := writeWindowFacts(ctx, events, repo.full, 7, "head-7", row.touch, func(tx pgx.Tx) (bool, error) {
						if !row.touch {
							if _, err := tx.Exec(ctx, `update pull_request_window_facts set updated_at = clock_timestamp()
								where repo = $1 and number = 7`, repo.full); err != nil {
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
					t.Fatal(err)
				}
			}
			if err := testwait.Receive(t, "the mark", marked); err != nil {
				t.Fatal(err)
			}
			var exists, unread, newer bool
			if err := events.QueryRow(ctx, `
				select count(*) > 0, coalesce(bool_or($1 = any(unread)), false), coalesce(bool_or(updated_at > $2), false)
				from pull_request_window_facts where repo = 'acme/widgets' and number = 7`,
				mergewindow.UnreadState, started).Scan(&exists, &unread, &newer); err != nil {
				t.Fatal(err)
			}
			if exists != row.held || unread != row.unread || newer != row.held {
				t.Fatalf("after the mark: row=%t unread=%t newer=%t, want %t %t %t", exists, unread, newer, row.held, row.unread, row.held)
			}
			if wake := notifiedBeforeMarker(t, ctx, events, refresh, MergeWindowRefreshChannel); wake != nil {
				t.Fatalf("a mark that wrote nothing asked for a refresh: %q", wake.Payload)
			}
		})
	}
}

// windowDueQueryFault lets the real due query fail independently of the refresh
// context, or lets that query be the point at which the refresh is canceled.
type windowDueQueryFault struct {
	repo  string
	fault func(context.Context) context.Context
	asked []string
}

func (f *windowDueQueryFault) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if !strings.Contains(data.SQL, "queue_retry_at > clock_timestamp()") || len(data.Args) == 0 {
		return ctx
	}
	repo, _ := data.Args[0].(string)
	f.asked = append(f.asked, repo)
	if repo == f.repo {
		return f.fault(ctx)
	}
	return ctx
}

func (*windowDueQueryFault) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func TestRefreshDueQueryFailureOnlyStopsOnCancellation(t *testing.T) {
	t.Parallel()
	for _, canceled := range []bool{false, true} {
		t.Run(fmt.Sprintf("refresh_canceled=%t", canceled), func(t *testing.T) {
			t.Parallel()
			repos := []string{"acme/widgets", "acme/gadgets"}
			r, fake := newWindowTestReconcile(t, &windowTestCI{present: true}, repos...)
			for i, repo := range repos {
				oweRefreshLink(t, r, fake, repo, 20+i)
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			fault := &windowDueQueryFault{repo: repos[0], fault: func(query context.Context) context.Context {
				if canceled {
					cancel()
					return query
				}
				failed, fail := context.WithCancel(query)
				fail()
				return failed
			}}
			r.pool = storetest.Traced(t, r.pool, fault, nil)
			if err := r.Refresh(ctx); err == nil {
				t.Fatal("a refresh whose due query failed returned no error")
			}
			wantRepos, wantReads := repos, 1
			if canceled {
				wantRepos, wantReads = repos[:1], 0
			}
			if !slices.Equal(fault.asked, wantRepos) {
				t.Fatalf("the refresh asked the due queries of %q, want %q", fault.asked, wantRepos)
			}
			assertRefreshLink(t, r, fake, repos[0], 20, 0, true)
			assertRefreshLink(t, r, fake, repos[1], 21, wantReads, canceled)
		})
	}
}
