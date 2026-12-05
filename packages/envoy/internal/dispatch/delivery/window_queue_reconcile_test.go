package delivery

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/pglisten"
	"github.com/sjawhar/envoy/internal/testwait"
)

// windowQueueBasis is #n's queue place as ReadWindow answers it, and whether Ready finds it
// ready on the queued basis alone (no approval is given).
func windowQueueBasis(t *testing.T, r *WindowReconcile, n int) string {
	t.Helper()
	facts := windowFactsOf(t, r, n).Facts
	ready := mergewindow.Ready(mergewindow.PullRequest{Number: n, Head: fmt.Sprintf("head-%d", n), FactsHead: facts.HeadSHA, Queued: facts.Queued, Unread: facts.Unread}, []string{"ci-ok"})
	return fmt.Sprintf("queued=%t unread=%t basis=%q", facts.Queued, slices.Contains(facts.Unread, mergewindow.UnreadQueue), ready.Basis)
}

func TestAMergeWindowQueueReadOfAHolderThatLostItsLeaseIsRefused(t *testing.T) {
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
			newer.wait = r.wait
			answered, release := make(chan struct{}), make(chan struct{})
			pause := sync.OnceFunc(func() {
				close(answered)
				select {
				case <-release:
				case <-ctx.Done():
				}
			})
			r.wait = func(context.Context, time.Duration) error { pause(); return ctx.Err() }
			fake.mu.Lock()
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
			testwait.Receive(t, "the former holder has the old queue answer", answered)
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
			close(release)
			if err := testwait.Receive(t, "the former holder finished", done); (err != nil) != failed {
				t.Fatalf("former holder's pass = %v; want failure: %t", err, failed)
			}

			// A pass can commit its queue before a successor takes over but reach its repository
			// upsert after the successor. The older complete read must also be refused.
			old := windowQueue{branch: "old-main", base: "old-base", started: latest.Repository.ReadAt.Add(-time.Second)}
			if err := r.writeRepository(ctx, repo, old, []string{"old-check"}, latest.Repository.BaseSHA); err != nil {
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
				wrote, err := r.writePull(t.Context(), repo, windowGitHubPull{
					Number: 7, Head: "head-7", BaseRef: base, StackUnread: stackUnread,
				}, true, time.Now())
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
	ready := mergewindow.Ready(mergewindow.PullRequest{Number: 8, Head: "head-8", FactsHead: facts.HeadSHA, Queued: facts.Queued, Unread: facts.Unread}, []string{"ci-ok"})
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
		ctx, cancel := context.WithCancel(t.Context())
		leases, err := r.pool.Leases()
		if err != nil {
			cancel()
			t.Fatal(err)
		}
		lease, err := leases.For(windowReconcileLease)
		if err != nil {
			cancel()
			t.Fatal(err)
		}
		hub := &pglisten.Hub{Owner: "window-test", Dial: r.pool.Listener}
		wake := hub.Wake(MergeWindowRefreshChannel)
		listenerDone, runnerDone := make(chan struct{}), make(chan struct{})
		go func() { defer close(listenerDone); hub.Run(ctx) }()
		go func() { defer close(runnerDone); r.Run(ctx, lease, wake, 0) }()
		t.Cleanup(func() { cancel(); <-runnerDone; <-listenerDone })
		readAt := func() (time.Time, bool) {
			read, err := ReadWindow(ctx, r.pool, "acme/widgets")
			if err != nil {
				t.Fatal(err)
			}
			if read.Repository == nil {
				return time.Time{}, false
			}
			return read.Repository.ReadAt, true
		}
		boot := testwait.Until(t, "the initial full reconcile", readAt)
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
		waitForRead()
		record(t, r, move("dequeued"))
		release <- struct{}{}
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
// asks GitHub nothing.
func TestAQueueRefreshKeepsTheWindowsGraphQLPace(t *testing.T) {
	t.Parallel()
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
	const took = 1234 * time.Millisecond
	var mu sync.Mutex
	clock := time.Now()
	var waits []time.Duration
	// Each reading of the clock is one query's time after the one before, so each query, timed
	// from one reading to the next, takes took.
	r.now = func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		clock = clock.Add(took)
		return clock
	}
	r.wait = func(_ context.Context, d time.Duration) error {
		mu.Lock()
		defer mu.Unlock()
		waits = append(waits, d)
		return nil
	}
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
	for range 2 {
		if err := r.Refresh(t.Context()); err != nil {
			t.Fatalf("Refresh: %v", err)
		}
	}
	var waiting int
	if err := r.pool.QueryRow(t.Context(), `select count(*) from pull_request_window_facts where queue_request is not null`).Scan(&waiting); err != nil || waiting != 0 {
		t.Fatalf("%d rows still wait for a queue read (%v), want none", waiting, err)
	}
	fake.mu.Lock()
	reads := fake.queueReads
	fake.mu.Unlock()
	mu.Lock()
	defer mu.Unlock()
	if reads != 1 || !slices.Equal(waits, []time.Duration{2 * took}) {
		t.Fatalf("two refreshes after three moves read the queue %d times with waits %v, want one read and a wait of %s", reads, waits, 2*took)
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
		wait := 2 * time.Second
		if !read.heard {
			wait = 500 * time.Millisecond
		}
		if heard := nextNotification(t, t.Context(), conn, wait) != nil; heard != read.heard {
			t.Fatalf("%s: notified %t, want %t", read.name, heard, read.heard)
		}
	}
}
