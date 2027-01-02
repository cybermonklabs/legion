package main

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestARunSetAsideIsNeitherAPassNorAFailure(t *testing.T) {
	t.Parallel()
	const why = "2 seconds of the window sent over twice their schedule"
	judged := func(aside *setAsideSummary, lines ...string) (judgedStep, string, int, string) {
		dir := stepWithPodLines(t, map[string][]string{"final-metrics-pod.log": lines})
		sum := readTestJSON[summary](t, filepath.Join(dir, summaryFileName))
		sum.SetAside = aside
		writeJudgeStepJSON(t, dir, summaryFileName, sum)
		readAssembledInput(t, dir)
		rep, md, _ := judgeStep(t, dir)
		var stdout, stderr bytes.Buffer
		code, _ := runLoadgen([]string{"judge", "-step", dir}, &stdout, &stderr)
		return rep, md, code, stderr.String()
	}
	passed := func(rep judgedStep) (gated int) {
		for _, m := range rep.Measures {
			if m.Gated && m.State == measurePass {
				gated++
			}
		}
		return gated
	}
	failing := noAddressLine(winStart.Add(time.Minute), "/api/v1/dropped", "x")

	rep, md, code, _ := judged(nil, failing)
	if code != exitFailed || passed(rep) == 0 || rep.Run.SetAside != nil || strings.Contains(md, "set aside") {
		t.Fatalf("the same run not set aside exits %d with %d gated passes and %+v, want a failed run with passes and no word of it, or this test shows nothing", code, passed(rep), rep.Run.SetAside)
	}
	rep, md, code, said := judged(&setAsideSummary{Why: why}, failing)
	if code != exitUnmeasured || !strings.Contains(said, "the run is SET ASIDE, neither a pass nor a failure: "+why) {
		t.Errorf("the judge exits %d and says %q, want %d and that the run is set aside, with the reason", code, said, exitUnmeasured)
	}
	if n := passed(rep); n != 0 {
		t.Errorf("%d gated lines of a run that is set aside read as a pass", n)
	}
	if m := measureByID(t, rep.Measures, "family.issue-read.read.p95"); m.State != "set aside" || m.Value == nil || !strings.HasPrefix(m.Reason, setAsideLine) {
		t.Errorf("a line that met its limit is %+v, want its value with the state set aside", m)
	}
	if m := measureByID(t, rep.Measures, measureLoadWithoutRoute); m.State != measureFail {
		t.Errorf("a line that failed is %+v, want it failed still", m)
	}
	if rep.Run.SetAside == nil || rep.Run.SetAside.Why != why {
		t.Errorf("report.json holds set_aside %+v, want the reason", rep.Run.SetAside)
	}
	if first := "# Load test report\n\n**The run is set aside: it is neither a pass nor a failure.** The load program's reason (summary.json `set_aside`): " + why + ". "; !strings.HasPrefix(md, first) {
		t.Errorf("the report does not begin with\n%s\nit is\n%s", first, md)
	}
}

func TestALighterRoutesPassIsSetAsideToo(t *testing.T) {
	t.Parallel()
	measures := withSetAside([]measure{{ID: "lighter", Gated: true, State: measureLighter}, {ID: "unmeasured", Gated: true, State: measureUnmeasured}, {ID: "reported", State: measurePass}}, &setAsideSummary{})
	for i, want := range []measureState{measureSetAside, measureUnmeasured, measurePass} {
		if measures[i].State != want {
			t.Errorf("the line %s is %q, want %q", measures[i].ID, measures[i].State, want)
		}
	}
}
