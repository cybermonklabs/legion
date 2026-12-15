package cancel_test

import (
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/cancel"
	"github.com/sjawhar/envoy/internal/logtest"
)

// unfinishedLine is the worker's line naming where a decision's unfinished runs came from.
const unfinishedLine = "dispatch: merge group cancel: the unfinished runs"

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
		// confirms d by its ID, and e's run, recorded since the listing began, is read by its ID,
		// so d's decision cancels c and e, both of pull request 8 and older than d, with no
		// listing of its own.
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
		if got := moments(r.lookups()); !slices.Equal(got, []time.Duration{0}) {
			t.Fatalf("the asking run was listed at %v, want once, at 0s", got)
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
}

// requireNoHintRead fails the row unless guid's event made no read of a hinted run.
func requireNoHintRead(t *testing.T, r *rig, guid string) {
	t.Helper()
	if hinted, ok := logtest.LineWhere(r.lines(requestLine, guid), func(line map[string]any) bool { return line["call"] == "asking_hint" }); ok {
		t.Fatalf("event %s read a hinted run: %v", guid, hinted)
	}
}
