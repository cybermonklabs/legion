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

var startedRows = []traceCase{
	{"asking-ref-and-head", func(t *testing.T, r *rig) {
		a := groupRun(101, 7, 1, 101, ago(10))
		d := groupRun(102, 7, 2, 102, ago(7)) // the asking group's branch at another head
		b := groupRun(103, 7, 2, 103, ago(5))
		r.gh.add(a, d, b)
		id := r.record(startedOf("guid-b", b))
		r.drain(r.worker("a", r.db.Pool))
		lookups := r.lookups()
		if len(lookups) != 1 || lookups[0].Query.Get("branch") != b.HeadBranch || lookups[0].Query.Get("head_sha") != b.HeadSHA {
			t.Fatalf("the asking run was read by %v, want one read of branch %s (refs/heads/ stripped, nothing else) at head %s", lookups, b.HeadBranch, b.HeadSHA)
		}
		r.requirePosts(101, 102)
		r.requireVerdicts("guid-b", map[int64]string{101: "cancel", 102: "cancel", 103: "keep"})
		if why := r.why("guid-b", 103); why != "this is the asking run" {
			t.Fatalf("the asking run is kept because %q, want as the asking run", why)
		}
		r.requireOutcome(id, "guid-b", cancel.OutcomeCancelled)
		if line := r.outcome("guid-b"); line["asking_run_id"] != float64(103) || line["received_at"] == nil || line["head_ref"] != "refs/heads/"+b.HeadBranch {
			t.Fatalf("the outcome line %v names no asking run 103, receipt or head ref", line)
		}
		scopes := r.lines(scopeLine, "guid-b")
		if len(scopes) != 2 || scopes[0]["permissions"] != "actions: read, contents: read" || scopes[1]["permissions"] != "actions: write" ||
			scopes[0]["token_repository"] != testRepo {
			t.Fatalf("token scope lines %v, want the read token's then the write token's, each of %s", scopes, testRepo)
		}
		post, ok := logtest.LineWhere(r.lines(requestLine, "guid-b"), func(line map[string]any) bool { return line["call"] == "force_cancel" })
		if !ok || post["method"] != "POST" || post["template"] != "/repos/{owner}/{repo}/actions/runs/{id}/force-cancel" ||
			post["auth"] != "installation_token" || post["installation"] != float64(testInstallation) || post["answer"] != float64(http.StatusAccepted) ||
			post["rate_resource"] != "core" || post["rate_limit"] != float64(15000) || post["rate_remaining"] == "unknown" || post["rate_reset"] != float64(1796530932) {
			t.Fatalf("the force-cancel's request line is %v, want its template, installation token, answer and GitHub's rate headers", post)
		}
		mint, ok := logtest.LineWhere(r.lines(requestLine, "guid-b"), func(line map[string]any) bool {
			return line["template"] == "/app/installations/{installation}/access_tokens"
		})
		if !ok || mint["auth"] != "app_jwt" || mint["method"] != "POST" {
			t.Fatalf("the token mint's request line is %v, want the App's JWT", mint)
		}
	}},
	{"older-groups-only", func(t *testing.T, r *rig) {
		a := groupRun(201, 7, 1, 201, ago(10))
		done := groupRun(202, 7, 2, 202, ago(9))
		done.Status = "completed"
		queued := groupRun(203, 7, 3, 203, ago(8))
		queued.Status = "queued"
		other := groupRun(204, 8, 1, 204, ago(10))
		b := groupRun(205, 7, 4, 205, ago(5))
		sameSecond := groupRun(206, 7, 5, 206, ago(5).Add(400*time.Millisecond))
		later := groupRun(207, 7, 6, 207, ago(1))
		later.Status = "waiting"
		r.gh.add(a, done, queued, other, b, sameSecond, later)
		id := r.record(startedOf("guid-b", b))
		r.drain(r.worker("a", r.db.Pool))
		r.requirePosts(201, 203)
		r.requireVerdicts("guid-b", map[int64]string{201: "cancel", 203: "cancel", 204: "keep", 205: "keep", 206: "keep", 207: "keep"})
		listed := map[string]bool{}
		for _, req := range r.gh.of("list") {
			if req.Query.Has("status") {
				listed[req.Query.Get("event")+" "+req.Query.Get("status")] = true
			}
		}
		for _, event := range []string{"merge_group", "workflow_dispatch"} {
			for _, status := range []string{"requested", "pending", "waiting", "queued", "in_progress"} {
				if !listed[event+" "+status] {
					t.Fatalf("no listing of %s runs %s: %v", event, status, listed)
				}
			}
		}
		r.requireOutcome(id, "guid-b", cancel.OutcomeCancelled)
	}},
	{"older-group-and-replacement", func(t *testing.T, r *rig) {
		a := groupRun(301, 7, 1, 301, ago(10))
		b := groupRun(303, 7, 2, 303, ago(5))
		r.gh.add(a, replacement(302, a, ago(8)), b)
		id := r.record(startedOf("guid-b", b))
		r.drain(r.worker("a", r.db.Pool))
		r.requirePosts(301, 302)
		r.requireVerdicts("guid-b", map[int64]string{301: "cancel", 302: "cancel", 303: "keep"})
		r.requireOutcome(id, "guid-b", cancel.OutcomeCancelled)
	}},
	{"unrelated-dispatch-kept", func(t *testing.T, r *rig) {
		a := groupRun(401, 7, 1, 401, ago(10))
		unrelated := &fakeRun{
			ID: 402, Event: "workflow_dispatch", HeadBranch: a.HeadBranch, HeadSHA: a.HeadSHA, Status: "in_progress", CreatedAt: ago(8),
			DisplayTitle: "CI replacement: run 1, work changes, attempt 1, head " + a.HeadSHA, Actor: "github-actions[bot]",
		}
		elsewhere := &fakeRun{ID: 403, Event: "workflow_dispatch", HeadBranch: "feature/widgets", HeadSHA: sha(403), Status: "in_progress", CreatedAt: ago(6)}
		b := groupRun(404, 7, 2, 404, ago(5))
		r.gh.add(a, unrelated, elsewhere, b)
		id := r.record(startedOf("guid-b", b))
		r.drain(r.worker("a", r.db.Pool))
		r.requirePosts(401)
		r.requireVerdicts("guid-b", map[int64]string{401: "cancel", 402: "keep", 404: "keep"})
		if reads := r.gh.of("run"); len(reads) != 1 || reads[0].Run != 1 || reads[0].Status != http.StatusNotFound {
			t.Fatalf("run reads %v, want the one read of run 1 the dispatch's title names, answered 404", reads)
		}
		r.requireOutcome(id, "guid-b", cancel.OutcomeCancelled)
	}},
	{"completed-group-live-replacement", func(t *testing.T, r *rig) {
		a := groupRun(501, 7, 1, 501, ago(10))
		a.Status = "completed"
		live := replacement(502, a, ago(8))
		live.Status = "in_progress"
		b := groupRun(503, 7, 2, 503, ago(5))
		r.gh.add(a, live, b)
		id := r.record(startedOf("guid-b", b))
		r.drain(r.worker("a", r.db.Pool))
		if reads := r.gh.of("run"); len(reads) != 1 || reads[0].Run != 501 {
			t.Fatalf("run reads %v, want the one read of the completed group run 501 the replacement names", reads)
		}
		r.requirePosts(502)
		r.requireVerdicts("guid-b", map[int64]string{501: "keep", 502: "cancel", 503: "keep"})
		r.requireOutcome(id, "guid-b", cancel.OutcomeCancelled)
	}},
	{"late-replacement-kept-until-removal", func(t *testing.T, r *rig) {
		a := groupRun(601, 7, 1, 601, ago(10))
		b := groupRun(602, 7, 2, 602, ago(5))
		late := replacement(603, a, ago(4))
		r.gh.add(a, b, late)
		r.gh.change(func(f *fakeGitHub) { f.refs[a.HeadBranch] = gone })
		w := r.worker("a", r.db.Pool)
		started := r.record(startedOf("guid-b", b))
		r.drain(w)
		r.requirePosts(601)
		r.requireVerdicts("guid-b", map[int64]string{601: "cancel", 602: "keep", 603: "keep"})
		r.requireOutcome(started, "guid-b", cancel.OutcomeCancelled)
		r.clock.Set(t0.Add(time.Minute))
		destroyed := r.record(destroyedOf("guid-a-destroyed", a, "dequeued"))
		r.drain(w)
		r.requirePosts(601, 603)
		r.requireVerdicts("guid-a-destroyed", map[int64]string{601: "cancel", 603: "cancel"})
		r.requireOutcome(destroyed, "guid-a-destroyed", cancel.OutcomeCancelled)
	}},
	{"asking-on-third-read", func(t *testing.T, r *rig) {
		a := groupRun(701, 7, 1, 701, ago(10))
		b := groupRun(702, 7, 2, 702, ago(5))
		b.ListedFrom = t0.Add(30 * time.Second)
		r.gh.add(a, b)
		id := r.record(startedOf("guid-b", b))
		passes := r.drain(r.worker("a", r.db.Pool))
		want := every(0, 30*time.Second, 15*time.Second)
		if got := moments(r.lookups()); !slices.Equal(got, want) {
			t.Fatalf("the asking run was read at %v, want at %v", got, want)
		}
		if got := moments(r.gh.of("cancel")); !slices.Equal(got, []time.Duration{30 * time.Second}) || len(passes) != 3 {
			t.Fatalf("force-cancels at %v by passes at %v, want one at 30s by the third pass", got, passes)
		}
		r.requirePosts(701)
		if waits := r.lines(waitsLine, "guid-b"); len(waits) != 2 {
			t.Fatalf("waits lines %v, want two, each naming the next read 15 s on", waits)
		}
		r.requireOutcome(id, "guid-b", cancel.OutcomeCancelled)
	}},
	{"asking-on-last-read", func(t *testing.T, r *rig) {
		a := groupRun(801, 7, 1, 801, ago(10))
		b := groupRun(802, 7, 2, 802, ago(5))
		b.ListedFrom = t0.Add(3 * time.Minute)
		r.gh.add(a, b)
		id := r.record(startedOf("guid-b", b))
		r.drain(r.worker("a", r.db.Pool))
		if got, want := moments(r.lookups()), every(0, 3*time.Minute, 15*time.Second); !slices.Equal(got, want) || len(want) != 13 {
			t.Fatalf("the asking run was read at %v, want the 13 reads %v", got, want)
		}
		r.requirePosts(801)
		if got := moments(r.gh.of("cancel")); !slices.Equal(got, []time.Duration{3 * time.Minute}) {
			t.Fatalf("force-cancels at %v, want one at the last read, 3m0s", got)
		}
		r.requireOutcome(id, "guid-b", cancel.OutcomeCancelled)
	}},
	{"asking-missing-at-bound", func(t *testing.T, r *rig) {
		a := groupRun(901, 7, 1, 901, ago(10))
		b := groupRun(902, 7, 2, 902, ago(5)) // never listed
		r.gh.add(a)
		id := r.record(startedOf("guid-b", b))
		r.drain(r.worker("a", r.db.Pool))
		if got, want := moments(r.lookups()), every(0, 3*time.Minute, 15*time.Second); !slices.Equal(got, want) {
			t.Fatalf("the asking run was read at %v, want at %v", got, want)
		}
		if lists := r.gh.of("list"); len(lists) != 13 {
			t.Fatalf("%d listings, want the 13 reads of the asking run and nothing else", len(lists))
		}
		r.requirePosts()
		r.requireOutcome(id, "guid-b", cancel.OutcomeHandedOff)
		if lines := r.logs.Lines("no merge_group run of the group's branch and head was listed by the three-minute bound"); !strings.Contains(lines, "guid-b") {
			t.Fatalf("no hand-off line of guid-b:\n%s", r.logs.String())
		}
	}},
	{"known-asking-run-not-listed-again", func(t *testing.T, r *rig) {
		// Worker one lists the asking run, then its process stops while the fake holds its first
		// listing of the unfinished runs, so the event is released, due at once. GitHub has
		// already answered which run asks, and a run's ID and creation time never change, so
		// worker two, another process, resumes the event with neither read again. Group c was
		// created after the asking run, so only the asking run's own creation time keeps it.
		a, b := r.olderAndAsking(1101, 1102)
		c := groupRun(1103, 7, 3, 1103, ago(3))
		r.gh.add(c)
		id := r.record(startedOf("guid-b", b))
		r.stopMidRequest(r.worker("one", r.db.Pool), "one", func(req request) bool { return req.Kind == "list" && req.Query.Has("status") })
		r.requireReleased(id, "guid-b")
		if lookups := r.lookups(); len(lookups) != 1 || lookups[0].Worker != "one" || lookups[0].Status != http.StatusOK {
			t.Fatalf("before worker two the asking run was read by %v, want worker one's one listing, answered 200", lookups)
		}
		r.drain(r.worker("two", r.otherPool()))
		if lookups := r.lookups(); len(lookups) != 1 {
			t.Fatalf("the asking run was listed by %v, want worker one's listing alone: worker two resumes from the asking run worker one found", lookups)
		}
		if reads := r.runReads("two"); len(reads) != 0 {
			t.Fatalf("worker two read runs %v by ID, want none: the asking run and its creation time are known", reads)
		}
		requireGroupRuns(t, r, "guid-b", 1)
		r.requirePosts(a.ID)
		r.requireVerdicts("guid-b", map[int64]string{a.ID: "cancel", b.ID: "keep", c.ID: "keep"})
		if why := r.why("guid-b", b.ID); why != "this is the asking run" {
			t.Fatalf("run %d is kept because %q, want as the asking run", b.ID, why)
		}
		r.requireOutcome(id, "guid-b", cancel.OutcomeCancelled)
		if line := r.outcome("guid-b"); line["worker"] != "two" || line["asking_run_id"] != float64(b.ID) {
			t.Fatalf("the outcome line is %v, want worker two's, naming asking run %d", line, b.ID)
		}
	}},
	{"events-out-of-order", func(t *testing.T, r *rig) {
		a := groupRun(1001, 7, 1, 1001, ago(10))
		b := groupRun(1002, 7, 2, 1002, ago(5))
		c := groupRun(1003, 7, 3, 1003, ago(1))
		r.gh.add(a, b, c)
		w := r.worker("a", r.db.Pool)
		eventC := r.record(startedOf("guid-c", c))
		r.drain(w)
		r.requirePosts(1001, 1002)
		r.requireOutcome(eventC, "guid-c", cancel.OutcomeCancelled)
		r.clock.Advance(time.Second)
		eventA := r.record(startedOf("guid-a", a))
		r.drain(w)
		r.requirePosts(1001, 1002)
		r.requireVerdicts("guid-a", map[int64]string{1001: "keep", 1002: "keep", 1003: "keep"})
		r.requireOutcome(eventA, "guid-a", cancel.OutcomeKept)
		r.clock.Advance(time.Second)
		eventB := r.record(startedOf("guid-b", b))
		r.drain(w)
		r.requirePosts(1001, 1002)
		r.requireVerdicts("guid-b", map[int64]string{1001: "cancel", 1002: "keep", 1003: "keep"})
		r.requireOutcome(eventB, "guid-b", cancel.OutcomeCancelled)
	}},
	{"asking-from-hint-before-the-event", func(t *testing.T, r *rig) {
		// The asking run's workflow_run deliveries, each of its actions and a redelivery, reach
		// Dispatch before the checks_requested: one hint, read once by its ID, no search for the
		// asking run, and one listing of the group's runs.
		a, b := r.olderAndAsking(1501, 1502)
		for i, want := range []bool{true, false, false} {
			if inserted, woken := r.hint(b.ID, b, t0.Add(time.Duration(i-3)*time.Second)); inserted != want || woken != 0 {
				t.Fatalf("hint %d of run %d: inserted %t, woke %d; want inserted %t, and no event woken before the event is recorded", i, b.ID, inserted, woken, want)
			}
		}
		id := r.record(startedOf("guid-b", b))
		r.drain(r.worker("a", r.db.Pool))
		if lookups := r.lookups(); len(lookups) != 0 {
			t.Fatalf("the asking run was listed by %v, want no listing: a hint named it", lookups)
		}
		if reads := r.runReads("a"); !slices.Equal(reads, []int64{b.ID}) {
			t.Fatalf("runs read by ID %v, want the hinted run %d once", reads, b.ID)
		}
		requireGroupRuns(t, r, "guid-b", 1)
		if _, ok := logtest.LineWhere(r.lines(requestLine, "guid-b"), func(line map[string]any) bool { return line["call"] == "asking_hint" }); !ok {
			t.Fatalf("no request line of the hinted run's read, call asking_hint:\n%s", r.logs.Lines(requestLine))
		}
		r.requirePosts(a.ID)
		r.requireVerdicts("guid-b", map[int64]string{a.ID: "cancel", b.ID: "keep"})
		r.requireOutcome(id, "guid-b", cancel.OutcomeCancelled)
		if found := r.found("guid-b"); found["asking_source"] != "hint" || found["run_id"] != float64(b.ID) || found["hints"] != float64(1) {
			t.Fatalf("the found line %v, want run %d from its one hint", found, b.ID)
		}
	}},
	{"hint-after-a-listing-wakes-the-event", func(t *testing.T, r *rig) {
		// The asking run is not listed yet at the event's first pass, and its workflow_run comes 5 s
		// later: the hint makes the event due at once, and the pass reads the run by its ID rather
		// than list again at 15 s.
		a, b := r.olderAndAsking(1601, 1602)
		b.ListedFrom = t0.Add(time.Minute)
		id := r.record(startedOf("guid-b", b))
		w := r.worker("a", r.db.Pool)
		if next := w.Pass(t.Context()); !next.Equal(t0.Add(15 * time.Second)) {
			t.Fatalf("the first pass answered %s, want the next listing at 15s", next.Sub(t0))
		}
		r.clock.Set(t0.Add(5 * time.Second))
		if inserted, woken := r.hint(b.ID, b, r.clock.Now()); !inserted || woken != 1 {
			t.Fatalf("the hint of run %d: inserted %t, woke %d; want inserted, waking the waiting event", b.ID, inserted, woken)
		}
		r.drain(w)
		if got := moments(r.lookups()); !slices.Equal(got, []time.Duration{0}) {
			t.Fatalf("the asking run was listed at %v, want once, at 0s", got)
		}
		requireGroupRuns(t, r, "guid-b", 1)
		if got := moments(r.gh.of("cancel")); !slices.Equal(got, []time.Duration{5 * time.Second}) {
			t.Fatalf("force-cancels at %v, want one at the hint, 5s", got)
		}
		r.requirePosts(a.ID)
		r.requireOutcome(id, "guid-b", cancel.OutcomeCancelled)
		if found := r.found("guid-b"); found["asking_source"] != "hint" || found["run_id"] != float64(b.ID) {
			t.Fatalf("the found line %v, want run %d from its hint", found, b.ID)
		}
	}},
	{"hints-of-other-runs-are-refused", func(t *testing.T, r *rig) {
		// Hints of b's branch and head that name a run GitHub knows none of, and runs GitHub answers
		// as another branch's, another head's, another event's, another workflow's and one created
		// before the listing's window, beside b's own: b alone is taken, with no search for the asking
		// run.
		a, b := r.olderAndAsking(1701, 1702)
		refusals := map[int64]string{1700: "GitHub knows no such run"}
		refuse := func(id int64, why string, change func(*fakeRun)) {
			run := &fakeRun{ID: id, HeadBranch: b.HeadBranch, HeadSHA: b.HeadSHA, Status: "completed", CreatedAt: ago(6)}
			change(run)
			r.gh.add(run)
			refusals[id] = why
		}
		refuse(1711, `on the branch "`+branchOf(7, 9)+`"`, func(run *fakeRun) { run.HeadBranch = branchOf(7, 9) })
		refuse(1712, `at the head "`+sha(1799)+`"`, func(run *fakeRun) { run.HeadSHA = sha(1799) })
		refuse(1713, `event is "workflow_dispatch"`, func(run *fakeRun) { run.Event = "workflow_dispatch" })
		refuse(1714, `of the workflow ".github/workflows/other.yaml"`, func(run *fakeRun) { run.Path = ".github/workflows/other.yaml" })
		refuse(1715, "outside the creation window", func(run *fakeRun) { run.CreatedAt = t0.Add(-36 * 24 * time.Hour) })
		for _, id := range []int64{1700, b.ID, 1711, 1712, 1713, 1714, 1715} {
			r.hint(id, b, t0.Add(-time.Second))
		}
		id := r.record(startedOf("guid-b", b))
		r.drain(r.worker("a", r.db.Pool))
		if lookups := r.lookups(); len(lookups) != 0 {
			t.Fatalf("the asking run was listed by %v, want no listing: b's own hint named it", lookups)
		}
		if reads := r.runReads("a"); !slices.Equal(reads, []int64{1700, b.ID, 1711, 1712, 1713, 1714, 1715}) {
			t.Fatalf("runs read by ID %v, want each hinted run once, in order", reads)
		}
		refused := r.lines(refusedLine, "guid-b")
		for _, line := range refused {
			run := int64(line["run_id"].(float64))
			if why, _ := line["why"].(string); !strings.Contains(why, refusals[run]) || refusals[run] == "" {
				t.Errorf("run %d's hint is refused because %q, want %q", run, why, refusals[run])
			}
		}
		if len(refused) != len(refusals) {
			t.Fatalf("%d hints refused, want %d: %v", len(refused), len(refusals), refused)
		}
		requireGroupRuns(t, r, "guid-b", 1)
		r.requirePosts(a.ID)
		r.requireVerdicts("guid-b", map[int64]string{a.ID: "cancel", b.ID: "keep"})
		r.requireOutcome(id, "guid-b", cancel.OutcomeCancelled)
		if found := r.found("guid-b"); found["asking_source"] != "hint" || found["run_id"] != float64(b.ID) || found["hints"] != float64(7) {
			t.Fatalf("the found line %v, want run %d from the seven hints", found, b.ID)
		}
	}},
	{"a-refused-hint-leaves-the-listing", func(t *testing.T, r *rig) {
		// The one hint of b's branch and head names another group's run: the pass lists the asking
		// run as it does with no hint.
		a, b := r.olderAndAsking(1801, 1802)
		other := groupRun(1811, 8, 3, 1811, ago(4))
		r.gh.add(other)
		r.hint(other.ID, b, t0.Add(-time.Second))
		id := r.record(startedOf("guid-b", b))
		r.drain(r.worker("a", r.db.Pool))
		if lookups := r.lookups(); len(lookups) != 1 {
			t.Fatalf("the asking run was listed by %v, want once", lookups)
		}
		if reads := r.runReads("a"); !slices.Equal(reads, []int64{other.ID}) {
			t.Fatalf("runs read by ID %v, want the hinted run %d once", reads, other.ID)
		}
		if refused := r.lines(refusedLine, "guid-b"); len(refused) != 1 || refused[0]["run_id"] != float64(other.ID) {
			t.Fatalf("refused hints %v, want run %d's", refused, other.ID)
		}
		requireGroupRuns(t, r, "guid-b", 0)
		r.requirePosts(a.ID)
		r.requireVerdicts("guid-b", map[int64]string{a.ID: "cancel", b.ID: "keep", other.ID: "keep"})
		r.requireOutcome(id, "guid-b", cancel.OutcomeCancelled)
		if found := r.found("guid-b"); found["asking_source"] != "listing" || found["run_id"] != float64(b.ID) || found["hints"] != float64(1) {
			t.Fatalf("the found line %v, want run %d from the listing, beside one hint", found, b.ID)
		}
	}},
	{"an-expired-hint-is-not-read", func(t *testing.T, r *rig) {
		// A hint received before the retention reads as none: the pass lists the asking run. The
		// worker's first pass, with no event open, makes its hourly purge, so the hint is still
		// stored when the event's pass reads the hints.
		a, b := r.olderAndAsking(1901, 1902)
		w := r.worker("a", r.db.Pool)
		if next := w.Pass(t.Context()); !next.IsZero() {
			t.Fatalf("a pass with no event open answered %s, want none", next)
		}
		r.hint(b.ID, b, t0.Add(-cancel.Retention-time.Second))
		id := r.record(startedOf("guid-b", b))
		r.drain(w)
		var stored int
		if err := r.db.Pool.QueryRow(t.Context(), `select count(*) from merge_group_cancel_run_hints`).Scan(&stored); err != nil || stored != 1 {
			t.Fatalf("%d hints stored (%v), want the expired one, which no purge has deleted yet", stored, err)
		}
		if reads := r.runReads("a"); len(reads) != 0 {
			t.Fatalf("runs read by ID %v, want none: the hint has expired", reads)
		}
		if lookups := r.lookups(); len(lookups) != 1 {
			t.Fatalf("the asking run was listed by %v, want once", lookups)
		}
		requireGroupRuns(t, r, "guid-b", 0)
		r.requirePosts(a.ID)
		r.requireOutcome(id, "guid-b", cancel.OutcomeCancelled)
		if found := r.found("guid-b"); found["asking_source"] != "listing" || found["hints"] != float64(0) {
			t.Fatalf("the found line %v, want the listing, with no hint", found)
		}
	}},
	{"an-earlier-run-of-the-group-is-the-asking-run", func(t *testing.T, r *rig) {
		// GitHub holds two unfinished merge_group runs of b's branch and head, and the hint names the
		// later one. The listing of the group's runs names the earlier, which the search for the
		// asking run would have taken, so the later is kept, not cancelled.
		a, b := r.olderAndAsking(2001, 2002)
		later := &fakeRun{ID: 2003, HeadBranch: b.HeadBranch, HeadSHA: b.HeadSHA, Status: "in_progress", CreatedAt: ago(4)}
		r.gh.add(later)
		r.hint(later.ID, b, t0.Add(-time.Second))
		id := r.record(startedOf("guid-b", b))
		r.drain(r.worker("a", r.db.Pool))
		if lookups := r.lookups(); len(lookups) != 0 {
			t.Fatalf("the asking run was listed by %v, want no listing", lookups)
		}
		requireGroupRuns(t, r, "guid-b", 1)
		r.requirePosts(a.ID)
		r.requireVerdicts("guid-b", map[int64]string{a.ID: "cancel", b.ID: "keep", later.ID: "keep"})
		if why := r.why("guid-b", b.ID); why != "this is the asking run" {
			t.Fatalf("run %d is kept because %q, want as the asking run", b.ID, why)
		}
		r.requireOutcome(id, "guid-b", cancel.OutcomeCancelled)
		if line := r.outcome("guid-b"); line["asking_run_id"] != float64(b.ID) {
			t.Fatalf("the outcome line %v, want asking run %d", line, b.ID)
		}
	}},
	{"a-hint-during-the-first-listing-wakes-the-event", func(t *testing.T, r *rig) {
		// GitHub creates b's run as the first pass lists b's branch and head, and that listing does
		// not name it yet. The run's workflow_run delivery is recorded 2 s later, while the pass still
		// holds b and has not yet left it waiting for its next listing. b still needs its asking run,
		// so the hint makes b due at once, as a hint that comes after the pass does: the run is read
		// by its ID at 2 s, not at the next listing's time, 15 s.
		a, b := r.olderAndAsking(2101, 2102)
		b.ListedFrom = t0.Add(time.Minute)
		id := r.record(startedOf("guid-b", b))
		type recorded struct {
			woken int64
			err   error
		}
		hinted := make(chan recorded, 1)
		var once sync.Once
		r.gh.change(func(f *fakeGitHub) {
			f.fault = func(req request, _ int) int {
				if req.Kind == "list" && req.Query.Get("branch") == b.HeadBranch {
					once.Do(func() {
						r.clock.Set(t0.Add(2 * time.Second))
						_, woken, err := cancel.RecordRunHint(r.t.Context(), r.db.Pool, cancel.RunHint{
							Repo: testRepo, Workflow: testWorkflow, HeadBranch: b.HeadBranch, HeadSHA: b.HeadSHA, RunID: b.ID,
						}, r.clock.Now())
						hinted <- recorded{woken, err}
					})
				}
				return 0
			}
		})
		w := r.worker("a", r.db.Pool)
		next := w.Pass(t.Context())
		var hint recorded
		select {
		case hint = <-hinted:
		default:
			t.Fatalf("no hint was recorded during b's first listing: %v", r.gh.sent())
		}
		if hint.err != nil {
			t.Fatalf("record b's hint during its first listing: %v", hint.err)
		}
		if next.After(r.clock.Now()) {
			t.Fatalf("the pass whose listing missed b's run answered its next pass at %s, though b's hint was recorded at %s, waking %d events, while b still needed its run: the hint waits for the next listing's time",
				next.Sub(t0), r.clock.Now().Sub(t0), hint.woken)
		}
		r.drain(w)
		if got := moments(r.lookups()); !slices.Equal(got, []time.Duration{0}) {
			t.Fatalf("the asking run was listed at %v, want once, at 0s", got)
		}
		if got := moments(r.gh.of("cancel")); !slices.Equal(got, []time.Duration{2 * time.Second}) {
			t.Fatalf("force-cancels at %v, want one at the hint, 2s", got)
		}
		r.requirePosts(a.ID)
		r.requireOutcome(id, "guid-b", cancel.OutcomeCancelled)
	}},
}
