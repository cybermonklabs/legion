package cancel_test

import (
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/cancel"
	"github.com/sjawhar/envoy/internal/logtest"
)

// earlierRunLine is the worker's line naming the run of the group's branch and head, created
// before the hinted one, that it takes as the asking run.
const earlierRunLine = "dispatch: merge group cancel: an earlier merge_group run of the group's branch and head is the asking run in place of the hinted one"

// callCount is how many request lines of guid's event name call.
func (r *rig) callCount(guid, call string) int {
	calls := 0
	for _, line := range r.lines(requestLine, guid) {
		if line["call"] == call {
			calls++
		}
	}
	return calls
}

// requireGroupRuns fails the row unless guid's event listed its group's runs want times: once for
// each pass whose asking run came from a hint or a saved run, and never on a pass whose own search
// listed it.
func requireGroupRuns(t *testing.T, r *rig, guid string, want int) {
	t.Helper()
	if got := r.callCount(guid, "group_runs"); got != want {
		t.Fatalf("event %s listed its group's runs %d times, want %d", guid, got, want)
	}
}

// twoPullRequests is a world of two pull requests' groups for the rows that decide two events of
// the worker: pull request 7's older group run a and its asking run b, hinted before b's event; and
// pull request 8's older group run c, created long before, a run e of another of its groups,
// created 3 s after t0, and its asking run d, created 6 s after t0. GitHub lists neither e nor d
// before it creates them.
type twoPullRequests struct {
	a, b, c, d, e *fakeRun
}

func (r *rig) twoPullRequests(base int64) twoPullRequests {
	w := twoPullRequests{
		a: groupRun(base+1, 7, 1, int(base+1), ago(10)), b: groupRun(base+2, 7, 2, int(base+2), ago(5)),
		c: groupRun(base+11, 8, 1, int(base+11), ago(10)),
		e: groupRun(base+12, 8, 2, int(base+12), t0.Add(3*time.Second)),
		d: groupRun(base+13, 8, 3, int(base+13), t0.Add(6*time.Second)),
	}
	w.e.ListedFrom, w.d.ListedFrom = w.e.CreatedAt, w.d.CreatedAt
	r.gh.add(w.a, w.b, w.c, w.e, w.d)
	r.hint(w.b.ID, w.b, t0.Add(-time.Second))
	return w
}

// decideB works b's event at t0 on w, which lists the unfinished runs then, and then records e's
// and d's workflow_run deliveries at 4 s and 7 s, as GitHub sends them once it creates each run.
func (r *rig) decideB(w *cancel.Worker, world twoPullRequests) int64 {
	r.t.Helper()
	id := r.record(startedOf("guid-b", world.b))
	r.drain(w)
	r.requirePosts(world.a.ID)
	r.requireOutcome(id, "guid-b", cancel.OutcomeCancelled)
	r.clock.Set(t0.Add(4 * time.Second))
	r.hint(world.e.ID, world.e, r.clock.Now())
	r.clock.Set(t0.Add(7 * time.Second))
	r.hint(world.d.ID, world.d, r.clock.Now())
	return id
}

// runEventRows are the rows of the workflow_run deliveries the worker uses in place of GitHub's
// repeated listings of a group's branch and head: a hint GitHub refused, an earlier run of that
// branch and head, and hints beside the group's destroyed event.
var runEventRows = []traceCase{
	{"a-refused-hint-is-read-once", func(t *testing.T, r *rig) {
		// The one hint of b's branch and head names a run GitHub knows none of, and b's run is never
		// listed. The first pass reads the hinted run and GitHub refuses it; each later pass through
		// the three minutes lists b's branch and head alone, with no second read of that run.
		a, b := groupRun(2201, 7, 1, 2201, ago(10)), groupRun(2202, 7, 2, 2202, ago(5))
		r.gh.add(a)
		r.hint(2299, b, t0.Add(-time.Second))
		id := r.record(startedOf("guid-b", b))
		r.drain(r.worker("a", r.db.Pool))
		if reads := r.runReads("a"); !slices.Equal(reads, []int64{2299}) {
			t.Fatalf("runs read by ID %v, want the refused hint's run 2299 once", reads)
		}
		if got, want := moments(r.lookups()), every(0, 3*time.Minute, 15*time.Second); !slices.Equal(got, want) {
			t.Fatalf("the asking run was listed at %v, want at %v", got, want)
		}
		if refused := r.lines(refusedLine, "guid-b"); len(refused) != 1 || refused[0]["run_id"] != float64(2299) {
			t.Fatalf("refused hints %v, want run 2299's once", refused)
		}
		requireGroupRuns(t, r, "guid-b", 0)
		r.requirePosts()
		r.requireOutcome(id, "guid-b", cancel.OutcomeHandedOff)
	}},
	{"a-hint-during-a-listing-whose-hint-read-failed-wakes-the-event", func(t *testing.T, r *rig) {
		// As the acceptance row a-hint-during-the-first-listing-wakes-the-event, but the store
		// refuses every read of b's hints, so each pass lists b's branch and head. The hint
		// recorded during the first listing still leaves b due at once: the same pass lists b's
		// branch and head again at 2 s, not at the next listing's time, 15 s.
		_, b := r.olderAndAsking(3301, 3302)
		b.ListedFrom = t0.Add(time.Minute)
		r.record(startedOf("guid-b", b))
		var once sync.Once
		r.gh.change(func(f *fakeGitHub) {
			f.fault = func(req request, _ int) int {
				if req.Kind == "list" && req.Query.Get("branch") == b.HeadBranch {
					once.Do(func() {
						r.clock.Set(t0.Add(2 * time.Second))
						_, woken, err := cancel.RecordRunHint(r.t.Context(), r.db.Pool, cancel.RunHint{
							Repo: testRepo, Workflow: testWorkflow, HeadBranch: b.HeadBranch, HeadSHA: b.HeadSHA, RunID: b.ID,
						}, r.clock.Now())
						if err != nil || woken != 1 {
							t.Errorf("b's hint woke %d events (%v), want b's", woken, err)
						}
					})
				}
				return 0
			}
		})
		db := &failingDB{DB: r.db.Pool, fail: func(sql string) bool { return strings.Contains(sql, "array(select h.run_id") }}
		r.worker("a", db).Pass(t.Context())
		if got := moments(r.lookups()); !slices.Equal(got, []time.Duration{0, 2 * time.Second}) {
			t.Fatalf("b's branch and head were listed at %v, want at 0s and again at the hint, 2s", got)
		}
		if refused := db.refused.Load(); refused != 2 {
			t.Fatalf("the store refused %d statements, want the two passes' hint reads", refused)
		}
		requireGroupRuns(t, r, "guid-b", 0)
	}},
	{"a-lapsed-pass-keeps-its-refused-hint-and-asking-run", func(t *testing.T, r *rig) {
		// b's branch and head have two hints: b's own run, and run 2999, which GitHub knows none
		// of. Worker one refuses 2999, confirms b and force-cancels a, and the store refuses the
		// record of GitHub's 202, so its claim lapses. The worker that takes the event over reads
		// neither hint again: it reads a, whose force-cancel's result is unknown, alone.
		a, b := r.olderAndAsking(3001, 3002)
		a.ReadStatus = "completed"
		r.hint(2999, b, t0.Add(-time.Second))
		r.hint(b.ID, b, t0.Add(-time.Second))
		id := r.record(startedOf("guid-b", b))
		failing := &failingDB{DB: r.db.Pool, fail: recordAnswerSQL}
		if due := r.worker("one", failing).Pass(t.Context()); !due.Equal(t0.Add(time.Minute)) {
			t.Fatalf("the pass whose record failed answered %s, want its claim's expiry, 1m0s", due.Sub(t0))
		}
		if reads := r.runReads("one"); !slices.Equal(reads, []int64{2999, b.ID}) {
			t.Fatalf("worker one read runs %v, want the two hinted runs", reads)
		}
		r.requireLapsed(id, "guid-b", "one", t0.Add(time.Minute))
		next := r.worker("next", r.db.Pool)
		r.takeOverAfterLapse(next, "next", t0.Add(time.Minute))
		if reads := r.runReads("next"); !slices.Equal(reads, []int64{a.ID}) {
			t.Fatalf("the next worker read runs %v, want run %d alone", reads, a.ID)
		}
		requireGroupRuns(t, r, "guid-b", 2)
		r.requirePosts(a.ID)
		r.requireOutcome(id, "guid-b", cancel.OutcomeCancelled)
	}},
	{"an-earlier-unfinished-run-of-the-hinted-branch-and-head-is-the-asking-run", func(t *testing.T, r *rig) {
		// The second-event row's world, where GitHub also created run f on d's branch and head at
		// 2 s, before e, and f is unfinished; no delivery named f. d's listing of its branch and
		// head names f, the group's earliest run, so f is the asking run and e, created after it,
		// is kept.
		world := r.twoPullRequests(2700)
		f := groupRun(2714, 8, 3, 2713, t0.Add(2*time.Second))
		f.ListedFrom = f.CreatedAt
		r.gh.add(f)
		w := r.worker("a", r.db.Pool)
		r.decideB(w, world)
		r.clock.Set(t0.Add(10 * time.Second))
		id := r.record(startedOf("guid-d", world.d))
		r.drain(w)
		r.requireVerdicts("guid-d", map[int64]string{world.a.ID: "keep", world.b.ID: "keep", world.c.ID: "cancel", world.d.ID: "keep",
			world.e.ID: "keep", f.ID: "keep"})
		if found := r.lines(earlierRunLine, "guid-d"); len(found) != 1 || found[0]["run_id"] != float64(f.ID) {
			t.Fatalf("d's earlier-run lines are %v, want one naming f", found)
		}
		requireGroupRuns(t, r, "guid-b", 1)
		requireGroupRuns(t, r, "guid-d", 1)
		r.requirePosts(world.a.ID, world.c.ID)
		r.requireOutcome(id, "guid-d", cancel.OutcomeCancelled)
	}},
	{"a-hint-before-the-groups-destroyed-event", func(t *testing.T, r *rig) {
		// b's run is hinted before its group's checks_requested and destroyed events, both
		// received at t0, with the group's branch gone. The checks_requested event reads the hinted
		// run once and cancels a; the destroyed event reads no hint, lists its own group's runs once
		// its second snapshot is taken, and cancels b.
		a, b := r.olderAndAsking(2501, 2502)
		r.gh.change(func(f *fakeGitHub) { f.refs[b.HeadBranch] = gone })
		r.hint(b.ID, b, t0.Add(-time.Second))
		started := r.record(startedOf("guid-b", b))
		destroyed := r.record(destroyedOf("guid-b-destroyed", b, "dequeued"))
		r.drain(r.worker("a", r.db.Pool))
		if reads := r.runReads("a"); !slices.Equal(reads, []int64{b.ID}) {
			t.Fatalf("runs read by ID %v, want b's hinted run once", reads)
		}
		requireNoHintRead(t, r, "guid-b-destroyed")
		requireGroupRuns(t, r, "guid-b", 1)
		requireGroupRuns(t, r, "guid-b-destroyed", 0)
		r.requirePosts(a.ID, b.ID)
		r.requireOutcome(started, "guid-b", cancel.OutcomeCancelled)
		r.requireOutcome(destroyed, "guid-b-destroyed", cancel.OutcomeCancelled)
	}},
	{"a-hint-after-the-groups-destroyed-event", func(t *testing.T, r *rig) {
		// b's checks_requested is received at t0, before GitHub lists b's run, and its group's
		// destroyed event at 2 s, with the branch gone. b's run is hinted at 5 s: the hint wakes the
		// checks_requested event alone, which reads b by its ID at once and cancels a; the destroyed
		// event takes its second snapshot at 12 s, reads no hint, lists b's run, which GitHub lists
		// from 10 s, and cancels it.
		a, b := r.olderAndAsking(2601, 2602)
		b.ListedFrom = t0.Add(10 * time.Second)
		r.gh.change(func(f *fakeGitHub) { f.refs[b.HeadBranch] = gone })
		started := r.record(startedOf("guid-b", b))
		w := r.worker("a", r.db.Pool)
		if next := w.Pass(t.Context()); !next.Equal(t0.Add(15 * time.Second)) {
			t.Fatalf("the first pass answered %s, want b's next listing at 15s", next.Sub(t0))
		}
		r.clock.Set(t0.Add(2 * time.Second))
		destroyed := r.record(destroyedOf("guid-b-destroyed", b, "dequeued"))
		if next := w.Pass(t.Context()); !next.Equal(t0.Add(12 * time.Second)) {
			t.Fatalf("the destroyed event's first pass answered %s, want its second snapshot at 12s", next.Sub(t0))
		}
		r.clock.Set(t0.Add(5 * time.Second))
		if inserted, woken := r.hint(b.ID, b, r.clock.Now()); !inserted || woken != 1 {
			t.Fatalf("the hint of run %d: inserted %t, woke %d; want inserted, waking the checks_requested event alone", b.ID, inserted, woken)
		}
		r.drain(w)
		if lookups := r.callCount("guid-b", "asking_lookup"); lookups != 1 {
			t.Fatalf("b's event listed its asking run %d times, want once, by its first pass", lookups)
		}
		if reads := r.runReads("a"); !slices.Equal(reads, []int64{b.ID}) {
			t.Fatalf("runs read by ID %v, want b's hinted run once", reads)
		}
		requireNoHintRead(t, r, "guid-b-destroyed")
		requireGroupRuns(t, r, "guid-b", 1)
		requireGroupRuns(t, r, "guid-b-destroyed", 0)
		if got := moments(r.gh.of("cancel")); len(got) != 2 || got[0] != 5*time.Second || got[1] < 12*time.Second {
			t.Fatalf("force-cancels at %v, want a's at the hint, 5s, and b's after the second snapshot, from 12s", got)
		}
		r.requirePosts(a.ID, b.ID)
		r.requireOutcome(started, "guid-b", cancel.OutcomeCancelled)
		r.requireOutcome(destroyed, "guid-b-destroyed", cancel.OutcomeCancelled)
	}},
	{"a-replacement-whose-delivery-is-lost-within-30-s-is-cancelled", func(t *testing.T, r *rig) {
		// The second-event row's world, where CI also dispatched a replacement of c at 2 s, after b's
		// listing began, and no delivery named it. A whole listing at d's event names the
		// replacement, unfinished, of an older group of pull request 8, and d's decision cancels it
		// beside c. CI's own act cannot: it lists only merge_group runs
		// (.github/scripts/cancel-started-act.sh, `--event merge_group`). So a lost delivery must not
		// keep the replacement out of d's decision.
		world := r.twoPullRequests(2900)
		rep := replacement(2915, world.c, t0.Add(2*time.Second))
		rep.ListedFrom = rep.CreatedAt
		r.gh.add(rep)
		w := r.worker("a", r.db.Pool)
		r.decideB(w, world)
		r.clock.Set(t0.Add(10 * time.Second))
		id := r.record(startedOf("guid-d", world.d))
		r.drain(w)
		if posts := r.gh.posts(); !slices.Contains(posts, rep.ID) {
			t.Fatalf("force-cancels of %v, want c's replacement %d among them: it is unfinished and older than d, and only its delivery is missing", posts, rep.ID)
		}
		r.requireOutcome(id, "guid-d", cancel.OutcomeCancelled)
	}},
	{"a-refused-hint-is-not-read-again-as-a-recorded-run", func(t *testing.T, r *rig) {
		// The second-event row's world, with a second hint of d's branch and head at 8 s naming a run
		// GitHub knows none of. d's pass reads it and GitHub refuses it as d's asking run; d's pass
		// then takes b's listing and reads the runs recorded since, and the refused run is one of
		// them. A refused hint is read once.
		world := r.twoPullRequests(3000)
		w := r.worker("a", r.db.Pool)
		r.decideB(w, world)
		r.clock.Set(t0.Add(8 * time.Second))
		r.hint(3099, world.d, r.clock.Now())
		r.clock.Set(t0.Add(10 * time.Second))
		id := r.record(startedOf("guid-d", world.d))
		r.drain(w)
		reads := 0
		for _, run := range r.runReads("a") {
			if run == 3099 {
				reads++
			}
		}
		if reads != 1 {
			t.Fatalf("the refused hint's run 3099 was read by ID %d times, want once: runs read %v", reads, r.runReads("a"))
		}
		r.requireOutcome(id, "guid-d", cancel.OutcomeCancelled)
	}},
	{"an-earlier-completed-run-of-the-hinted-branch-and-head-stays-the-asking-run", func(t *testing.T, r *rig) {
		// The second-event row's world, where GitHub also created run f on d's branch and head at
		// 2 s, before e, and f has completed; no delivery named f. A listing of d's branch and head,
		// as the base makes for d's event, names f, the group's earliest run: f is the asking run,
		// and e, created after it, is kept. The unfinished runs leave f out, so a decision on them and
		// d's hint alone takes d as the asking run and cancels e.
		world := r.twoPullRequests(3900)
		f := groupRun(3914, 8, 3, 3913, t0.Add(2*time.Second))
		f.ListedFrom, f.Status = f.CreatedAt, "completed"
		r.gh.add(f)
		w := r.worker("a", r.db.Pool)
		r.decideB(w, world)
		r.clock.Set(t0.Add(10 * time.Second))
		id := r.record(startedOf("guid-d", world.d))
		r.drain(w)
		if verdicts := r.verdicts("guid-d"); verdicts[world.e.ID] == "cancel" {
			t.Fatalf("d's verdicts are %v, want e kept: f, the earliest run of d's branch and head, was created before e", verdicts)
		}
		r.requirePosts(world.a.ID, world.c.ID)
		r.requireOutcome(id, "guid-d", cancel.OutcomeCancelled)
	}},
	{"an-earlier-run-re-run-during-the-listings-stays-the-asking-run", func(t *testing.T, r *rig) {
		// As the row before, but GitHub re-runs f while d's pass makes its tenth listing of the
		// unfinished runs: f was completed when the merge_group listings of each unfinished status
		// were answered, and is in progress from then on. A lookup of d's branch and head that names
		// no status names f whatever its status, so f stays the asking run and e, created after it,
		// is kept. A listing of the completed runs made after the re-run leaves f out.
		world := r.twoPullRequests(4000)
		early := groupRun(4014, 8, 3, 4013, t0.Add(2*time.Second))
		early.ListedFrom, early.Status = early.CreatedAt, "completed"
		r.gh.add(early)
		w := r.worker("a", r.db.Pool)
		r.decideB(w, world)
		listed := 0
		r.gh.change(func(f *fakeGitHub) {
			f.fault = func(req request, _ int) int {
				if req.Kind == "list" && req.Query.Has("status") && !req.Query.Has("branch") {
					r.gh.change(func(*fakeGitHub) {
						if listed++; listed == 10 {
							early.Status = "in_progress"
						}
					})
				}
				return 0
			}
		})
		r.clock.Set(t0.Add(10 * time.Second))
		id := r.record(startedOf("guid-d", world.d))
		r.drain(w)
		var made int
		r.gh.change(func(*fakeGitHub) { made = listed })
		if made < 10 {
			t.Fatalf("d's pass made %d listings of the unfinished runs, want ten before f is re-run", made)
		}
		if verdicts := r.verdicts("guid-d"); verdicts[world.e.ID] == "cancel" {
			t.Fatalf("d's verdicts are %v, want e kept: f, the earliest run of d's branch and head, was created before e and re-run during d's listings", verdicts)
		}
		r.requirePosts(world.a.ID, world.c.ID)
		r.requireOutcome(id, "guid-d", cancel.OutcomeCancelled)
	}},
}

// requireNoHintRead fails the row unless guid's event made no read of a hinted run.
func requireNoHintRead(t *testing.T, r *rig, guid string) {
	t.Helper()
	if hinted, ok := logtest.LineWhere(r.lines(requestLine, guid), func(line map[string]any) bool { return line["call"] == "asking_hint" }); ok {
		t.Fatalf("event %s read a hinted run: %v", guid, hinted)
	}
}
