package main

import (
	"slices"
	"strings"
	"testing"
	"time"
)

func prewindowRun(m int, baseOf func(def backgroundLoopDef) int64, start func(def backgroundLoopDef, base int64) int64, stops []float64, baseStop float64) reportBackground {
	last := time.Date(2026, 12, 20, 10, 10, 0, 0, time.UTC)
	baseLast := last.Add(-time.Hour)
	base := &backgroundFile{Phase: backgroundPhaseStart, Multiple: 1,
		Prewindow: &backgroundPrewindow{Duration: "10m", LastWrite: baseLast,
			Pods: []reportPrewindowPod{{Pod: "base-a", Deployment: "dispatch", GoneAt: baseLast.Add(time.Duration(baseStop * float64(time.Second))), SecondsAfterLastWrite: baseStop}}}}
	startFile := &backgroundFile{Phase: backgroundPhaseStart, Multiple: float64(m)}
	count := func(def backgroundLoopDef, n int64) backgroundLoop {
		l := backgroundLoop{Loop: def.name, Owed: n, Unit: def.unit, Class: def.class.String()}
		if n < 0 {
			l.Owed, l.Unmeasured = 0, "no -nats was given"
		}
		return l
	}
	for _, def := range backgroundLoops {
		b := baseOf(def)
		base.Loops = append(base.Loops, count(def, b))
		startFile.Loops = append(startFile.Loops, count(def, start(def, b)))
	}
	p := &reportPrewindow{Multiple: m, Duration: "10m", LastWrite: last, Base: base, Rooms: &prewindowRooms{Multiple: m, Sockets: 5,
		BySize: prewindowRoomPick{Rooms: 3}, Fallback: prewindowRoomPick{Rooms: 1}, StoppedAt: last.Add(30 * time.Second), RoomsAtStop: 4, SocketsAtStop: 5}}
	for i, s := range stops {
		p.Pods = append(p.Pods, reportPrewindowPod{Pod: "dispatch-" + string(rune('a'+i)), Deployment: "dispatch",
			GoneAt: last.Add(time.Duration(s * float64(time.Second))), SecondsAfterLastWrite: s})
	}
	return reportBackground{Start: startFile, Prewindow: p}
}

func judgedLoops() []backgroundLoopDef {
	var out []backgroundLoopDef
	for _, def := range backgroundLoops {
		if def.class == classReMark || def.class == classPhase {
			out = append(out, def)
		}
	}
	return out
}

func startID(def backgroundLoopDef) string {
	if def.lowerOnly != "" {
		return "background." + def.name + ".start_share"
	}
	return "background." + def.name + ".start_deviation"
}

func timesBase(m int64) func(backgroundLoopDef, int64) int64 {
	return func(_ backgroundLoopDef, b int64) int64 { return m * b }
}

func hundred(backgroundLoopDef) int64 { return 100 }

// The pre-window phase's pass is judged where a base is present: each covered loop's base at least
// 20 and its start within 10% of M times its base (compaction's lower side alone, at least 90%),
// each pod's stop within the compaction tail, and the two runs' latest stops within a minute, each
// line failing by its loop's or pod's name; the controls that fail are a phase or a raise at half
// the multiple, an overshoot, a base under 20, a late pod and runs whose stops are apart. Every
// covered loop but the settlement resumption, the one c-copy-background exempts, has a base line. A
// base of another T, or a count the files do not hold, is unmeasured by name; a run above multiple 1
// with no base, or no phase, has no line; and a run at multiple 1 is its own base, with no second
// run to compare stops with.
func TestThePrewindowPhaseIsJudgedByEachLoopAndPod(t *testing.T) {
	t.Parallel()
	if tail, err := serverDuration("internal/dispatch/docs.compactTail"); err != nil || tail != prewindowCompactionTail {
		t.Fatalf("the judge holds each pod's stop to %s, and the server's compactTail is %s (%v)", prewindowCompactionTail, tail, err)
	}
	judged := judgedLoops()
	if len(judged) == 0 || !slices.ContainsFunc(judged, func(def backgroundLoopDef) bool { return def.lowerOnly != "" }) {
		t.Fatalf("backgroundLoops holds %d loops whose start is judged, none of them gated on its lower side alone", len(judged))
	}
	verdicts := func(bg reportBackground) map[string]measure {
		out := map[string]measure{}
		for _, m := range prewindowMeasures(bg) {
			if _, twice := out[m.ID]; twice {
				t.Errorf("two measures are named %s", m.ID)
			}
			if !m.Gated {
				t.Errorf("%s is not gated", m.ID)
			}
			out[m.ID] = m
		}
		return out
	}
	stateOf := func(got map[string]measure, id string) measureState {
		m, ok := got[id]
		if !ok {
			return "missing"
		}
		return m.State
	}

	pass := verdicts(prewindowRun(10, hundred, timesBase(10), []float64{40, 75}, 60))
	for _, def := range judged {
		for _, id := range []string{"background." + def.name + ".base", startID(def)} {
			if s := stateOf(pass, id); s != measurePass {
				t.Errorf("a run at ten times each base of 100 judges %s %s, want pass", id, s)
			}
		}
	}
	for _, id := range []string{"background.pod.dispatch-a.stop_after_last_write", "background.pod.dispatch-b.stop_after_last_write", "background.pods.latest_stop_apart"} {
		if s := stateOf(pass, id); s != measurePass {
			t.Errorf("a run whose pods stopped 40 s and 75 s after its last write, the base's 60 s, judges %s %s, want pass", id, s)
		}
	}
	if code, ids := reportExit(prewindowMeasures(prewindowRun(10, hundred, timesBase(10), []float64{40, 75}, 60))); code != exitAllPass {
		t.Errorf("the correct run exits %d naming %v", code, ids)
	}
	for _, def := range backgroundLoops {
		if def.class == classUngated || def.class == classOut {
			for id := range pass {
				if strings.HasPrefix(id, "background."+def.name+".") {
					t.Errorf("%s, %s, is judged by %s", def.name, def.class, id)
				}
			}
		}
	}
	var unbased []string
	for _, def := range backgroundLoops {
		if _, based := pass["background."+def.name+".base"]; def.class.covered() && !based {
			unbased = append(unbased, def.name)
		}
	}
	if !slices.Equal(unbased, []string{"settlement resumption", "index upkeep"}) {
		t.Errorf("the covered loops %q have no base line; c-copy-background holds every covered loop to its base but the settlement resumption and the index upkeep", unbased)
	}

	for _, c := range []struct {
		name  string
		bg    reportBackground
		fails []string
	}{
		{"a phase at half the multiple", prewindowRun(10, hundred, func(def backgroundLoopDef, b int64) int64 {
			if def.class == classPhase {
				return 5 * b
			}
			return 10 * b
		}, []float64{40}, 40), phaseStarts(judged)},
		{"a raise at half the multiple", prewindowRun(10, hundred, func(def backgroundLoopDef, b int64) int64 {
			if def.name == embeddingQueueLoop {
				return 5 * b
			}
			return 10 * b
		}, []float64{40}, 40), []string{"background.embedding queue.start_deviation"}},
		{"an overshoot", prewindowRun(10, hundred, func(def backgroundLoopDef, b int64) int64 {
			if def.name == "deploy fan-out" || def.name == "compaction sweep" {
				return 12 * b
			}
			return 10 * b
		}, []float64{40}, 40), []string{"background.deploy fan-out.start_deviation"}},
		{"a base under 20", prewindowRun(10, func(def backgroundLoopDef) int64 {
			if def.name == "merge-group cancel" {
				return 19
			}
			return 100
		}, timesBase(10), []float64{40}, 40), []string{"background.merge-group cancel.base"}},
		{"a pod stopped past the compaction tail", prewindowRun(10, hundred, timesBase(10), []float64{40, 130}, 100),
			[]string{"background.pod.dispatch-b.stop_after_last_write"}},
		{"runs whose latest stops are more than a minute apart", prewindowRun(10, hundred, timesBase(10), []float64{40, 75}, 10),
			[]string{"background.pods.latest_stop_apart"}},
	} {
		got := verdicts(c.bg)
		code, ids := reportExit(prewindowMeasures(c.bg))
		if code != exitFailed || !slices.Equal(slices.Sorted(slices.Values(ids)), slices.Sorted(slices.Values(c.fails))) {
			t.Errorf("%s exits %d naming %v, want 1 naming %v", c.name, code, ids, c.fails)
		}
		for _, id := range c.fails {
			if s := stateOf(got, id); s != measureFail {
				t.Errorf("%s judges %s %s, want fail", c.name, id, s)
			}
		}
	}

	otherT := prewindowRun(10, hundred, timesBase(10), []float64{40}, 40)
	otherT.Prewindow.Base.Prewindow.Duration = "5m"
	got := verdicts(otherT)
	for _, def := range judged {
		for _, id := range []string{"background." + def.name + ".base", startID(def)} {
			if m := got[id]; m.State != measureUnmeasured || !strings.Contains(m.Reason, "T 5m") || !strings.Contains(m.Reason, "10m") {
				t.Errorf("a base of T 5m judges %s %s (%q), want it unmeasured naming both T", id, m.State, m.Reason)
			}
		}
	}
	unread := prewindowRun(10, hundred, func(def backgroundLoopDef, b int64) int64 {
		if def.name == "CI verify" {
			return -1
		}
		return 10 * b
	}, []float64{40}, 40)
	if m := verdicts(unread)["background.CI verify.start_deviation"]; m.State != measureUnmeasured || !strings.Contains(m.Reason, "CI verify") {
		t.Errorf("a start file holding CI verify unmeasured judges its start %s (%q), want it unmeasured naming the loop", m.State, m.Reason)
	}
	noBase := prewindowRun(10, hundred, timesBase(10), []float64{40}, 40)
	noBase.Prewindow.Base = nil
	if got := prewindowMeasures(noBase); len(got) != 0 {
		t.Errorf("a run at multiple 10 with no base is judged by %d lines, want none", len(got))
	}
	if got := prewindowMeasures(reportBackground{Start: noBase.Start}); len(got) != 0 {
		t.Errorf("a run with no pre-window phase is judged by %d lines, want none", len(got))
	}
	own := prewindowRun(1, hundred, timesBase(1), []float64{40}, 40)
	own.Start.Prewindow, own.Prewindow.Base = own.Prewindow.Base.Prewindow, nil
	got = verdicts(own)
	if s := stateOf(got, "background.embedding queue.start_deviation"); s != measurePass {
		t.Errorf("a run at multiple 1, its own base, judges the embedding queue's start %s, want pass", s)
	}
	if _, has := got["background.pods.latest_stop_apart"]; has {
		t.Error("a run at multiple 1, its own base, compares its stops with its own")
	}
}

// c-copy-background holds each loop's start to 9 to 11 times its base at multiple 10, both ends
// in: at a base of 20, a start of 180 or 220 passes every start line, and one of 179 or 221 fails
// the start of each loop that side gates, by its name, the compaction sweep's at 179 alone. A line
// that passes holds a value no greater than its limit, and one that fails a greater one.
func TestThePrewindowStartBandHoldsBothOfItsEnds(t *testing.T) {
	t.Parallel()
	twenty := func(backgroundLoopDef) int64 { return 20 }
	var all, upper []string
	for _, def := range judgedLoops() {
		all = append(all, startID(def))
		if def.lowerOnly == "" {
			upper = append(upper, startID(def))
		}
	}
	for _, c := range []struct {
		start int64
		fails []string
	}{{180, nil}, {220, nil}, {179, all}, {221, upper}} {
		measures := prewindowMeasures(prewindowRun(10, twenty, func(backgroundLoopDef, int64) int64 { return c.start }, []float64{40}, 40))
		code, ids := reportExit(measures)
		want := exitFailed
		if len(c.fails) == 0 {
			want = exitAllPass
		}
		if code != want || !slices.Equal(slices.Sorted(slices.Values(ids)), slices.Sorted(slices.Values(c.fails))) {
			t.Errorf("a start of %d at multiple 10 over a base of 20 exits %d naming %v, want %d naming %v", c.start, code, ids, want, c.fails)
		}
		for _, m := range measures {
			if !slices.Contains(all, m.ID) || m.Comparison != compareAtMost {
				continue
			}
			if over := *m.Value > *m.Limit; over != (m.State == measureFail) {
				t.Errorf("a start of %d judges %s %s with value %g and limit %g", c.start, m.ID, m.State, *m.Value, *m.Limit)
			}
		}
	}
}

// Each stop is judged as the time between two instants, the pod's gone_at and the phase's last
// write: a pod gone exactly 120 s after the last write is within the compaction tail and one a
// nanosecond later is past it, and the two runs' latest stops exactly 60 s apart are within a
// minute, though their seconds, subtracted as floats, come to more.
func TestThePhasesStopsAreJudgedAsDurations(t *testing.T) {
	t.Parallel()
	const podStop, apart = "background.pod.dispatch-a.stop_after_last_write", "background.pods.latest_stop_apart"
	for _, c := range []struct {
		this, base time.Duration
		id         string
		want       measureState
	}{
		{120 * time.Second, 100 * time.Second, podStop, measurePass},
		{120*time.Second + time.Nanosecond, 100 * time.Second, podStop, measureFail},
		{64036666264, 4036666264, apart, measurePass},
		{64036666265, 4036666264, apart, measureFail},
	} {
		bg := prewindowRun(10, hundred, timesBase(10), []float64{40}, 40)
		p, b := bg.Prewindow, bg.Prewindow.Base.Prewindow
		p.Pods[0].GoneAt, p.Pods[0].SecondsAfterLastWrite = p.LastWrite.Add(c.this), c.this.Seconds()
		b.Pods[0].GoneAt, b.Pods[0].SecondsAfterLastWrite = b.LastWrite.Add(c.base), c.base.Seconds()
		got := measureState("missing")
		for _, m := range prewindowMeasures(bg) {
			if m.ID == c.id {
				got = m.State
			}
		}
		if got != c.want {
			t.Errorf("a stop %s after the last write, the base's %s after its, judges %s %s, want %s", c.this, c.base, c.id, got, c.want)
		}
	}
}

// The phase is judged on the rooms the open-documents drive held as step 4 stopped the api and
// rooms pods: every room it held still connected passes, and a room short or none fails. A phase
// whose step holds no report of the drive leaves the line unmeasured naming the file, and a run
// that declares the phase and holds no such file leaves the part unwritten.
func TestThePhaseIsJudgedOnTheRoomsItHeldAtTheStop(t *testing.T) {
	t.Parallel()
	const id = "background.rooms.held_at_stop"
	for _, c := range []struct {
		name     string
		atStop   int
		noReport bool
		want     measureState
	}{
		{"every room held", 4, false, measurePass},
		{"a room closed before the stop", 3, false, measureFail},
		{"the drive lost before the stop", 0, false, measureFail},
		{"no report of the drive", 0, true, measureUnmeasured},
	} {
		bg := prewindowRun(10, hundred, timesBase(10), []float64{40}, 40)
		if c.noReport {
			bg.Prewindow.Rooms = nil
		} else {
			bg.Prewindow.Rooms.RoomsAtStop = c.atStop
		}
		measures := prewindowMeasures(bg)
		var judged *measure
		for _, m := range measures {
			if m.ID == id {
				judged = &m
			}
		}
		switch {
		case judged == nil:
			t.Errorf("%s: the phase is judged by no %s line", c.name, id)
			continue
		case judged.State != c.want || !judged.Gated:
			t.Errorf("%s: %s is %s (gated %t, %q), want %s and gated", c.name, id, judged.State, judged.Gated, judged.Reason, c.want)
		case c.noReport && !strings.Contains(judged.Reason, prewindowRoomsFile):
			t.Errorf("%s: %s is unmeasured for %q, which does not name %s", c.name, id, judged.Reason, prewindowRoomsFile)
		}
		if code, ids := reportExit(measures); (code == exitAllPass) != (c.want == measurePass) {
			t.Errorf("%s: the phase exits %d naming %v", c.name, code, ids)
		}
	}

	step := t.TempDir()
	writeJudgeStepJSON(t, step, prewindowFile, prewindowRecord{Multiple: 10})
	if got := unwrittenFiles(step, partPhase); !slices.Equal(got, []string{prewindowRoomsFile}) {
		t.Errorf("a step that holds phase.json alone leaves the phase's %v unwritten, want %s", got, prewindowRoomsFile)
	}
}

// A loop the run's CI lane mode stops, which the base and the start both hold inactive with no
// owed work, has no line, and the run passes; a base and a start counted in different modes leave
// that loop's lines unmeasured, naming the side that holds it inactive and why.
func TestThePrewindowJudgeLeavesOutALoopItsCILaneModeStops(t *testing.T) {
	t.Parallel()
	const why = "the CI lane serves event evidence"
	stop := func(f *backgroundFile, loop string) {
		for i := range f.Loops {
			if f.Loops[i].Loop == loop {
				f.Loops[i].Owed, f.Loops[i].Inactive = 0, why
			}
		}
	}
	serving := prewindowRun(10, hundred, timesBase(10), []float64{40}, 40)
	stop(serving.Prewindow.Base, "CI verify")
	stop(serving.Start, "CI verify")
	judged := prewindowMeasures(serving)
	for _, m := range judged {
		if strings.HasPrefix(m.ID, "background.CI verify.") {
			t.Errorf("a run whose base and start both hold CI verify inactive judges it by %s (%s)", m.ID, m.State)
		}
	}
	if code, ids := reportExit(judged); code != exitAllPass {
		t.Errorf("a run whose base and start both hold CI verify inactive exits %d naming %v, want a pass", code, ids)
	}
	for _, side := range []string{"base", "start"} {
		mixed := prewindowRun(10, hundred, timesBase(10), []float64{40}, 40)
		if side == "base" {
			stop(mixed.Prewindow.Base, "CI intake")
		} else {
			stop(mixed.Start, "CI intake")
		}
		got := map[string]measure{}
		for _, m := range prewindowMeasures(mixed) {
			got[m.ID] = m
		}
		for _, id := range []string{"background.CI intake.base", "background.CI intake.start_deviation"} {
			if m := got[id]; m.State != measureUnmeasured || !strings.Contains(m.Reason, "inactive") || !strings.Contains(m.Reason, why) {
				t.Errorf("a run whose %s alone holds the CI intake inactive judges %s %s (%q), want it unmeasured naming the mode", side, id, m.State, m.Reason)
			}
		}
	}
}

// A loop the base or the start file holds unmeasured leaves its lines unmeasured, naming the file
// and the reason it holds; a loop a file holds no row of leaves them unmeasured saying so.
func TestThePrewindowJudgeNamesWhyAFileHoldsALoopUnmeasured(t *testing.T) {
	t.Parallel()
	const why = "the copy's NATS holds no consumer dispatch-ci-notifications of ENVOY_NOTIFICATIONS, which the loop reads in the copy's CI lane mode, so what it owes there cannot be counted"
	reasons := func(bg reportBackground) (base, start string) {
		for _, m := range prewindowMeasures(bg) {
			switch {
			case m.ID == "background.CI intake.base" && m.State == measureUnmeasured:
				base = m.Reason
			case m.ID == "background.CI intake.start_deviation" && m.State == measureUnmeasured:
				start = m.Reason
			}
		}
		return base, start
	}
	unmeasure := func(f *backgroundFile) {
		l := loopOf(f, "CI intake")
		l.Owed, l.Unmeasured = 0, why
	}
	inBase := prewindowRun(10, hundred, timesBase(10), []float64{40}, 40)
	unmeasure(inBase.Prewindow.Base)
	if base, start := reasons(inBase); base != "the base file holds CI intake unmeasured: "+why || start != base {
		t.Errorf("a base file holding the CI intake unmeasured judges it unmeasured for %q and its start for %q, want both to name the base file and its reason", base, start)
	}
	if code, _ := reportExit(prewindowMeasures(inBase)); code == exitAllPass {
		t.Error("a base file holding the CI intake unmeasured passes")
	}
	inStart := prewindowRun(10, hundred, timesBase(10), []float64{40}, 40)
	unmeasure(inStart.Start)
	if base, start := reasons(inStart); base != "" || start != "the start file holds CI intake unmeasured: "+why {
		t.Errorf("a start file holding the CI intake unmeasured judges its base unmeasured for %q and its start for %q, want the base judged and the start naming the start file and its reason", base, start)
	}
	noRow := prewindowRun(10, hundred, timesBase(10), []float64{40}, 40)
	noRow.Prewindow.Base.Loops = slices.DeleteFunc(noRow.Prewindow.Base.Loops, func(l backgroundLoop) bool { return l.Loop == "CI intake" })
	if base, _ := reasons(noRow); base != "the base holds no count of CI intake" {
		t.Errorf("a base file with no row of the CI intake judges it unmeasured for %q, want it to say the base holds no count", base)
	}
}

func phaseStarts(judged []backgroundLoopDef) []string {
	var ids []string
	for _, def := range judged {
		if def.class == classPhase {
			ids = append(ids, startID(def))
		}
	}
	return ids
}
