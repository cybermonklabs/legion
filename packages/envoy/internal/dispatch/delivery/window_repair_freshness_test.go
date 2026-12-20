package delivery

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// windowTestFeed is a WindowEventFeed that answers state, or err.
type windowTestFeed struct {
	state WindowEventState
	err   error
}

func (f *windowTestFeed) State(context.Context) (WindowEventState, error) { return f.state, f.err }

// windowReadAt is acme/widgets' read_at and complete_read_at.
func windowReadAt(t *testing.T, ctx context.Context, pool *store.Pool) (readAt, complete time.Time) {
	t.Helper()
	if err := pool.QueryRow(ctx, `select read_at, complete_read_at from merge_window_repositories where repo = 'acme/widgets'`).Scan(&readAt, &complete); err != nil {
		t.Fatalf("read acme/widgets' read times: %v", err)
	}
	return readAt, complete
}

// The repair pass stamps a repository's read_at, the time the window's state is current as of,
// only where the window's events were caught up at the pass's start (every message the stream held
// for the delivery durable delivered to a bound holder) and every read the repository owed was
// made: the window then gives way (mergewindow.GitHubReadBound) while its events stall or its owed
// reads outlast the bound, as it did when a complete read failed. More owed than the bound
// (windowRepairReads) reads the bound, the longest owed first, and stamps nothing.
func TestTheRepairPassStampsReadAtOnlyWhileTheWindowsEventsAreCaughtUp(t *testing.T) {
	t.Parallel()
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
	ctx := t.Context()
	feed := &windowTestFeed{state: WindowEventState{CaughtUp: true, Created: time.Unix(1_800_000_000, 0), MaxAge: 72 * time.Hour}}
	r.WithEventFeed(feed)
	if err := r.Repair(ctx); err != nil {
		t.Fatalf("the cold start: %v", err)
	}
	cold, complete := windowReadAt(t, ctx, r.pool)
	if !cold.Equal(complete) {
		t.Fatalf("control: the cold start stamped read_at %s and complete_read_at %s, want one time", cold, complete)
	}

	feed.state.CaughtUp = false
	if err := r.Repair(ctx); err != nil {
		t.Fatalf("the repair pass while the events lag: %v", err)
	}
	if lagging, _ := windowReadAt(t, ctx, r.pool); !lagging.Equal(cold) {
		t.Errorf("read_at after a pass whose events lagged = %s, want it left at %s", lagging, cold)
	}

	feed.state.CaughtUp = true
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

// Each way events of the window's stream can be lost before the window applies them records a gap,
// and a gap owes each repository a cold start, a complete read, at the next repair pass, once: the
// stream created again; the delivery durable created again at the stream's next message with no
// start of its own while the window holds events it applied (Intake.recordTipCreateGap); the
// durable not caught up for the stream's MaxAge less windowGapAgeMargin; and an envelope of the
// repository that does not decode. A loss no gap records is bounded by the slow reconcile: a
// repository whose last complete read began more than an hour ago, by the database's clock, owes
// one too (windowColdReadAge). The pass after the cold start, the loss over, makes no complete
// read. Negative control: the same passes with nothing lost read no list.
func TestEachLossOfTheWindowsEventsOwesAColdStart(t *testing.T) {
	t.Parallel()
	created := time.Unix(1_800_000_000, 0).UTC()
	for _, row := range []struct {
		name string
		lose func(t *testing.T, r *WindowReconcile, feed *windowTestFeed)
	}{
		{"nothing lost", func(*testing.T, *WindowReconcile, *windowTestFeed) {}},
		{"the stream created again", func(_ *testing.T, _ *WindowReconcile, feed *windowTestFeed) {
			feed.state.Created = created.Add(time.Hour)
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
			feed.state.CaughtUp = false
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
			feed := &windowTestFeed{state: WindowEventState{CaughtUp: true, Created: created, MaxAge: 72 * time.Hour}}
			r.WithEventFeed(feed)
			if err := r.Repair(ctx); err != nil {
				t.Fatalf("the cold start: %v", err)
			}
			if err := r.Repair(ctx); err != nil {
				t.Fatalf("the pass that records the stream's state: %v", err)
			}
			lists := windowGitHubReadsOf(fake).lists
			healthy := feed.state
			row.lose(t, r, feed)
			if err := r.Repair(ctx); err != nil {
				t.Fatalf("the pass after %s: %v", row.name, err)
			}
			healthy.Created = feed.state.Created
			feed.state = healthy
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
