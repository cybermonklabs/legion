package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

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

func phaseLineReported(id string) bool {
	return strings.HasPrefix(id, "background.pod.") || strings.HasPrefix(id, "background.pods.") ||
		id == measurePrewindowRoomsAtStop || strings.HasPrefix(id, "background.compaction sweep.")
}

func gatedOnly(ids []string) []string {
	return slices.DeleteFunc(slices.Clone(ids), phaseLineReported)
}

func TestThePrewindowPhaseIsJudgedByEachLoopAndPod(t *testing.T) {
	t.Parallel()
	if tail, err := serverDuration("internal/dispatch/docs.compactTail"); err != nil || tail != prewindowCompactionTail {
		t.Fatalf("the judge holds each pod's stop to %s, and the server's compactTail is %s (%v)", prewindowCompactionTail, tail, err)
	}
	judged := judgedLoops()
	if len(judged) == 0 || !slices.ContainsFunc(judged, func(def backgroundLoopDef) bool { return def.lowerOnly != "" }) {
		t.Fatalf("backgroundLoops holds %d loops whose start is judged, none of them judged on its lower side alone", len(judged))
	}
	verdicts := func(bg reportBackground) map[string]measure {
		out := map[string]measure{}
		for _, m := range prewindowMeasures(bg) {
			if _, twice := out[m.ID]; twice {
				t.Errorf("two measures are named %s", m.ID)
			}
			if m.Gated == phaseLineReported(m.ID) {
				t.Errorf("%s is gated %t, want %t", m.ID, m.Gated, !phaseLineReported(m.ID))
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
		if def.class == classUngated || def.class == classRecorded || def.class == classOut {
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
	if !slices.Equal(unbased, []string{"search index compaction", "search index write-out", "version words", "settlement resumption"}) {
		t.Errorf("the covered loops %q have no base line; c-copy-background holds every covered loop to its base but those that are only recorded and those whose ratio is not gated", unbased)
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
			[]string{"background.pod.dispatch-b.stop_after_last_write", "background.pod.dispatch-b.stop_after_cutoff_write"}},
		{"runs whose latest stops are more than a minute apart", prewindowRun(10, hundred, timesBase(10), []float64{40, 75}, 10),
			[]string{"background.pods.latest_stop_apart", "background.pods.latest_stop_apart_cutoff"}},
	} {
		got := verdicts(c.bg)
		code, ids := reportExit(prewindowMeasures(c.bg))
		named, want := gatedOnly(c.fails), exitFailed
		if len(named) == 0 {
			want = exitAllPass
		}
		if code != want || !slices.Equal(slices.Sorted(slices.Values(ids)), slices.Sorted(slices.Values(named))) {
			t.Errorf("%s exits %d naming %v, want %d naming %v", c.name, code, ids, want, named)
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
	for _, id := range []string{"background.pod.dispatch-a.stop_after_last_write", measurePrewindowRoomsAtStop} {
		if m := verdicts(noBase)[id]; m.State != measurePass || m.Gated {
			t.Errorf("a run at multiple 10 with no base judges %s %s, gated %t; want a reported pass", id, m.State, m.Gated)
		}
	}
	for _, id := range []string{"background.embedding queue.base", "background.embedding queue.start_deviation", measurePrewindowLatestApart} {
		if m := verdicts(noBase)[id]; m.State != measureUnmeasured || m.Gated == phaseLineReported(id) || !strings.Contains(m.Reason, backgroundBaseFile) {
			t.Errorf("a run at multiple 10 with no base judges %s %s, gated %t (%q); want unmeasured naming %s", id, m.State, m.Gated, m.Reason, backgroundBaseFile)
		}
	}
	if code, ids := reportExit(prewindowMeasures(noBase)); code == exitAllPass {
		t.Errorf("a run at multiple 10 with no base exits %d naming %v, want an incomplete judgment", code, ids)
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
	noStop := prewindowRun(10, hundred, timesBase(10), nil, 40)
	noStop.Prewindow.Cutoff, noStop.Prewindow.Rooms = time.Time{}, nil
	for id := range verdicts(noStop) {
		if strings.HasPrefix(id, "background.pod.") || strings.HasPrefix(id, "background.pods.") || id == measurePrewindowRoomsAtStop {
			t.Errorf("a phase.json with no cutoff and no pod, a phase that ran no step 4, is judged by %s", id)
		}
	}
	if code, ids := reportExit(prewindowMeasures(noStop)); code != exitAllPass {
		t.Errorf("a phase that ran no step 4, each loop at ten times its base, exits %d naming %v, want a pass", code, ids)
	}
}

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
		named, want := gatedOnly(c.fails), exitFailed
		if len(named) == 0 {
			want = exitAllPass
		}
		if code != want || !slices.Equal(slices.Sorted(slices.Values(ids)), slices.Sorted(slices.Values(named))) {
			t.Errorf("a start of %d at multiple 10 over a base of 20 exits %d naming %v, want %d naming %v", c.start, code, ids, want, named)
		}
		for _, id := range c.fails {
			if m := measureByID(t, measures, id); m.State != measureFail {
				t.Errorf("a start of %d judges %s %s, want fail", c.start, id, m.State)
			}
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
		p.Pods[0].GoneAt, p.Pods[0].LastPresentAt = p.LastWrite.Add(c.this), p.LastWrite.Add(c.this)
		b.Pods[0].GoneAt, b.Pods[0].LastPresentAt = b.LastWrite.Add(c.base), b.LastWrite.Add(c.base)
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
		case judged.State != c.want || judged.Gated:
			t.Errorf("%s: %s is %s (gated %t, %q), want %s, reported", c.name, id, judged.State, judged.Gated, judged.Reason, c.want)
		case c.noReport && !strings.Contains(judged.Reason, prewindowRoomsFile):
			t.Errorf("%s: %s is unmeasured for %q, which does not name %s", c.name, id, judged.Reason, prewindowRoomsFile)
		}
		if _, ids := reportExit(measures); slices.Contains(ids, id) {
			t.Errorf("%s: the exit names %v, among them the reported %s", c.name, ids, id)
		}
	}

	stopped := time.Date(2026, 12, 20, 10, 10, 20, 0, time.UTC)
	for _, c := range []struct {
		name    string
		rec     prewindowRecord
		stopRan bool
	}{
		{"no cutoff and no pod", prewindowRecord{Multiple: 10, Duration: "10m"}, false},
		{"a cutoff and a pod", prewindowRecord{Multiple: 10, Duration: "10m", Cutoff: stopped, Pods: []prewindowPod{{Pod: "dispatch-a", UID: "uid-a",
			Deployment: "dispatch", ScaledAt: stopped, LastPresentAt: stopped.Add(20 * time.Second), GoneAt: stopped.Add(20 * time.Second)}}}, true},
	} {
		step := judgeInputFixture(t)
		writeJudgeStepJSON(t, step, summaryFileName, summary{Parts: []string{partPhase}})
		writeJudgeStepJSON(t, step, prewindowFile, c.rec)
		for name, phase := range map[string]string{backgroundBeforeFile: backgroundPhaseBefore, backgroundDrainFile: backgroundPhaseDrain, backgroundHeldFile: backgroundPhaseHeld} {
			writeJudgeStepJSON(t, step, name, backgroundFile{Phase: phase, Multiple: 10})
		}
		writes := filepath.Join(step, prewindowWritesDir)
		if err := os.MkdirAll(writes, 0o755); err != nil {
			t.Fatal(err)
		}
		writeJudgeStepJSON(t, writes, "meta.json", metaFile{Step: "phase", WindowStart: stopped.Add(-10 * time.Minute), WindowEnd: stopped})
		writeJudgeStepJSON(t, writes, summaryFileName, summary{Requests: requestsSummary{LastSent: &stopped}})
		readAssembledInput(t, step)
		in, _, err := readJudgeInput(step)
		if err != nil {
			t.Fatal(err)
		}
		var ids []string
		var part measure
		for _, m := range runJudgeMeasures(in) {
			if m.ID == "part.phase" || strings.HasPrefix(m.ID, "background.pod") || m.ID == measurePrewindowRoomsAtStop {
				ids = append(ids, m.ID)
			}
			if m.ID == "part.phase" {
				part = m
			}
		}
		switch {
		case !c.stopRan && len(ids) > 0:
			t.Errorf("a step whose phase.json holds %s, with no %s, is judged by %v, want neither part.phase nor a stop or room line", c.name, prewindowRoomsFile, ids)
		case c.stopRan && (!part.Gated || part.State != measureUnmeasured || !strings.Contains(part.Reason, prewindowRoomsFile)):
			t.Errorf("a step whose phase.json holds %s, with no %s, judges part.phase %+v, want it gated, unmeasured and naming %s", c.name, prewindowRoomsFile, part, prewindowRoomsFile)
		}
	}
}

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

func TestH26PrewindowWithoutBaseKeepsItsOwnStopAndRoomLines(t *testing.T) {
	t.Parallel()
	bg := prewindowRun(10, hundred, timesBase(10), []float64{40}, 40)
	bg.Prewindow.Base = nil
	bg.Prewindow.Rooms.RoomsAtStop = 0
	bg.Prewindow.Pods[0].GoneAt = bg.Prewindow.LastWrite.Add(120*time.Second + time.Nanosecond)
	bg.Prewindow.Pods[0].LastPresentAt = bg.Prewindow.Pods[0].GoneAt
	measures := prewindowMeasures(bg)
	for _, id := range []string{"background.rooms.held_at_stop", "background.pod.dispatch-a.stop_after_last_write"} {
		found := false
		for _, m := range measures {
			if m.ID != id {
				continue
			}
			found = true
			if m.State != measureFail || m.Gated {
				t.Errorf("without a base, %s is %s (gated %t), want a reported fail", id, m.State, m.Gated)
			}
		}
		if !found {
			t.Errorf("without a base, missing %s line; generated %d measures", id, len(measures))
		}
	}
	if _, ids := reportExit(measures); slices.ContainsFunc(ids, phaseLineReported) {
		t.Errorf("without a base, zero rooms and stop 120s+1ns: the exit names %v, a reported line among them", ids)
	}
}

func TestThePrewindowWithoutBaseReportsMissingStopAndRoomEvidence(t *testing.T) {
	t.Parallel()
	bg := prewindowRun(10, hundred, timesBase(10), nil, 40)
	bg.Prewindow.Base, bg.Prewindow.Rooms = nil, nil
	measures := prewindowMeasures(bg)
	for _, id := range []string{measurePrewindowPodStops, measurePrewindowRoomsAtStop} {
		found := false
		for _, m := range measures {
			if m.ID == id {
				found = true
				if m.State != measureUnmeasured || m.Gated || m.Reason == "" {
					t.Errorf("%s = %s, gated %t (%q); want reported unmeasured with its reason", id, m.State, m.Gated, m.Reason)
				}
			}
		}
		if !found {
			t.Errorf("phase without a base omits %s", id)
		}
	}
	if code, ids := reportExit(measures); code == exitAllPass {
		t.Errorf("phase with no base, stop or rooms exits %d naming %v, want an incomplete judgment", code, ids)
	}
}

func TestThePhaseRequiresBothActualAndCutoffStopClocks(t *testing.T) {
	t.Parallel()
	bg := prewindowRun(10, hundred, timesBase(10), []float64{90}, 40)
	base := bg.Prewindow.Base.Prewindow
	base.StopClocks.Actual = phaseClockOrigin{Earliest: base.LastWrite.Add(20 * time.Second), Latest: base.LastWrite.Add(20 * time.Second)}
	base.StopClocks.ByUID["base-uid"] = phasePodOrigins{Actual: base.StopClocks.Actual, Cutoff: base.StopClocks.Cutoff}
	measures := prewindowMeasures(bg)
	states := map[string]measureState{}
	for _, m := range measures {
		states[m.ID] = m.State
	}
	if states[measurePrewindowLatestApart] != measureFail || states[measurePrewindowLatestApartCutoff] != measurePass {
		t.Errorf("paired clocks = %v, want actual 90s versus 20s fail and cutoff 90s versus 40s pass", states)
	}
	if _, ids := reportExit(measures); slices.ContainsFunc(ids, phaseLineReported) {
		t.Errorf("cutoff-only counterexample: the exit names %v, a reported line among them", ids)
	}
}

func TestThePhaseStopClocksUseWorstCaseTimingBounds(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name   string
		origin phaseClockOrigin
		want   measureState
	}{
		{"exact bound", phaseClockOrigin{}, measurePass},
		{"uncertainty crosses bound", phaseClockOrigin{Earliest: time.Date(2026, 12, 20, 10, 9, 59, 999999999, time.UTC)}, measureUnmeasured},
		{"unknown possible last send", phaseClockOrigin{Unknown: []string{"room update has no receipt"}}, measureUnmeasured},
	} {
		t.Run(c.name, func(t *testing.T) {
			bg := prewindowRun(10, hundred, timesBase(10), []float64{120}, 100)
			origin := bg.Prewindow.StopClocks.Actual
			if !c.origin.Earliest.IsZero() {
				origin.Earliest = c.origin.Earliest
			}
			origin.Unknown = c.origin.Unknown
			bg.Prewindow.StopClocks.Actual = origin
			bg.Prewindow.StopClocks.ByUID["uid-a"] = phasePodOrigins{Actual: origin, Cutoff: bg.Prewindow.StopClocks.Cutoff}
			for _, m := range prewindowMeasures(bg) {
				if m.ID == "background.pod.dispatch-a.stop_after_last_write" && (m.State != c.want || m.Gated) {
					t.Errorf("actual clock = %s, gated %t (%s), want %s, reported", m.State, m.Gated, m.Reason, c.want)
				}
			}
		})
	}
}

func TestThePairedPhaseClocksUseChronologicallyLatestStopsAndBothEndpoints(t *testing.T) {
	t.Parallel()
	bg := prewindowRun(10, hundred, timesBase(10), []float64{40, 90}, 30)
	bg.Prewindow.StopClocks.Actual.Latest = bg.Prewindow.LastWrite.Add(time.Nanosecond)
	bg.Prewindow.StopClocks.ByUID["uid-b"] = phasePodOrigins{Actual: bg.Prewindow.StopClocks.Actual, Cutoff: bg.Prewindow.StopClocks.Cutoff}
	measures := prewindowMeasures(bg)
	for _, m := range measures {
		if m.ID == measurePrewindowLatestApart && m.State != measurePass {
			t.Errorf("latest stop at 90s versus 30s = %s, want pass at the 60s bound", m.State)
		}
	}
	bg.Prewindow.StopClocks.Actual.Earliest = bg.Prewindow.LastWrite.Add(-time.Nanosecond)
	bg.Prewindow.StopClocks.ByUID["uid-b"] = phasePodOrigins{Actual: bg.Prewindow.StopClocks.Actual, Cutoff: bg.Prewindow.StopClocks.Cutoff}
	bg.Prewindow.StopClocks.ByUID["uid-a"] = bg.Prewindow.StopClocks.ByUID["uid-b"]
	for _, m := range prewindowMeasures(bg) {
		if m.ID == measurePrewindowLatestApart && m.State != measureUnmeasured {
			t.Errorf("paired delay uncertainty crossing 60s = %s, want unmeasured", m.State)
		}
	}
}

func TestThePhaseRequiresEveryCapturedOldPodStop(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name  string
		spoil func(*reportPrewindow)
	}{
		{"missing UID", func(p *reportPrewindow) { p.Pods[0].UID = "" }},
		{"missing stop", func(p *reportPrewindow) { p.Pods[0].GoneAt = time.Time{} }},
		{"missing scale", func(p *reportPrewindow) { p.Pods[0].ScaledAt = time.Time{} }},
		{"repeated UID", func(p *reportPrewindow) { p.Pods[1].UID = p.Pods[0].UID }},
	} {
		t.Run(c.name, func(t *testing.T) {
			bg := prewindowRun(10, hundred, timesBase(10), []float64{40, 60}, 50)
			c.spoil(bg.Prewindow)
			measures := prewindowMeasures(bg)
			if _, ids := reportExit(measures); slices.ContainsFunc(ids, phaseLineReported) {
				t.Errorf("%s: the exit names %v, a reported line among them", c.name, ids)
			}
			for _, m := range measures {
				if strings.HasPrefix(m.ID, "background.pod.") && m.State == measurePass {
					t.Errorf("incomplete old-pod inventory permits %s to pass", m.ID)
				}
			}
		})
	}
}

func TestThePhaseNeverJudgesFromItsInformationalLastSent(t *testing.T) {
	t.Parallel()
	bg := prewindowRun(10, hundred, timesBase(10), []float64{40}, 40)
	bg.Prewindow.LastWrite = bg.Prewindow.LastWrite.Add(time.Hour)
	bg.Prewindow.StopClocks = phaseClockOrigins{}
	for _, m := range prewindowMeasures(bg) {
		if (strings.HasPrefix(m.ID, "background.pod.") || m.ID == measurePrewindowLatestApart || m.ID == measurePrewindowLatestApartCutoff) && m.State != measureUnmeasured {
			t.Errorf("legacy last_sent permits %s to be %s, want unmeasured", m.ID, m.State)
		}
	}
	if _, ids := reportExit(prewindowMeasures(bg)); slices.ContainsFunc(ids, phaseLineReported) {
		t.Errorf("missing receipt clocks: the exit names %v, a reported line among them", ids)
	}
}

func TestThePhaseCutoffClockCannotBorrowALaterActualSend(t *testing.T) {
	t.Parallel()
	bg := prewindowRun(10, hundred, timesBase(10), []float64{130}, 100)
	bg.Prewindow.StopClocks.Actual = phaseClockOrigin{
		Earliest: bg.Prewindow.LastWrite.Add(20 * time.Second),
		Latest:   bg.Prewindow.LastWrite.Add(20 * time.Second),
	}
	bg.Prewindow.StopClocks.ByUID["uid-a"] = phasePodOrigins{Actual: bg.Prewindow.StopClocks.Actual, Cutoff: bg.Prewindow.StopClocks.Cutoff}
	states := map[string]measureState{}
	for _, m := range prewindowMeasures(bg) {
		states[m.ID] = m.State
	}
	if states["background.pod.dispatch-a.stop_after_last_write"] != measurePass || states["background.pod.dispatch-a.stop_after_cutoff_write"] != measureFail {
		t.Errorf("per-pod clocks = %v, want actual 110s pass and frozen cutoff 130s fail", states)
	}
}

func TestThePhaseCoordinatorQuantumWidensBothStopBounds(t *testing.T) {
	t.Parallel()
	bg := prewindowRun(10, hundred, timesBase(10), []float64{120}, 100)
	bg.Prewindow.StopClocks.QuantumNS = int64(time.Second)
	for _, m := range prewindowMeasures(bg) {
		if strings.HasPrefix(m.ID, "background.pod.dispatch-a.") && (m.State != measureUnmeasured || m.Gated) {
			t.Errorf("a stop floor at the 120 s bound with a 1 s coordinator quantum judges %s %s, want reported unmeasured", m.ID, m.State)
		}
	}
	bg.Prewindow.Pods[0].GoneAt = bg.Prewindow.LastWrite.Add(119 * time.Second)
	bg.Prewindow.Pods[0].LastPresentAt = bg.Prewindow.Pods[0].GoneAt
	for _, m := range prewindowMeasures(bg) {
		if strings.HasPrefix(m.ID, "background.pod.dispatch-a.") && m.State != measurePass {
			t.Errorf("a stop floor at 119 s with a 1 s coordinator quantum judges %s %s, want pass", m.ID, m.State)
		}
	}
	bg.Prewindow.Pods[0].GoneAt = bg.Prewindow.LastWrite.Add(121 * time.Second)
	bg.Prewindow.Pods[0].LastPresentAt = bg.Prewindow.Pods[0].GoneAt
	for _, m := range prewindowMeasures(bg) {
		if strings.HasPrefix(m.ID, "background.pod.dispatch-a.") && m.State != measureFail {
			t.Errorf("a stop floor at 121 s with a 1 s coordinator quantum judges %s %s, want fail", m.ID, m.State)
		}
	}
}

func TestThePairedPhaseClocksUseEachRunsOwnQuantum(t *testing.T) {
	t.Parallel()
	bg := prewindowRun(10, hundred, timesBase(10), []float64{90}, 30)
	bg.Prewindow.StopClocks.QuantumNS = int64(time.Second)
	for _, id := range []string{measurePrewindowLatestApart, measurePrewindowLatestApartCutoff} {
		for _, m := range prewindowMeasures(bg) {
			if m.ID == id && m.State != measureUnmeasured {
				t.Errorf("a 60 s apart pair whose run has a 1 s quantum judges %s %s, want unmeasured", id, m.State)
			}
		}
	}
}

func TestThePhaseUsesEachUIDsOwnClockOrigins(t *testing.T) {
	t.Parallel()
	bg := prewindowRun(10, hundred, timesBase(10), []float64{100, 130}, 100)
	bg.Prewindow.StopClocks.Actual = phaseClockOrigin{Earliest: bg.Prewindow.LastWrite.Add(20 * time.Second), Latest: bg.Prewindow.LastWrite.Add(20 * time.Second)}
	bg.Prewindow.StopClocks.Cutoff = bg.Prewindow.StopClocks.Actual
	bg.Prewindow.StopClocks.ByUID["uid-a"] = phasePodOrigins{Actual: bg.Prewindow.StopClocks.Actual, Cutoff: bg.Prewindow.StopClocks.Actual}
	states := map[string]measureState{}
	for _, m := range prewindowMeasures(bg) {
		states[m.ID] = m.State
	}
	for _, id := range []string{"background.pod.dispatch-b.stop_after_last_write", "background.pod.dispatch-b.stop_after_cutoff_write"} {
		if states[id] != measureFail {
			t.Errorf("%s = %s, want fail at UID b's 130 s, not pass from UID a's +20 s send", id, states[id])
		}
	}
	delete(bg.Prewindow.StopClocks.ByUID, "uid-b")
	for _, m := range prewindowMeasures(bg) {
		if strings.HasPrefix(m.ID, "background.pod.dispatch-b.") && m.State != measureUnmeasured {
			t.Errorf("no origin for UID b permits %s to be %s", m.ID, m.State)
		}
	}
}

func TestThePairedPhaseClocksUseTheRunsQualifiedOrigin(t *testing.T) {
	t.Parallel()
	bg := prewindowRun(10, hundred, timesBase(10), []float64{40, 90}, 20)
	origin := phaseClockOrigin{Earliest: bg.Prewindow.LastWrite.Add(30 * time.Second), Latest: bg.Prewindow.LastWrite.Add(30 * time.Second)}
	bg.Prewindow.StopClocks.ByUID["uid-a"] = phasePodOrigins{Actual: origin, Cutoff: origin}
	for _, m := range prewindowMeasures(bg) {
		if (m.ID == measurePrewindowLatestApart || m.ID == measurePrewindowLatestApartCutoff) && m.State != measurePass {
			t.Errorf("%s = %s, want run-origin 60s versus base 20s pass", m.ID, m.State)
		}
	}
}
