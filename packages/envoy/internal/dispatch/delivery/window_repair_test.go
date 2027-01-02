package delivery

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logtest"
)

type windowGitHubReads struct{ lists, queues, direct int }

func windowGitHubReadsOf(fake *windowTestGitHub) windowGitHubReads {
	fake.mu.Lock()
	defer fake.mu.Unlock()
	return windowGitHubReads{lists: fake.listReads, queues: fake.queueReads, direct: fake.directReads}
}

// A repository's complete read happens at its cold start and then once an hour, never at each
// period, while GitHub's events keep the window's state: over the hour after Run's first attempt,
// which reads acme/widgets whole because no complete read of it is recorded, each period's repair
// pass reads no list of open pull requests and no pull request either, since none owes a repair,
// until the attempt an hour after the cold start, the slow reconcile, which reads it whole again
// (windowColdReadPeriods): so no event lost without a trace leaves a pull request's state wrong
// longer than an hour. The repair pass's one fixed read is the merge queue (which also answers the
// default branch and its head, the one repair of a lost push to the base and of a lost queue
// move): one a period. Today's Run reads the repository whole at its first attempt and at each of
// the twelve periods after it. The test logs every request the hour made of GitHub, the figure
// the pull request's body gives.
//
// Fails at the base: 13 list reads in the hour. Fails without the slow reconcile: 1.
func TestARepositorysFullReadsAnHourFallToTheRepairPassBound(t *testing.T) {
	t.Parallel()
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
	r.WithEventFeed(caughtUpFeed())
	run := startWindowRun(t, r, nil)
	hour := windowTestStart.Add(time.Hour)
	attempts := 1
	for {
		at := run.next(t, "the loop's wait for its next attempt")
		if at.After(hour) {
			break
		}
		run.clock.Set(at)
		attempts++
	}
	if attempts != 24 {
		t.Fatalf("Run made %d attempts in the hour, want 13 scheduled passes and 11 refreshes", attempts)
	}
	if got, want := windowGitHubReadsOf(fake), (windowGitHubReads{lists: 2, queues: 13}); got != want {
		t.Errorf("over the hour the window read %+v of GitHub, want %+v: the cold start's complete read and the slow reconcile's an hour later, one queue read a period, and no named read since nothing owes one", got, want)
	}
	t.Logf("GitHub requests of the hour, for one repository with nothing owed: %d in all, %+v", fake.requests.Load(), windowGitHubReadsOf(fake))
}

// A window event lost after the listener answered GitHub is caught at the first repair pass after
// the evidence of it, by one read of the pull request it names, never by a read of everything: the
// pass reads no list of open pull requests, and reads #7 alone, once, beside its one queue read.
//
//   - A lost synchronize, the head row having learned of #7's head-7b (a read of it through the
//     App), while the window's facts still hold head-7, as no event moved them.
//   - A lost synchronize no read has learned of: the head row and the facts both hold head-7, and a
//     settlement of #7's checks at head-7b arrives, which no head the window holds explains.
//   - A marker: the body of #7's synchronize was too large for one message, and the window owes the
//     pull request one read for it.
//
// The repair pass comes one period after Run's first attempt, which reads acme/widgets whole as its
// cold start, so a lost event is repaired within one period (WindowReconcileInterval). After the
// read, the facts hold head-7b, and the next period reads #7 no more.
//
// Fails at the base: the period's pass reads the repository's list of open pull requests.
func TestALostEventIsCaughtByTheRepairPassWithinItsBound(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		lose func(t *testing.T, r *WindowReconcile)
	}{
		{"a lost synchronize", func(t *testing.T, r *WindowReconcile) {
			if err := UpsertPullRequestHead(t.Context(), r.pool, nil, PullRequestHead{Repo: "acme/widgets", Number: 7, HeadSHA: "head-7b",
				HeadRef: "branch-7", BaseRef: "main", State: "open"}); err != nil {
				t.Fatalf("move #7's head row: %v", err)
			}
		}},
		{"a marker", func(t *testing.T, r *WindowReconcile) {
			in := &Intake{pool: r.pool, github: r.github, attributor: NewAttributor(), windowRepos: []string{"acme/widgets"}, heldDurable: heldDurable{tuning: tuningFor(t)}}
			marker := &contracts.Envelope{EventID: "delivery-marker-7", Source: "github", SourceEventID: "delivery-marker-7",
				Topic: contracts.GithubTopicPrefix + "acme.widgets.pr.7", GithubEvent: "pull_request",
				GithubBodyOmitted: &contracts.EnvelopeGithubBodyOmitted{BodyOmitted: "past max_payload", BodyBytes: 2 << 20, Event: "pull_request",
					Action: "synchronize", Delivery: "delivery-marker-7", Repository: "acme/widgets", Number: "7", HeadSha: "head-7b"}}
			if _, err := in.route(t.Context(), nil, marker); err != nil {
				t.Fatalf("route the marker: %v", err)
			}
		}},
		{"a settlement at a head the window does not hold", func(t *testing.T, r *WindowReconcile) {
			in := &Intake{pool: r.pool, github: r.github, attributor: NewAttributor(), windowRepos: []string{"acme/widgets"}, heldDurable: heldDurable{tuning: tuningFor(t)}}
			settlement := &contracts.Envelope{EventID: "settlement-7b", Source: "github", SourceEventID: "settlement-7b",
				Topic:   contracts.GithubTopicPrefix + "acme.widgets.pr.7.checks",
				Payload: `{"kind":"checks","repo":"acme/widgets","number":"7","sha":"head-7b","failed":{"checks":["ci-ok"]}}`}
			if _, err := in.route(t.Context(), nil, settlement); err != nil {
				t.Fatalf("route the settlement: %v", err)
			}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
			r.WithEventFeed(caughtUpFeed())
			run := startWindowRun(t, r, nil)
			second := run.next(t, "the loop's wait after its cold start")
			if got := windowHeadAndDraft(t, t.Context(), r.pool, 7); got != "head=head-7 draft=false" {
				t.Fatalf("control: #7's facts after the cold start = %s, want head-7", got)
			}
			fake.mu.Lock()
			fake.pulls = []map[string]any{windowTestPullAt(7, "main", "head-7b")}
			fake.direct[7] = windowTestPullAt(7, "main", "head-7b")
			fake.rest[7] = windowRESTPullAt(7, "a change", "main", "head-7b")
			fake.mu.Unlock()
			row.lose(t, r)
			before := windowGitHubReadsOf(fake)

			run.clock.Set(second)
			refresh := run.next(t, "the loop's wait after the repair pass")
			if got, want := windowGitHubReadsOf(fake), (windowGitHubReads{lists: before.lists, queues: before.queues + 1, direct: before.direct + 1}); got != want {
				t.Errorf("the repair pass read %+v of GitHub in all, want %+v: its one read of the merge queue, one direct read of #7 and no list", got, want)
			}
			if got := windowHeadAndDraft(t, t.Context(), r.pool, 7); got != "head=head-7b draft=false" {
				t.Errorf("#7's facts after the repair pass = %s, want head-7b", got)
			}

			repaired := windowGitHubReadsOf(fake)
			run.clock.Set(refresh)
			third := run.next(t, "the loop's wait after the refresh")
			if got := windowGitHubReadsOf(fake); got != repaired {
				t.Fatalf("the refresh after the repair changed GitHub reads from %+v to %+v with nothing owed", repaired, got)
			}
			run.clock.Set(third)
			run.next(t, "the loop's wait after the period after the repair")
			if got, want := windowGitHubReadsOf(fake), (windowGitHubReads{lists: repaired.lists, queues: repaired.queues + 1, direct: repaired.direct}); got != want {
				t.Errorf("the period after the repair read %+v of GitHub in all, want %+v: its queue read alone, since nothing owes a read any more", got, want)
			}
		})
	}
}

func windowRepairTestRig(t *testing.T) (*WindowReconcile, *windowTestGitHub, *Intake) {
	t.Helper()
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
	r.WithEventFeed(caughtUpFeed())
	if err := r.Repair(t.Context()); err != nil {
		t.Fatalf("the cold start: %v", err)
	}
	in := &Intake{pool: r.pool, github: r.github, attributor: NewAttributor(), windowRepos: []string{"acme/widgets"},
		heldDurable: heldDurable{tuning: tuningFor(t)}}
	return r, fake, in
}

func windowMergeableOf(t *testing.T, r *WindowReconcile, number int) string {
	t.Helper()
	var head string
	if err := r.pool.QueryRow(t.Context(), `select coalesce(mergeable_head, '-') from pull_request_window_facts where repo = 'acme/widgets' and number = $1`, number).Scan(&head); err != nil {
		t.Fatal(err)
	}
	return head
}

// A push to a pull request has its mergeable answer read for the new head at the next repair pass:
// the merge bot takes a pull request only where GitHub reads it mergeable at its head
// (mergebot.Ready), and no event carries that answer. #7 is read MERGEABLE at head-7; a
// synchronize moves it to head-7b, which leaves no answer at the new head, and owes one read; the
// next pass reads #7 alone (no list). An UNKNOWN while GitHub computes owes nothing more: the pass
// after reads nothing, and the periodic readiness read takes GitHub's later answer.
//
// Fails without the read the push owes: the pass reads nothing. Fails with a debt for the UNKNOWN:
// the pass after it reads #7 again.
func TestAPushToAPullRequestHasItsMergeableReadAtTheNextRepairPass(t *testing.T) {
	t.Parallel()
	r, fake, in := windowRepairTestRig(t)
	ctx := t.Context()
	fake.mu.Lock()
	fake.pulls = []map[string]any{windowTestPullAt(7, "main", "head-7")}
	fake.direct[7] = windowTestPullAt(7, "main", "head-7")
	fake.pulls[0]["mergeable"] = "MERGEABLE"
	fake.direct[7]["mergeable"] = "MERGEABLE"
	fake.rest[7] = windowRESTPullAt(7, "a change", "main", "head-7")
	fake.mu.Unlock()
	if err := r.Pass(ctx); err != nil {
		t.Fatalf("the read that answers MERGEABLE at head-7: %v", err)
	}
	if got := windowMergeableOf(t, r, 7); got != "head-7" {
		t.Fatalf("control: #7's mergeable answer after its read = %s, want head-7", got)
	}
	fake.mu.Lock()
	fake.direct[7] = windowTestPullAt(7, "main", "head-7b")
	fake.direct[7]["mergeable"] = "UNKNOWN"
	fake.rest[7] = windowRESTPullAt(7, "a change", "main", "head-7b")
	fake.mu.Unlock()
	if _, err := in.route(ctx, nil, windowBodyEnvelope(t, "delivery-push-7", "pr.7", "pull_request",
		windowPullRequestBody("synchronize", 7, "head-7b", "2026-12-31T12:00:00Z", 1, 1, 0))); err != nil {
		t.Fatalf("route #7's synchronize: %v", err)
	}
	pass := func(step string, direct int) {
		t.Helper()
		before := windowGitHubReadsOf(fake)
		if err := r.Repair(ctx); err != nil {
			t.Fatalf("%s: %v", step, err)
		}
		if got, want := windowGitHubReadsOf(fake), (windowGitHubReads{lists: before.lists, queues: before.queues + 1, direct: before.direct + direct}); got != want {
			t.Errorf("%s read %+v of GitHub in all, want %+v", step, got, want)
		}
	}
	pass("the pass after the push, GitHub computing", 1)
	if got := windowMergeableOf(t, r, 7); got != "-" {
		t.Errorf("#7's mergeable answer after GitHub answered UNKNOWN = %s, want none", got)
	}
	fake.mu.Lock()
	fake.direct[7]["mergeable"] = "MERGEABLE"
	fake.mu.Unlock()
	pass("the pass after the UNKNOWN", 0)
	if got := windowMergeableOf(t, r, 7); got != "-" {
		t.Errorf("#7's mergeable answer after a pass that owed no read = %s, want none", got)
	}
}

// A push to the default branch that the window applied starts no complete read: the passes after it
// list no open pull requests. The readiness sweep reads the conflict of each pull request with the
// new base on its own schedule and stores it. A base that the queue read finds moved with no push
// event the window applied shows a lost event, so the pass that finds it does list them.
func TestAPushToTheBaseStartsNoCompleteRead(t *testing.T) {
	t.Parallel()
	r, fake := newReadinessTestReconcile(t)
	ctx := t.Context()
	r.WithEventFeed(caughtUpFeed())
	pull := readinessTestPull("MERGEABLE", "base")
	fake.pulls = []map[string]any{pull}
	conflict := func(when, want, base string) {
		t.Helper()
		if got := readGitHubReadinessTest(t, r); got["conflict"] != want || got["base"] != base {
			t.Fatalf("%s the stored conflict of #7 is %v at %v, want %s at %s", when, got["conflict"], got["base"], want, base)
		}
	}
	pass := func(when string, want int) {
		t.Helper()
		before := windowGitHubReadsOf(fake).lists
		if err := r.Repair(ctx); err != nil {
			t.Fatalf("%s: %v", when, err)
		}
		if got := windowGitHubReadsOf(fake).lists - before; got != want {
			t.Errorf("%s read the list %d times, want %d", when, got, want)
		}
	}
	pass("the cold start", 1)
	if err := r.sweepGitHubReadiness(ctx); err != nil {
		t.Fatalf("the readiness sweep before the push: %v", err)
	}
	conflict("before the push", "MERGEABLE", "base")

	fake.mu.Lock()
	fake.base = "base-2"
	maps.Copy(pull, readinessTestPull("CONFLICTING", "base-2"))
	pull["baseRef"] = map[string]any{"target": map[string]any{"oid": "base-2"}}
	fake.mu.Unlock()
	in := &Intake{pool: r.pool, github: r.github, attributor: NewAttributor(), windowRepos: []string{"acme/widgets"},
		heldDurable: heldDurable{tuning: tuningFor(t)}}
	if _, err := in.route(ctx, nil, windowBodyEnvelope(t, "delivery-push-main", "push.branch.main", "push", windowPushBody("base", "base-2", "a.go"))); err != nil {
		t.Fatalf("route the push to main: %v", err)
	}
	pass("the pass after the push", 0)
	pass("the pass after that", 0)
	if err := r.sweepGitHubReadiness(ctx); err != nil {
		t.Fatalf("the readiness sweep after the push: %v", err)
	}
	conflict("after the sweep that follows the push", "CONFLICTING", "base-2")

	fake.mu.Lock()
	fake.base = "base-3"
	fake.mu.Unlock()
	pass("the pass that finds the base moved with no event", 1)
}

// A complete read that fails waits one period for the next (5 minutes), then twice as long each time,
// at most an hour. The passes between read the repository as ever. A complete read that succeeds ends
// the count, so the next failure waits one period again.
func TestACompleteReadThatFailsWaitsLongerEachTime(t *testing.T) {
	t.Parallel()
	r, fake, _ := windowRepairTestRig(t)
	ctx := t.Context()
	oweWindowSlowReconcile(t, ctx, r.pool)
	fail := func(repo string) {
		fake.mu.Lock()
		fake.failListOf = repo
		fake.mu.Unlock()
	}
	listed := func(from, to int) (passes []int) {
		t.Helper()
		for pass := from; pass <= to; pass++ {
			before := windowGitHubReadsOf(fake)
			err := r.Repair(ctx)
			after := windowGitHubReadsOf(fake)
			whole := after.lists != before.lists
			if whole {
				passes = append(passes, pass)
			}
			if failed := err != nil; failed != (whole && fake.failListOf != "") {
				t.Fatalf("pass %d listed the open pull requests: %t, and ended with %v", pass, whole, err)
			}
			if after.queues == before.queues {
				t.Fatalf("pass %d read no merge queue", pass)
			}
		}
		return passes
	}
	fail("acme/widgets")
	if got, want := listed(1, 40), []int{1, 2, 4, 8, 16, 28, 40}; !slices.Equal(got, want) {
		t.Errorf("with each complete read failing, the passes %v made one, want %v: waits of 5, 10, 20, 40, 60 and 60 minutes", got, want)
	}
	fail("")
	if got, want := listed(41, 52), []int{52}; !slices.Equal(got, want) {
		t.Errorf("once GitHub answers, the passes %v made a complete read, want %v", got, want)
	}
	oweWindowSlowReconcile(t, ctx, r.pool)
	fail("acme/widgets")
	if got, want := listed(53, 56), []int{53, 54, 56}; !slices.Equal(got, want) {
		t.Errorf("after a complete read that succeeded, the passes %v made one, want %v: the waits start again at 5 minutes", got, want)
	}
}

// While a complete read waits, the passes still read each pull request that owes a repair, but where
// events of the repository may be lost they leave read_at, and the base that GitHub answers, as
// they are: only the complete read shows the window whole again.
func TestAPassBeforeAWaitingCompleteReadHidesNoLostEvent(t *testing.T) {
	t.Parallel()
	for name, lose := range map[string]func(t *testing.T, r *WindowReconcile, fake *windowTestGitHub){
		"a gap in the events": func(t *testing.T, r *WindowReconcile, _ *windowTestGitHub) {
			if _, err := r.pool.Exec(t.Context(), `insert into merge_window_event_gaps (repo, reason, recorded_at)
				values ('acme/widgets', 'an event the window lost', clock_timestamp())`); err != nil {
				t.Fatal(err)
			}
		},
		"a base moved with no push the window applied": func(_ *testing.T, _ *WindowReconcile, fake *windowTestGitHub) {
			fake.mu.Lock()
			fake.base = "base-2"
			fake.mu.Unlock()
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r, fake, _ := windowRepairTestRig(t)
			ctx := t.Context()
			readAt := func() (at time.Time, base string) {
				t.Helper()
				if err := r.pool.QueryRow(ctx, `select read_at, base_sha from merge_window_repositories where repo = 'acme/widgets'`).Scan(&at, &base); err != nil {
					t.Fatalf("read the repository's row: %v", err)
				}
				return at, base
			}
			lose(t, r, fake)
			fake.mu.Lock()
			fake.failListOf = "acme/widgets"
			fake.mu.Unlock()
			for pass := range 2 {
				if err := r.Repair(ctx); err == nil {
					t.Fatalf("control: pass %d, whose list GitHub refuses, returned no error", pass)
				}
			}
			before, baseBefore := readAt()
			fake.mu.Lock()
			fake.failListOf = ""
			fake.direct[7] = windowTestPull(7, "main")
			fake.direct[7]["mergeable"] = "MERGEABLE"
			fake.mu.Unlock()
			if err := oweWindowRepair(ctx, r.pool, "acme/widgets", 7, windowRepairMarker); err != nil {
				t.Fatal(err)
			}
			var logs logtest.Buffer
			r.logger = slog.New(slog.NewJSONHandler(&logs, nil))
			lists := windowGitHubReadsOf(fake).lists
			if err := r.Repair(ctx); err != nil {
				t.Fatalf("the pass while the complete read waits: %v", err)
			}
			if got := windowGitHubReadsOf(fake).lists; got != lists {
				t.Fatalf("control: the pass while the complete read waits listed the open pull requests")
			}
			if owed := windowRepairNumbers(t, r); len(owed) != 0 {
				t.Errorf("the pass left the repairs %v owed, want none", owed)
			}
			if left, want := windowLeft(t, &logs), [][]string{{windowLeftComplete}}; !slices.EqualFunc(left, want, slices.Equal[[]string]) {
				t.Errorf("the pass logged left %q, want %q", left, want)
			}
			after, baseAfter := readAt()
			if !after.Equal(before) || baseAfter != baseBefore {
				t.Errorf("the pass left read_at %s and the base %s, want them as they were, %s and %s", after, baseAfter, before, baseBefore)
			}
			if err := r.Repair(ctx); err != nil {
				t.Fatalf("the pass after the wait: %v", err)
			}
			if got := windowGitHubReadsOf(fake).lists; got != lists+1 {
				t.Errorf("the pass after the wait listed the open pull requests %d times, want once", got-lists)
			}
			if at, _ := readAt(); !at.After(before) {
				t.Errorf("read_at after the complete read = %s, want it moved past %s", at, before)
			}
		})
	}
}

// A repository with no complete read on record has no row that says how old its facts are, so while
// its first complete read waits, a pass asks GitHub nothing and records nothing.
func TestARepositorysFirstCompleteReadWaitsWithoutARow(t *testing.T) {
	t.Parallel()
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
	ctx := t.Context()
	r.WithEventFeed(caughtUpFeed())
	fake.failListOf = "acme/widgets"
	for pass := range 2 {
		if err := r.Repair(ctx); err == nil {
			t.Fatalf("control: pass %d, whose list GitHub refuses, returned no error", pass)
		}
	}
	rows := func() (n int) {
		t.Helper()
		if err := r.pool.QueryRow(ctx, `select count(*) from merge_window_repositories where repo = 'acme/widgets'`).Scan(&n); err != nil {
			t.Fatalf("count the repository's rows: %v", err)
		}
		return n
	}
	fake.mu.Lock()
	fake.failListOf = ""
	fake.mu.Unlock()
	before := windowGitHubReadsOf(fake)
	if err := r.Repair(ctx); err != nil {
		t.Fatalf("the pass while the first complete read waits: %v", err)
	}
	if got := windowGitHubReadsOf(fake); got != before || rows() != 0 {
		t.Errorf("the pass while the first complete read waits reached GitHub %+v in all and left %d rows, want %+v and none", got, rows(), before)
	}
	if err := r.Repair(ctx); err != nil {
		t.Fatalf("the pass after the wait: %v", err)
	}
	if got := windowGitHubReadsOf(fake).lists; got != before.lists+1 || rows() != 1 {
		t.Errorf("the pass after the wait listed the open pull requests %d times and left %d rows, want once and one", got-before.lists, rows())
	}
}

// A repair read that moves a pull request's head forgets the change counts of the old head, which
// key the head's files (windowFilesCounted): a body gave #7's counts at head-7; its synchronize is
// lost, and a read through the App moves the head row to head-7b; the repair pass reads #7, and the
// facts hold head-7b with no counts, so the files listed at head-7b count, whatever their counts.
//
// Fails where writePull keeps the counts: the facts hold head-7b with head-7's counts.
func TestARepairReadThatMovesTheHeadForgetsTheOldCounts(t *testing.T) {
	t.Parallel()
	r, fake, in := windowRepairTestRig(t)
	ctx := t.Context()
	if _, err := in.route(ctx, nil, windowBodyEnvelope(t, "delivery-labeled-7", "pr.7", "pull_request",
		windowPullRequestBody("labeled", 7, "head-7", "2026-12-31T12:00:00Z", 3, 40, 2))); err != nil {
		t.Fatalf("route #7's labeled: %v", err)
	}
	if got := windowFactsCounts(t, ctx, r.pool, 7); got != "head=head-7 files=3 +40 -2" {
		t.Fatalf("control: #7's facts after its body = %s, want head-7's counts", got)
	}
	fake.mu.Lock()
	fake.direct[7] = windowTestPullAt(7, "main", "head-7b")
	fake.direct[7]["mergeable"] = "MERGEABLE"
	fake.rest[7] = windowRESTPullAt(7, "a change", "main", "head-7b")
	fake.mu.Unlock()
	if err := UpsertPullRequestHead(ctx, r.pool, nil, PullRequestHead{Repo: "acme/widgets", Number: 7, HeadSHA: "head-7b",
		HeadRef: "branch-7", BaseRef: "main", State: "open"}); err != nil {
		t.Fatalf("move #7's head row: %v", err)
	}
	if err := r.Repair(ctx); err != nil {
		t.Fatalf("the repair pass: %v", err)
	}
	if got := windowFactsCounts(t, ctx, r.pool, 7); got != "head=head-7b files=- +- --" {
		t.Errorf("#7's facts after the read moved its head = %s, want head-7b with no counts", got)
	}
}

// A repair read that an event fences off, the event reaching #7's facts while the read is in
// flight, writes nothing, so it ends no debt: the marker's read stays owed for the next pass, which
// reads #7 again and ends it.
//
// Fails where the event's write passes for the read's: the debt ends unread.
func TestARepairReadAnEventFencedOffKeepsItsDebt(t *testing.T) {
	t.Parallel()
	r, fake, _ := windowRepairTestRig(t)
	ctx := t.Context()
	if err := oweWindowRepair(ctx, r.pool, "acme/widgets", 7, windowRepairMarker); err != nil {
		t.Fatal(err)
	}
	fake.mu.Lock()
	fake.direct[7] = windowTestPullAt(7, "main", "head-7")
	fake.beforeDirect = sync.OnceFunc(func() {
		if _, err := RecordWindowEnvelope(ctx, r.pool, []string{"acme/widgets"},
			`{"kind":"pr","action":"labeled","repo":"acme/widgets","number":"7","head_sha":"head-7","base_ref":"main","state":"open","updated_at":"2026-12-31T12:00:00Z"}`); err != nil {
			t.Error(err)
		}
	})
	fake.mu.Unlock()
	owed := func() int {
		t.Helper()
		var n int
		if err := r.pool.QueryRow(ctx, `select count(*) from merge_window_repairs where repo = 'acme/widgets' and number = 7`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if err := r.Repair(ctx); err != nil {
		t.Fatalf("the fenced repair pass: %v", err)
	}
	if got := owed(); got != 1 {
		t.Fatalf("after a read an event fenced off, #7 owes %d reads, want its marker's still owed", got)
	}
	if err := r.Repair(ctx); err != nil {
		t.Fatalf("the pass after: %v", err)
	}
	if got := owed(); got != 0 {
		t.Errorf("after an unfenced read, #7 owes %d reads, want none", got)
	}
}

// An event that only owes a read fences nothing off, so a repair read already under way can hold
// an answer older than the event. That debt outlasts the read, and a debt made again keeps its
// place in the line, or a busy pull request would never have its turn.
func TestARepairOwedAgainDuringItsReadIsStillOwed(t *testing.T) {
	t.Parallel()
	r, fake, in := windowRepairTestRig(t)
	ctx := t.Context()
	seedWindowHead(t, ctx, r.pool, "acme/widgets", 8, "main")
	owe := func(delivery string, number int) {
		if _, err := in.route(ctx, nil, &contracts.Envelope{EventID: delivery, Source: "github", SourceEventID: delivery,
			Topic: fmt.Sprintf("%sacme.widgets.pr.%d", contracts.GithubTopicPrefix, number), GithubEvent: "pull_request",
			GithubBodyOmitted: &contracts.EnvelopeGithubBodyOmitted{BodyOmitted: "past max_payload", BodyBytes: 2 << 20, Event: "pull_request",
				Action: "synchronize", Delivery: delivery, Repository: "acme/widgets", Number: strconv.Itoa(number)}}); err != nil {
			t.Errorf("route %s: %v", delivery, err)
		}
	}
	requireOwed := func(when string, want ...int) {
		t.Helper()
		var owed []int
		if err := r.pool.QueryRow(ctx, `select coalesce(array_agg(number order by owed_at), '{}') from merge_window_repairs where repo = 'acme/widgets'`).Scan(&owed); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(owed, want) {
			t.Fatalf("%s the reads owed, longest first, are of %v, want %v", when, owed, want)
		}
	}
	owe("delivery-7", 7)
	owe("delivery-8", 8)
	owe("delivery-7-again", 7)
	requireOwed("after a second event of #7", 7, 8)

	fake.mu.Lock()
	fake.direct[7], fake.direct[8] = windowTestPull(7, "main"), windowTestPull(8, "main")
	fake.beforeDirect = sync.OnceFunc(func() { owe("delivery-7-during", 7) })
	fake.mu.Unlock()
	if err := r.Repair(ctx); err != nil {
		t.Fatalf("the repair pass with an event of #7 during its read: %v", err)
	}
	requireOwed("after a read of #7 and #8 with an event of #7 during it", 7)
	if err := r.Repair(ctx); err != nil {
		t.Fatalf("the pass after: %v", err)
	}
	requireOwed("after a read of #7 with no event during it")
}

// A repair pass whose queue read finds the base moved, before the push event that moved it, records
// a force push of the base only where GitHub answers that the new base does not contain the old one.
// An ordinary merge records none. A comparison GitHub fails decides nothing: the pass fails, the
// stored base stays, and the next pass asks again.
//
// Fails where every move the window has no event of counts as a force push: the merge records one.
func TestARepairRecordsABaseForcePushOnlyWhereTheBaseWasRewritten(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, comparison string
		lost             bool
		records          int
		base             string
		fails            bool
	}{
		{name: "an ordinary merge", comparison: "behind", base: "base-2"},
		{name: "a force push", comparison: "diverged", records: 1, base: "base-2"},
		{name: "a base reset to an older commit", comparison: "ahead", records: 1, base: "base-2"},
		{name: "a base with an unrelated history", comparison: "unrelated", records: 1, base: "base-2"},
		{name: "an old base GitHub no longer holds", comparison: "gone", lost: true, records: 1, base: "base-2"},
		{name: "a new base GitHub does not compare yet", comparison: "gone", base: "base", fails: true},
		{name: "a comparison GitHub fails", comparison: "refused", base: "base", fails: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
			ctx := t.Context()
			r.WithEventFeed(caughtUpFeed())
			fake.mu.Lock()
			fake.pulls = []map[string]any{windowTestPull(7, "main"), windowTestPull(8, "main")}
			fake.direct[7], fake.direct[8] = windowTestPull(7, "main"), windowTestPull(8, "main")
			fake.mu.Unlock()
			if err := r.Repair(ctx); err != nil {
				t.Fatalf("the cold start: %v", err)
			}
			fake.mu.Lock()
			fake.base, fake.comparison, fake.lostCommits = "base-2", row.comparison, row.lost
			fake.mu.Unlock()
			if err := callPastPageRetries(t, r, func() error { return r.Repair(ctx) }); (err != nil) != row.fails {
				t.Fatalf("the pass that finds the base moved: %v, want a failure %t", err, row.fails)
			}
			var base string
			var records int
			if err := r.pool.QueryRow(ctx, `select base_sha, (select count(*) from merge_window_base_force_pushes where repo = 'acme/widgets')
				from merge_window_repositories where repo = 'acme/widgets'`).Scan(&base, &records); err != nil {
				t.Fatal(err)
			}
			if records != row.records || base != row.base {
				t.Errorf("%d force pushes are recorded and the stored base is %q; want %d and %q", records, base, row.records, row.base)
			}
			fake.mu.Lock()
			defer fake.mu.Unlock()
			if len(fake.comparisons) == 0 || fake.comparisons[0] != "base-2...base" {
				t.Errorf("GitHub was asked to compare %q, want base-2...base", fake.comparisons)
			}
		})
	}
}

// A push whose body was too large for one message reaches the window as a marker, and the
// marker's envelope still holds the listener's fields of that push. The window reads the push from
// those fields, as it reads a push with its body: an ordinary push records no force push of the
// base, a force push or a branch deletion records one as a confirmed rewrite, and a tag push moves
// no branch. Only a marker whose envelope names no force flag counts as a move the window cannot
// judge.
//
// Fails where the window reads the push from the marker alone: an ordinary push records an
// uncertain force push of the base, so no repair of a pull request on it read before the push can
// end, and a tag push records a move of a branch named after the tag.
func TestAPushMarkerMovesTheBaseByItsForceFlag(t *testing.T) {
	t.Parallel()
	zero := strings.Repeat("0", 40)
	for _, row := range []struct {
		name, ref, before, after, forced string
		records                          int
		uncertain                        bool
	}{
		{name: "an ordinary push", ref: "refs/heads/main", before: "base", after: "base-2", forced: "false"},
		{name: "a force push", ref: "refs/heads/main", before: "base", after: "base-2", forced: "true", records: 1},
		{name: "a marker that names no force flag", ref: "refs/heads/main", before: "base", after: "base-2", records: 1, uncertain: true},
		{name: "a branch deletion", ref: "refs/heads/release", before: strings.Repeat("1", 40), after: zero, forced: "false", records: 1},
		{name: "a tag push", ref: "refs/tags/v1", before: "tag-1", after: "tag-2", forced: "true"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
			ctx := t.Context()
			wantBase := "base"
			if row.ref == "refs/heads/main" {
				wantBase = row.after
			}
			r.WithEventFeed(caughtUpFeed())
			fake.mu.Lock()
			fake.pulls = []map[string]any{windowTestPull(7, "main"), windowTestPull(8, "main")}
			fake.direct[7], fake.direct[8] = windowTestPull(7, "main"), windowTestPull(8, "main")
			fake.mu.Unlock()
			if err := r.Repair(ctx); err != nil {
				t.Fatalf("the cold start: %v", err)
			}
			fake.mu.Lock()
			fake.base = wantBase
			fake.mu.Unlock()
			in := &Intake{pool: r.pool, github: r.github, attributor: NewAttributor(), windowRepos: []string{"acme/widgets"}, heldDurable: heldDurable{tuning: tuningFor(t)}}
			marker := windowTestPushMarker(t, row.ref, windowTestPush(row.before, row.after, row.forced, windowTestPushTime))
			if _, err := in.route(ctx, nil, &marker); err != nil {
				t.Fatalf("route the marker: %v", err)
			}
			if err := callPastPageRetries(t, r, func() error { return r.Repair(ctx) }); err != nil {
				t.Fatalf("the repair pass after the marker: %v", err)
			}
			var base string
			var records int
			var uncertain bool
			if err := r.pool.QueryRow(ctx, `select base_sha,
					(select count(*) from merge_window_base_force_pushes where repo = 'acme/widgets'),
					(select coalesce(bool_or(uncertain), false) from merge_window_base_force_pushes where repo = 'acme/widgets')
				from merge_window_repositories where repo = 'acme/widgets'`).Scan(&base, &records, &uncertain); err != nil {
				t.Fatal(err)
			}
			if records != row.records || uncertain != row.uncertain || base != wantBase {
				t.Errorf("%d force pushes are recorded (uncertain %t) and the stored base is %q; want %d (uncertain %t) and %s",
					records, uncertain, base, row.records, row.uncertain, wantBase)
			}
			fake.mu.Lock()
			defer fake.mu.Unlock()
			if len(fake.comparisons) != 0 {
				t.Errorf("GitHub was asked to compare %q, want no comparison: the stored base is GitHub's", fake.comparisons)
			}
		})
	}
}

// A push time more than envelopeClockLead past the time the listener received the push counts as
// no time, for a push with its body, for a marker and for a push the window parks, as a push time
// at the epoch does. A time that far ahead orders every later push of the branch before it, so the
// window would take none of them as the branch's newest move.
//
// Fails where the window keeps a push time an hour ahead: the branch's record holds that time.
func TestAPushTimeFarAheadOfTheClockCountsAsNoTime(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC().Truncate(time.Second)
	for _, row := range []struct {
		name           string
		marker, parked bool
		pushedAt       time.Time
		kept           bool
	}{
		{name: "a push with its body an hour ahead", pushedAt: now.Add(time.Hour)},
		{name: "a marker an hour ahead", marker: true, pushedAt: now.Add(time.Hour)},
		{name: "a parked push an hour ahead", parked: true, pushedAt: now.Add(time.Hour)},
		{name: "a marker at the epoch", marker: true, pushedAt: time.Unix(0, 0)},
		{name: "a push with its body a minute ago", pushedAt: now.Add(-time.Minute), kept: true},
		{name: "a marker a minute ago", marker: true, pushedAt: now.Add(-time.Minute), kept: true},
		{name: "a parked push a minute ago", parked: true, pushedAt: now.Add(-time.Minute), kept: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			envelope, input := pushEnvelopeOf(t, "acme", "widgets", "refs/heads/release", windowTestPush("release-1", "release-2", "true", row.pushedAt))
			if row.marker {
				envelope = contracts.GithubBodyMarker(envelope, input, 2<<20, "past max_payload")
			} else {
				projection, err := json.Marshal(input.Body)
				if err != nil {
					t.Fatal(err)
				}
				input.BodyProjection = string(projection)
				envelope = contracts.GithubEnvelopes(input, "@legion")[0]
			}
			in := &Intake{pool: pool, attributor: NewAttributor(), windowRepos: []string{"acme/widgets"}, heldDurable: heldDurable{tuning: tuningFor(t)}}
			record := `select nullif(pushed_at, '-infinity') from merge_window_base_force_pushes where repo = 'acme/widgets' and base_ref = 'release'`
			if row.parked {
				if _, err := pool.Exec(ctx, `
					create function refuse_force_push() returns trigger language plpgsql as $$ begin raise exception 'refused'; end $$;
					create trigger refused before insert on merge_window_base_force_pushes for each row execute function refuse_force_push()`); err != nil {
					t.Fatal(err)
				}
				_, failures := in.route(ctx, nil, &envelope)
				err := joined(failures)
				var window *windowDeliveryError
				if !errors.As(err, &window) {
					t.Fatalf("route the push while its record is refused: %v; want the window's delivery error", err)
				}
				if _, err := in.parkPastCap(ctx, envelope.Topic, window); err != nil {
					t.Fatalf("park the push: %v", err)
				}
				record = `select case when pushed_owed_at = owed_at then nullif(rewrite_pushed_at, '-infinity') end from merge_window_base_moves_owed
					where repo = 'acme/widgets' and base_ref = 'release'`
			} else if _, err := in.route(ctx, nil, &envelope); err != nil {
				t.Fatalf("route the push: %v", err)
			}
			var pushedAt *time.Time
			if err := pool.QueryRow(ctx, record).Scan(&pushedAt); err != nil {
				t.Fatalf("read the record of the push to release: %v", err)
			}
			if row.kept != (pushedAt != nil) || pushedAt != nil && !pushedAt.Equal(row.pushedAt) {
				t.Errorf("the push to release at %v is recorded at push time %v; want the push time kept %t", row.pushedAt, pushedAt, row.kept)
			}
		})
	}
}

// A push whose envelope carries no GitHub body moves the base by the force flag of its payload, as
// a marker does: an ordinary push records no force push, a forced one a confirmed record, and one
// that names no flag an uncertain record. A flag other than "true" or "false" names no flag. The
// listener writes the flag only from a boolean in the GitHub body, as "true" or "false", and leaves
// it out otherwise, so another value does not come from the listener; a marker drops it
// (TestAPushMarkerTakesOnlyItsOwnPushsFields), while an envelope with no body hands its payload on
// as it is (windowPayloadSource).
//
// Fails where the window takes any present value as a flag (windowPushMovesBase reading the field
// as it is): "unknown" moves the stored base as an ordinary push does, with no record.
func TestAPushWithNoBodyMovesTheBaseByItsForceFlag(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, forced string
		records      int
		uncertain    bool
	}{
		{name: "an ordinary push", forced: "false"},
		{name: "a force push", forced: "true", records: 1},
		{name: "a push that names no force flag", records: 1, uncertain: true},
		{name: "a force flag that is neither true nor false", forced: "unknown", records: 1, uncertain: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
			ctx := t.Context()
			r.WithEventFeed(caughtUpFeed())
			fake.mu.Lock()
			fake.pulls = []map[string]any{windowTestPull(7, "main")}
			fake.direct[7] = windowTestPull(7, "main")
			fake.mu.Unlock()
			if err := r.Repair(ctx); err != nil {
				t.Fatalf("the cold start: %v", err)
			}
			fake.mu.Lock()
			fake.base = "base-2"
			fake.mu.Unlock()
			in := &Intake{pool: r.pool, github: r.github, attributor: NewAttributor(), windowRepos: []string{"acme/widgets"}, heldDurable: heldDurable{tuning: tuningFor(t)}}
			envelope := windowTestPushEnvelope(t, "main", "base", "base-2", row.forced)
			if envelope.GithubBody != "" || envelope.GithubBodyOmitted != nil {
				t.Fatalf("the envelope carries body %q and marker %v, want neither", envelope.GithubBody, envelope.GithubBodyOmitted)
			}
			if _, err := in.route(ctx, nil, &envelope); err != nil {
				t.Fatalf("route the push: %v", err)
			}
			if err := callPastPageRetries(t, r, func() error { return r.Repair(ctx) }); err != nil {
				t.Fatalf("the repair pass after the push: %v", err)
			}
			var base string
			var records int
			var uncertain bool
			if err := r.pool.QueryRow(ctx, `select base_sha,
					(select count(*) from merge_window_base_force_pushes where repo = 'acme/widgets'),
					(select coalesce(bool_or(uncertain), false) from merge_window_base_force_pushes where repo = 'acme/widgets')
				from merge_window_repositories where repo = 'acme/widgets'`).Scan(&base, &records, &uncertain); err != nil {
				t.Fatal(err)
			}
			if records != row.records || uncertain != row.uncertain || base != "base-2" {
				t.Errorf("with force flag %q, %d force pushes are recorded (uncertain %t) and the stored base is %q; want %d (uncertain %t) and base-2",
					row.forced, records, uncertain, base, row.records, row.uncertain)
			}
			fake.mu.Lock()
			defer fake.mu.Unlock()
			if len(fake.comparisons) != 0 {
				t.Errorf("GitHub was asked to compare %q, want no comparison: the push moved the stored base", fake.comparisons)
			}
		})
	}
}

// A push marker takes the force flag, the push time and a deleted branch's zero tip from its
// envelope's fields only where those fields are the same push's: the same repository, branch, and
// old and new tips. The listener's marker keeps no zero tip of either object format, so a deletion
// matches a zero tip of its fields as wide as its old tip, and its force flag counts only as true or
// false. A marker that names no new tip and takes no fields stays a move the window cannot judge.
//
// Fails where the window takes the flag from the fields of another push, or drops a deletion's zero
// tip, of either object format, and so records the deletion as a move it cannot judge.
func TestAPushMarkerTakesOnlyItsOwnPushsFields(t *testing.T) {
	t.Parallel()
	zero := strings.Repeat("0", 40)
	zero256 := strings.Repeat("0", 64)
	pushedAt := windowTestPushTime.Format(time.RFC3339)
	for _, row := range []struct {
		name, before, after, forced, wantAfter, wantForced, wantPushedAt string
		edit                                                             func(map[string]string)
		wantMoved                                                        bool
	}{
		{name: "an ordinary push", before: "base", after: "base-2", forced: "false", wantAfter: "base-2", wantForced: "false", wantPushedAt: pushedAt},
		{name: "a branch deletion", before: strings.Repeat("b", 40), after: zero, forced: "false", wantAfter: zero, wantForced: "false", wantPushedAt: pushedAt, wantMoved: true},
		{name: "a SHA-256 branch deletion", before: strings.Repeat("a", 64), after: zero256, forced: "false",
			wantAfter: zero256, wantForced: "false", wantPushedAt: pushedAt, wantMoved: true},
		{name: "neither marker nor payload names the old tip", after: "base-2", forced: "true", wantAfter: "base-2"},
		{name: "neither marker nor payload names the new tip", before: "base", forced: "true", wantMoved: true},
		{name: "the marker omits the new tip and the payload names a nonzero tip", before: strings.Repeat("b", 40), forced: "true", wantMoved: true,
			edit: func(p map[string]string) { p["after"] = strings.Repeat("c", 40) }},
		{name: "the payload names a zero tip of the other object format", before: strings.Repeat("b", 40), forced: "true", wantMoved: true,
			edit: func(p map[string]string) { p["after"] = zero256 }},
		{name: "the fields of a push to another tip", before: "base", after: "base-2", forced: "true", wantAfter: "base-2", wantMoved: true,
			edit: func(p map[string]string) { p["after"] = "base-3" }},
		{name: "the fields of another repository", before: "base", after: "base-2", forced: "true", wantAfter: "base-2", wantMoved: true,
			edit: func(p map[string]string) { p["repo"] = "acme/gadgets" }},
		{name: "the fields of a push to another branch", before: "base", after: "base-2", forced: "true", wantAfter: "base-2", wantMoved: true,
			edit: func(p map[string]string) { p["ref"] = "refs/heads/main" }},
		{name: "the fields of a push from another tip", before: "base", after: "base-2", forced: "true", wantAfter: "base-2", wantMoved: true,
			edit: func(p map[string]string) { p["before"] = "base-1" }},
		{name: "the fields of another event", before: "base", after: "base-2", forced: "true", wantAfter: "base-2", wantMoved: true,
			edit: func(p map[string]string) { p["kind"] = "pr" }},
		{name: "a zero timestamp", before: "base", after: "base-2", forced: "true", wantAfter: "base-2", wantForced: "true", wantMoved: true,
			edit: func(p map[string]string) { p["pushed_at"] = "1970-01-01T00:00:00Z" }},
		{name: "a force flag that is neither true nor false", before: "base", after: "base-2", forced: "true", wantAfter: "base-2", wantPushedAt: pushedAt, wantMoved: true,
			edit: func(p map[string]string) { p[contracts.GithubPushForcedField] = "yes" }},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			marker := windowTestPushMarker(t, "refs/heads/release", windowTestPush(row.before, row.after, row.forced, windowTestPushTime))
			var payload map[string]string
			if err := json.Unmarshal([]byte(marker.Payload), &payload); err != nil {
				t.Fatal(err)
			}
			if row.edit != nil {
				row.edit(payload)
			}
			source, err := windowSourceOf([]string{"acme/widgets", "acme/gadgets"}, &marker, payload, nil)
			if err != nil {
				t.Fatal(err)
			}
			_, moved, _ := windowPushMovesBase(source.p)
			if source.p["after"] != row.wantAfter || source.p[contracts.GithubPushForcedField] != row.wantForced ||
				source.p["pushed_at"] != row.wantPushedAt || moved != row.wantMoved {
				t.Errorf("the marker's push has new tip %q, force flag %q and push time %q, and moves the base %t; want %q, %q, %q, and %t",
					source.p["after"], source.p[contracts.GithubPushForcedField], source.p["pushed_at"], moved, row.wantAfter, row.wantForced, row.wantPushedAt, row.wantMoved)
			}
		})
	}
}

// A push time counts from the first instant after the epoch up to envelopeClockLead after the
// listener received the push.
//
// Fails where the epoch bound reads the time in whole seconds: half a second after the epoch counts
// as no time.
func TestAPushTimeCountsAfterTheEpochAndWithinTheClockLead(t *testing.T) {
	t.Parallel()
	received := time.Date(2026, 12, 31, 1, 0, 0, 0, time.UTC)
	for _, row := range []struct {
		value string
		kept  bool
	}{
		{"", false},
		{"1970-01-01T00:00:00Z", false},
		{"1969-12-31T23:59:59Z", false},
		{"1970-01-01T00:00:00.5Z", true},
		{received.Add(envelopeClockLead).Format(time.RFC3339), true},
		{received.Add(envelopeClockLead + time.Second).Format(time.RFC3339), false},
	} {
		if got := windowPushTime(row.value, received); (got != nil) != row.kept {
			t.Errorf("the push time %q, received at %v, counts as %v; want it kept %t", row.value, received, got, row.kept)
		}
	}
}

var windowTestPushTime = time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)

func windowTestPushMarker(t *testing.T, ref string, edit func(map[string]any)) contracts.Envelope {
	t.Helper()
	envelope, input := pushEnvelopeOf(t, "acme", "widgets", ref, edit)
	marker := contracts.GithubBodyMarker(envelope, input, 2<<20, "past max_payload")
	if err := marker.Validate(); err != nil {
		t.Fatalf("the marker of a push to %s: %v", ref, err)
	}
	return marker
}

// A complete read owes another for an unknown mergeable answer only where it answered that pull
// request itself: one the list records nothing of, unapproved in a repository that is not
// WithEveryPullRequest's, keeps no answer however many complete reads come, so the hourly complete
// read brings no other one. #9 opens with no review and no event the list can answer; #7 is answered
// MERGEABLE; an hour goes by, the next pass reads acme/widgets whole, and the pass after reads no
// list.
//
// Fails where every open pull request with no answer counts: the pass after the complete read reads
// the list again.
func TestAnAnswerTheListCannotGiveOwesNoRetry(t *testing.T) {
	t.Parallel()
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
	ctx := t.Context()
	r.WithEventFeed(caughtUpFeed())
	fake.mu.Lock()
	fake.pulls = []map[string]any{windowTestPull(7, "main")}
	fake.direct[7] = windowTestPull(7, "main")
	fake.pulls[0]["mergeable"] = "MERGEABLE"
	fake.mu.Unlock()
	if err := r.Repair(ctx); err != nil {
		t.Fatalf("the cold start: %v", err)
	}
	seedWindowHead(t, ctx, r.pool, "acme/widgets", 9, "main")
	in := &Intake{pool: r.pool, github: r.github, attributor: NewAttributor(), windowRepos: []string{"acme/widgets"},
		heldDurable: heldDurable{tuning: tuningFor(t)}}
	if _, err := in.route(ctx, nil, windowBodyEnvelope(t, "delivery-opened-9", "pr.9", "pull_request",
		windowPullRequestBody("opened", 9, "head-9", "2026-12-31T12:00:00Z", 1, 1, 0))); err != nil {
		t.Fatalf("route #9's opened: %v", err)
	}
	if _, err := r.pool.Exec(ctx, `delete from merge_window_repairs where repo = 'acme/widgets'`); err != nil {
		t.Fatal(err)
	}
	if got := windowMergeableOf(t, r, 9); got != "-" {
		t.Fatalf("control: #9's mergeable answer = %s, want none", got)
	}
	oweWindowSlowReconcile(t, ctx, r.pool)
	before := windowGitHubReadsOf(fake).lists
	if err := r.Repair(ctx); err != nil {
		t.Fatalf("the complete read: %v", err)
	}
	if got := windowGitHubReadsOf(fake).lists; got != before+1 {
		t.Fatalf("control: the pass that owed a complete read read the list %d times, want once", got-before)
	}
	if err := r.Repair(ctx); err != nil {
		t.Fatalf("the pass after: %v", err)
	}
	if got := windowGitHubReadsOf(fake).lists; got != before+1 {
		t.Errorf("the pass after the complete read read the list %d more times, want none: no answer of this read is missing", got-before-1)
	}
}
