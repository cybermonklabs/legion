package delivery

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store"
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
// reached the stream's last sequence at that start (every event published before it applied): the
// window then gives way (mergewindow.GitHubReadBound) while its events stall. A floor one short of
// that sequence stamps nothing, however briefly the durable lags; a floor past it stamps, though
// more messages came since, which no empty queue at one instant could show. More owed than the
// bound (windowRepairReads) reads the bound, the longest owed first, and still stamps: a read still
// owed makes only its own pull request unread, once it has been owed for longer than the bound
// (mergewindow.PullRequest.ReadOwedSince).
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
	if bounded, _ := windowReadAt(t, ctx, r.pool); !bounded.After(current) {
		t.Errorf("read_at after a caught-up pass that left reads owed = %s, want it past %s", bounded, current)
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

// A repository whose events all applied, at a repair pass that owes more reads than its bound
// (windowRepairReads), is still read: the window does not give way, "GitHub not read since …", only
// because a pull request's owed read waits for the next pass. Seen in legion on 2026-12-30 (check
// run 162963642618 on #15268): passes from 01:47Z to 01:57Z each repaired, complete and caught up,
// and the window gave way at the bound after its last whole read. The row at 5 owed is the control.
// A read owed for longer than the bound is unread only for its own pull request, naming since
// when, beside 44 reads owed for less; a peer it might outrank carries that fact as a peer's.
func TestMoreOwedReadsThanTheRepairBoundDoNotMakeTheWindowGiveWay(t *testing.T) {
	t.Parallel()
	for _, owed := range []int{5, windowRepairReads + 5} {
		t.Run(fmt.Sprintf("%d owed", owed), func(t *testing.T) {
			t.Parallel()
			r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
			ctx := t.Context()
			r.WithEventFeed(caughtUpFeed())
			if err := r.Repair(ctx); err != nil {
				t.Fatalf("the cold start: %v", err)
			}
			if _, err := r.pool.Exec(ctx, `update merge_window_repositories
				set read_at = clock_timestamp() - $1::interval, github_readiness_complete_at = clock_timestamp()
				where repo = 'acme/widgets'`, mergewindow.GitHubReadBound+time.Minute); err != nil {
				t.Fatal(err)
			}
			fake.mu.Lock()
			for n := 100; n < 100+owed; n++ {
				fake.direct[n] = windowTestPull(n, "main")
			}
			fake.mu.Unlock()
			for n := 100; n < 100+owed; n++ {
				if err := oweWindowRepair(ctx, r.pool, "acme/widgets", n, windowRepairMarker); err != nil {
					t.Fatal(err)
				}
			}
			if err := r.Repair(ctx); err != nil {
				t.Fatalf("the repair pass with %d owed: %v", owed, err)
			}
			var now time.Time
			if err := r.pool.QueryRow(ctx, `select clock_timestamp()`).Scan(&now); err != nil {
				t.Fatal(err)
			}
			s, err := windowAttributor().LoadWindowSnapshot(ctx, r.pool, "acme/widgets", now)
			if err != nil {
				t.Fatal(err)
			}
			if s.GiveWay || strings.HasPrefix(s.Unread, "GitHub not read") {
				t.Fatalf("after a caught-up repair pass with %d owed the window gives way %t, unread %q", owed, s.GiveWay, s.Unread)
			}
		})
	}
	t.Run("one stale beside 44 fresh", func(t *testing.T) {
		t.Parallel()
		r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
		ctx := t.Context()
		r.WithEventFeed(caughtUpFeed())
		fake.mu.Lock()
		for n := 100; n < 145; n++ {
			fake.pulls = append(fake.pulls, windowTestPull(n, "main"))
		}
		fake.mu.Unlock()
		for n := 100; n < 145; n++ {
			seedWindowHead(t, ctx, r.pool, "acme/widgets", n, "main")
		}
		if err := r.Repair(ctx); err != nil {
			t.Fatalf("the cold start: %v", err)
		}
		for n := 100; n < 145; n++ {
			if err := oweWindowRepair(ctx, r.pool, "acme/widgets", n, windowRepairMarker); err != nil {
				t.Fatal(err)
			}
		}
		const stale = 120
		if _, err := r.pool.Exec(ctx, `update merge_window_repairs set owed_at = clock_timestamp() - $1::interval
			where repo = 'acme/widgets' and number = $2`, mergewindow.GitHubReadBound+time.Minute, stale); err != nil {
			t.Fatal(err)
		}
		var now time.Time
		if err := r.pool.QueryRow(ctx, `update merge_window_repositories set github_readiness_complete_at = clock_timestamp()
			where repo = 'acme/widgets' returning clock_timestamp()`).Scan(&now); err != nil {
			t.Fatal(err)
		}
		s, err := windowAttributor().LoadWindowSnapshot(ctx, r.pool, "acme/widgets", now)
		if err != nil {
			t.Fatal(err)
		}
		if s.GiveWay || s.Unread != "" {
			t.Fatalf("one stale owed read made the window give way %t, unread %q", s.GiveWay, s.Unread)
		}
		for _, p := range s.PullRequests {
			if (p.ReadOwedSince != nil) != (p.Number == stale) {
				t.Errorf("#%d has a read owed since %v; want only #%d past the bound", p.Number, p.ReadOwedSince, stale)
			}
		}
		own := fmt.Sprintf("the GitHub facts of #%d, not read since ", stale)
		judged := 0
		for _, h := range mergewindow.Evaluate(s, nil).Heads {
			for _, v := range h.PullRequests {
				if v.Number < 100 || v.Number >= 145 {
					continue
				}
				judged++
				for _, fact := range v.Unread {
					if strings.Contains(fact, "not read since") && !strings.HasPrefix(fact, own) {
						t.Errorf("#%d is unread for %q; want an owed read named only for #%d", v.Number, fact, stale)
					}
				}
				if v.Number == stale && (v.Kind != mergewindow.NotJudged ||
					!slices.ContainsFunc(v.Unread, func(fact string) bool { return strings.HasPrefix(fact, own) })) {
					t.Errorf("#%d is %v, unread %q; want Not judged for its owed read", v.Number, v.Kind, v.Unread)
				}
			}
		}
		if judged != 45 {
			t.Fatalf("the window judged %d of the 45 pull requests", judged)
		}
	})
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
