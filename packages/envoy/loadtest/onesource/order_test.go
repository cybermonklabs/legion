package onesource_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/loadtest/onesource"
)

const pass = "the pass that ends overdue short answers"

type died struct{}

type world struct {
	now   time.Time
	acts  []string
	kept  onesource.Record
	saves []onesource.Record

	takes   map[string]time.Duration
	faults  int64
	loads   map[string]float64
	broken  map[string]bool
	dies    string
	fails   string
	silent  bool
	rows    map[onesource.Build]int64
	medians map[onesource.Build]float64
	pages   map[onesource.Build]float64
	dropped bool
	blunt   bool
	more    []onesource.Item
	none    bool
	quick   bool
	uses    []string
	shares  map[string]float64
	plans   map[string]string

	clone   string
	ran     []ranHour
	cpu     map[string]float64
	lacking map[string]bool
	late    map[string]time.Duration
	paused  func(long time.Duration)
	unread  bool
}

type ranHour struct {
	name     string
	from, to time.Time
}

func (w *world) Name() string { return w.clone }

func (w *world) Minutes(context.Context, string) (minutes []onesource.Minute, others int, err error) {
	if w.unread {
		return nil, 0, nil
	}
	for at := time.Date(2027, 1, 13, 7, 0, 20, 0, time.UTC); !at.After(w.now); at = at.Add(time.Minute) {
		share, there := 0.2, true
		for _, hour := range w.ran {
			if began := at.Add(-time.Minute); began.Before(hour.from) || at.After(hour.to) {
				continue
			} else if own, ok := w.cpu[hour.name]; ok {
				share = own
			}
			there = there && (!w.lacking[hour.name] || at.Sub(hour.from) >= 3*time.Minute)
			there = there && !w.now.Before(hour.to.Add(w.late[hour.name]))
		}
		if there {
			minutes = append(minutes, onesource.Minute{At: at, Utilization: &share})
		}
	}
	return minutes, 0, nil
}

func newWorld() *world {
	return &world{
		now: time.Date(2027, 1, 13, 17, 0, 0, 0, time.UTC), takes: map[string]time.Duration{}, loads: map[string]float64{}, broken: map[string]bool{},
		rows: map[onesource.Build]int64{}, medians: map[onesource.Build]float64{}, pages: map[onesource.Build]float64{},
	}
}

func (w *world) act(name string, took time.Duration) error {
	w.acts = append(w.acts, name)
	if exact, ok := w.takes[name]; ok {
		took = exact
	}
	w.now = w.now.Add(took)
	if name == w.dies {
		w.dies = ""
		panic(died{})
	}
	if name == w.fails {
		return errors.New("a-planted-word")
	}
	return nil
}

func (w *world) Rights(context.Context) error { return w.act("rights", 0) }

func (w *world) Clone(_ context.Context, half int) (string, error) {
	w.clone = fmt.Sprintf("clone-%d", half)
	return fmt.Sprintf("0123456789abcdef0123456789abcdef0123456%d", half), w.act(fmt.Sprintf("clone %d", half), 0)
}

func (w *world) Answers(context.Context, int) bool { return !w.silent }

func (w *world) Serve(context.Context) error { return w.act("serve", 0) }

func (w *world) Faults(context.Context) (int64, error) { return w.faults, w.act("faults", 0) }

func (w *world) Alone(_ context.Context, build onesource.Build) ([]onesource.Item, error) {
	item := onesource.Item{Subject: onesource.ControlSubject, Item: "INFRA-1", Runs: 30, Rows: 100, Pages: 100, Median: 5, Request: 6, Limit: 300}
	if rows, ok := w.rows[build]; ok {
		item.Rows = rows
	}
	if median, ok := w.medians[build]; ok {
		item.Median = median
	}
	if pages, ok := w.pages[build]; ok {
		item.Pages = pages
	}
	name := "alone " + string(build)
	if w.dropped {
		name += " without the indexes"
		if !w.blunt {
			item.Pages, item.Median = 90000, 400
			item.Request = 401
			if w.quick {
				item.Request = 41
			}
		}
	}
	items := append([]onesource.Item{item}, w.more...)
	if w.none {
		items = nil
	}
	return items, w.act(name, time.Hour/2)
}

func (w *world) Hour(_ context.Context, build onesource.Build, name string) (onesource.Hour, error) {
	from := w.now
	err := w.act("load "+string(build)+" "+name, time.Hour)
	w.ran = append(w.ran, ranHour{name, from, w.now})
	value, ok := w.loads[name]
	if !ok {
		value = 200
	}
	hour := onesource.Hour{
		Build: string(build), From: from, To: w.now, Numbers: []onesource.Number{{Name: number, Subject: subject, Limit: 300, Value: value}},
		Statements: map[string]map[string]onesource.Statement{subject: {"1": {Use: onesource.Use{Calls: 1, ExecMs: 1, Pages: 1}, Plans: []string{"Limit"}}}},
	}
	if build == onesource.Graph {
		hour.Indexes = w.uses
	}
	if plan, ok := w.plans[name]; ok {
		one := hour.Statements[subject]["1"]
		one.Plans = []string{plan}
		hour.Statements[subject]["1"] = one
	}
	if share, ok := w.shares[name]; ok {
		hour.Shares = map[string]float64{pass: share}
	}
	if w.broken[name] {
		hour.Broken = "the load ended early"
		delete(w.broken, name)
	}
	return hour, err
}

func (w *world) Roll(_ context.Context, to onesource.Build) (onesource.Waits, error) {
	return onesource.Waits{Writes: 10, Longest: 12}, w.act("roll "+string(to), time.Hour/4)
}

func (w *world) Settle(context.Context) error { return w.act("settle", time.Hour/4) }

func (w *world) Analyze(_ context.Context, vacuum bool) error {
	if vacuum {
		return w.act("vacuum", time.Hour/4)
	}
	return w.act("analyze", 0)
}

func (w *world) Indexes(context.Context) ([]string, error) {
	if slices.Contains(w.acts, "roll deletes") {
		return []string{"asks_open"}, nil
	}
	return []string{"asks_open", "asks_closed_at"}, nil
}

func (w *world) Drop(context.Context, []string) error {
	w.dropped = true
	return w.act("drop", 0)
}

func (w *world) Down(context.Context) error { return w.act("down", 0) }

func (w *world) Read(context.Context) (onesource.Record, error) { return w.kept, nil }

func (w *world) Write(_ context.Context, record onesource.Record) error {
	raw, err := json.Marshal(record)
	if err != nil {
		return err
	}
	w.kept = onesource.Record{}
	if err := json.Unmarshal(raw, &w.kept); err != nil {
		return err
	}
	w.saves = append(w.saves, w.kept)
	return nil
}

func usual() onesource.Options {
	return onesource.Options{Runs: [2]onesource.Word{"i10253-1", "i10253-2"}, LoadHours: 1}
}

func (w *world) run(t *testing.T, options onesource.Options) (out string, err error, lost bool) {
	t.Helper()
	var log bytes.Buffer
	defer func() {
		if e := recover(); e != nil {
			if _, ok := e.(died); !ok {
				panic(e)
			}
			lost = true
		}
		out = log.String()
		holdsNoWord(t, out)
	}()
	clock := func() time.Time { return w.now }
	options.Pause = func(_ context.Context, long time.Duration) error {
		if w.paused != nil {
			w.paused(long)
		}
		w.now = w.now.Add(long)
		return nil
	}
	err = onesource.Run(context.Background(), onesource.NewLog(&log, clock), w, w, clock, options)
	return log.String(), err, false
}

func steps(out string) (lines []string) {
	for line := range strings.Lines(out) {
		if rest, ok := strings.CutPrefix(line, "loadtest-step/1 "); ok {
			rest, _, _ = strings.Cut(strings.TrimSpace(rest), " seconds=")
			lines = append(lines, rest)
		}
	}
	return lines
}

func wantSteps(t *testing.T, out string, want ...string) {
	t.Helper()
	if got := steps(out); !slices.Equal(got, want) {
		t.Errorf("the lines are %q; want %q", got, want)
	}
}

func wantActs(t *testing.T, got []string, want ...string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Errorf("the acts are\n  %s\nwant\n  %s", strings.Join(got, "\n  "), strings.Join(want, "\n  "))
	}
}

var (
	bothStarted = []string{"run=i10253-1 step=lists state=started", "run=i10253-1 step=lists state=ended", "run=i10253-2 step=lists state=started", "run=i10253-2 step=lists state=ended"}
	firstActs   = []string{"rights", "clone 1", "faults", "serve", "alone original", "load original first-1-try1", "down"}
	afterLoads  = []string{"roll before", "settle", "faults", "vacuum", "alone before", "roll fill", "analyze", "roll graph", "vacuum"}
	lastActs    = []string{"alone graph", "roll deletes", "vacuum", "alone deletes", "drop", "alone deletes without the indexes", "down"}
)

func join(parts ...[]string) []string { return slices.Concat(parts...) }

func TestTheShortCourseRunsOneHourWhereTheOriginalBuildKeptEachLimit(t *testing.T) {
	t.Parallel()
	w := newWorld()
	out, err, _ := w.run(t, usual())
	if err != nil {
		t.Fatal(err)
	}
	wantSteps(t, out, bothStarted...)
	wantActs(t, w.acts, join(firstActs, []string{"clone 2", "faults", "serve", "alone original"}, afterLoads, []string{"load graph head-1"}, lastActs)...)
	result := w.kept.Second.Result
	if result.Course != "short" || !result.PartTwoPassed || !result.PartThreePassed || result.Control != "the list failed without its indexes" {
		t.Errorf("the result is %+v", result)
	}
	if !slices.Equal(result.GoneIndexes, []string{"asks_closed_at"}) || len(result.GoneInPlans) != 0 {
		t.Errorf("gone indexes %q, in plans %q", result.GoneIndexes, result.GoneInPlans)
	}
	if w.kept.First.Hours != 1.5 {
		t.Errorf("the first clone took %v hours; want 1.5", w.kept.First.Hours)
	}
}

func TestTheShareOfAPassIsNamedForBothBuildsAndFailsNothing(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name           string
		missed         float64
		shares         map[string]float64
		original, head float64
	}{
		{"on the short course", 200, map[string]float64{"first-1-try1": 0.2, "head-1": 0.9}, 0.2, 0.9},
		{"on the longer course", 301, map[string]float64{
			"first-1-try1": 0.5, "original-1-try1": 0.5, "original-2-try1": 0.1, "original-3-try1": 0.3, "original-4-try1": 0.2,
			"head-1": 0.9, "head-2": 0.8, "head-3": 0.9, "head-4": 0.9, "head-5": 0.9, "head-6": 0.9, "head-7": 0.7,
		}, 0.2, 0.9},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := newWorld()
			w.loads["first-1-try1"], w.shares = tc.missed, tc.shares
			out, err, _ := w.run(t, usual())
			if err != nil {
				t.Fatal(err)
			}
			result := w.kept.Second.Result
			if !result.PartTwoPassed || len(result.PartTwo) != 1 {
				t.Errorf("part 2 passed: %v, by %d verdicts; want a pass by the one number of the hours", result.PartTwoPassed, len(result.PartTwo))
			}
			for build, want := range map[string]float64{"original": tc.original, "graph": tc.head} {
				line := fmt.Sprintf(`"what":"a background pass's share of the database's processors","pass":%q,"build":%q,"share":%v`, pass, build, want)
				if !strings.Contains(out, line) {
					t.Errorf("the log lacks %s", line)
				}
			}
			if !strings.Contains(out, `"processors":"not judged yet`) {
				t.Error("the end of part 2 does not say that the processors are not judged yet")
			}
		})
	}
}

func TestTheHeadGetsThreeMoreHoursWhereItsOneMissesALimit(t *testing.T) {
	t.Parallel()
	w := newWorld()
	w.loads["head-1"], w.loads["head-3"] = 200, 900
	w.loads["head-1"] = 301
	out, err, _ := w.run(t, usual())
	if err != nil {
		t.Fatal(err)
	}
	wantSteps(t, out, bothStarted...)
	if got := w.loadsRun("graph"); !slices.Equal(got, []string{"head-1", "head-2", "head-3", "head-4"}) {
		t.Errorf("the head ran %q", got)
	}
	if v := w.kept.Second.Result.PartTwo[0]; !v.Pass || v.First == "" || v.Head != 200 {
		t.Errorf("the verdict is %+v; want a pass by the median of the later hours, with a word about the first", v)
	}
}

func TestTheLongerCourseRunsWhereTheOriginalBuildMissedALimit(t *testing.T) {
	t.Parallel()
	w := newWorld()
	w.loads["first-1-try1"] = 301
	out, err, _ := w.run(t, usual())
	if err != nil {
		t.Fatal(err)
	}
	wantSteps(t, out, bothStarted...)
	if got := w.loadsRun("original"); !slices.Equal(got, []string{"first-1-try1", "original-1-try1", "original-2-try1", "original-3-try1", "original-4-try1"}) {
		t.Errorf("the original build ran %q", got)
	}
	if got := w.loadsRun("graph"); len(got) != 7 {
		t.Errorf("the head ran %q; want seven hours", got)
	}
	for i, act := range w.acts {
		if act == "roll before" && slices.ContainsFunc(w.acts[i:], func(a string) bool { return strings.HasPrefix(a, "load original") }) {
			t.Error("the original build ran after the first migration")
		}
	}
	if !strings.Contains(out, `"what":"a limit that the original build missed","number":"inbox p95","value":301,"limit":300`) {
		t.Error("the log does not name the limit that the original build missed")
	}
}

func TestWithNoFirstResultTheOriginalBuildRunsFirstAndPicksTheCourse(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, course    string
		value           float64
		original, heads int
	}{
		{"it keeps each limit", "short", 299, 1, 1},
		{"it misses one", "longer", 301, 4, 7},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := newWorld()
			w.kept.First = lostHalf(w.now)
			w.loads["original-1-try1"] = tc.value
			out, err, _ := w.run(t, usual())
			if err != nil {
				t.Fatal(err)
			}
			wantSteps(t, out, "run=i10253-1 step=lists state=failed", "run=i10253-2 step=lists state=started", "run=i10253-2 step=lists state=ended")
			if got := w.loadsRun("original"); len(got) != tc.original {
				t.Errorf("the original build ran %q; want %d hours", got, tc.original)
			}
			if got := w.loadsRun("graph"); len(got) != tc.heads {
				t.Errorf("the head ran %q; want %d hours", got, tc.heads)
			}
			result := w.kept.Second.Result
			if result.Course != tc.course || !slices.Equal(result.Fewer, []string{onesource.ControlSubject}) {
				t.Errorf("course %q, lists with fewer rows %q; want %q and every list", result.Course, result.Fewer, tc.course)
			}
		})
	}
}

func lostHalf(at time.Time) *onesource.FirstHalf {
	ended := at
	return &onesource.FirstHalf{Started: at.Add(-3 * time.Hour), Ended: &ended, Hours: 3, Failed: "the pod of this half was lost"}
}

func TestAFaultAfterTheMultiplyEndsTheRunForGood(t *testing.T) {
	t.Parallel()
	w := newWorld()
	w.faults = 2
	out, err, _ := w.run(t, usual())
	if err == nil {
		t.Fatal("the run went on after a comparison that is not 0")
	}
	wantSteps(t, out, "run=i10253-1 step=lists state=started", "run=i10253-1 step=lists state=failed")
	wantActs(t, w.acts, "rights", "clone 1", "faults", "down")
	w.acts = nil
	if out, err, _ = w.run(t, usual()); err == nil {
		t.Error("a second start went on")
	}
	wantSteps(t, out, "run=i10253-1 step=lists state=failed")
	wantActs(t, w.acts, "rights")
}

func TestAFirstHalfThatFailsLeavesTheSecondToRun(t *testing.T) {
	t.Parallel()
	w := newWorld()
	w.fails = "load original first-1-try1"
	out, err, _ := w.run(t, usual())
	if err != nil {
		t.Fatal(err)
	}
	wantSteps(t, out, "run=i10253-1 step=lists state=started", "run=i10253-1 step=lists state=failed", "run=i10253-2 step=lists state=started", "run=i10253-2 step=lists state=ended")
}

func TestARestartedPodGoesOnWhereItMay(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, dies string
		silent     bool
		away       time.Duration
		lines      []string
		firstHours float64
		refused    bool
	}{
		{"it died in the first half and the clone still answers", "alone original", false, 14 * time.Hour,
			[]string{"run=i10253-1 step=lists state=failed", "run=i10253-2 step=lists state=started", "run=i10253-2 step=lists state=ended"}, 14.5, false},
		{"it died in the first half and the clone is gone", "alone original", true, 14 * time.Hour,
			[]string{"run=i10253-1 step=lists state=failed", "run=i10253-2 step=lists state=started", "run=i10253-2 step=lists state=ended"}, 12, false},
		{"it died after the first half", "clone 2", false, time.Hour,
			[]string{"run=i10253-1 step=lists state=ended", "run=i10253-2 step=lists state=started", "run=i10253-2 step=lists state=ended"}, 1.5, false},
		{"it died after the first migration began", "roll before", false, time.Hour,
			[]string{"run=i10253-1 step=lists state=ended", "run=i10253-2 step=lists state=failed"}, 1.5, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := newWorld()
			w.dies = tc.dies
			if _, _, lost := w.run(t, usual()); !lost {
				t.Fatal("the pod did not die")
			}
			w.now, w.silent = w.now.Add(tc.away), tc.silent
			out, err, _ := w.run(t, usual())
			if (err != nil) != tc.refused {
				t.Fatalf("the second start answers %v", err)
			}
			wantSteps(t, out, tc.lines...)
			if last := w.acts[len(w.acts)-1]; last != "down" {
				t.Errorf("the last act is %q; want the servers taken down", last)
			}
			if w.kept.First.Hours != tc.firstHours {
				t.Errorf("the first clone counts %v hours; want %v", w.kept.First.Hours, tc.firstHours)
			}
		})
	}
}

func TestTheHoursOfASecondCloneCountFromItsFirstStart(t *testing.T) {
	t.Parallel()
	w := newWorld()
	w.dies = "serve"
	w.kept.First = resultOf(w.now, 200)
	if _, _, lost := w.run(t, usual()); !lost {
		t.Fatal("the pod did not die")
	}
	w.now = w.now.Add(20 * time.Hour)
	out, err, _ := w.run(t, usual())
	if err == nil || !strings.Contains(err.Error(), "does not fit into the hours") {
		t.Errorf("a start 20 hours later answers %v; want a stop, since 1.5 and 20 hours are gone and the rest needs more than is left", err)
	}
	wantSteps(t, out, "run=i10253-1 step=lists state=ended", "run=i10253-2 step=lists state=started", "run=i10253-2 step=lists state=failed")
}

func resultOf(at time.Time, value float64) *onesource.FirstHalf {
	ended := at
	return &onesource.FirstHalf{
		Hour: &onesource.Loaded{Clone: "clone-1", From: at.Add(-time.Hour), To: at}, Started: at.Add(-90 * time.Minute), Ended: &ended, Hours: 1.5, Numbers: []onesource.Number{{Name: number, Subject: subject, Limit: 300, Value: value}},
		Items: []onesource.Item{{Subject: onesource.ControlSubject, Item: "INFRA-1", Runs: 30, Rows: 100, Pages: 100, Median: 5}},
	}
}

func TestAHandMadeFirstResultPicksTheCourse(t *testing.T) {
	t.Parallel()
	for value, course := range map[float64]string{299: "short", 300.5: "longer"} {
		w := newWorld()
		w.kept.First = resultOf(w.now, value)
		options := usual()
		options.Half = 2
		out, err, _ := w.run(t, options)
		if err != nil {
			t.Fatal(err)
		}
		wantSteps(t, out, "run=i10253-2 step=lists state=started", "run=i10253-2 step=lists state=ended")
		if got := w.kept.Second.Result.Course; got != course {
			t.Errorf("a first half with %v of 300 leads to the course %q; want %q", value, got, course)
		}
	}
}

func TestPartThreeWaitsForHoursThatAreLeft(t *testing.T) {
	t.Parallel()
	w := newWorld()
	w.kept.First = resultOf(w.now, 200)
	options := usual()
	options.Half, options.Expected = 2, map[onesource.Word]float64{"f": 19}
	if _, err, _ := w.run(t, options); err != nil {
		t.Fatal(err)
	}
	result := w.kept.Second.Result
	if !strings.Contains(result.PartThree, "hours of the clones are not enough") || result.PartThreePassed || slices.Contains(w.acts, "roll deletes") {
		t.Errorf("part 3 is %q, passed %v", result.PartThree, result.PartThreePassed)
	}
	if result.Control != "the list failed without its indexes" || !slices.Contains(w.acts, "alone graph without the indexes") {
		t.Errorf("the control is %q; want it on the head of part 2", result.Control)
	}
}

func TestABrokenHourOfTheHeadIsAFailureAndRunsAgain(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, broken string
		first        float64
		heads        []string
	}{
		{"the one hour of the short course", "head-1", 200, []string{"head-1", "head-2", "head-3", "head-4"}},
		{"a later hour of the longer course", "head-3", 301, []string{"head-1", "head-2", "head-3", "head-3-again-try1", "head-4", "head-5", "head-6", "head-7"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := newWorld()
			w.kept.First = resultOf(w.now, tc.first)
			w.broken[tc.broken] = true
			options := usual()
			options.Half = 2
			if _, err, _ := w.run(t, options); err != nil {
				t.Fatal(err)
			}
			if got := w.loadsRun("graph"); !slices.Equal(got, tc.heads) {
				t.Errorf("the head ran %q; want %q", got, tc.heads)
			}
			result := w.kept.Second.Result
			if result.PartTwoPassed || len(result.Broke) != 1 || !result.PartTwo[0].Pass {
				t.Errorf("part 2 passed %v with broken hours %q and the verdict %+v; want a failure by the broken hour alone", result.PartTwoPassed, result.Broke, result.PartTwo[0])
			}
		})
	}
}

func TestABrokenHourOfTheOriginalBuildOnlyRunsAgain(t *testing.T) {
	t.Parallel()
	w := newWorld()
	w.broken["first-1-try1"] = true
	out, err, _ := w.run(t, usual())
	if err != nil {
		t.Fatal(err)
	}
	if why := `"what":"the hour broke off","hour":"first-1-try1","why":"the load ended early"`; strings.Count(out, "the hour broke off") != 1 || !strings.Contains(out, why) {
		t.Errorf("the log does not say once why the one hour broke off: %s", out)
	}
	if got := w.loadsRun("original"); !slices.Equal(got, []string{"first-1-try1", "first-1-try2"}) || !w.kept.Second.Result.PartTwoPassed {
		t.Errorf("the original build ran %q, part 2 passed %v", got, w.kept.Second.Result.PartTwoPassed)
	}
}

func TestAListWithFewerRowsAlsoHasToKeepTheTimeOfTheOriginalBuild(t *testing.T) {
	t.Parallel()
	w := newWorld()
	w.kept.First = resultOf(w.now, 200)
	w.rows[onesource.Original], w.rows[onesource.Graph], w.rows[onesource.Deletes] = 80, 80, 80
	w.medians[onesource.Graph], w.medians[onesource.Deletes] = 10.1, 10.1
	options := usual()
	options.Half = 2
	if _, err, _ := w.run(t, options); err != nil {
		t.Fatal(err)
	}
	result := w.kept.Second.Result
	if result.PartTwoPassed || len(result.AgeLosses) != 1 || !result.PartTwo[0].Pass {
		t.Errorf("part 2 passed %v, losses at one age %+v; want a failure by the list whose rows are fewer and whose median is 5.1 ms longer", result.PartTwoPassed, result.AgeLosses)
	}
}

func TestAListWhoseRowsTheHeadChangesIsNoPassAtOneAge(t *testing.T) {
	t.Parallel()
	w := newWorld()
	w.kept.First = resultOf(w.now, 200)
	w.rows[onesource.Original], w.rows[onesource.Graph], w.rows[onesource.Deletes] = 80, 79, 79
	options := usual()
	options.Half = 2
	out, err, _ := w.run(t, options)
	if err != nil {
		t.Fatal(err)
	}
	if result := w.kept.Second.Result; result.PartTwoPassed || len(result.AgeLosses) != 0 || len(result.AgeLeftOut) != 1 || !strings.Contains(out, `"part 2 names a list with fewer rows"`) {
		t.Errorf("part 2 passed %v, left out %+v; want a failure by the list that could not be compared", result.PartTwoPassed, result.AgeLeftOut)
	}
}

func TestPartThreeIsNoPassWhereNothingWasCompared(t *testing.T) {
	t.Parallel()
	w := newWorld()
	w.rows[onesource.Deletes] = 99
	out, err, _ := w.run(t, usual())
	if err != nil {
		t.Fatal(err)
	}
	if result := w.kept.Second.Result; !result.PartTwoPassed || result.PartThreePassed || len(result.Losses) != 0 || len(result.LeftOut) != 1 {
		t.Errorf("part 3 passed %v, left out %+v; want no pass where the rows of the only item changed", result.PartThreePassed, result.LeftOut)
	}
	if !strings.Contains(out, `"what":"part 3 counts only where part 2 passed, by the processors too","part_two_passed":true,"compared":0`) {
		t.Errorf("the log does not say on what part 3 rests: %s", out)
	}
}

func TestPartThreeIsNoPassWhereAnItemIsLeftOutOrNoneIsThere(t *testing.T) {
	t.Parallel()
	same := onesource.Item{Subject: "another list", Item: "INFRA-2", Runs: 30, Rows: 1, Pages: 1, Median: 1, Request: 1, Limit: 300}
	for _, c := range []struct {
		name       string
		rows       int64
		more       []onesource.Item
		none, pass bool
	}{
		{"every item is compared", 100, []onesource.Item{same}, false, true},
		{"one of two items is left out", 99, []onesource.Item{same}, false, false},
		{"no item is there", 100, nil, true, false},
	} {
		w := newWorld()
		w.rows[onesource.Deletes], w.more, w.none = c.rows, c.more, c.none
		if _, err, _ := w.run(t, usual()); err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if result := w.kept.Second.Result; result.PartThree != "measured" || result.PartThreePassed != c.pass || len(result.Losses) != 0 {
			t.Errorf("%s: part 3 is %q, passed %v, and names %+v; want %v", c.name, result.PartThree, result.PartThreePassed, result.Losses, c.pass)
		}
	}
}

func TestTheLoadOfTheControlIsShorterThanAnHour(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name       string
		hour, want time.Duration
	}{{"head-1", time.Hour, time.Hour}, {"control", time.Hour, 10 * time.Minute}, {"control", time.Minute, time.Minute}} {
		if got := onesource.LongFor(c.name, c.hour); got != c.want {
			t.Errorf("the load %s of %s lasts %s; want %s", c.name, c.hour, got, c.want)
		}
	}
}

func TestPartThreeFailsByItsPagesWithoutChangingPartTwo(t *testing.T) {
	t.Parallel()
	w := newWorld()
	w.pages[onesource.Deletes] = 111
	if _, err, _ := w.run(t, usual()); err != nil {
		t.Fatal(err)
	}
	result := w.kept.Second.Result
	if !result.PartTwoPassed || result.PartThreePassed || len(result.Losses) != 1 {
		t.Errorf("part 2 passed %v, part 3 passed %v with %+v", result.PartTwoPassed, result.PartThreePassed, result.Losses)
	}
}

func TestPartThreeFailsWhereAPlanOfTheHeadUsesAnIndexThatGoes(t *testing.T) {
	t.Parallel()
	for _, uses := range [][]string{{"asks_open"}, {"asks_open", "asks_closed_at"}} {
		w := newWorld()
		w.uses = uses
		if _, err, _ := w.run(t, usual()); err != nil {
			t.Fatal(err)
		}
		result := w.kept.Second.Result
		if want := len(uses) == 1; result.PartThreePassed != want || len(result.GoneInPlans) != len(uses)-1 || !slices.Equal(result.GoneIndexes, []string{"asks_closed_at"}) {
			t.Errorf("plans with %q: part 3 passed %v, gone %q, in a plan %q", uses, result.PartThreePassed, result.GoneIndexes, result.GoneInPlans)
		}
	}
}

func TestTheControlOnASmallDatabaseIsJudgedByItsPages(t *testing.T) {
	t.Parallel()
	for byPages, want := range map[bool]string{false: "the list kept its limit without its indexes", true: "the list failed without its indexes"} {
		w := newWorld()
		w.quick = true
		options := usual()
		options.JudgeByPages = byPages
		if _, err, _ := w.run(t, options); err != nil {
			t.Fatal(err)
		}
		if got := w.kept.Second.Result; got.Control != want || got.ControlPassed != byPages {
			t.Errorf("judged by pages %v: the control says %q, passed %v; want %q", byPages, got.Control, got.ControlPassed, want)
		}
		if loaded := slices.Contains(w.acts, "load deletes control"); loaded == byPages {
			t.Errorf("judged by pages %v: a load for the control ran: %v", byPages, loaded)
		}
	}
}

func TestAControlThatStaysGoodIsNamed(t *testing.T) {
	t.Parallel()
	w := newWorld()
	w.blunt = true
	if _, err, _ := w.run(t, usual()); err != nil {
		t.Fatal(err)
	}
	if got := w.kept.Second.Result; got.Control != "part 3 did not name the list without its indexes" || got.ControlPassed {
		t.Errorf("the control says %q, passed %v", got.Control, got.ControlPassed)
	}
	if !slices.Contains(w.acts, "load deletes control") {
		t.Error("a list that keeps its limit alone got no load for its control")
	}
}

func TestAFailureOfTheSecondHalfStillRemovesItsServers(t *testing.T) {
	t.Parallel()
	w := newWorld()
	w.fails = "roll fill"
	out, err, _ := w.run(t, usual())
	if err == nil {
		t.Fatal("no error")
	}
	wantSteps(t, out, "run=i10253-1 step=lists state=started", "run=i10253-1 step=lists state=ended", "run=i10253-2 step=lists state=started", "run=i10253-2 step=lists state=failed")
	if w.acts[len(w.acts)-1] != "down" || w.kept.Second.Failed == "" {
		t.Errorf("the last act is %q and the record says %q", w.acts[len(w.acts)-1], w.kept.Second.Failed)
	}
}

func TestThePodTriesItsRightsBeforeItWaits(t *testing.T) {
	t.Parallel()
	w := newWorld()
	w.fails = "rights"
	if out, err, _ := w.run(t, usual()); err == nil || len(steps(out)) != 0 {
		t.Errorf("a pod with no right answers %v and prints %q", err, steps(out))
	}
	wantActs(t, w.acts, "rights")
}

func (w *world) loadsRun(build string) (names []string) {
	for _, act := range w.acts {
		if name, ok := strings.CutPrefix(act, "load "+build+" "); ok {
			names = append(names, name)
		}
	}
	return names
}
