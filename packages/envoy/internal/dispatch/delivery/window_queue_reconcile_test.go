package delivery

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// windowQueueBasis is #n's queue place as ReadWindow answers it, and whether Ready finds it
// ready on the queued basis alone (no approval is given).
func windowQueueBasis(t *testing.T, r *WindowReconcile, n int) string {
	t.Helper()
	facts := windowFactsOf(t, r, n).Facts
	ready := mergewindow.Ready(mergewindow.PullRequest{Number: n, Head: fmt.Sprintf("head-%d", n), FactsHead: facts.HeadSHA, Queued: facts.Queued, Unread: facts.Unread}, []string{"ci-ok"}, mergewindow.ApprovalCheck{})
	return fmt.Sprintf("queued=%t unread=%t basis=%q", facts.Queued, slices.Contains(facts.Unread, mergewindow.UnreadQueue), ready.Basis)
}

// A queue read that the window's former holder began before it lost the lease, and that the
// successor's read overtook, writes nothing, whether GitHub answered it (late answer) or refused
// it (late failure): the pull request facts hold #7 out of the queue and #8 in it
// (windowQueueBasis), the repository record the successor's checks (ReadWindow), and the queue
// record the successor's #8 alone (LoadWindowSnapshot).
func TestAMergeWindowQueueReadOfAHolderThatLostItsLeaseIsRefused(t *testing.T) {
	t.Parallel()
	for _, failed := range []bool{false, true} {
		name := "late answer"
		if failed {
			name = "late failure"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
			const repo = "acme/widgets"
			seedWindowHead(t, ctx, r.pool, repo, 8, "main")
			entry := func(n int) []any {
				return []any{map[string]any{
					"headCommit":  map[string]any{"oid": fmt.Sprintf("group-%d", n)},
					"pullRequest": map[string]any{"number": n, "headRefOid": fmt.Sprintf("head-%d", n)},
				}}
			}
			fake.mu.Lock()
			fake.queue = entry(7)
			fake.direct[8] = windowTestPull(8, "main")
			fake.mu.Unlock()
			if err := r.Pass(ctx); err != nil {
				t.Fatalf("record the initial queue: %v", err)
			}

			// Close just the lease connection, not the former holder's write pool or read context.
			oldLease, err := pgx.ConnectConfig(ctx, r.pool.Config().ConnConfig)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = oldLease.Close(ctx) }()
			if _, err := oldLease.Exec(ctx, `select pg_advisory_lock($1, hashtext($2))`, duty.LeaseNamespace, windowReconcileLease); err != nil {
				t.Fatal(err)
			}
			newer := NewWindowReconcile(r.pool, r.github, r.ci, r.repos, r.logger)
			newer.clock = clocktest.New(windowTestStart)
			formerClock := r.clock.(*clocktest.Fake)
			// A one-second query arms a two-second pace wait after its answer, before any
			// queue write. Keep that wait held until the successor has committed its read.
			fake.mu.Lock()
			fake.beforeQueue = sync.OnceFunc(func() { formerClock.Advance(time.Second) })
			fake.queueRefused = failed
			fake.mu.Unlock()
			done := make(chan error, 1)
			go func() {
				defer close(done)
				done <- r.Pass(ctx)
			}()
			defer func() {
				cancel()
				if err, ok := <-done; ok && err != nil && !errors.Is(err, context.Canceled) {
					t.Errorf("cancel the former holder's pass: %v", err)
				}
			}()
			formerClock.AwaitArmedAt(t, "the former holder's pace wait after the old queue answer", windowTestStart.Add(3*time.Second))
			if err := oldLease.Close(ctx); err != nil {
				t.Fatal(err)
			}

			fake.mu.Lock()
			fake.queue, fake.queueRefused = entry(8), false
			fake.mu.Unlock()
			lease := windowReconcileLeaseOf(t, newer)
			testwait.Eventually(t, "the successor takes the lease", func() bool {
				return duty.Exclusive(ctx, newer.logger, lease, windowReconcileLease, time.Time{}, 0,
					func(ctx context.Context) { err = newer.Pass(ctx) })
			})
			if err != nil {
				t.Fatalf("the successor's pass failed: %v", err)
			}
			latest, err := ReadWindow(ctx, r.pool, repo)
			if err != nil || latest.Repository == nil || !slices.Equal(latest.Repository.RequiredChecks, []string{"CodeQL", "ci-ok"}) {
				t.Fatalf("the successor's repository = %+v, %v; want the current checks", latest.Repository, err)
			}
			formerClock.Advance(2 * time.Second)
			if err := testwait.Receive(t, "the former holder finished", done); (err != nil) != failed {
				t.Fatalf("former holder's pass = %v; want failure: %t", err, failed)
			}
			wantQueue := []mergewindow.QueueEntry{{Number: 8, Head: "head-8", Group: "group-8"}}
			if s, err := r.attributor.LoadWindowSnapshot(ctx, r.pool, repo, windowSnapshotNow(t, ctx, r.pool)); err != nil || !slices.Equal(s.Queue, wantQueue) {
				t.Fatalf("the queue record after the former holder's pass = %+v, %v; want the successor's alone, %+v", s.Queue, err, wantQueue)
			}

			// A pass can commit its queue before a successor takes over but reach its repository
			// upsert after the successor. The older complete read must also be refused.
			old := windowQueue{branch: "old-main", base: "old-base", started: latest.Repository.ReadAt.Add(-time.Second)}
			if err := r.writeRepository(ctx, repo, old, windowRulesRead{required: []string{"old-check"}}, latest.Repository.BaseSHA); err != nil {
				t.Fatal(err)
			}
			if got, want := windowQueueBasis(t, r, 7), `queued=false unread=false basis=""`; got != want {
				t.Errorf("the PR that left the queue = %s, want %s", got, want)
			}
			if got, want := windowQueueBasis(t, r, 8), `queued=true unread=false basis="queued"`; got != want {
				t.Errorf("the PR that joined the queue = %s, want %s", got, want)
			}
			after, err := ReadWindow(ctx, r.pool, repo)
			if err != nil || after.Repository == nil {
				t.Fatalf("read the repository after the old write: %+v, %v", after.Repository, err)
			}
			got, want := after.Repository, latest.Repository
			if got.DefaultBranch != want.DefaultBranch || got.BaseSHA != want.BaseSHA ||
				!got.ReadAt.Equal(want.ReadAt) || !slices.Equal(got.RequiredChecks, want.RequiredChecks) {
				t.Fatalf("the old write changed the repository to %+v, want %+v", got, want)
			}
		})
	}
}

// A queue read must not clear the pending refresh of a move committed after that read began.
func TestAReconcileWriteDoesNotUndoANewerEvent(t *testing.T) {
	t.Parallel()
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
	seedApprovedSeven(t, t.Context(), r.pool, "head-7")
	entered, release := make(chan struct{}), make(chan struct{})
	fake.mu.Lock()
	fake.pulls = nil
	fake.beforeQueue = sync.OnceFunc(func() { close(entered); <-release })
	fake.mu.Unlock()
	done := make(chan error, 1)
	go func() { done <- r.Pass(t.Context()) }()
	testwait.Receive(t, "the queue read began", entered)
	if _, err := RecordWindowEnvelope(t.Context(), r.pool, []string{"acme/widgets"}, `{"kind":"pr","repo":"acme/widgets","number":"7","action":"enqueued","head_sha":"head-7"}`); err != nil {
		t.Fatal(err)
	}
	close(release)
	if err := testwait.Receive(t, "the pass ended", done); err != nil {
		t.Fatalf("Pass: %v", err)
	}
	if got, want := windowQueueBasis(t, r, 7), `queued=false unread=true basis=""`; got != want {
		t.Fatalf("the pass changed the queue observation to %s, want %s", got, want)
	}
}

func TestAReconciledRetargetInvalidatesTheLastQueuePlace(t *testing.T) {
	t.Parallel()
	for _, unread := range []bool{false, true} {
		t.Run(fmt.Sprintf("stack_unread=%t", unread), func(t *testing.T) {
			t.Parallel()
			r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
			fake.mu.Lock()
			fake.queue = []any{map[string]any{
				"headCommit":  map[string]any{"oid": "group-7"},
				"pullRequest": map[string]any{"number": 7, "headRefOid": "head-7"},
			}}
			fake.mu.Unlock()
			if err := r.Pass(t.Context()); err != nil {
				t.Fatal(err)
			}
			repo := windowRepo{full: "acme/widgets", owner: "acme", name: "widgets"}
			observe := func(base string, stackUnread bool) {
				t.Helper()
				// The read begins on the database's clock, the one its write's fence compares the
				// events' writes against (windowClock).
				started, err := r.windowClock(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				wrote, err := r.writePull(t.Context(), repo, windowGitHubPull{
					Number: 7, Head: "head-7", BaseRef: base, StackUnread: stackUnread,
				}, true, started, nil, false)
				if err != nil || !wrote {
					t.Fatalf("record the pull at base %q: wrote=%t, %v", base, wrote, err)
				}
			}
			observe("main", false)
			if got, want := windowQueueBasis(t, r, 7), `queued=true unread=false basis="queued"`; got != want {
				t.Fatalf("the current base lost its queue place: got %s, want %s", got, want)
			}
			// GitHub's pull read sees the new base before the edit and dequeue events arrive.
			observe("branch-8", unread)
			if got, want := windowQueueBasis(t, r, 7), `queued=true unread=true basis=""`; got != want {
				t.Fatalf("the previous base still grants readiness: got %s, want %s", got, want)
			}
		})
	}
}

// A partial queue read retains the last observed membership but marks it unread. Only a later
// queue read can reestablish that membership.
func TestAQueueEntryWithNoPullRequestMarksTheQueuedRowsUnread(t *testing.T) {
	t.Parallel()
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
	seedWindowHead(t, t.Context(), r.pool, "acme/widgets", 8, "main")
	fake.mu.Lock()
	fake.pulls = append(fake.pulls, windowTestPull(8, "main"))
	queued := map[string]any{"headCommit": map[string]any{"oid": "group-9"}, "pullRequest": map[string]any{"number": 8, "headRefOid": "head-8"}}
	fake.queue = []any{queued}
	fake.mu.Unlock()
	if err := r.Pass(t.Context()); err != nil {
		t.Fatalf("initial queue read: %v", err)
	}
	fake.mu.Lock()
	fake.queue = []any{map[string]any{"headCommit": map[string]any{"oid": "group-9"}, "pullRequest": nil}}
	fake.mu.Unlock()
	if err := r.Pass(t.Context()); err != nil {
		t.Fatalf("a queue entry with no pull request failed the read of the repository: %v", err)
	}
	read, err := ReadWindow(t.Context(), r.pool, "acme/widgets")
	if err != nil || read.Repository == nil || !slices.Equal(read.MergeGroups, []string{"group-9"}) {
		t.Fatalf("after a partial queue: repository %+v, groups %v, %v; want the read recorded and group-9", read.Repository, read.MergeGroups, err)
	}
	facts := windowFactsOf(t, r, 8).Facts
	ready := mergewindow.Ready(mergewindow.PullRequest{Number: 8, Head: "head-8", FactsHead: facts.HeadSHA, Queued: facts.Queued, Unread: facts.Unread}, []string{"ci-ok"}, mergewindow.ApprovalCheck{})
	if !facts.Queued || !slices.Contains(facts.Unread, mergewindow.UnreadQueue) || ready.Ready || ready.Unread == "" {
		t.Fatalf("#8 after a partial queue read = %+v, Ready %+v; want prior membership unread and not ready", facts, ready)
	}
	fake.mu.Lock()
	fake.queue = []any{queued}
	fake.mu.Unlock()
	if err := r.Pass(t.Context()); err != nil {
		t.Fatalf("Pass: %v", err)
	}
	if got, want := factsRow(t, r, 8), "head=head-8 queued=true failed=[] checks=head-8 unread=[]"; got != want {
		t.Fatalf("#8 after a complete queue read confirms its queue place = %s, want %s", got, want)
	}
	fake.mu.Lock()
	fake.queue = nil
	fake.mu.Unlock()
	if err := r.Pass(t.Context()); err != nil {
		t.Fatalf("Pass: %v", err)
	}
	if windowFactsOf(t, r, 8).Facts.Queued {
		t.Fatal("a complete queue read with no entry left #8 queued")
	}
}

// A merge group GitHub destroyed while a queue read that still listed it was in flight stays
// destroyed: the read's record of the group cannot open it again, and ReadWindow answers no
// destroyed group.
func TestADestroyedMergeGroupStaysDestroyed(t *testing.T) {
	t.Parallel()
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
	fake.mu.Lock()
	fake.queue = []any{map[string]any{"headCommit": map[string]any{"oid": "group-9"}, "pullRequest": map[string]any{"number": 7, "headRefOid": "head-7"}}}
	fake.beforeQueue = sync.OnceFunc(func() {
		if _, err := RecordWindowEnvelope(t.Context(), r.pool, []string{"acme/widgets"}, `{"kind":"merge_group","action":"destroyed","repo":"acme/widgets","head_sha":"group-9","head_ref":"queue","base_sha":"base"}`); err != nil {
			t.Error(err)
		}
	})
	fake.mu.Unlock()
	if err := r.Pass(t.Context()); err != nil {
		t.Fatalf("Pass: %v", err)
	}
	if read, err := ReadWindow(t.Context(), r.pool, "acme/widgets"); err != nil || len(read.MergeGroups) != 0 {
		t.Fatalf("the merge groups after a queue read that listed a group destroyed during it = %v, %v; want none", read.MergeGroups, err)
	}
}

// GitHub leaves a pull request's updated_at as it is when the pull request enters or leaves the
// merge queue, so every queue move of one pull request can carry the same time, and Dispatch's
// redelivery can replay one an hour later. A queue move is a reason to read the queue, never the
// queue's answer: until a read of the queue that began after it, the pull request is ready on no
// queued basis, and the read's answer is what it holds after.
func TestQueueRefreshReadsCurrentMembership(t *testing.T) {
	t.Parallel()
	const tied = "2026-11-29T12:53:35Z"
	move := func(action string) string {
		return fmt.Sprintf(`{"kind":"pr","repo":"acme/widgets","number":"7","action":%q,"head_sha":"head-7","base_ref":"main","draft":"false","updated_at":%q}`, action, tied)
	}
	record := func(t *testing.T, r *WindowReconcile, payloads ...string) {
		t.Helper()
		for _, payload := range payloads {
			if _, err := RecordWindowEnvelope(t.Context(), r.pool, []string{"acme/widgets"}, payload); err != nil {
				t.Fatal(err)
			}
		}
	}
	t.Run("tied moves replayed before the reconciliation", func(t *testing.T) {
		t.Parallel()
		r, _ := newWindowTestReconcile(t, &windowTestCI{present: true})
		seedApprovedSeven(t, t.Context(), r.pool, "head-7")
		record(t, r, move("enqueued"), move("dequeued"), move("enqueued"))
		if got, want := windowQueueBasis(t, r, 7), `queued=false unread=true basis=""`; got != want {
			t.Fatalf("#7 after tied queue moves and no read = %s, want %s", got, want)
		}
		if err := r.Pass(t.Context()); err != nil {
			t.Fatalf("Pass: %v", err)
		}
		if got, want := windowQueueBasis(t, r, 7), `queued=false unread=false basis=""`; got != want {
			t.Fatalf("#7 after a queue read that holds no entry = %s, want %s", got, want)
		}
	})
	t.Run("a tied move replayed after the reconciliation", func(t *testing.T) {
		t.Parallel()
		r, _ := newWindowTestReconcile(t, &windowTestCI{present: true})
		if err := r.Pass(t.Context()); err != nil {
			t.Fatalf("Pass: %v", err)
		}
		record(t, r, move("enqueued"))
		if got, want := windowQueueBasis(t, r, 7), `queued=false unread=true basis=""`; got != want {
			t.Fatalf("#7 after an enqueue replayed after the read = %s, want %s", got, want)
		}
	})
	t.Run("a move during a queue read needs another read", func(t *testing.T) {
		t.Parallel()
		r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
		ctx := t.Context()
		// Run's woken loop waits its gap before each refresh a wake asks for, on the reconcile's
		// fake clock, and the row moves the fake to the gap's end. The hub's own wake after its
		// LISTEN is taken before Run starts, and the loop waits for the next period with no wake
		// owed once the boot pass is done (startWokenWindowRun): so the first move's notification
		// is the only cause of the loop's first gap, and the second move's the only possible cause
		// of its second.
		run, boot, readAt := startWokenWindowRun(t, r)
		entered, release := make(chan struct{}), make(chan struct{})
		fake.mu.Lock()
		fake.queue = []any{map[string]any{"pullRequest": map[string]any{"number": 7, "headRefOid": "head-7"}, "headCommit": map[string]any{"oid": "group-7"}}}
		fake.beforeQueue = func() {
			select {
			case entered <- struct{}{}:
			case <-ctx.Done():
				return
			}
			select {
			case <-release:
			case <-ctx.Done():
			}
		}
		fake.mu.Unlock()
		waitForRead := func() {
			t.Helper()
			select {
			case <-entered:
			case <-testwait.Context(t).Done():
				t.Fatal("no queue read followed the committed queue move")
			}
		}
		record(t, r, move("enqueued"))
		run.clock.Set(run.nextGap(t, "the loop's gap before the refresh the queue move wakes"))
		waitForRead()
		record(t, r, move("dequeued"))
		release <- struct{}{}
		run.clock.Set(run.nextGap(t, "the loop's gap before the refresh the second move wakes"))
		waitForRead()
		if got, want := windowQueueBasis(t, r, 7), `queued=false unread=true basis=""`; got != want {
			t.Fatalf("read predating the second move recorded %s, want %s", got, want)
		}
		release <- struct{}{}
		testwait.Until(t, "the queue read following the second move", func() (string, bool) {
			basis := windowQueueBasis(t, r, 7)
			return basis, basis == `queued=true unread=false basis="queued"`
		})
		if at, _ := readAt(); !at.Equal(boot) {
			t.Fatalf("a queue move repeated the full reconcile: %s became %s", boot, at)
		}
	})
	t.Run("a refusal retains the observation and a successful read releases the retry", func(t *testing.T) {
		t.Parallel()
		r, fake := newWindowTestReconcile(t, &windowTestCI{})
		ctx := t.Context()
		fake.mu.Lock()
		fake.pulls = nil
		pull := windowTestPull(7, "main")
		pull["latestOpinionatedReviews"] = map[string]any{
			"pageInfo": map[string]any{"hasNextPage": false},
			"nodes":    []any{},
		}
		fake.direct[7] = pull
		fake.queue = []any{map[string]any{"pullRequest": map[string]any{"number": 7, "headRefOid": "head-7"}, "headCommit": map[string]any{"oid": "group-7"}}}
		fake.mu.Unlock()
		record(t, r, move("enqueued"))
		if err := r.Refresh(ctx); err != nil {
			t.Fatal(err)
		}
		if got, want := windowQueueBasis(t, r, 7), `queued=true unread=false basis="queued"`; got != want {
			t.Fatalf("initial queue read = %s, want %s", got, want)
		}
		fake.mu.Lock()
		fake.queue, fake.queueRefused = nil, true
		fake.mu.Unlock()
		record(t, r, move("dequeued"))
		if err := r.Refresh(ctx); err == nil {
			t.Fatal("a refused queue read returned success")
		}
		const pending = `queued=true unread=true basis=""`
		if got := windowQueueBasis(t, r, 7); got != pending {
			t.Fatalf("refused queue read = %s, want %s", got, pending)
		}
		fake.mu.Lock()
		reads := fake.queueReads
		fake.mu.Unlock()
		if err := r.Refresh(ctx); err != nil {
			t.Fatalf("wake during retry delay: %v", err)
		}
		fake.mu.Lock()
		if got := fake.queueReads; got != reads {
			fake.mu.Unlock()
			t.Fatalf("wake during retry delay made %d queue reads, want %d", got, reads)
		}
		fake.queueRefused = false
		fake.beforeQueue = func() {
			if _, err := RecordWindowEnvelope(ctx, r.pool, []string{"acme/widgets"}, move("dequeued")); err != nil {
				t.Errorf("record move while the read is in flight: %v", err)
			}
		}
		fake.mu.Unlock()
		if err := r.Pass(ctx); err != nil {
			t.Fatal(err)
		}
		if got := windowQueueBasis(t, r, 7); got != pending {
			t.Fatalf("read that began before the new queue move = %s, want %s", got, pending)
		}
		fake.mu.Lock()
		fake.beforeQueue = nil
		fake.mu.Unlock()
		if err := r.Refresh(ctx); err != nil {
			t.Fatal(err)
		}
		fake.mu.Lock()
		gotReads := fake.queueReads
		fake.mu.Unlock()
		if gotReads != reads+2 {
			t.Fatalf("complete pass and the following refresh made %d queue reads, want 2", gotReads-reads)
		}
		window, err := ReadWindow(ctx, r.pool, "acme/widgets")
		if err != nil {
			t.Fatal(err)
		}
		if len(window.PullRequests) != 0 {
			t.Fatalf("the departure should leave no verdict candidates, got %+v", window.PullRequests)
		}
	})
}

// A queue refresh reads through the reconcile's own pace: the queue moves of three pull requests,
// a push to one already waiting for the read among them, fold into one read of the queue, that
// read's query is followed by a wait of twice the query's time, as every query of a complete pass
// is (githubapp.GraphQLWait at the reconcile's share), and a refresh with no move left to answer
// asks GitHub nothing. Each query takes took on the reconcile's clock, a fake the fake GitHub
// moves that far as it begins to answer it, and each wait is a timer the pace arms on that clock
// (windowPace).
func TestAQueueRefreshKeepsTheWindowsGraphQLPace(t *testing.T) {
	t.Parallel()
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
	const took = 1234 * time.Millisecond
	pace := newWindowPace(t, took)
	r.clock = pace.clock
	fake.mu.Lock()
	fake.beforeQuery = pace.query
	fake.mu.Unlock()
	for _, move := range []string{
		`{"kind":"pr","repo":"acme/widgets","number":"7","action":"enqueued","head_sha":"head-7"}`,
		`{"kind":"pr","repo":"acme/widgets","number":"8","action":"dequeued","head_sha":"head-8"}`,
		`{"kind":"pr","repo":"acme/widgets","number":"9","action":"enqueued","head_sha":"head-9"}`,
		`{"kind":"pr","repo":"acme/widgets","number":"9","action":"synchronize","head_sha":"head-9b"}`,
	} {
		if _, err := RecordWindowEnvelope(t.Context(), r.pool, []string{"acme/widgets"}, move); err != nil {
			t.Fatal(err)
		}
	}
	var waits []time.Duration
	for range 2 {
		spans, _, err := pace.run(t, func() error { return r.Refresh(t.Context()) })
		if err != nil {
			t.Fatalf("Refresh: %v", err)
		}
		waits = append(waits, spans...)
	}
	if armed := pace.clock.Armed(); len(armed) != 0 {
		t.Fatalf("armed on the reconcile's clock after both refreshes = %v, want nothing", armed)
	}
	var waiting int
	if err := r.pool.QueryRow(t.Context(), `select count(*) from pull_request_window_facts where queue_request is not null`).Scan(&waiting); err != nil || waiting != 0 {
		t.Fatalf("%d rows still wait for a queue read (%v), want none", waiting, err)
	}
	fake.mu.Lock()
	reads, direct, reviews := fake.queueReads, fake.directReads, fake.reviewPages
	fake.mu.Unlock()
	if reads != 1 || direct != 0 || reviews != 0 || !slices.Equal(waits, []time.Duration{2 * took}) {
		t.Fatalf("two refreshes after three moves read the queue %d times, %d direct pages and %d review pages, with waits %v; want one read of the queue, no other pages and a wait of %s", reads, direct, reviews, waits, 2*took)
	}
}

// A queue read whose answer leaves every row as it was writes no row, so it wakes no evaluator:
// the window's tables notify the evaluator only for a statement that changed a row, and each
// notification makes the evaluator read the window again. #7 is queued and #8 is not; the first
// read, which queues #7, is heard, and a second read of the same queue is heard by no listener.
// Negative control: a read that rewrote #7's unchanged row would be heard the second time.
func TestAnUnchangedQueueReadWakesNoEvaluator(t *testing.T) {
	t.Parallel()
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
	seedWindowHead(t, t.Context(), r.pool, "acme/widgets", 8, "main")
	recordWindowPayload(t, t.Context(), r.pool, map[string]any{"kind": "pr", "action": "labeled", "number": "8", "head_sha": "head-8", "base_ref": "main", "draft": "false"})
	fake.mu.Lock()
	fake.queue = []any{map[string]any{"headCommit": map[string]any{"oid": "group-7"}, "pullRequest": map[string]any{"number": 7, "headRefOid": "head-7"}}}
	fake.mu.Unlock()
	repo, err := settingRepo("acme/widgets")
	if err != nil {
		t.Fatal(err)
	}
	for _, read := range []struct {
		name  string
		heard bool
	}{{"the first read, which queues #7", true}, {"a second read of the same queue", false}} {
		conn := listenConn(t, t.Context(), r.pool, mergewindow.MergeWindowChannel)
		if _, _, err := r.readQueue(t.Context(), repo, &windowPassCost{}); err != nil {
			t.Fatalf("%s: %v", read.name, err)
		}
		requireNotifiedBeforeMarker(t, t.Context(), r.pool, conn, mergewindow.MergeWindowChannel, read.name, read.heard)
	}
}

// A queue read records the queue as GitHub answered it, front first, and LoadWindowSnapshot
// answers it: each entry's pull request at its head, its merge group's commit where GitHub builds
// one, an entry GitHub names no pull request for, and whether a client put an entry in against a
// held verdict, the window's check posted at the entry's head a failure when a read first found it
// there. That fact stays with the entry while it stays at that head, though the window then posts
// its queued success there. Before the first read the snapshot names the queue as not read, and
// an empty queue is read as empty. Each pull request's approval carries the time it was given.
func TestAQueueReadRecordsTheQueueInOrder(t *testing.T) {
	t.Parallel()
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
	seedApprovedSeven(t, t.Context(), r.pool, "head-7")
	seedWindowHead(t, t.Context(), r.pool, "acme/widgets", 8, "main")
	fake.mu.Lock()
	fake.pulls = append(fake.pulls, windowTestPull(8, "main"))
	fake.mu.Unlock()
	snapshot := func(step string) mergewindow.Snapshot {
		t.Helper()
		s, err := windowAttributor().LoadWindowSnapshot(t.Context(), r.pool, "acme/widgets", windowSnapshotNow(t, t.Context(), r.pool))
		if err != nil {
			t.Fatalf("%s: %v", step, err)
		}
		return s
	}
	if s := snapshot("before any read"); s.QueueUnread != "the merge queue of acme/widgets" || len(s.Queue) != 0 {
		t.Fatalf("before any read the queue is %+v, unread %q; want it not read", s.Queue, s.QueueUnread)
	}
	posted := func(head, conclusion string) {
		t.Helper()
		if _, err := r.pool.Exec(t.Context(), `
			insert into merge_window_verdicts (repo, head_sha, check_run_id, conclusion, title, summary_sha256, posted_at)
			values ('acme/widgets', $1, 1, $2, '', '', now())
			on conflict (repo, head_sha) do update set conclusion = excluded.conclusion`, head, conclusion); err != nil {
			t.Fatal(err)
		}
	}
	posted("head-7", "success")
	posted("head-8", "failure")
	read := func(step string, entries ...any) []mergewindow.QueueEntry {
		t.Helper()
		fake.mu.Lock()
		fake.queue = entries
		fake.mu.Unlock()
		if err := r.Pass(t.Context()); err != nil {
			t.Fatalf("%s: %v", step, err)
		}
		s := snapshot(step)
		if s.QueueUnread != "" {
			t.Fatalf("%s: the queue is not read: %q", step, s.QueueUnread)
		}
		return s.Queue
	}
	entry := func(group any, number int, head, state string, position int) map[string]any {
		pull := any(nil)
		if number != 0 {
			pull = map[string]any{"number": number, "headRefOid": head}
		}
		return map[string]any{"headCommit": group, "pullRequest": pull, "state": state, "position": position}
	}
	first := read("the first read",
		entry(map[string]any{"oid": "group-7"}, 7, "head-7", "AWAITING_CHECKS", 1), entry(nil, 8, "head-8", "QUEUED", 2), entry(map[string]any{"oid": "group-x"}, 0, "", "MERGEABLE", 3))
	want := []mergewindow.QueueEntry{
		{Number: 7, Position: 1, Head: "head-7", Group: "group-7", State: "AWAITING_CHECKS"},
		{Number: 8, Position: 2, Head: "head-8", State: "QUEUED", AgainstHeld: true},
		{Position: 3, Group: "group-x", State: "MERGEABLE"},
	}
	if !slices.Equal(first, want) {
		t.Fatalf("the first read recorded %+v, want %+v", first, want)
	}
	posted("head-8", "success")
	if again := read("a read after the window posts #8's queued success",
		entry(map[string]any{"oid": "group-7"}, 7, "head-7", "AWAITING_CHECKS", 1), entry(map[string]any{"oid": "group-8"}, 8, "head-8", "AWAITING_CHECKS", 2)); !slices.Equal(again,
		[]mergewindow.QueueEntry{{Number: 7, Position: 1, Head: "head-7", Group: "group-7", State: "AWAITING_CHECKS"}, {Number: 8, Position: 2, Head: "head-8", Group: "group-8", State: "AWAITING_CHECKS", AgainstHeld: true}}) {
		t.Fatalf("a later read recorded %+v; want #8 still put in against a held verdict, its group built", again)
	}
	if moved := read("a read of #8 at another head", entry(nil, 8, "head-9", "QUEUED", 1)); !slices.Equal(moved, []mergewindow.QueueEntry{{Number: 8, Position: 1, Head: "head-9", State: "QUEUED"}}) {
		t.Fatalf("#8 at a head whose check was no failure recorded %+v, want it put in against no held verdict", moved)
	}
	if empty := read("a read of an empty queue"); len(empty) != 0 {
		t.Fatalf("an empty queue recorded %+v", empty)
	}
	s := snapshot("the approval")
	if k := slices.IndexFunc(s.PullRequests, func(p mergewindow.PullRequest) bool { return p.Number == 7 }); k < 0 ||
		len(s.PullRequests[k].Approvals) != 1 || !s.PullRequests[k].Approvals[0].At.Equal(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("#7's approvals in the snapshot = %+v, want alice's dated 2026-01-01", s.PullRequests)
	}
}

// An entry the last queue read held, its pull request at the same head, keeps whether it was put
// in against a held verdict, and only an entry new to the queue is judged by the window's check at
// its head: #7 was put in while the check at head-7 was no failure, the window then posts a
// failure there, and #8 enters the queue at head-7. #8 was put in against a held verdict, and #7
// still was not.
func TestAnEntryTheLastReadHeldKeepsItsHeldMarkBesideANewEntryAtItsHead(t *testing.T) {
	t.Parallel()
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
	read := func(step string, numbers ...int) []mergewindow.QueueEntry {
		t.Helper()
		queue := make([]any, len(numbers))
		for k, n := range numbers {
			queue[k] = map[string]any{"headCommit": nil, "pullRequest": map[string]any{"number": n, "headRefOid": "head-7"}, "state": "QUEUED", "position": k + 1}
		}
		fake.mu.Lock()
		fake.queue = queue
		fake.mu.Unlock()
		if err := r.Pass(t.Context()); err != nil {
			t.Fatalf("%s: %v", step, err)
		}
		s, err := windowAttributor().LoadWindowSnapshot(t.Context(), r.pool, "acme/widgets", windowSnapshotNow(t, t.Context(), r.pool))
		if err != nil || s.QueueUnread != "" {
			t.Fatalf("%s: the queue %+v, unread %q, %v; want it read", step, s.Queue, s.QueueUnread, err)
		}
		return s.Queue
	}
	if first := read("the read that finds #7", 7); !slices.Equal(first, []mergewindow.QueueEntry{{Number: 7, Position: 1, Head: "head-7", State: "QUEUED"}}) {
		t.Fatalf("the first read recorded %+v, want #7 put in against no held verdict", first)
	}
	if _, err := r.pool.Exec(t.Context(), `
		insert into merge_window_verdicts (repo, head_sha, check_run_id, conclusion, title, summary_sha256, posted_at)
		values ('acme/widgets', 'head-7', 1, 'failure', '', '', now())`); err != nil {
		t.Fatal(err)
	}
	want := []mergewindow.QueueEntry{
		{Number: 7, Position: 1, Head: "head-7", State: "QUEUED"},
		{Number: 8, Position: 2, Head: "head-7", State: "QUEUED", AgainstHeld: true},
	}
	if got := read("the read that finds #8 at #7's head", 7, 8); !slices.Equal(got, want) {
		t.Fatalf("a read that finds #8 new at #7's head, whose check is now a failure, recorded %+v; want %+v: #7 still put in against no held verdict, #8 against one", got, want)
	}
}

// tornRead is a pool on which a queue read commits, once, between a window read's statements:
// torn runs before the first statement that reads the queue record, whether that statement runs
// on the pool itself or in a transaction the pool opened.
type tornRead struct {
	*store.Pool
	torn func()
	once sync.Once
}

func (r *tornRead) before(sql string) {
	if strings.Contains(sql, "from merge_window_queues") {
		r.once.Do(r.torn)
	}
}

func (r *tornRead) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	r.before(sql)
	return r.Pool.Query(ctx, sql, args...)
}

func (r *tornRead) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	r.before(sql)
	return r.Pool.QueryRow(ctx, sql, args...)
}

func (r *tornRead) BeginTx(ctx context.Context, options pgx.TxOptions) (pgx.Tx, error) {
	tx, err := r.Pool.BeginTx(ctx, options)
	if err != nil {
		return nil, err
	}
	return &tornTx{Tx: tx, read: r}, nil
}

type tornTx struct {
	pgx.Tx
	read *tornRead
}

func (t *tornTx) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	t.read.before(sql)
	return t.Tx.Query(ctx, sql, args...)
}

func (t *tornTx) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	t.read.before(sql)
	return t.Tx.QueryRow(ctx, sql, args...)
}

// The evaluator's snapshot reads a repository's facts and its queue record as one snapshot of the
// database: a queue read writes both in one transaction, so a queue read that commits between the
// snapshot's read of the facts and its read of the record changes neither, and the queue is not
// taken for one a later queue fact contradicts (BuildSnapshot). Here the read that commits finds
// #7 gone from the queue; the snapshot holds the queue as it was, whole, and the next one as it is.
func TestLoadWindowSnapshotReadsTheFactsAndTheQueueAsOneSnapshot(t *testing.T) {
	t.Parallel()
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
	seedApprovedSeven(t, t.Context(), r.pool, "head-7")
	fake.mu.Lock()
	fake.queue = []any{map[string]any{"headCommit": map[string]any{"oid": "group-7"}, "pullRequest": map[string]any{"number": 7, "headRefOid": "head-7"},
		"position": 1, "state": "AWAITING_CHECKS"}}
	fake.mu.Unlock()
	if err := r.Pass(t.Context()); err != nil {
		t.Fatal(err)
	}
	db := &tornRead{Pool: r.pool, torn: func() {
		ctx := context.Background()
		tx, err := r.pool.Begin(ctx)
		if err != nil {
			t.Error(err)
			return
		}
		defer tx.Rollback(ctx)
		if _, err := tx.Exec(ctx, `update pull_request_window_facts set queued = false, queue_head = '' where repo = 'acme/widgets' and number = 7`); err != nil {
			t.Error(err)
			return
		}
		if _, err := tx.Exec(ctx, `update merge_window_queues set entries = '[]' where repo = 'acme/widgets'`); err != nil {
			t.Error(err)
			return
		}
		if err := tx.Commit(ctx); err != nil {
			t.Error(err)
		}
	}}
	queued := func(s mergewindow.Snapshot) bool {
		k := slices.IndexFunc(s.PullRequests, func(p mergewindow.PullRequest) bool { return p.Number == 7 })
		return k >= 0 && s.PullRequests[k].Queued
	}
	s, err := windowAttributor().LoadWindowSnapshot(t.Context(), db, "acme/widgets", windowSnapshotNow(t, t.Context(), r.pool))
	if err != nil {
		t.Fatal(err)
	}
	if s.QueueUnread != "" || !queued(s) || len(s.Queue) != 1 {
		t.Fatalf("a queue read that committed between the snapshot's reads left QueueUnread %q, #7 queued %t, queue %+v; want the queue as it was, whole and read", s.QueueUnread, queued(s), s.Queue)
	}
	if s, err = windowAttributor().LoadWindowSnapshot(t.Context(), r.pool, "acme/widgets", windowSnapshotNow(t, t.Context(), r.pool)); err != nil || s.QueueUnread != "" || queued(s) || len(s.Queue) != 0 {
		t.Fatalf("the next snapshot = QueueUnread %q, #7 queued %t, queue %+v, %v; want the queue as that read left it", s.QueueUnread, queued(s), s.Queue, err)
	}
}
