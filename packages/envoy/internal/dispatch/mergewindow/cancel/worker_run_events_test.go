package cancel_test

import (
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/cancel"
	"github.com/sjawhar/envoy/internal/logtest"
)

// The worker's lines naming where a decision's unfinished runs came from, and that a decision waits
// for the worker's next listing.
const (
	unfinishedLine = "dispatch: merge group cancel: the unfinished runs"
	deferredLine   = "dispatch: merge group cancel: the decision waits for the next listing of the unfinished runs"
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
// reads, and of the listings a burst of events shares: a hint GitHub refused, a decision that waits
// for the next listing, and hints beside the group's destroyed event.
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
	{"a-second-event-within-30-s-waits-for-the-next-listing", func(t *testing.T, r *rig) {
		// b's event lists the unfinished runs at t0. d's hint confirms d's run at 10 s, less than 30 s
		// after that listing began, so d's decision waits for the worker's next listing, at 30 s,
		// which names e and d, created after b's listing began, and cancels c and e, both of pull
		// request 8 and older than d. No run is read by its ID but the hinted ones.
		world := r.twoPullRequests(2300)
		w := r.worker("a", r.db.Pool)
		r.decideB(w, world)
		r.clock.Set(t0.Add(10 * time.Second))
		id := r.record(startedOf("guid-d", world.d))
		r.drain(w)
		if got, want := moments(r.statusListings()), listingsAt(0, 30*time.Second); !slices.Equal(got, want) {
			t.Fatalf("the unfinished runs were listed at %v, want ten listings at 0s and ten at 30s", got)
		}
		if reads := r.runReads("a"); !slices.Equal(reads, []int64{world.b.ID, world.d.ID}) {
			t.Fatalf("runs read by ID %v, want b's and d's hinted runs alone", reads)
		}
		if waits := r.lines(deferredLine, "guid-d"); len(waits) != 1 || !timeOf(t, waits[0]["next_listing_at"]).Equal(t0.Add(30*time.Second)) {
			t.Fatalf("d's deferral lines are %v, want one naming the next listing at 30s", waits)
		}
		requireListing(t, r, "guid-d", "listing", 30*time.Second)
		r.requirePosts(world.a.ID, world.c.ID, world.e.ID)
		r.requireOutcome(id, "guid-d", cancel.OutcomeCancelled)
	}},
	{"a-burst-of-events-within-30-s-shares-one-listing", func(t *testing.T, r *rig) {
		// As the row before, with pull request 9's older group run g and its asking run x, created
		// at 9 s and hinted at 11 s, beside d. d's event at 10 s and x's at 12 s both wait for the
		// next listing at 30 s: the first of them lists, the other takes that listing, and the
		// burst makes 20 listings of the unfinished runs, where a listing for each event makes 30.
		world := r.twoPullRequests(2400)
		g, x := groupRun(2421, 9, 1, 2421, ago(10)), groupRun(2423, 9, 2, 2423, t0.Add(9*time.Second))
		x.ListedFrom = x.CreatedAt
		r.gh.add(g, x)
		w := r.worker("a", r.db.Pool)
		r.decideB(w, world)
		r.clock.Set(t0.Add(10 * time.Second))
		d := r.record(startedOf("guid-d", world.d))
		r.clock.Set(t0.Add(11 * time.Second))
		r.hint(x.ID, x, r.clock.Now())
		r.clock.Set(t0.Add(12 * time.Second))
		xe := r.record(startedOf("guid-x", x))
		r.drain(w)
		if got, want := moments(r.statusListings()), listingsAt(0, 30*time.Second); !slices.Equal(got, want) {
			t.Fatalf("the unfinished runs were listed at %v, want ten listings at 0s and ten at 30s", got)
		}
		sources := map[string]bool{}
		for _, guid := range []string{"guid-d", "guid-x"} {
			line, ok := logtest.LineWhere(r.lines(unfinishedLine, guid), func(map[string]any) bool { return true })
			if !ok || !timeOf(t, line["listed_at"]).Equal(t0.Add(30*time.Second)) {
				t.Fatalf("%s's unfinished-runs line is %v, want the listing at 30s", guid, line)
			}
			sources[line["source"].(string)] = true
		}
		if !sources["listing"] || !sources["kept_listing"] {
			t.Fatalf("the two events took their runs from %v, want one listing and the other its kept copy", sources)
		}
		r.requirePosts(world.a.ID, world.c.ID, world.e.ID, g.ID)
		r.requireOutcome(d, "guid-d", cancel.OutcomeCancelled)
		r.requireOutcome(xe, "guid-x", cancel.OutcomeCancelled)
	}},
	{"a-listing-30-s-old-is-not-waited-for", func(t *testing.T, r *rig) {
		// As the second-event row, but d's event comes 30 s after b's pass began its listing: d's
		// pass lists the unfinished runs at once.
		world := r.twoPullRequests(2500)
		w := r.worker("a", r.db.Pool)
		r.decideB(w, world)
		r.clock.Set(t0.Add(30 * time.Second))
		id := r.record(startedOf("guid-d", world.d))
		r.drain(w)
		if got, want := moments(r.statusListings()), listingsAt(0, 30*time.Second); !slices.Equal(got, want) {
			t.Fatalf("the unfinished runs were listed at %v, want ten listings at 0s and ten at 30s", got)
		}
		if waits := r.lines(deferredLine, "guid-d"); len(waits) != 0 {
			t.Fatalf("d's deferral lines are %v, want none", waits)
		}
		r.requirePosts(world.a.ID, world.c.ID, world.e.ID)
		r.requireOutcome(id, "guid-d", cancel.OutcomeCancelled)
	}},
	{"a-deferred-event-lists-for-itself-after-a-restart", func(t *testing.T, r *rig) {
		// d's decision waits for worker a's next listing at 30 s, and worker a's process stops.
		// Worker b, which takes d over, keeps no listing, so it lists the unfinished runs for d
		// itself.
		world := r.twoPullRequests(2600)
		w := r.worker("a", r.db.Pool)
		r.decideB(w, world)
		r.clock.Set(t0.Add(10 * time.Second))
		id := r.record(startedOf("guid-d", world.d))
		if next := w.Pass(t.Context()); !next.Equal(t0.Add(30 * time.Second)) {
			t.Fatalf("d's first pass answered %s, want the next listing at 30s", next.Sub(t0))
		}
		r.clock.Set(t0.Add(30 * time.Second))
		r.drain(r.worker("b", r.db.Pool))
		var byB []request
		for _, req := range r.statusListings() {
			if req.Worker == "b" {
				byB = append(byB, req)
			}
		}
		if len(r.statusListings()) != 20 || len(byB) != 10 {
			t.Fatalf("the unfinished runs were listed %d times, %d of them by worker b, want ten by a and ten by b", len(r.statusListings()), len(byB))
		}
		r.requirePosts(world.a.ID, world.c.ID, world.e.ID)
		r.requireOutcome(id, "guid-d", cancel.OutcomeCancelled)
	}},
	{"a-run-found-late-decides-past-the-three-minute-search", func(t *testing.T, r *rig) {
		// b's event comes at t0 with no hint, and GitHub lists b's run from 165 s. Pull request 9's
		// event x, hinted, lists the unfinished runs at 160 s. b's lookup finds its run at 165 s, so
		// b's decision waits for the next listing, at 190 s, past the three minutes the search for
		// the asking run may take: b decides then, on its own listing, and cancels a.
		a, b := r.olderAndAsking(3501, 3502)
		b.ListedFrom = t0.Add(165 * time.Second)
		g, x := groupRun(3521, 9, 1, 3521, ago(10)), groupRun(3523, 9, 2, 3523, t0.Add(150*time.Second))
		r.gh.add(g, x)
		id := r.record(startedOf("guid-b", b))
		w := r.worker("a", r.db.Pool)
		for next := w.Pass(t.Context()); next.Before(t0.Add(160 * time.Second)); next = w.Pass(t.Context()) {
			r.clock.Set(next)
		}
		r.clock.Set(t0.Add(160 * time.Second))
		r.hint(x.ID, x, r.clock.Now())
		xe := r.record(startedOf("guid-x", x))
		r.drain(w)
		if waits := r.lines(deferredLine, "guid-b"); len(waits) != 1 || !timeOf(t, waits[0]["next_listing_at"]).Equal(t0.Add(190*time.Second)) {
			t.Fatalf("b's deferral lines are %v, want one naming the next listing at 190s", waits)
		}
		requireListing(t, r, "guid-b", "listing", 190*time.Second)
		r.requirePosts(g.ID, a.ID)
		r.requireOutcome(id, "guid-b", cancel.OutcomeCancelled)
		r.requireOutcome(xe, "guid-x", cancel.OutcomeCancelled)
	}},
	{"a-reopened-event-takes-no-listing-from-before-its-run-was-found-again", func(t *testing.T, r *rig) {
		// d's decision waits for the next listing at 30 s, and that listing fails, so d is handed
		// off. x lists the unfinished runs at 40 s, when c's replacement rep has completed; rep runs
		// again at 45 s, and no delivery names it. d's repeated delivery at 50 s opens it again, and
		// its hint confirms d's run anew: x's listing began before that, so d waits for the next
		// listing, at 70 s, which names rep in progress, and cancels it.
		world := r.twoPullRequests(3600)
		rep := replacement(3615, world.c, ago(1))
		rep.Status = "completed"
		g, x := groupRun(3621, 9, 1, 3621, ago(10)), groupRun(3623, 9, 2, 3623, t0.Add(38*time.Second))
		r.gh.add(rep, g, x)
		w := r.worker("a", r.db.Pool)
		r.decideB(w, world)
		r.clock.Set(t0.Add(10 * time.Second))
		d := r.record(startedOf("guid-d", world.d))
		if next := w.Pass(t.Context()); !next.Equal(t0.Add(30 * time.Second)) {
			t.Fatalf("d's first pass answered %s, want the next listing at 30s", next.Sub(t0))
		}
		r.gh.change(func(f *fakeGitHub) {
			f.fault = func(req request, _ int) int {
				if req.Kind == "list" && req.Query.Has("status") && r.clock.Now().Before(t0.Add(35*time.Second)) {
					return http.StatusBadGateway
				}
				return 0
			}
		})
		r.clock.Set(t0.Add(30 * time.Second))
		w.Pass(t.Context())
		r.requireOutcome(d, "guid-d", cancel.OutcomeHandedOff)
		r.clock.Set(t0.Add(39 * time.Second))
		r.hint(x.ID, x, r.clock.Now())
		r.clock.Set(t0.Add(40 * time.Second))
		xe := r.record(startedOf("guid-x", x))
		w.Pass(t.Context())
		r.requireOutcome(xe, "guid-x", cancel.OutcomeCancelled)
		r.clock.Set(t0.Add(45 * time.Second))
		r.gh.change(func(*fakeGitHub) { rep.Status = "queued" })
		r.clock.Set(t0.Add(50 * time.Second))
		r.record(startedOf("guid-d", world.d))
		r.drain(w)
		if waits := r.lines(deferredLine, "guid-d"); len(waits) != 2 || !timeOf(t, waits[1]["next_listing_at"]).Equal(t0.Add(70*time.Second)) {
			t.Fatalf("d's deferral lines are %v, want a second one naming the next listing at 70s", waits)
		}
		if posts := r.gh.posts(); !slices.Contains(posts, rep.ID) {
			t.Fatalf("force-cancels of %v, want c's replacement %d among them", posts, rep.ID)
		}
		r.requireOutcome(d, "guid-d", cancel.OutcomeCancelled)
	}},
	{"a-deferral-of-an-earlier-claim-binds-no-later-one", func(t *testing.T, r *rig) {
		// Worker a defers d to 30 s and pauses. Worker b takes d over at 91 s, its listing fails,
		// and d is handed off. a lists for x at 92 s, when c's replacement rep has completed; rep runs
		// again at 96 s, and no delivery names it. d's repeated delivery at 100 s goes to b, which
		// finds d's run again, waits for its next listing at 125 s, and stops. a claims d at 125 s:
		// its deferral to 30 s was of its earlier claim, so a takes no listing from before d's run
		// was found again, lists for d itself, and cancels rep.
		world := r.twoPullRequests(3700)
		rep := replacement(3715, world.c, ago(1))
		rep.Status = "completed"
		g, x := groupRun(3721, 9, 1, 3721, ago(10)), groupRun(3723, 9, 2, 3723, t0.Add(90*time.Second))
		yo, y := groupRun(3731, 10, 1, 3731, ago(10)), groupRun(3733, 10, 2, 3733, t0.Add(93*time.Second))
		r.gh.add(rep, g, x, yo, y)
		a, b := r.worker("a", r.db.Pool), r.worker("b", r.db.Pool)
		r.decideB(a, world)
		r.clock.Set(t0.Add(10 * time.Second))
		d := r.record(startedOf("guid-d", world.d))
		if next := a.Pass(t.Context()); !next.Equal(t0.Add(30 * time.Second)) {
			t.Fatalf("d's first pass answered %s, want the next listing at 30s", next.Sub(t0))
		}
		r.gh.change(func(f *fakeGitHub) {
			f.fault = func(req request, _ int) int {
				if req.Worker == "b" && req.Kind == "list" && req.Query.Has("status") && r.clock.Now().Before(t0.Add(92*time.Second)) {
					return http.StatusBadGateway
				}
				return 0
			}
		})
		r.clock.Set(t0.Add(91 * time.Second))
		b.Pass(t.Context())
		r.requireOutcome(d, "guid-d", cancel.OutcomeHandedOff)
		r.clock.Set(t0.Add(92 * time.Second))
		r.hint(x.ID, x, r.clock.Now())
		r.record(startedOf("guid-x", x))
		a.Pass(t.Context())
		r.clock.Set(t0.Add(95 * time.Second))
		r.hint(y.ID, y, r.clock.Now())
		r.record(startedOf("guid-y", y))
		b.Pass(t.Context())
		r.clock.Set(t0.Add(96 * time.Second))
		r.gh.change(func(*fakeGitHub) { rep.Status = "queued" })
		r.clock.Set(t0.Add(100 * time.Second))
		r.record(startedOf("guid-d", world.d))
		if next := b.Pass(t.Context()); !next.Equal(t0.Add(125 * time.Second)) {
			t.Fatalf("b's pass of d's repeated delivery answered %s, want b's next listing at 125s", next.Sub(t0))
		}
		if released, err := cancel.ReleaseWaiting(t.Context(), r.db.Pool, b.Identity()); err != nil || released != 1 {
			t.Fatalf("worker b's release = %d, %v; want d", released, err)
		}
		r.clock.Set(t0.Add(125 * time.Second))
		r.drain(a)
		if posts := r.gh.posts(); !slices.Contains(posts, rep.ID) {
			t.Fatalf("force-cancels of %v, want c's replacement %d among them", posts, rep.ID)
		}
		r.requireOutcome(d, "guid-d", cancel.OutcomeCancelled)
	}},
	{"a-takeover-near-the-deadline-lists-at-once", func(t *testing.T, r *rig) {
		// Worker a defers d, received at 10 s, to 30 s and stops. Worker b, whose last listing began
		// at 285 s, takes d over at 286 s: waiting for its next listing, at 315 s, would leave d past
		// its deadline at 310 s, so b lists for d at once and cancels c and e.
		world := r.twoPullRequests(3800)
		a := r.worker("a", r.db.Pool)
		r.decideB(a, world)
		r.clock.Set(t0.Add(10 * time.Second))
		d := r.record(startedOf("guid-d", world.d))
		if next := a.Pass(t.Context()); !next.Equal(t0.Add(30 * time.Second)) {
			t.Fatalf("d's first pass answered %s, want the next listing at 30s", next.Sub(t0))
		}
		b := r.worker("b", r.db.Pool)
		b.KeepListingAt(cancel.Entry{Repo: testRepo, Workflow: testWorkflow}, t0.Add(285*time.Second))
		r.clock.Set(t0.Add(286 * time.Second))
		r.drain(b)
		if waits := r.lines(deferredLine, "guid-d"); len(waits) != 1 {
			t.Fatalf("d's deferral lines are %v, want a's alone", waits)
		}
		requireListing(t, r, "guid-d", "listing", 286*time.Second)
		r.requirePosts(world.a.ID, world.c.ID, world.e.ID)
		r.requireOutcome(d, "guid-d", cancel.OutcomeCancelled)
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
	{"a-rerun-at-attempt-2-within-30-s-is-in-the-next-listing", func(t *testing.T, r *rig) {
		// c, pull request 8's older group run, has completed when b's pass lists the unfinished runs
		// at t0, so that listing does not name it. GitHub reruns it at attempt 2 at 5 s, and no
		// delivery names the rerun. d's decision waits for the next listing at 30 s, which names c
		// in progress again, and cancels it beside e, with no read of c by its ID.
		world := r.twoPullRequests(2700)
		world.c.Status = "completed"
		w := r.worker("a", r.db.Pool)
		r.decideB(w, world)
		r.gh.change(func(*fakeGitHub) { world.c.Status = "in_progress" })
		r.clock.Set(t0.Add(10 * time.Second))
		id := r.record(startedOf("guid-d", world.d))
		r.drain(w)
		if reads := r.runReads("a"); !slices.Equal(reads, []int64{world.b.ID, world.d.ID}) {
			t.Fatalf("runs read by ID %v, want b's and d's hinted runs alone", reads)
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
}

// requireNoHintRead fails the row unless guid's event made no read of a hinted run.
func requireNoHintRead(t *testing.T, r *rig, guid string) {
	t.Helper()
	if hinted, ok := logtest.LineWhere(r.lines(requestLine, guid), func(line map[string]any) bool { return line["call"] == "asking_hint" }); ok {
		t.Fatalf("event %s read a hinted run: %v", guid, hinted)
	}
}

// listingsAt is the moments of a listing of the unfinished runs, ten requests, at each of at.
func listingsAt(at ...time.Duration) []time.Duration {
	var moments []time.Duration
	for _, moment := range at {
		for range 10 {
			moments = append(moments, moment)
		}
	}
	return moments
}

// requireListing fails the row unless guid's decision took its unfinished runs from source, a
// listing that began at began.
func requireListing(t *testing.T, r *rig, guid, source string, began time.Duration) {
	t.Helper()
	line, ok := logtest.LineWhere(r.lines(unfinishedLine, guid), func(map[string]any) bool { return true })
	if !ok || line["source"] != source || !timeOf(t, line["listed_at"]).Equal(t0.Add(began)) {
		t.Fatalf("%s's unfinished-runs line is %v, want source %s, listed at %s", guid, line, source, began)
	}
}
