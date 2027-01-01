package delivery

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

func windowStackPassOf(t *testing.T, r *WindowReconcile) func() (mergewindow.Snapshot, string) {
	t.Helper()
	a := windowAttributor()
	var loaded []mergewindow.Snapshot
	e := &mergewindow.Evaluator{Pool: r.pool, Repos: []string{"acme/widgets"}, ReadOnly: true,
		Load: func(ctx context.Context, repo string, at time.Time) (mergewindow.Snapshot, error) {
			s, err := a.LoadEveryWindowSnapshot(ctx, r.pool, repo, at)
			if err == nil {
				loaded = append(loaded, s)
			}
			return s, err
		}}
	return func() (mergewindow.Snapshot, string) {
		t.Helper()
		ctx := t.Context()
		if _, err := r.pool.Exec(ctx, `delete from merge_window_passes where repo = 'acme/widgets'`); err != nil {
			t.Fatalf("forget the window's recorded input: %v", err)
		}
		loaded = nil
		e.PassUnder(ctx, r.pool, 2*time.Second)
		var input string
		err := r.pool.QueryRow(ctx, `select coalesce(nullif(pending, ''), completed) from merge_window_passes where repo = 'acme/widgets'`).Scan(&input)
		if err != nil || input == "" || len(loaded) != 1 {
			t.Fatalf("the window's pass loaded %d snapshots and recorded the input %q (%v), want one snapshot and its input", len(loaded), input, err)
		}
		return mergewindow.HandChains(loaded[0]), input
	}
}

func windowStackPlaces(s mergewindow.Snapshot) []string {
	prs := slices.SortedFunc(slices.Values(s.PullRequests), func(a, b mergewindow.PullRequest) int { return cmp.Compare(a.Number, b.Number) })
	places := make([]string, len(prs))
	for i, p := range prs {
		stack := "no stack"
		if p.Stack != nil {
			stack = fmt.Sprintf("stack %d on %s", p.Stack.Number, p.Stack.Trunk)
		}
		places[i] = fmt.Sprintf("#%d in %s (known %t, unread %t), by hand to %q",
			p.Number, stack, p.StackKnown, slices.Contains(p.Unread, mergewindow.UnreadStack), p.HandTrunk)
	}
	return places
}

func windowStacksStored(t *testing.T, r *WindowReconcile) bool {
	t.Helper()
	var stored bool
	if err := r.pool.QueryRow(t.Context(), `select count(*) = 2 from pull_request_window_facts
		where repo = 'acme/widgets' and number in (7, 8) and stack_number is not null`).Scan(&stored); err != nil {
		t.Fatalf("read the stacks of #7 and #8: %v", err)
	}
	return stored
}

func windowReadsOwedOfTheChain(t *testing.T, r *WindowReconcile) int {
	t.Helper()
	var owed int
	if err := r.pool.QueryRow(t.Context(), `select count(*) from merge_window_repairs
		where repo = 'acme/widgets' and number in (7, 8) and read_owed`).Scan(&owed); err != nil {
		t.Fatalf("read the repairs #7 and #8 owe: %v", err)
	}
	return owed
}

// TestAStackTheMergeBotMadeOfAChainMadeByHandReachesTheWindow reads main <- #7 <- #8 in a
// repository whose merge bot is on: #8 is based on #7's head branch, and GitHub answers neither in
// a stack, so the window reads the chain as one made by hand, and #8's HandTrunk is main
// (mergewindow.HandChains). GitHub then answers both in stack 77 on main at the same heads and
// bases, as after the merge bot made that stack (mergebot's makeStack), and no event and no push
// comes. A complete read of the repository stores the stack at its next pass: a cold start's, the
// slow reconcile's or any pass's with no event feed. With the event feed caught up, as the merge
// bot's repositories run, the window's Run reads only the pull requests that owe a read at its
// bounded repair passes: where the merge bot owed a read of each layer (OweWindowReads, in any case
// of the repository's name, as mergebotgithub.LandWrites owes them), after its stack call
// (WindowRepairStackMade) or after it read the stack the window did not hold
// (WindowRepairStackSeen), the next repair pass, one WindowReconcileInterval after the cold start,
// reads #7 and #8, stores the stack with no list of the open pull requests and ends both repairs;
// where none is owed, the stack waits for the slow reconcile an hour after the cold start
// (windowColdStartOwed). The snapshot the window's pass then judges (LoadEveryWindowSnapshot,
// HandChains) places both in stack 77 on main, known and with no unread stack, #8 is no longer a
// layer of a chain made by hand, and the input the pass records, which the merge bot's landing
// compares with the evaluation it holds (StagingWindowInput), moves. In the controls where GitHub
// answers the chain in no stack again, the same passes leave both in no stack, #8 still on main by
// hand, and the input as it was; in the Run's control with no read owed, the stack waits the hour.
//
// Fails without the owed reads: an owed row's stack is stored only at 1h0m0s, after one list read.
func TestAStackTheMergeBotMadeOfAChainMadeByHandReachesTheWindow(t *testing.T) {
	t.Parallel()
	byHand := []string{
		`#7 in no stack (known true, unread false), by hand to ""`,
		`#8 in no stack (known true, unread false), by hand to "main"`,
	}
	stacked := []string{
		`#7 in stack 77 on main (known true, unread false), by hand to ""`,
		`#8 in stack 77 on main (known true, unread false), by hand to ""`,
	}
	for _, row := range []struct {
		name    string
		run     bool
		stacked bool
		owed    string
	}{
		{"a complete pass", false, true, ""},
		{"control: a complete pass, GitHub answers no stack", false, false, ""},
		{"the window's Run with its events caught up, the layers owed a read after the stack call", true, true, WindowRepairStackMade},
		{"the window's Run with its events caught up, the layers owed a read after the stack was seen", true, true, WindowRepairStackSeen},
		{"control: the window's Run with its events caught up, no read owed", true, true, ""},
		{"control: the window's Run with its events caught up, GitHub answers no stack", true, false, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
			r.WithEveryPullRequest([]string{"acme/widgets"})
			ctx := t.Context()
			seedWindowHead(t, ctx, r.pool, "acme/widgets", 8, "branch-7")
			lower, upper := windowTestPull(7, "main"), windowTestPull(8, "branch-7")
			fake.mu.Lock()
			fake.pulls = []map[string]any{lower, upper}
			fake.direct[7], fake.direct[8] = lower, upper
			fake.rest[7] = windowRESTPullAt(7, "the lower layer", "main", "head-7")
			fake.rest[8] = windowRESTPullAt(8, "the upper layer", "branch-7", "head-8")
			fake.mu.Unlock()
			var run *windowRunLoop
			var due time.Time
			var cold windowGitHubReads
			if row.run {
				r.WithEventFeed(caughtUpFeed())
				run = startWindowRun(t, r, nil)
				due = run.next(t, "the loop's wait after its cold start")
				cold = windowGitHubReadsOf(fake)
			} else if err := r.Pass(ctx); err != nil {
				t.Fatalf("the first pass: %v", err)
			}
			pass := windowStackPassOf(t, r)
			before, input := pass()
			if got := windowStackPlaces(before); !slices.Equal(got, byHand) {
				t.Fatalf("the window after the first read holds %q, want %q", got, byHand)
			}

			if row.stacked {
				fake.mu.Lock()
				for _, pull := range []map[string]any{lower, upper} {
					pull["stack"] = map[string]any{"number": 77, "baseRefName": "main"}
				}
				fake.mu.Unlock()
			}
			if row.owed != "" {
				if err := OweWindowReads(ctx, r.pool, "Acme/Widgets", []int{7, 8}, row.owed); err != nil {
					t.Fatalf("owe the window reads of #7 and #8: %v", err)
				}
			}
			if row.run {
				hour := windowTestStart.Add(time.Hour)
				for !windowStacksStored(t, r) && !due.After(hour) {
					run.clock.Set(due)
					due = run.next(t, "the loop's wait after its attempt")
				}
				stored := "not stored"
				if windowStacksStored(t, r) {
					stored = "stored"
				}
				got := fmt.Sprintf("%s at %s after the cold start, after %d list reads, with %d reads owed", stored,
					run.clock.Now().Sub(windowTestStart), windowGitHubReadsOf(fake).lists-cold.lists, windowReadsOwedOfTheChain(t, r))
				want := fmt.Sprintf("stored at %s after the cold start, after 0 list reads, with 0 reads owed", WindowReconcileInterval)
				switch {
				case !row.stacked:
					want = "not stored at 1h0m0s after the cold start, after 1 list reads, with 0 reads owed"
				case row.owed == "":
					want = "stored at 1h0m0s after the cold start, after 1 list reads, with 0 reads owed"
				}
				if got != want {
					t.Errorf("the window's Run: the stack %s; want %s", got, want)
				}
			} else if err := r.Pass(ctx); err != nil {
				t.Fatalf("the pass after GitHub answered: %v", err)
			}
			after, moved := pass()
			want := byHand
			if row.stacked {
				want = stacked
			}
			if got := windowStackPlaces(after); !slices.Equal(got, want) {
				t.Errorf("the window after GitHub answered holds %q, want %q", got, want)
			}
			if changed := moved != input; changed != row.stacked {
				t.Errorf("the window's pass recorded the input %s after %s: moved %t, want %t", moved, input, changed, row.stacked)
			}
		})
	}
}
