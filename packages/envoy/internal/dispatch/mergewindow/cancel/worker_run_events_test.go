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

// The worker's lines naming where a decision's unfinished runs came from, and that the listing it
// meant to take aged past listingFresh during its reads.
const (
	unfinishedLine = "dispatch: merge group cancel: the unfinished runs"
	agedLine       = "dispatch: merge group cancel: the recent listing aged past 30 seconds during the pass's reads; the unfinished runs are listed"
)

// statusListings is the listings of the unfinished runs: the listings of one event and status.
func (r *rig) statusListings() []request {
	var listed []request
	for _, req := range r.gh.of("list") {
		if req.Query.Has("status") {
			listed = append(listed, req)
		}
	}
	return listed
}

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
// reads: a hint GitHub refused, the unfinished runs of a recent listing, and hints beside the
// group's destroyed event.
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
		r.requirePosts()
		r.requireOutcome(id, "guid-b", cancel.OutcomeHandedOff)
	}},
	{"a-second-event-within-30-s-takes-the-first-listing", func(t *testing.T, r *rig) {
		// b's event lists the unfinished runs at t0. d's event, 10 s later, takes that listing in
		// place of listing again: it names c, and GitHub created e and d after it. d's own hint
		// confirms d by its ID, d's branch and head are listed again, since the listing predates
		// them, and e's run, recorded since the listing began, is read by its ID, so d's decision
		// cancels c and e, both of pull request 8 and older than d, with no listing of the
		// unfinished runs of its own.
		world := r.twoPullRequests(2300)
		w := r.worker("a", r.db.Pool)
		r.decideB(w, world)
		r.clock.Set(t0.Add(10 * time.Second))
		id := r.record(startedOf("guid-d", world.d))
		r.drain(w)
		if got := moments(r.statusListings()); len(got) != 10 || slices.ContainsFunc(got, func(at time.Duration) bool { return at != 0 }) {
			t.Fatalf("the unfinished runs were listed at %v, want ten listings, one of each event and status, all by b's pass at 0s", got)
		}
		if reads := r.runReads("a"); !slices.Equal(reads, []int64{world.b.ID, world.d.ID, world.e.ID}) {
			t.Fatalf("runs read by ID %v, want b's and d's hinted runs and then e, recorded after the listing began", reads)
		}
		if lookups := r.callCount("guid-d", "asking_lookup"); lookups != 1 {
			t.Fatalf("d's event listed its branch and head %d times, want once", lookups)
		}
		r.requirePosts(world.a.ID, world.c.ID, world.e.ID)
		r.requireVerdicts("guid-d", map[int64]string{world.a.ID: "keep", world.b.ID: "keep", world.c.ID: "cancel", world.d.ID: "keep", world.e.ID: "cancel"})
		r.requireOutcome(id, "guid-d", cancel.OutcomeCancelled)
		line, ok := logtest.LineWhere(r.lines(unfinishedLine, "guid-d"), func(map[string]any) bool { return true })
		if !ok || line["source"] != "recent_listing" || !timeOf(t, line["listed_at"]).Equal(t0) || line["recorded_reads"] != float64(1) {
			t.Fatalf("d's unfinished-runs line is %v, want the listing b's pass began at t0, beside one recorded run read", line)
		}
		if line, ok := logtest.LineWhere(r.lines(unfinishedLine, "guid-b"), func(map[string]any) bool { return true }); !ok || line["source"] != "listing" {
			t.Fatalf("b's unfinished-runs line is %v, want its own listing", line)
		}
	}},
	{"a-listing-30-s-old-is-taken-again", func(t *testing.T, r *rig) {
		// As the row before, but d's event comes 30 s after b's pass began its listing: that
		// listing is too old to decide on, so d's pass lists the unfinished runs again and reads no
		// recorded run by its ID.
		world := r.twoPullRequests(2400)
		w := r.worker("a", r.db.Pool)
		r.decideB(w, world)
		r.clock.Set(t0.Add(30 * time.Second))
		id := r.record(startedOf("guid-d", world.d))
		r.drain(w)
		listed := moments(r.statusListings())
		if len(listed) != 20 || slices.Index(listed, 30*time.Second) != 10 {
			t.Fatalf("the unfinished runs were listed at %v, want ten listings at 0s and ten more at 30s", listed)
		}
		if reads := r.runReads("a"); !slices.Equal(reads, []int64{world.b.ID, world.d.ID}) {
			t.Fatalf("runs read by ID %v, want b's and d's hinted runs alone", reads)
		}
		r.requirePosts(world.a.ID, world.c.ID, world.e.ID)
		r.requireOutcome(id, "guid-d", cancel.OutcomeCancelled)
		if line, ok := logtest.LineWhere(r.lines(unfinishedLine, "guid-d"), func(map[string]any) bool { return true }); !ok || line["source"] != "listing" {
			t.Fatalf("d's unfinished-runs line is %v, want its own listing", line)
		}
	}},
	{"an-earlier-unrecorded-run-of-the-hinted-branch-and-head-is-the-asking-run", earlierRunIsAsking("in_progress", false)},
	{"an-earlier-completed-run-of-the-hinted-branch-and-head-is-the-asking-run", earlierRunIsAsking("completed", false)},
	{"an-earlier-completed-run-stays-the-asking-run-when-the-records-cannot-be-read", earlierRunIsAsking("completed", true)},
	{"a-delivery-after-a-record-claiming-its-attempt-completed-reads-the-run", func(t *testing.T, r *rig) {
		// c, pull request 8's older group run, has completed when b's pass lists the unfinished
		// runs at t0, and a record no one confirmed claims its attempt 2 completed. GitHub reruns c
		// at attempt 2 at 5 s, and its queued delivery changes neither the attempt nor the status the
		// record holds, but it is a delivery since the listing: d's pass at 10 s reads c by its ID
		// and cancels it.
		world := r.twoPullRequests(3200)
		world.c.Status = "completed"
		claimed := cancel.RunHint{HeadBranch: world.c.HeadBranch, HeadSHA: world.c.HeadSHA, RunID: world.c.ID, Attempt: 2, Status: "completed"}
		if recorded, _ := r.runRecord(claimed, t0.Add(-time.Minute)); recorded != cancel.RunInserted {
			t.Fatalf("the claim of c's attempt 2: %s, want inserted", recorded)
		}
		w := r.worker("a", r.db.Pool)
		r.decideB(w, world)
		r.gh.change(func(*fakeGitHub) { world.c.Status = "in_progress" })
		rerun := claimed
		rerun.Status = "queued"
		if recorded, _ := r.runRecord(rerun, t0.Add(5*time.Second)); recorded != cancel.RunUnchanged {
			t.Fatalf("c's rerun at attempt 2: %s, want unchanged", recorded)
		}
		r.clock.Set(t0.Add(10 * time.Second))
		id := r.record(startedOf("guid-d", world.d))
		r.drain(w)
		if reads := r.runReads("a"); !slices.Equal(reads, []int64{world.b.ID, world.d.ID, world.c.ID, world.e.ID}) {
			t.Fatalf("runs read by ID %v, want b's and d's hinted runs, then c and e, each delivered since the listing began", reads)
		}
		r.requirePosts(world.a.ID, world.c.ID, world.e.ID)
		r.requireOutcome(id, "guid-d", cancel.OutcomeCancelled)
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
	}},
	{"a-run-recorded-completed-is-read-by-its-id", func(t *testing.T, r *rig) {
		// As the second-event row, but a delivery names e's attempt completed at 5 s, though GitHub
		// holds it in progress. d's pass reads e by its ID all the same, and cancels it.
		world := r.twoPullRequests(3100)
		w := r.worker("a", r.db.Pool)
		r.decideB(w, world)
		completed := cancel.RunHint{HeadBranch: world.e.HeadBranch, HeadSHA: world.e.HeadSHA, RunID: world.e.ID, Status: "completed"}
		if recorded, _ := r.runRecord(completed, t0.Add(5*time.Second)); recorded != cancel.RunChanged {
			t.Fatalf("e's completed delivery: %s, want changed", recorded)
		}
		r.clock.Set(t0.Add(10 * time.Second))
		id := r.record(startedOf("guid-d", world.d))
		r.drain(w)
		if reads := r.runReads("a"); !slices.Equal(reads, []int64{world.b.ID, world.d.ID, world.e.ID}) {
			t.Fatalf("runs read by ID %v, want b's and d's hinted runs and then e", reads)
		}
		r.requirePosts(world.a.ID, world.c.ID, world.e.ID)
		r.requireOutcome(id, "guid-d", cancel.OutcomeCancelled)
	}},
	{"a-listing-that-ages-past-30-s-during-the-reads-is-taken-again", func(t *testing.T, r *rig) {
		// d's event comes 29 s after b's pass began its listing, and GitHub answers d's read of e
		// at 31 s. The listing is 31 s old once the reads are answered, so d's pass lists the
		// unfinished runs again before it decides.
		world := r.twoPullRequests(2900)
		w := r.worker("a", r.db.Pool)
		r.decideB(w, world)
		late := t0.Add(31 * time.Second)
		r.gh.change(func(f *fakeGitHub) {
			f.fault = func(req request, _ int) int {
				if req.Kind == "run" && req.Run == world.e.ID && r.clock.Now().Before(late) {
					r.clock.Set(late)
				}
				return 0
			}
		})
		r.clock.Set(t0.Add(29 * time.Second))
		id := r.record(startedOf("guid-d", world.d))
		r.drain(w)
		listed := moments(r.statusListings())
		if len(listed) != 20 || slices.Index(listed, 31*time.Second) != 10 {
			t.Fatalf("the unfinished runs were listed at %v, want ten listings at 0s and ten more at 31s", listed)
		}
		if aged := r.lines(agedLine, "guid-d"); len(aged) != 1 {
			t.Fatalf("d's aged-listing lines are %v, want one", aged)
		}
		if line, ok := logtest.LineWhere(r.lines(unfinishedLine, "guid-d"), func(map[string]any) bool { return true }); !ok || line["source"] != "listing" {
			t.Fatalf("d's unfinished-runs line is %v, want its own listing", line)
		}
		r.requirePosts(world.a.ID, world.c.ID, world.e.ID)
		r.requireOutcome(id, "guid-d", cancel.OutcomeCancelled)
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
		r.requirePosts(a.ID)
		r.requireOutcome(id, "guid-b", cancel.OutcomeCancelled)
	}},
	{"a-rerun-at-attempt-2-recorded-since-the-listing-is-read", func(t *testing.T, r *rig) {
		// c, pull request 8's older group run, completed its first attempt before b's pass listed
		// the unfinished runs at t0, so that listing does not name it. GitHub reruns it at 5 s, and
		// its second attempt is recorded; its first attempt's end, delivered again at 8 s, does not
		// take the record back. d's event at 10 s takes the listing, reads c by its ID beside e,
		// and cancels both.
		world := r.twoPullRequests(2700)
		world.c.Status = "completed"
		c := cancel.RunHint{HeadBranch: world.c.HeadBranch, HeadSHA: world.c.HeadSHA, RunID: world.c.ID, Attempt: 1, Status: "completed"}
		if recorded, _ := r.runRecord(c, t0.Add(-time.Minute)); recorded != cancel.RunInserted {
			t.Fatalf("c's first attempt's end: %s, want inserted", recorded)
		}
		w := r.worker("a", r.db.Pool)
		r.decideB(w, world)
		r.clock.Set(t0.Add(5 * time.Second))
		r.gh.change(func(*fakeGitHub) { world.c.Status = "in_progress" })
		rerun := c
		rerun.Attempt, rerun.Status = 2, "queued"
		if recorded, woken := r.runRecord(rerun, r.clock.Now()); recorded != cancel.RunChanged || woken != 0 {
			t.Fatalf("c's second attempt: %s, woke %d; want changed, waking none", recorded, woken)
		}
		if recorded, _ := r.runRecord(c, t0.Add(8*time.Second)); recorded != cancel.RunUnchanged {
			t.Fatalf("c's first attempt's end delivered again: %s, want unchanged", recorded)
		}
		r.clock.Set(t0.Add(10 * time.Second))
		id := r.record(startedOf("guid-d", world.d))
		r.drain(w)
		if got := r.statusListings(); len(got) != 10 {
			t.Fatalf("%d listings of the unfinished runs, want b's ten alone", len(got))
		}
		if reads := r.runReads("a"); !slices.Equal(reads, []int64{world.b.ID, world.d.ID, world.c.ID, world.e.ID}) {
			t.Fatalf("runs read by ID %v, want b's and d's hinted runs, then c and e, recorded since the listing began", reads)
		}
		r.requirePosts(world.a.ID, world.c.ID, world.e.ID)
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
}

// requireNoHintRead fails the row unless guid's event made no read of a hinted run.
func requireNoHintRead(t *testing.T, r *rig, guid string) {
	t.Helper()
	if hinted, ok := logtest.LineWhere(r.lines(requestLine, guid), func(line map[string]any) bool { return line["call"] == "asking_hint" }); ok {
		t.Fatalf("event %s read a hinted run: %v", guid, hinted)
	}
}

// earlierRunIsAsking is the row of the second-event row's world where GitHub also created run f on
// d's branch and head at 2 s, before e, at status, and no delivery named f. b's listing at t0
// predates f, so d's pass lists d's branch and head again: f is the asking run, whatever its
// status, and e, created after f, is kept. A decision on b's listing and d's hint alone would take
// d as the asking run and cancel e. With recordsFail, the store refuses d's read of the recorded
// runs, so d's pass lists the unfinished runs again, and f, from the branch and head's listing,
// is still the asking run.
func earlierRunIsAsking(status string, recordsFail bool) func(t *testing.T, r *rig) {
	return func(t *testing.T, r *rig) {
		world := r.twoPullRequests(2800)
		f := groupRun(2814, 8, 3, 2813, t0.Add(2*time.Second))
		f.ListedFrom, f.Status = f.CreatedAt, status
		r.gh.add(f)
		db := &failingDB{DB: r.db.Pool, fail: func(sql string) bool {
			return recordsFail && strings.Contains(sql, "select run_id, head_branch from merge_group_cancel_run_hints")
		}}
		w := r.worker("a", db)
		r.decideB(w, world)
		r.clock.Set(t0.Add(10 * time.Second))
		id := r.record(startedOf("guid-d", world.d))
		r.drain(w)
		if refused, want := db.refused.Load(), map[bool]int32{false: 0, true: 1}[recordsFail]; refused != want {
			t.Fatalf("the store refused %d statements, want %d", refused, want)
		}
		r.requirePosts(world.a.ID, world.c.ID)
		verdicts := r.verdicts("guid-d")
		if verdicts[world.c.ID] != "cancel" || verdicts[world.e.ID] != "keep" || verdicts[f.ID] != "keep" || verdicts[world.d.ID] != "keep" {
			t.Fatalf("d's verdicts are %v, want c cancelled, and d, e and f kept", verdicts)
		}
		if found := r.lines("dispatch: merge group cancel: a merge_group run of the group's branch and head created before the hinted one is the asking run", "guid-d"); len(found) != 1 || found[0]["run_id"] != float64(f.ID) {
			t.Fatalf("d's earlier-run lines are %v, want one naming f", found)
		}
		r.requireOutcome(id, "guid-d", cancel.OutcomeCancelled)
	}
}
