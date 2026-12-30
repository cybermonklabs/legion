package main

import (
	"cmp"
	"context"
	"io"
	"math/rand/v2"
	"net/http"
	"net/http/httptrace"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
)

const (
	oneProjectCreates = "add POST /api/v1/issues like POST /api/v1/issues one-project per-hour=2570"
	oneProjectMoves   = "add PATCH /api/v1/issues/{key} like PATCH /api/v1/issues/{key} callers=user one-project per-hour=2020"
	createsLine       = "POST /api/v1/issues one-project"
	movesLine         = "PATCH /api/v1/issues/{key} board-move"
)

func oneProjectSetup(t *testing.T, o mixReplayOptions, edit func(*copyRecord), changes ...string) (*mixSetup, error) {
	t.Helper()
	doc, _, err := readMixFile(mixFixtureFile)
	if err != nil {
		t.Fatal(err)
	}
	doc.Routes = slices.DeleteFunc(doc.Routes, func(r mixRoute) bool {
		return !slices.Contains([]string{mixSpecRoute, mixBoardMoveRoute, "GET /api/v1/issues/{key}", "POST /api/v1/issues/{key}/comments"}, r.Method+" "+r.Route)
	})
	for i := range doc.Routes {
		doc.Routes[i].RequestsPerDay = mixDay.Seconds()
	}
	rec, _, err := readCopyRecordPath(copyFixtureFile)
	if err != nil {
		t.Fatal(err)
	}
	if edit != nil {
		edit(&rec)
	}
	pools := dryMixPools(16)
	pools.specs = []string{"# First\n\nThe queue drains.\n", "# Second\n\nThe lane opens.\n", "# Third\n\nThe pool grows.\n"}
	pools.specNext, pools.lineSpecNext = new(atomic.Uint64), new(atomic.Uint64)
	pools.forcedCreates = 0.25
	o.rate, o.sessions, o.hour, o.rngSeed, o.changes = cmp.Or(o.rate, 1), 1, mixHourDay, 7, changes
	return planMixSetup(o, doc, "mixsha", rec, "copysha", pools)
}

func plannedOneProject(t *testing.T, o mixReplayOptions, changes ...string) *mixSetup {
	t.Helper()
	s, err := oneProjectSetup(t, o, nil, changes...)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// TestAOneProjectChangeIsParsedOrRefused: a one-project line adds issue creates or board moves at
// one rate, a number an hour or a share, under a name that no entry of the mix has; any other route,
// a rate that is missing, not finite, not above 0 or given twice, an empty key, and a number an hour
// on an ordinary add are refused.
func TestAOneProjectChangeIsParsedOrRefused(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		text, target, project, source string
		perHour, share                float64
	}{
		{oneProjectCreates, createsLine, "", mixOneProjectMostCreates, 2570, 0},
		{oneProjectMoves, movesLine, "", mixOneProjectMostCreates, 2020, 0},
		{"add PATCH /api/v1/issues/{key} like POST /api/v1/issues one-project=FIXT2 share=0.5", movesLine, "FIXT2", mixOneProjectGiven, 0, 0.5},
	} {
		got, err := parseMixChange(c.text)
		if err != nil || got.OneProject == nil {
			t.Errorf("%q parsed as %+v (%v), want a one-project line", c.text, got, err)
			continue
		}
		if got.Target != c.target || got.OneProject.Project != c.project || got.OneProject.Source != c.source || got.PerHour != c.perHour || got.Share != c.share {
			t.Errorf("%q parsed as %+v with %+v, want %+v", c.text, got, got.OneProject, c)
		}
	}
	const creates, moves = "add POST /api/v1/issues like POST /api/v1/issues ", "add PATCH /api/v1/issues/{key} like PATCH /api/v1/issues/{key} "
	for _, refused := range []string{
		creates + "one-project",
		creates + "one-project per-hour=0",
		creates + "one-project per-hour=-5",
		creates + "one-project per-hour=NaN",
		creates + "one-project per-hour=Inf",
		creates + "one-project per-hour=many",
		creates + "one-project per-hour=",
		creates + "one-project per-hour=2570 share=0.5",
		creates + "one-project= per-hour=2570",
		creates + "per-hour=2570",
		moves + "per-hour=2020",
		"add PATCH /api/v1/issues/{key}?view=all like PATCH /api/v1/issues/{key} one-project per-hour=2020",
		"add POST /api/v1/issues/{key}/comments like POST /api/v1/issues one-project per-hour=2020",
		"add PATCH /api/v1/comments/{id} like PATCH /api/v1/comments/{id} one-project per-hour=2020",
		"move 0.5 POST /api/v1/issues -> PATCH /api/v1/issues/{key} one-project",
		"move 0.5 POST /api/v1/issues -> PATCH /api/v1/issues/{key} per-hour=2020",
		"redraw GET /api/v1/issues max-issues=10 one-project",
	} {
		if got, err := parseMixChange(refused); err == nil {
			t.Errorf("%q parsed as %+v, want a refusal", refused, got)
		}
	}
}

func writeCreateTargets(targets ...copyWriteTarget) func(*copyRecord) {
	return func(rec *copyRecord) {
		rec.WriteTargets.Targets = slices.DeleteFunc(rec.WriteTargets.Targets, func(target copyWriteTarget) bool { return target.EventType == evIssueCreated })
		for _, target := range targets {
			target.EventType = cmp.Or(target.EventType, evIssueCreated)
			rec.WriteTargets.Targets = append(rec.WriteTargets.Targets, target)
		}
	}
}

// TestAOneProjectLineTakesTheProjectWithTheMostCreates: the project is the one whose creates in
// copy.json's write_targets add up to the most, other events left out, and of two with as many the
// first in byte order. A key that one line gives stands for both lines.
func TestAOneProjectLineTakesTheProjectWithTheMostCreates(t *testing.T) {
	t.Parallel()
	named := strings.Replace(oneProjectMoves, "one-project", "one-project=FIXT", 1)
	for _, c := range []struct {
		name            string
		targets         []copyWriteTarget
		moves           string
		project, source string
		creates         int64
	}{
		{"a sum of two rows", []copyWriteTarget{{Project: "FIXT", Count: 40}, {Project: "FIXT2", Count: 30}, {Project: "FIXT2", Count: 30}}, oneProjectMoves, "FIXT2", mixOneProjectMostCreates, 60},
		{"another event's count", []copyWriteTarget{{Project: "FIXT", Count: 900, EventType: evCommentCreated}, {Project: "FIXT", Count: 5}, {Project: "FIXT2", Count: 6}}, oneProjectMoves, "FIXT2", mixOneProjectMostCreates, 6},
		{"a tie", []copyWriteTarget{{Project: "FIXT2", Count: 50}, {Project: "FIXT", Count: 50}}, oneProjectMoves, "FIXT", mixOneProjectMostCreates, 50},
		{"a key", []copyWriteTarget{{Project: "FIXT", Count: 1}, {Project: "FIXT2", Count: 50}}, named, "FIXT", mixOneProjectGiven, 1},
	} {
		s, err := oneProjectSetup(t, mixReplayOptions{}, writeCreateTargets(c.targets...), oneProjectCreates, c.moves)
		if err != nil {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		if one := s.oneProject; one == nil || one.Project != c.project || one.Source != c.source || one.Creates != c.creates {
			t.Errorf("%s: the lines send to %+v, want %s, %s, of %d creates", c.name, one, c.project, c.source, c.creates)
		}
		for _, change := range s.changes {
			if change.OneProject != s.oneProject {
				t.Errorf("%s: %q records the project %+v, want the run's %+v", c.name, change.Text, change.OneProject, s.oneProject)
			}
		}
	}
}

// TestAOneProjectLineIsRefusedForAProjectItCannotUse: a key that the copy does not hold, two keys in
// one run, no create to choose a project by, the pre-window phase, and a board move in a project with
// under two open issues are refused before the run. A create needs no open issue.
func TestAOneProjectLineIsRefusedForAProjectItCannotUse(t *testing.T) {
	t.Parallel()
	key := func(change, project string) string {
		return strings.Replace(change, "one-project", "one-project="+project, 1)
	}
	openIssues := func(open int64) func(*copyRecord) {
		return func(rec *copyRecord) {
			rec.Census.IssuesByProjectStatus = []copyProjectStatusCount{{Project: "FIXT", Status: "done", Copy: 700}, {Project: "FIXT", Status: "todo", Copy: open}, {Project: "FIXT2", Status: "todo", Copy: 90}}
		}
	}
	for _, c := range []struct {
		name    string
		o       mixReplayOptions
		edit    func(*copyRecord)
		changes []string
		refused bool
	}{
		{"a project the copy lacks", mixReplayOptions{}, nil, []string{key(oneProjectCreates, "ABSENT")}, true},
		{"two projects", mixReplayOptions{}, nil, []string{key(oneProjectCreates, "FIXT"), key(oneProjectMoves, "FIXT2")}, true},
		{"one project twice", mixReplayOptions{}, nil, []string{key(oneProjectCreates, "FIXT"), key(oneProjectMoves, "FIXT")}, false},
		{"a phase", mixReplayOptions{phaseCopies: 1}, nil, []string{oneProjectCreates}, true},
		{"a move with one open issue", mixReplayOptions{}, openIssues(1), []string{oneProjectMoves}, true},
		{"a move with two open issues", mixReplayOptions{}, openIssues(2), []string{oneProjectMoves}, false},
		{"creates with one open issue", mixReplayOptions{}, openIssues(1), []string{oneProjectCreates}, false},
	} {
		_, err := oneProjectSetup(t, c.o, c.edit, c.changes...)
		if (err != nil) != c.refused || err != nil && !strings.Contains(err.Error(), c.changes[len(c.changes)-1]) {
			t.Errorf("%s: the plan ends with %v, want a refusal %t that quotes the line", c.name, err, c.refused)
		}
	}
	s := &mixSetup{createTargets: map[string][]copyWriteTarget{}, changes: []mixChange{{Op: "add", OneProject: &mixOneProject{Source: mixOneProjectMostCreates}}}}
	if err := s.planOneProject(); err == nil {
		t.Errorf("with no create in write_targets the lines send to %+v, want a refusal", s.oneProject)
	}
}

// TestARateAnHourTakesNoRateMultiple: at ten times the mix's rate a line of N an hour stays at N an
// hour, and one at a share of its source takes that share of the multiplied rate. The mix's entries,
// its busiest hour and its rate then are those of the run without the lines.
func TestARateAnHourTakesNoRateMultiple(t *testing.T) {
	t.Parallel()
	base := plannedOneProject(t, mixReplayOptions{rate: 10})
	s := plannedOneProject(t, mixReplayOptions{rate: 10}, oneProjectCreates, oneProjectMoves)
	creates, moves := setupEntry(t, s, createsLine), setupEntry(t, s, movesLine)
	if !within(creates.total, 2570.0/3600, 1e-9) || !within(moves.total, 2020.0/3600, 1e-9) || !slices.Equal(moves.kinds, []string{mixPersonKind}) {
		t.Errorf("the creates are %g/s and the moves %g/s by %v, want %g/s and %g/s by people", creates.total, moves.total, moves.kinds, 2570.0/3600, 2020.0/3600)
	}
	shared := plannedOneProject(t, mixReplayOptions{rate: 10}, strings.Replace(oneProjectCreates, "per-hour=2570", "share=0.5", 1))
	if got := setupEntry(t, shared, createsLine).total; !within(got, 5, 1e-9) {
		t.Errorf("at a share of 0.5 the creates are %g/s, want half of the source's 10/s", got)
	}
	for _, e := range base.entries {
		if got := setupEntry(t, s, e.Name); got.total != e.total || got.oneProject {
			t.Errorf("%s is %g/s with the lines and %g/s without", e.Name, got.total, e.total)
		}
	}
	for _, lined := range []*mixSetup{s, shared} {
		if lined.tenfold != base.tenfold || lined.drawnPerSecond() != base.drawnPerSecond() {
			t.Errorf("the mix is %+v at %g/s with the lines, want %+v at %g/s", lined.tenfold, lined.drawnPerSecond(), base.tenfold, base.drawnPerSecond())
		}
	}
}

// TestOneProjectLinesLeaveTheMixsDrawsAsTheyAre: for one seed the mix's arrivals, routes, callers,
// paths, bodies and markers are the same with the two lines and without them, while the lines draw
// between them.
func TestOneProjectLinesLeaveTheMixsDrawsAsTheyAre(t *testing.T) {
	t.Parallel()
	type arrival struct {
		at   time.Time
		req  mixRequest
		held bool
	}
	walk := func(s *mixSetup) []arrival {
		var marker int64
		d := newMixDrawer(s, s.sessionIDs(), 7159, func() int64 { marker++; return marker })
		one, lines := newOneProjectDrawer(s, s.sessionIDs(), 7159), rand.New(rand.NewPCG(7, mixOneProjectStream))
		start := time.Unix(0, 0).UTC()
		var out []arrival
		openLoopPlan(7, requestStream, s.mixRatePlan(s.drawnPerSecond(), start, start), start, start.Add(2*time.Minute), func(r *rand.Rand, at time.Time, _ bool) bool {
			req, held := d.draw(r)
			out = append(out, arrival{at, req, held})
			if one.total > 0 {
				one.draw(lines)
			}
			return true
		})
		return out
	}
	without, with := walk(plannedOneProject(t, mixReplayOptions{})), walk(plannedOneProject(t, mixReplayOptions{}, oneProjectCreates, oneProjectMoves))
	if len(without) != len(with) {
		t.Fatalf("the mix has %d arrivals without the lines and %d with them", len(without), len(with))
	}
	drawn := map[string]int{}
	for i := range without {
		a, b := without[i], with[i]
		if a.req.entry.Name != b.req.entry.Name {
			t.Fatalf("arrival %d is %s without the lines and %s with them", i, a.req.entry.Name, b.req.entry.Name)
		}
		drawn[a.req.entry.Name]++
		a.req.entry, b.req.entry = nil, nil
		if !reflect.DeepEqual(a, b) {
			t.Fatalf("arrival %d changed with the lines:\n%+v\n%+v", i, a, b)
		}
	}
	if drawn[mixSpecRoute] == 0 || drawn[mixBoardMoveRoute] == 0 {
		t.Fatalf("the mix drew %v, want its own creates and title changes among them", drawn)
	}
}

// TestThePlanGivesEachOneProjectLineItsProject: the plan counts each line as an entry of its own that
// names the project, beside the mix's entries with the counts they have without the lines. Each create
// names the project and is forced; each board move names two different issues of it, one in the path
// and one as the neighbour, and holds nothing else.
func TestThePlanGivesEachOneProjectLineItsProject(t *testing.T) {
	t.Parallel()
	base := planMix(plannedOneProject(t, mixReplayOptions{}), 2*time.Minute, requestStream)
	s := plannedOneProject(t, mixReplayOptions{}, oneProjectCreates, oneProjectMoves)
	plan := planMix(s, 2*time.Minute, requestStream)
	if plan.OneProject == nil || plan.OneProject.Project != "FIXT" || base.OneProject != nil {
		t.Fatalf("the plan names the project %+v, and %+v without the lines, want FIXT and none", plan.OneProject, base.OneProject)
	}
	for _, e := range base.Entries {
		if got := planEntry(t, plan, e.Name); got != e {
			t.Errorf("the plan holds %+v with the lines, want %+v", got, e)
		}
	}
	creates, moves := planEntry(t, plan, createsLine), planEntry(t, plan, movesLine)
	if creates.Project != "FIXT" || moves.Project != "FIXT" || creates.Offered == 0 || moves.Offered == 0 {
		t.Errorf("the plan's lines are %+v and %+v, want requests of each to FIXT", creates, moves)
	}
	if len(plan.Entries) != len(base.Entries)+2 || plan.Offered != base.Offered+creates.Offered+moves.Offered ||
		plan.CreatesByProject["FIXT"] != base.CreatesByProject["FIXT"]+creates.Offered || plan.CreatesByProject["FIXT2"] != base.CreatesByProject["FIXT2"] {
		t.Errorf("the plan offers %d in %d entries with the creates %v; without the lines %d in %d with %v", plan.Offered, len(plan.Entries), plan.CreatesByProject, base.Offered, len(base.Entries), base.CreatesByProject)
	}
	d, r := newOneProjectDrawer(s, s.sessionIDs(), 7159), rand.New(rand.NewPCG(1, 1))
	drawn := map[string]int{}
	for range 400 {
		req, held := d.draw(r)
		body, _ := req.body.(map[string]any)
		drawn[req.entry.Name]++
		if !held || req.target != "FIXT" || req.marker <= mixOneProjectFirstMarker {
			t.Fatalf("%s drew %+v (held %t), want a request to FIXT with a marker of the lines", req.entry.Name, req, held)
		}
		if req.entry.Name == createsLine {
			if body["project"] != "FIXT" || body["force"] != true {
				t.Fatalf("a create of the line sends %v", body)
			}
			continue
		}
		moved := pathID(req.entry.Route, req.path)
		rank, _ := body["rank"].(map[string]any)
		neighbour, _ := rank["before"].(string)
		if len(body) != 1 || len(rank) != 1 || neighbour == moved || !strings.HasPrefix(neighbour, "FIXT-") || !strings.HasPrefix(moved, "FIXT-") {
			t.Fatalf("a board move sends %v to %s, want one neighbour, another issue of FIXT", body, req.path)
		}
	}
	if drawn[createsLine] == 0 || drawn[movesLine] == 0 || len(drawn) != 2 {
		t.Errorf("the lines drew %v, want both and no entry of the mix", drawn)
	}
}

// TestABoardMovePutsTheIssueNextToItsNeighbour: on a server built at the head, each board move of the
// line, by a person and by a session, is answered 200 and leaves the moved issue directly before its
// neighbour, while the line's creates add issues to the project. Each write that owes an event is
// committed once: a move of an issue whose title holds an earlier write's marker adds no commit of it.
// Once the project has one open issue, the run is refused.
func TestABoardMovePutsTheIssueNextToItsNeighbour(t *testing.T) {
	t.Parallel()
	const above = `select coalesce((select p.key from issues p, issues n where n.key = $1
		and (p.rank, p.created_at, p.key collate "C") < (n.rank, n.created_at, n.key collate "C")
		order by p.rank desc, p.created_at desc, p.key collate "C" desc limit 1), '')`
	for _, caller := range []string{accesslog.KindUser, accesslog.KindSession} {
		t.Run(caller, func(t *testing.T) {
			t.Parallel()
			c := writeTargetCopy(t)
			c.exec(t, commitTriggerSQL)
			doc := mixDocument{Schema: mixSchema, Routes: []mixRoute{targetRoute(mixSpecRoute, caller, landing), targetRoute(mixBoardMoveRoute, caller, landing)}}
			rec := writesCopyRecord(1, 3)
			rec.WriteTargets.Targets = []copyWriteTarget{{EventType: evIssueCreated, Project: "ED", Count: 3}}
			mr, _ := changedDrawer(t, c.url, doc, rec, oneProjectCreates, strings.Replace(oneProjectMoves, "callers=user ", "", 1))
			if open := mr.setup.oneProject.OpenIssues; open == nil || *open != 3 {
				t.Fatalf("the lines send to %s, want 3 open issues of ED", mr.setup.oneProject.text())
			}
			titles := setupEntry(t, mr.setup, mixBoardMoveRoute)
			const retitled = 3
			for i := range retitled {
				marker := int64(i + 1)
				req := mixRequest{entry: titles, method: http.MethodPatch, path: "/api/v1/issues/ED-" + strconv.Itoa(i+1), who: who{person: "alice"},
					caller: mixPersonKind, body: map[string]any{"title": markerTag(7159, marker) + " lane"}, marker: marker}
				if status := c.send(t, mr, req); status != http.StatusOK {
					t.Fatalf("the new title of %s was answered %d", req.path, status)
				}
			}
			d, r := newOneProjectDrawer(mr.setup, []string{traceSession}, 7159), rand.New(rand.NewPCG(3, 9))
			creates, changed := 0, 0
			for range 24 {
				req, held := d.draw(r)
				if !held {
					t.Fatalf("%s drew no request", req.entry.Name)
				}
				body := req.body.(map[string]any)
				if req.entry.Name == createsLine {
					creates++
					if status := c.send(t, mr, req); status != http.StatusCreated {
						t.Fatalf("a create was answered %d", status)
					}
					continue
				}
				moved, neighbour := pathID(req.entry.Route, req.path), body["rank"].(map[string]any)["before"].(string)
				was := c.value(t, above, neighbour)
				status := c.send(t, mr, req)
				if got := c.value(t, above, neighbour); status != http.StatusOK || got != moved {
					t.Fatalf("the move of %s before %s was answered %d and %q stands before %s, want 200 and the moved issue", moved, neighbour, status, got, neighbour)
				}
				if was != moved {
					changed++
				}
			}
			if creates == 0 || changed == 0 {
				t.Fatalf("the lines sent %d creates and %d moves that changed the order, want some of each", creates, changed)
			}
			commits, err := readCommits(t.Context(), c.url, 7159, mr.markers())
			if err != nil {
				t.Fatal(err)
			}
			writes := mr.effects(7159, commits, mixFrames{}).Writes
			if len(writes) != retitled+creates {
				t.Errorf("the run owes the events of %d writes, want its %d titles and %d creates and no board move", len(writes), retitled, creates)
			}
			for _, w := range writes {
				if w.DBCount != 1 {
					t.Errorf("%s %s is committed %d times, want once", w.Kind, w.Ref, w.DBCount)
				}
			}
			c.exec(t, `update issues set status = 'done', closed_at = now() where key <> 'ED-1'`)
			pools, err := loadMixPools(t.Context(), c.url, mr.setup)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := planMixSetup(mr.setup.opt, doc, "", rec, "", pools); err == nil || !strings.Contains(err.Error(), "one-project") {
				t.Errorf("with one open issue in the project the plan ends with %v, want the board move refused", err)
			}
		})
	}
}

// TestTheRunSendsAndRecordsTheOneProjectLines: the run sends each line at the times the plan gives,
// beside the mix's requests, and records each as an entry of its own with its project, count and
// latencies. A board move owes no event.
func TestTheRunSendsAndRecordsTheOneProjectLines(t *testing.T) {
	t.Parallel()
	const window = 20 * time.Second
	s := plannedOneProject(t, mixReplayOptions{}, oneProjectCreates, oneProjectMoves)
	var rec *mixRecord
	var owed effectsInput
	synctest.Test(t, func(t *testing.T) {
		a := &api{base: "http://dispatch.example", client: &http.Client{Transport: apiTestTransport(func(r *http.Request) (*http.Response, error) {
			httptrace.ContextClientTrace(r.Context()).WroteRequest(httptrace.WroteRequestInfo{})
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`[]`))}, nil
		})}}
		st := &step{cfg: runConfig{rngSeed: s.opt.rngSeed}, lg: newLogger("test", io.Discard), ids: s.sessionIDs(), nonce: 7159}
		st.mix = newMixRun(s, st.lg)
		st.mix.ids = st.ids
		st.start = time.Now()
		st.winStart, st.winEnd = st.start, st.start.Add(window)
		load, done := st.runMix(context.Background(), a, &population{requestStream: requestStream})
		<-done
		rec, owed = st.mix.record(load.recs.snapshot(), nil, nil, mixSocketCounts{}), st.mix.effects(st.nonce, nil, mixFrames{})
	})
	plan := planMix(s, window, requestStream)
	if rec.OneProject == nil || rec.OneProject.Project != "FIXT" || len(rec.Entries) != len(plan.Entries) {
		t.Fatalf("the record names the project %+v in %d entries, want FIXT in the plan's %d", rec.OneProject, len(rec.Entries), len(plan.Entries))
	}
	for _, e := range rec.Entries {
		planned := planEntry(t, plan, e.Name)
		if e.Project != planned.Project || (e.Project == "FIXT") != (e.Name == createsLine || e.Name == movesLine) {
			t.Errorf("the record gives %s the project %q and the plan %q", e.Name, e.Project, planned.Project)
		}
		if e.Offered == 0 || e.Offered != int64(planned.Offered) || e.Sent != e.Offered || e.Answered != e.Sent || int64(e.LatencyMs.N) != e.Answered {
			t.Errorf("%s offered %d, sent %d, answered %d and timed %d, want the plan's %d of each", e.Name, e.Offered, e.Sent, e.Answered, e.LatencyMs.N, planned.Offered)
		}
	}
	kinds := map[string]int{}
	for _, w := range owed.Writes {
		kinds[w.Kind]++
	}
	if kinds[createsLine] == 0 || kinds[mixBoardMoveRoute] == 0 || kinds[movesLine] != 0 {
		t.Errorf("the run owes the events of %v, want the creates and the title changes and no board move", kinds)
	}
}
