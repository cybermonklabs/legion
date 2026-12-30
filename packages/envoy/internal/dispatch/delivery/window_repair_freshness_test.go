package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/logtest"
)

type windowTestFeed struct {
	stream   WindowStream
	consumer WindowConsumer
	err      error
}

func (f *windowTestFeed) Stream(context.Context) (WindowStream, error)     { return f.stream, f.err }
func (f *windowTestFeed) Consumer(context.Context) (WindowConsumer, error) { return f.consumer, f.err }

func caughtUpFeed() *windowTestFeed {
	return &windowTestFeed{stream: WindowStream{ID: "stream-1", LastSeq: 10, MaxAge: 72 * time.Hour}, consumer: WindowConsumer{Bound: true, AckFloor: 10}}
}

func windowReadAt(t *testing.T, ctx context.Context, pool *store.Pool) (readAt, complete time.Time) {
	t.Helper()
	if err := pool.QueryRow(ctx, `select read_at, complete_read_at from merge_window_repositories where repo = 'acme/widgets'`).Scan(&readAt, &complete); err != nil {
		t.Fatalf("read acme/widgets' read times: %v", err)
	}
	return readAt, complete
}

// The repair pass stamps a repository's read_at, the time the window's state is current as of,
// with the pass's start, only where the delivery durable is bound and its acknowledgement floor has
// reached the stream's last sequence at that start (every event published before it applied) and
// every read the repository owed was made: the window then gives way (mergewindow.GitHubReadBound)
// while its events stall or its owed reads outlast the bound, as it did when a complete read
// failed. A floor one short of that sequence stamps nothing, however briefly the durable lags; a
// floor past it stamps, though more messages came since, which no empty queue at one instant could
// show. More owed than the bound (windowRepairReads) reads the bound, the longest owed first, and
// stamps nothing.
func TestTheRepairPassStampsReadAtOnlyWhileTheWindowsEventsAreCaughtUp(t *testing.T) {
	t.Parallel()
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
	ctx := t.Context()
	feed := caughtUpFeed()
	r.WithEventFeed(feed)
	if err := r.Repair(ctx); err != nil {
		t.Fatalf("the cold start: %v", err)
	}
	cold, complete := windowReadAt(t, ctx, r.pool)
	if !cold.Equal(complete) {
		t.Fatalf("control: the cold start stamped read_at %s and complete_read_at %s, want one time", cold, complete)
	}

	feed.consumer.AckFloor, feed.consumer.Pending = feed.stream.LastSeq-1, 1
	if err := r.Repair(ctx); err != nil {
		t.Fatalf("the repair pass while the events lag: %v", err)
	}
	if lagging, _ := windowReadAt(t, ctx, r.pool); !lagging.Equal(cold) {
		t.Errorf("read_at after a pass whose durable had not reached the stream's last sequence = %s, want it left at %s", lagging, cold)
	}

	feed.consumer.AckFloor, feed.consumer.Pending = feed.stream.LastSeq+5, 0
	if err := r.Repair(ctx); err != nil {
		t.Fatalf("the repair pass caught up: %v", err)
	}
	current, stillComplete := windowReadAt(t, ctx, r.pool)
	if !current.After(cold) || !stillComplete.Equal(complete) {
		t.Errorf("after a caught-up pass read_at = %s and complete_read_at = %s, want read_at past %s and the complete read left at %s",
			current, stillComplete, cold, complete)
	}

	fake.mu.Lock()
	for n := 100; n < 100+windowRepairReads+5; n++ {
		fake.direct[n] = windowTestPull(n, "main")
	}
	direct := fake.directReads
	fake.mu.Unlock()
	for n := 100; n < 100+windowRepairReads+5; n++ {
		if err := oweWindowRepair(ctx, r.pool, "acme/widgets", n, windowRepairMarker); err != nil {
			t.Fatal(err)
		}
	}
	if err := r.Repair(ctx); err != nil {
		t.Fatalf("the repair pass with more owed than its bound: %v", err)
	}
	var owed int
	if err := r.pool.QueryRow(ctx, `select count(*) from merge_window_repairs where repo = 'acme/widgets'`).Scan(&owed); err != nil {
		t.Fatal(err)
	}
	fake.mu.Lock()
	queries := fake.directReads - direct
	fake.mu.Unlock()
	if owed != 5 || queries != (windowRepairReads+19)/20 {
		t.Errorf("after a pass with %d owed: %d still owed and %d direct queries, want 5 left and the bound's %d queries",
			windowRepairReads+5, owed, queries, (windowRepairReads+19)/20)
	}
	if bounded, _ := windowReadAt(t, ctx, r.pool); !bounded.Equal(current) {
		t.Errorf("read_at after a pass that left reads owed = %s, want it left at %s", bounded, current)
	}
}

// The caught-up rule over each state of the delivery durable, as a WindowEventFeed answers it (the
// real durable's reading is TestTheWindowsEventsCountAsAppliedWhereTheDurableHoldsNothing): the
// window's events count as applied where the delivery durable is bound and the stream holds
// nothing for it, undelivered or unacknowledged, even where its acknowledgement floor lies below
// the stream's last sequence: the floor moves only when a message the durable's filters take
// arrives, and ENVOY_NOTIFICATIONS carries the agent, Dispatch, Slack and CI subjects its filters
// leave out, so one message of another lane after the last window event leaves a caught-up durable
// below that sequence for as long as the lane is quiet. Measured on the build cluster (run
// 20261220T220830Z-134c80c33b70-701d): after one notifications.dispatch.* message, the stream's
// last sequence 2, the durable's floor 1, nothing pending or unacknowledged. A repair pass then
// stamps the repository read. A durable with a message still pending, or one unacknowledged, below
// the stream's last sequence stamps nothing, and neither does one no holder is bound to.
//
// Fails where the floor alone decides: the pass stamps no read_at.
func TestTheCaughtUpRuleReadsEachStateOfTheDurable(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		consumer WindowConsumer
		stamps   bool
	}{
		{"a message of another lane after the last window event", WindowConsumer{Bound: true, AckFloor: 1}, true},
		{"the floor at the stream's last sequence", WindowConsumer{Bound: true, AckFloor: 10}, true},
		{"a message of the window's own still pending", WindowConsumer{Bound: true, AckFloor: 1, Pending: 1}, false},
		{"a message delivered and unacknowledged", WindowConsumer{Bound: true, AckFloor: 1, AckPending: 1}, false},
		{"no holder bound", WindowConsumer{AckFloor: 10}, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r, _ := newWindowTestReconcile(t, &windowTestCI{present: true})
			ctx := t.Context()
			feed := caughtUpFeed()
			r.WithEventFeed(feed)
			if err := r.Repair(ctx); err != nil {
				t.Fatalf("the cold start: %v", err)
			}
			cold, _ := windowReadAt(t, ctx, r.pool)
			feed.consumer = row.consumer
			if err := r.Repair(ctx); err != nil {
				t.Fatalf("the repair pass: %v", err)
			}
			stamped, _ := windowReadAt(t, ctx, r.pool)
			if stamped.After(cold) != row.stamps {
				t.Errorf("with %+v the pass left read_at at %s and the cold start stamped %s; want stamped = %t", row.consumer, stamped, cold, row.stamps)
			}
		})
	}
}

type windowLateFeed struct {
	t      *testing.T
	pool   *store.Pool
	never  bool
	stream WindowStream
	passes int64
}

func (f *windowLateFeed) recorded(ctx context.Context) int64 {
	f.t.Helper()
	var passes int64
	if err := f.pool.QueryRow(ctx, `select coalesce((select repair_passes from merge_window_repositories where repo = 'acme/widgets'), -1)`).Scan(&passes); err != nil {
		f.t.Errorf("read acme/widgets' repair passes: %v", err)
	}
	return passes
}

func (f *windowLateFeed) Stream(ctx context.Context) (WindowStream, error) {
	f.stream.LastSeq++
	f.passes = f.recorded(ctx)
	return f.stream, nil
}

func (f *windowLateFeed) Consumer(ctx context.Context) (WindowConsumer, error) {
	if f.never || f.recorded(ctx) == f.passes {
		return WindowConsumer{Bound: true, AckFloor: f.stream.LastSeq - 1, Pending: 1}, nil
	}
	return WindowConsumer{Bound: true, AckFloor: f.stream.LastSeq}, nil
}

func windowTurnAt(t *testing.T, ctx context.Context, pool *store.Pool) time.Time {
	t.Helper()
	var at time.Time
	if err := pool.QueryRow(ctx, `select attempted_at from merge_window_reconcile_attempts where repo = 'acme/widgets'`).Scan(&at); err != nil {
		t.Fatalf("read acme/widgets' last turn: %v", err)
	}
	return at
}

func windowLoggedLines[T any](t *testing.T, logs *logtest.Buffer, message string) []T {
	t.Helper()
	var lines []T
	for line := range strings.Lines(logs.Lines(message)) {
		var logged T
		if err := json.Unmarshal([]byte(line), &logged); err != nil {
			t.Fatalf("decode the line %q: %v", line, err)
		}
		lines = append(lines, logged)
	}
	return lines
}

// A partial read counts where the delivery durable reaches the stream's last sequence at the pass's
// start only later in the same pass, after the pass read the repository: the pass asks the durable
// at its end, and stamps read_at with its start. The durable here reaches that sequence once the
// pass has recorded acme/widgets' read, as a durable that acknowledges a few seconds behind the
// stream does while the pass reads GitHub. Three such passes in a row each move read_at past the
// last, to a time no later than the repository's turn began (the pass's start, not its end), and
// each pass's line names the repository whose read_at it moved. A repository that read_at never
// follows gives way as a whole after three passes (mergewindow.GitHubReadBound) though every read
// works. Control: a durable that stays one short of that sequence for the whole pass leaves
// read_at at the cold start's after the same three passes, and the lines name no repository.
//
// Fails where the durable is asked at the repository's turn: no pass moves read_at.
func TestAPartialReadCountsWhereTheEventsCatchUpLaterInThePass(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		never bool
	}{
		{"caught up after the repository's read", false},
		{"control: behind for the whole pass", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r, _ := newWindowTestReconcile(t, &windowTestCI{present: true})
			ctx := t.Context()
			feed := &windowLateFeed{t: t, pool: r.pool, never: row.never, stream: WindowStream{ID: "stream-1", LastSeq: 10, MaxAge: 72 * time.Hour}}
			r.WithEventFeed(feed)
			if err := r.Repair(ctx); err != nil {
				t.Fatalf("the cold start: %v", err)
			}
			cold, _ := windowReadAt(t, ctx, r.pool)
			var logs logtest.Buffer
			r.logger = slog.New(slog.NewJSONHandler(&logs, nil))
			prior := cold
			for pass := 1; pass <= 3; pass++ {
				if err := r.Repair(ctx); err != nil {
					t.Fatalf("repair pass %d: %v", pass, err)
				}
				readAt, _ := windowReadAt(t, ctx, r.pool)
				turn := windowTurnAt(t, ctx, r.pool)
				switch {
				case row.never && !readAt.Equal(cold):
					t.Errorf("pass %d moved read_at to %s, want it left at the cold start's %s", pass, readAt, cold)
				case !row.never && (!readAt.After(prior) || readAt.After(turn)):
					t.Errorf("pass %d left read_at at %s; want it past %s and no later than the repository's turn at %s", pass, readAt, prior, turn)
				}
				prior = readAt
			}
			var want []string
			if !row.never {
				want = []string{"acme/widgets"}
			}
			passes := windowLoggedLines[struct {
				Moved []string `json:"read_at_moved"`
			}](t, &logs, "dispatch: merge window reconcile pass")
			reads := windowLoggedLines[struct {
				Uncounted *string `json:"uncounted"`
			}](t, &logs, "dispatch: merge window repository repair")
			if len(passes) != 3 || len(reads) != 3 {
				t.Fatalf("logged %d pass lines and %d repository repair lines, want 3 of each", len(passes), len(reads))
			}
			for i := range 3 {
				uncounted := "no field"
				if reads[i].Uncounted != nil {
					uncounted = *reads[i].Uncounted
				}
				if !slices.Equal(passes[i].Moved, want) || uncounted != "" {
					t.Errorf("pass %d logged read_at_moved %q and uncounted %q; want %q and an empty reason", i+1, passes[i].Moved, uncounted, want)
				}
			}
		})
	}
}

// A repair pass that finds more pull requests owed than it reads (windowRepairReads) reads that
// many and leaves read_at, since it read not every one; it also brings the slow reconcile's
// complete read forward to the next pass, which reads every open pull request and stamps read_at
// with its start. So a repository that owes more than one pass reads, pass after pass, keeps a
// read_at no older than two periods while its reads work, and does not give way as a whole at the
// third pass (mergewindow.GitHubReadBound). Three passes, each after events owed
// windowRepairReads+5 reads: the first reads the bound and leaves read_at, the second reads the
// repository whole and moves read_at to its complete read's start, the third reads the bound and
// leaves it there. Each partial read's line says why it does not count. Control: a repair read that
// GitHub refuses leaves read_at, and brings no complete read forward, at each of three passes, so
// a repository whose reads fail still gives way.
//
// Fails where only the slow reconcile reads whole: no pass after the cold start lists the open pull
// requests, and read_at stays at the cold start's.
func TestMoreOwedThanOnePassReadsOwesTheNextPassACompleteRead(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		owed    int
		refused bool
		lists   []int
		moves   []bool
		left    string
	}{
		{"more owed than one pass reads", windowRepairReads + 5, false, []int{0, 1, 0}, []bool{false, true, false}, windowLeftBound},
		{"control: a refused repair read", 1, true, []int{0, 0, 0}, []bool{false, false, false}, windowLeftFailed},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
			ctx := t.Context()
			r.WithEventFeed(caughtUpFeed())
			if err := r.Repair(ctx); err != nil {
				t.Fatalf("the cold start: %v", err)
			}
			prior, _ := windowReadAt(t, ctx, r.pool)
			fake.mu.Lock()
			for n := 100; n < 100+row.owed; n++ {
				fake.direct[n] = windowTestPull(n, "main")
			}
			fake.directRefused = row.refused
			fake.mu.Unlock()
			var logs logtest.Buffer
			r.logger = slog.New(slog.NewJSONHandler(&logs, nil))
			partial := 0
			for pass := range 3 {
				for n := 100; n < 100+row.owed; n++ {
					if err := oweWindowRepair(ctx, r.pool, "acme/widgets", n, windowRepairMarker); err != nil {
						t.Fatal(err)
					}
				}
				before := windowGitHubReadsOf(fake)
				if err := r.Repair(ctx); err != nil {
					t.Fatalf("repair pass %d: %v", pass+1, err)
				}
				lists := windowGitHubReadsOf(fake).lists - before.lists
				readAt, complete := windowReadAt(t, ctx, r.pool)
				moved := readAt.After(prior)
				if lists != row.lists[pass] || moved != row.moves[pass] || moved && !readAt.Equal(complete) {
					t.Errorf("pass %d made %d list reads and moved read_at %t (read_at %s, complete read %s); want %d list reads and moved %t, to the complete read's start",
						pass+1, lists, moved, readAt, complete, row.lists[pass], row.moves[pass])
				}
				if lists == 0 {
					partial++
				}
				prior = readAt
			}
			reads := windowLoggedLines[struct {
				Uncounted string `json:"uncounted"`
			}](t, &logs, "dispatch: merge window repository repair")
			var left []string
			for _, read := range reads {
				left = append(left, read.Uncounted)
			}
			if want := slices.Repeat([]string{row.left}, partial); !slices.Equal(left, want) {
				t.Errorf("the partial reads logged uncounted %q, want %q", left, want)
			}
		})
	}
}

// A complete read after a push moved the base that leaves an open pull request with no mergeable
// answer, GitHub still computing the merges, owes another complete read: the merge bot takes a
// pull request only where GitHub reads it mergeable at its head, and an UNKNOWN keeps no answer.
// The next pass reads the repository whole again, and goes on while the answers are missing, at
// most windowUnknownReads passes in a row at that base; once GitHub answers, no pass reads it whole
// again. A read at no base move owes none: a pull request GitHub leaves unanswered then is one more
// reads cannot help. The run counts for its base, so a second base move, its pull request still
// unanswered after the first run used its reads, gets a run of its own.
//
// Fails where an unknown answer owes nothing: the pass after the first reads no list. Fails where
// the run does not count for its base: the second base move gets no retries.
func TestAnUnknownMergeableAnswerOwesAnotherCompleteRead(t *testing.T) {
	t.Parallel()
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
	ctx := t.Context()
	r.WithEventFeed(caughtUpFeed())
	fake.mu.Lock()
	fake.pulls = []map[string]any{windowTestPull(7, "main")}
	fake.direct[7] = windowTestPull(7, "main")
	fake.pulls[0]["mergeable"] = "UNKNOWN"
	fake.mu.Unlock()
	if err := r.Repair(ctx); err != nil {
		t.Fatalf("the cold start: %v", err)
	}
	run := func(move string, moveBase func()) {
		t.Helper()
		moveBase()
		before := windowGitHubReadsOf(fake).lists
		if err := r.Repair(ctx); err != nil {
			t.Fatalf("%s: the read after the base move: %v", move, err)
		}
		lists := windowGitHubReadsOf(fake).lists
		if lists != before+1 {
			t.Fatalf("%s: the pass after the base move read the list %d times, want once", move, lists-before)
		}
		for pass := 1; pass <= windowUnknownReads; pass++ {
			if err := r.Repair(ctx); err != nil {
				t.Fatalf("%s: the pass after %d unknown answers: %v", move, pass, err)
			}
			if got, want := windowGitHubReadsOf(fake).lists, lists+pass; got != want {
				t.Fatalf("%s: after %d passes the window read the list %d times, want %d: each unknown answer owes another complete read", move, pass, got, want)
			}
		}
		if err := r.Repair(ctx); err != nil {
			t.Fatalf("%s: the pass past the bound: %v", move, err)
		}
		if got, want := windowGitHubReadsOf(fake).lists, lists+windowUnknownReads; got != want {
			t.Errorf("%s: past %d unknown reads in a row the window read the list %d times, want %d: the reads are bounded", move, windowUnknownReads, got, want)
		}
	}
	run("the first base move, a push event's", func() {
		if _, err := r.pool.Exec(ctx, `update merge_window_repositories set base_moved_at = clock_timestamp() where repo = 'acme/widgets'`); err != nil {
			t.Fatal(err)
		}
	})
	run("the second base move, found by the queue read", func() {
		fake.mu.Lock()
		fake.base = "base-2"
		fake.mu.Unlock()
	})

	fake.mu.Lock()
	fake.pulls[0]["mergeable"] = "MERGEABLE"
	fake.mu.Unlock()
	if _, err := r.pool.Exec(ctx, `update merge_window_repositories set mergeable_unknown_reads = 1 where repo = 'acme/widgets'`); err != nil {
		t.Fatal(err)
	}
	if err := r.Repair(ctx); err != nil {
		t.Fatalf("the pass that answers: %v", err)
	}
	answered := windowGitHubReadsOf(fake).lists
	if err := r.Repair(ctx); err != nil {
		t.Fatalf("the pass after the answer: %v", err)
	}
	if got := windowGitHubReadsOf(fake).lists; got != answered {
		t.Errorf("after GitHub answered MERGEABLE the next pass read the list %d more times, want none", got-answered)
	}
}

// Each way events of the window's stream can be lost before the window applies them records a gap,
// and a gap owes each repository a cold start, a complete read, at the next repair pass, once: the
// stream created again (its identity, bus.StreamIDMetadataKey, changed); the delivery durable
// created again at the stream's next message with no start of its own while the window holds
// events it applied (Intake.recordTipCreateGap); the durable not caught up for the stream's MaxAge
// less windowGapAgeMargin; and an envelope of the repository that does not decode. A loss no gap
// records is bounded by the slow reconcile: a repository whose last complete read began more than
// an hour ago, by the database's clock, owes one too (windowColdReadAge). The pass after the cold
// start, the loss over, makes no complete read. Negative control: the same passes with nothing lost
// read no list.
func TestEachLossOfTheWindowsEventsOwesAColdStart(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		lose func(t *testing.T, r *WindowReconcile, feed *windowTestFeed)
	}{
		{"nothing lost", func(*testing.T, *WindowReconcile, *windowTestFeed) {}},
		{"the stream created again", func(_ *testing.T, _ *WindowReconcile, feed *windowTestFeed) {
			feed.stream.ID = "stream-2"
		}},
		{"the durable created at the stream's next message", func(t *testing.T, r *WindowReconcile, _ *windowTestFeed) {
			if _, err := r.pool.Exec(t.Context(), `insert into merge_window_event_positions (repo, stream_seq, applied_at) values ('acme/widgets', 41, clock_timestamp())`); err != nil {
				t.Fatal(err)
			}
			in := &Intake{pool: r.pool, windowRepos: []string{"acme/widgets"}, heldDurable: heldDurable{tuning: tuningFor(t)}}
			if err := in.recordTipCreateGap(t.Context()); err != nil {
				t.Fatalf("record the gap of a durable created at the tip: %v", err)
			}
		}},
		{"an outage past the stream's MaxAge", func(t *testing.T, r *WindowReconcile, feed *windowTestFeed) {
			feed.consumer.AckFloor, feed.consumer.Pending = 0, 1
			if _, err := r.pool.Exec(t.Context(), `update merge_window_event_stream set caught_up_at = clock_timestamp() - interval '72 hours'`); err != nil {
				t.Fatal(err)
			}
		}},
		{"an envelope that does not decode", func(t *testing.T, r *WindowReconcile, _ *windowTestFeed) {
			in := &Intake{pool: r.pool, windowRepos: []string{"acme/widgets"}, heldDurable: heldDurable{tuning: tuningFor(t)}}
			if in.windowUndecodable(t.Context(), "notifications.github.acme.widgets.pr.7", errors.New("not JSON")) {
				t.Fatal("the gap of an envelope that does not decode was not recorded")
			}
		}},
		{"an hour since the last complete read", func(t *testing.T, r *WindowReconcile, _ *windowTestFeed) {
			if _, err := r.pool.Exec(t.Context(), `update merge_window_repositories set complete_read_at = clock_timestamp() - interval '61 minutes'
				where repo = 'acme/widgets'`); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
			ctx := t.Context()
			feed := caughtUpFeed()
			r.WithEventFeed(feed)
			if err := r.Repair(ctx); err != nil {
				t.Fatalf("the cold start: %v", err)
			}
			if err := r.Repair(ctx); err != nil {
				t.Fatalf("the pass that records the stream's state: %v", err)
			}
			lists := windowGitHubReadsOf(fake).lists
			healthy := feed.consumer
			row.lose(t, r, feed)
			if err := r.Repair(ctx); err != nil {
				t.Fatalf("the pass after %s: %v", row.name, err)
			}
			feed.consumer = healthy
			if err := r.Repair(ctx); err != nil {
				t.Fatalf("the pass after that: %v", err)
			}
			want := lists + 1
			if row.name == "nothing lost" {
				want = lists
			}
			if got := windowGitHubReadsOf(fake).lists; got != want {
				t.Errorf("after %s the two passes read the list %d times, want %d", row.name, got-lists, want-lists)
			}
		})
	}
}

// A push to the base owes the CODEOWNERS file a read only where its body shows a commit touched a
// path GitHub reads the file at, or says too little to tell: a forced push, a created or deleted
// branch, no commit list, one as long as GitHub lists at most, and a commit that names no paths.
func TestAPushOwesTheCodeOwnersFileOnlyWhereItMayHaveChangedIt(t *testing.T) {
	t.Parallel()
	commit := func(paths ...string) map[string]any {
		return map[string]any{"added": []any{}, "removed": []any{}, "modified": paths}
	}
	for _, row := range []struct {
		name string
		edit func(map[string]any)
		owes bool
	}{
		{"a commit elsewhere", func(map[string]any) {}, false},
		{"a commit of .github/CODEOWNERS", func(b map[string]any) { b["commits"] = []any{commit("a.go"), commit(".github/CODEOWNERS")} }, true},
		{"a commit of docs/CODEOWNERS", func(b map[string]any) { b["commits"] = []any{commit("docs/CODEOWNERS")} }, true},
		{"a forced push", func(b map[string]any) { b["forced"] = true }, true},
		{"a created branch", func(b map[string]any) { b["created"] = true }, true},
		{"no commit", func(b map[string]any) { b["commits"] = []any{} }, true},
		{"as many commits as GitHub lists", func(b map[string]any) {
			commits := make([]any, windowPushCommitsWhole)
			for i := range commits {
				commits[i] = commit("a.go")
			}
			b["commits"] = commits
		}, true},
		{"a commit that names no paths", func(b map[string]any) { b["commits"] = []any{map[string]any{"id": "c"}} }, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			body := windowPushBody("base", "base-2", "a.go")
			row.edit(body)
			source, err := windowSourceOf([]string{"acme/widgets"}, windowBodyEnvelope(t, "d", "push.branch.main", "push", body), nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			if got := source.p["code_owners_owed"]; got != fmt.Sprint(row.owes) {
				t.Errorf("code_owners_owed = %q, want %t", got, row.owes)
			}
		})
	}
}
