package delivery

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
)

type passedSleeps struct {
	clock.Clock
	mu    sync.Mutex
	slept []time.Duration
}

func (c *passedSleeps) Sleep(ctx context.Context, d time.Duration) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.slept = append(c.slept, d)
	return ctx.Err()
}

func uncomputedMergeable(fake *windowTestGitHub, unknowns int, answer any) {
	fake.mu.Lock()
	defer fake.mu.Unlock()
	fake.pulls = []map[string]any{windowTestPull(7, "main")}
	fake.pulls[0]["mergeable"] = "UNKNOWN"
	fake.direct[7] = windowTestPull(7, "main")
	fake.direct[7]["mergeable"] = "UNKNOWN"
	reads := 0
	fake.beforeDirect = func() {
		fake.mu.Lock()
		defer fake.mu.Unlock()
		if reads++; reads > unknowns {
			fake.direct[7]["mergeable"] = answer
		}
	}
}

func uncomputedRig(t *testing.T) (*WindowReconcile, *windowTestGitHub, *passedSleeps, *logtest.Buffer) {
	t.Helper()
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
	sleeps := &passedSleeps{Clock: r.clock}
	r.clock = sleeps
	logs := new(logtest.Buffer)
	r.logger = slog.New(slog.NewJSONHandler(logs, nil))
	return r, fake, sleeps, logs
}

func requireUncomputedCount(t *testing.T, logs *logtest.Buffer, asked, left float64) {
	t.Helper()
	lines := logtest.JSONLines(t, logs.Lines("dispatch: merge window reconcile pass"))
	if len(lines) != 1 || lines[0]["mergeable_asked_again"] != asked || lines[0]["mergeable_uncomputed"] != left {
		t.Errorf("the pass logged %v, want one line with mergeable_asked_again %v and mergeable_uncomputed %v", lines, asked, left)
	}
}

// GitHub computes a pull request's mergeable answer only once it is asked, and drops it at the next
// push to the base, so a complete read that finds UNKNOWN asks again within the pass, three times at
// most and 5 seconds apart. Where the base moves more often than the passes run, the next pass finds
// UNKNOWN again.
//
// Fails where a complete read leaves an UNKNOWN to the next pass: #7 has no answer after the pass.
func TestACompleteReadAsksAgainForAMergeableAnswerThatGitHubStillComputes(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		unknowns int
		answer   string
		want     string
		reads    int
		left     float64
	}{
		{"computed since the list was read", 0, "MERGEABLE", mergewindow.MergeableYes, 1, 0},
		{"computed at the third question", 2, "MERGEABLE", mergewindow.MergeableYes, 3, 0},
		{"a conflict with the base", 1, "CONFLICTING", mergewindow.MergeableConflicting, 2, 0},
		{"still not computed after three questions", 3, "MERGEABLE", mergewindow.MergeableUnknown, 3, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r, fake, sleeps, logs := uncomputedRig(t)
			uncomputedMergeable(fake, tc.unknowns, tc.answer)
			before := windowGitHubReadsOf(fake)
			if err := r.Pass(t.Context()); err != nil {
				t.Fatalf("the complete read: %v", err)
			}
			facts := windowFactsOf(t, r, 7).Facts
			if facts == nil {
				t.Fatal("the complete read stored no facts of #7")
			}
			if facts.Mergeable != tc.want {
				t.Errorf("after one complete read, #7's mergeable answer = %q, want %q", facts.Mergeable, tc.want)
			}
			after := windowGitHubReadsOf(fake)
			if lists, direct := after.lists-before.lists, after.direct-before.direct; lists != 1 || direct != tc.reads {
				t.Errorf("the pass read the list %d times and #7 alone %d times, want 1 and %d", lists, direct, tc.reads)
			}
			if want := slices.Repeat([]time.Duration{5 * time.Second}, tc.reads-1); !slices.Equal(sleeps.slept, want) {
				t.Errorf("the pass waited %v between its questions, want %v", sleeps.slept, want)
			}
			requireUncomputedCount(t, logs, 1, tc.left)
		})
	}
}

// One pull request whose second read GitHub refuses (#100) stays without an answer and is counted so,
// and the pull requests beside it and in the next batch of 20 still get theirs in the same pass.
//
// Fails where a failed read counts as an answer: mergeable_uncomputed is 0. Fails where one refusal
// ends the step: #121, in the second batch, has no answer.
func TestARefusedMergeableAnswerLeavesTheOthersTheirSecondRead(t *testing.T) {
	t.Parallel()
	r, fake, sleeps, logs := uncomputedRig(t)
	const refused, last = 100, 121
	for n := refused; n <= last; n++ {
		seedWindowHead(t, t.Context(), r.pool, "acme/widgets", n, "main")
		listed, direct := windowTestPull(n, "main"), windowTestPull(n, "main")
		listed["mergeable"], direct["mergeable"] = "UNKNOWN", "MERGEABLE"
		fake.mu.Lock()
		fake.pulls, fake.direct[n] = append(fake.pulls, listed), direct
		fake.mu.Unlock()
	}
	fake.mu.Lock()
	fake.beforeDirect = func() {
		fake.mu.Lock()
		defer fake.mu.Unlock()
		fake.nodeRefused = map[int]string{refused: "."}
	}
	fake.mu.Unlock()
	if err := r.Pass(t.Context()); err != nil {
		t.Fatalf("the complete read: %v", err)
	}
	for n := refused; n <= last; n++ {
		want := fmt.Sprintf("head-%d", n)
		if n == refused {
			want = "-"
		}
		if got := windowMergeableOf(t, r, n); got != want {
			t.Errorf("#%d's mergeable answer after the pass = %s, want %s", n, got, want)
		}
	}
	if direct := windowGitHubReadsOf(fake).direct; direct != 4 {
		t.Errorf("the pass read pull requests alone in %d queries, want 4: two batches, then #100 twice more", direct)
	}
	if want := slices.Repeat([]time.Duration{5 * time.Second}, 2); !slices.Equal(sleeps.slept, want) {
		t.Errorf("the pass waited %v between its questions, want %v", sleeps.slept, want)
	}
	requireUncomputedCount(t, logs, 22, 1)
	if warned := logtest.JSONLines(t, logs.Lines("mergeable answers that GitHub had not computed were not all read again")); len(warned) != 1 {
		t.Errorf("the pass logged the refused read %d times, want once: %v", len(warned), warned)
	}
}

// Where the 30 seconds for the second questions end in the middle of a round, the repairs of the
// answers that came before still end, since the pass goes on: #100's answer comes in the first batch
// of 20, and the time runs out in the second.
//
// Fails where the repairs end on the time that ran out: #100 stays owed.
func TestAMergeableAnswerEndsItsRepairThoughTheTimeForTheRestRunsOut(t *testing.T) {
	t.Parallel()
	r, fake, sleeps, _ := uncomputedRig(t)
	ctx := t.Context()
	const answered, last = 100, 121
	mergeable := func(listed string) {
		fake.mu.Lock()
		defer fake.mu.Unlock()
		for _, pull := range fake.pulls {
			if pull["number"] != 7 {
				pull["mergeable"] = listed
			}
		}
	}
	for n := answered; n <= last; n++ {
		seedWindowHead(t, ctx, r.pool, "acme/widgets", n, "main")
		direct := windowTestPull(n, "main")
		direct["mergeable"] = "MERGEABLE"
		fake.mu.Lock()
		fake.pulls, fake.direct[n] = append(fake.pulls, windowTestPull(n, "main")), direct
		fake.mu.Unlock()
	}
	mergeable("MERGEABLE")
	if err := r.Pass(ctx); err != nil {
		t.Fatalf("the read that stores the pull requests' facts: %v", err)
	}
	if err := oweWindowRepair(ctx, r.pool, "acme/widgets", answered, windowRepairMergeable); err != nil {
		t.Fatal(err)
	}
	if owed := windowRepairNumbers(t, r); !slices.Equal(owed, []int{answered}) {
		t.Fatalf("control: before the pass the owed repairs = %v, want #100's", owed)
	}
	mergeable("UNKNOWN")
	fake.mu.Lock()
	queries := 0
	fake.beforeDirect = func() {
		if queries++; queries == 2 {
			sleeps.Clock.(*clocktest.Fake).Advance(31 * time.Second)
		}
	}
	fake.mu.Unlock()
	logs := new(logtest.Buffer)
	r.logger = slog.New(slog.NewJSONHandler(logs, nil))
	if err := r.Pass(ctx); err != nil {
		t.Fatalf("the pass whose second questions run out of time: %v", err)
	}
	if got := windowMergeableOf(t, r, answered); got != "head-100" {
		t.Errorf("#100's mergeable answer after the pass = %s, want head-100", got)
	}
	if got := windowMergeableOf(t, r, last); got != "-" {
		t.Errorf("control: #121's mergeable answer after the pass = %s, want none, since the time ran out", got)
	}
	if owed := windowRepairNumbers(t, r); len(owed) != 0 {
		t.Errorf("after the pass the owed repairs = %v, want none: #100's answer is stored", owed)
	}
	requireUncomputedCount(t, logs, 22, 2)
}

// A pass near its deadline keeps its last 30 seconds for the stages after the second questions, so
// the repository's read is still recorded: with 25 seconds left, #7 is not read alone.
//
// Fails where the step takes no account of the pass: the read of #7 takes 26 seconds, the pass ends
// in it, and its complete read is not recorded.
func TestALateCompleteReadLeavesTheMergeableAnswersToTheNextPass(t *testing.T) {
	t.Parallel()
	r, fake, sleeps, logs := uncomputedRig(t)
	uncomputedMergeable(fake, 0, "MERGEABLE")
	passClock := sleeps.Clock.(*clocktest.Fake)
	fake.mu.Lock()
	fake.beforeList = func() { passClock.Advance(windowPassTimeout - 25*time.Second) }
	fake.beforeDirect = func() { passClock.Advance(26 * time.Second) }
	fake.mu.Unlock()
	if err := r.Pass(t.Context()); err != nil {
		t.Errorf("the late pass: %v", err)
	}
	if direct := windowGitHubReadsOf(fake).direct; direct != 0 {
		t.Errorf("the pass read #7 alone %d times with 25 seconds left, want none", direct)
	}
	if _, complete := windowReadAt(t, t.Context(), r.pool); complete.IsZero() {
		t.Error("the pass did not record its complete read")
	}
	requireUncomputedCount(t, logs, 0, 1)
}

// A complete read that fails for #8 asks no second question, and its line still counts #7, which it
// stored without an answer.
//
// Fails where only the second questions count: mergeable_uncomputed is 0 while #7 has no answer.
func TestAFailedCompleteReadStillCountsTheMergeableAnswersItLeaves(t *testing.T) {
	t.Parallel()
	r, fake, _, logs := uncomputedRig(t)
	uncomputedMergeable(fake, 0, "MERGEABLE")
	fake.mu.Lock()
	fake.pulls = append(fake.pulls, windowTestPull(8, "main"))
	fake.nodeRefused = map[int]string{8: "."}
	fake.mu.Unlock()
	if err := r.Pass(t.Context()); err == nil {
		t.Fatal("control: the pass whose list GitHub refuses for #8 reported no failure")
	}
	if got := windowMergeableOf(t, r, 7); got != "-" {
		t.Errorf("#7's mergeable answer after the pass = %s, want none", got)
	}
	requireUncomputedCount(t, logs, 0, 1)
}

// A draft holds nothing and lands nothing, so a complete read neither asks again for its answer nor,
// after a push moved the base, owes another complete read for it.
//
// Fails where an unanswered draft owes a read: the pass after the base move's reads the list again.
func TestACompleteReadAsksNotAgainForADraftsMergeableAnswer(t *testing.T) {
	t.Parallel()
	r, fake, _, _ := uncomputedRig(t)
	r.WithEventFeed(caughtUpFeed())
	uncomputedMergeable(fake, 0, "MERGEABLE")
	fake.mu.Lock()
	fake.pulls[0]["isDraft"] = true
	fake.mu.Unlock()
	repair := func(pass string, lists int) {
		t.Helper()
		if err := r.Repair(t.Context()); err != nil {
			t.Fatalf("%s: %v", pass, err)
		}
		if reads := windowGitHubReadsOf(fake); reads.direct != 0 || reads.lists != lists {
			t.Fatalf("up to %s the draft #7 was read alone %d times and the list %d times, want 0 and %d", pass, reads.direct, reads.lists, lists)
		}
	}
	repair("the cold start", 1)
	fake.mu.Lock()
	fake.base = "base-2"
	fake.mu.Unlock()
	repair("the pass that finds the base moved", 2)
	repair("the pass after it", 2)
}

// The answer to the second question ends a repair that owes only that answer.
//
// Fails where the answer is stored but the repair stays owed: each later pass reads #7 again.
func TestAMergeableAnswerReadAgainEndsTheRepairThatOwesOnlyIt(t *testing.T) {
	t.Parallel()
	r, fake, _ := windowRepairTestRig(t)
	ctx := t.Context()
	if err := oweWindowRepair(ctx, r.pool, "acme/widgets", 7, windowRepairMergeable); err != nil {
		t.Fatal(err)
	}
	if owed := windowRepairNumbers(t, r); !slices.Equal(owed, []int{7}) {
		t.Fatalf("control: before the pass the owed repairs = %v, want #7's", owed)
	}
	uncomputedMergeable(fake, 0, "MERGEABLE")
	if err := r.Pass(ctx); err != nil {
		t.Fatalf("the complete read: %v", err)
	}
	if got := windowMergeableOf(t, r, 7); got != "head-7" {
		t.Errorf("#7's mergeable answer after the pass = %s, want head-7", got)
	}
	if owed := windowRepairNumbers(t, r); len(owed) != 0 {
		t.Errorf("after GitHub answered the second question the owed repairs = %v, want none", owed)
	}
}

// The answer to the second question also ends a repair owed for more than that answer, of a pull
// request that the same complete read wrote whole: #100's repair is owed for its mergeable answer and
// then a marker, so it holds no mark of a mergeability-only debt (mergeability_owed_at), and the list
// answers UNKNOWN, which ends no such repair. GitHub answers UNKNOWN to the first question and
// MERGEABLE to the second, and the repair ends in that pass, with or without an approval. Control: a
// pull request event that intake applies between the two questions, while #100's facts hold no
// mergeable answer, owes #100's read again, so the second answer is stored and the repair stays owed.
//
// Fails where only a repair that owes the answer alone ends on it: #100's repair stays owed.
func TestAMergeableAnswerReadAgainEndsTheRepairOfAPullRequestReadWhole(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		approved bool
		event    bool
		owed     []int
	}{
		{"a pull request with no approval", false, false, []int{}},
		{"an approved pull request", true, false, []int{}},
		{"a pull request event between the questions", false, true, []int{100}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r, fake, _, _ := uncomputedRig(t)
			ctx := t.Context()
			listed := seedWindowRepairFreshnessPull(t, r, 100, row.approved)
			listed["mergeable"] = "UNKNOWN"
			if err := oweWindowRepair(ctx, r.pool, "acme/widgets", 100, windowRepairMarker); err != nil {
				t.Fatal(err)
			}
			var reason string
			var mark *time.Time
			if err := r.pool.QueryRow(ctx, `select reason, mergeability_owed_at from merge_window_repairs where repo = 'acme/widgets' and number = 100`).
				Scan(&reason, &mark); err != nil || reason != windowRepairMergeable || mark != nil {
				t.Fatalf("control: #100's repair has the reason %q and the mark %v (%v), want %q and none", reason, mark, err, windowRepairMergeable)
			}
			asked := windowTestPull(100, "main")
			asked["mergeable"] = "UNKNOWN"
			questions := 0
			labeled := windowDeadlockSource(t, `{"kind":"pr","action":"labeled","repo":"acme/widgets","number":"100","head_sha":"head-100","draft":"false","base_ref":"main","state":"open","stack_read":"true"}`)
			fake.mu.Lock()
			fake.pulls = append(fake.pulls, listed)
			fake.direct[100] = asked
			fake.beforeDirect = func() {
				fake.mu.Lock()
				questions++
				first := questions == 1
				if !first {
					asked["mergeable"] = "MERGEABLE"
				}
				fake.mu.Unlock()
				if first && row.event {
					if err := applyWindowSource(ctx, r.pool, nil, mergewindow.ApprovalCheck{}, slog.Default(), labeled, nil); err != nil {
						t.Errorf("apply a pull request event between the questions as intake does: %v", err)
					}
				}
			}
			fake.mu.Unlock()
			if err := r.Pass(ctx); err != nil {
				t.Fatalf("the complete read: %v", err)
			}
			fake.mu.Lock()
			asks := questions
			fake.mu.Unlock()
			if got := windowMergeableOf(t, r, 100); asks != 2 || got != "head-100" {
				t.Errorf("control: the pass asked for #100's mergeable answer %d times and stored it at %s, want 2 times and head-100", asks, got)
			}
			if owed := windowRepairNumbers(t, r); !slices.Equal(owed, row.owed) {
				t.Errorf("after the pass the owed repairs = %v, want %v", owed, row.owed)
			}
		})
	}
}
