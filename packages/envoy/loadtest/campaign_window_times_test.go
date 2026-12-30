package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

func TestCampaignPostsTheWindowsQuestionWithItsStepsAtOneAndTenTimes(t *testing.T) {
	t.Parallel()
	tenTimes := []campaignStep{{Step: "restore", StartedAt: "2026-12-10T06:00:00Z", EndedAt: "2026-12-10T14:00:00Z"},
		{Step: "graph_build", StartedAt: "2026-12-10T14:00:00Z", EndedAt: "2026-12-11T02:00:00Z"}}
	b, err := json.Marshal(map[string]any{"steps": tenTimes})
	path := filepath.Join(t.TempDir(), "ten-times-prepare.json")
	if err == nil {
		err = os.WriteFile(path, b, 0o644)
	}
	if err != nil {
		t.Fatal(err)
	}
	c := testHeldCampaign(t, func(c *testCampaign) { c.start = append(c.start, "-ten-times-steps", path) })
	if err := c.run("-state", c.state, "-resume", "-held-ruling", "large-48=window:dispatch://example/comment/1"); !testInputTaken(err) {
		t.Fatalf("the held shape's window sent to the window's ruling ended with %v; it printed:\n%s", err, &c.out)
	}
	st := c.stateNow()
	if len(st.WindowQuestions) != 1 {
		t.Fatalf("the campaign posted the questions %+v for the window's ruling, want one", st.WindowQuestions)
	}
	if q := st.WindowQuestions[0]; q.Shape != "large-48" || !slices.Equal(q.DryRun, testDryRunSteps) || q.DryRunFrom != st.Config.DryRunSteps ||
		!slices.Equal(q.TenTimes, tenTimes) || q.TenTimesFrom != st.Config.TenTimesSteps {
		t.Errorf("the window's question is %+v, want large-48's with the dry run's steps %v and the ten-times steps %v from %s", q, testDryRunSteps, tenTimes, st.Config.TenTimesSteps)
	}
	for _, s := range slices.Concat(testDryRunSteps, tenTimes) {
		if !strings.Contains(c.out.String(), s.Step+" "+s.StartedAt+" to "+s.EndedAt) {
			t.Errorf("the campaign did not post the step %+v beside the window's question; it printed:\n%s", s, &c.out)
		}
	}
}

func TestCampaignSendsAHeldShapesWindowToTheWindowsRuling(t *testing.T) {
	t.Parallel()
	tc := testHeldCampaign(t, nil)
	resume := func(args ...string) error { return tc.run(append([]string{"-state", tc.state, "-resume"}, args...)...) }
	for _, refused := range []struct {
		args  []string
		names string
	}{
		{[]string{"-held-ruling", "prod-32=window:dispatch://example/comment/1"}, "prod-32"},
		{[]string{"-window-ruling", "large-48=stop:dispatch://example/comment/2"}, "large-48"},
		{[]string{"-held-ruling", "large-48=person:dispatch://example/comment/1"}, "-held-ruling"},
	} {
		if err := resume(refused.args...); err == nil || !strings.Contains(err.Error(), refused.names) {
			t.Errorf("-resume %v ended with %v, want a refusal naming %s", refused.args, err, refused.names)
		}
	}
	if st := tc.stateNow(); len(st.HeldRulings) != 0 || len(st.WindowRulings) != 0 || len(st.WindowQuestions) != 0 {
		t.Fatalf("the state keeps refused rulings %v and %v and questions %+v", st.HeldRulings, st.WindowRulings, st.WindowQuestions)
	}
	sent := "large-48=window:dispatch://example/comment/1"
	if err := resume("-held-ruling", sent); !testInputTaken(err) {
		t.Fatalf("-resume -held-ruling %s ended with %v; it printed:\n%s", sent, err, &tc.out)
	}
	st := tc.stateNow()
	prepared, err := readCampaignSteps(filepath.Join(tc.state, "dumps", strconv.Itoa(len(st.Dumps)), "copies", tableCopyPrepared, "prepare.json"))
	if err != nil {
		t.Fatal(err)
	}
	if len(st.WindowQuestions) != 1 || st.WindowQuestions[0].Shape != "large-48" || !slices.Equal(st.WindowQuestions[0].DryRun, testDryRunSteps) ||
		!slices.Equal(st.WindowQuestions[0].TenTimes, prepared) {
		t.Fatalf("the questions for the window's ruling are %+v, want large-48's with the dry run's steps %v and the prepared copy's %v", st.WindowQuestions, testDryRunSteps, prepared)
	}
	before := len(st.Dumps)
	if err := tc.run(testNextDump(tc, "")...); !testInputTaken(err) {
		t.Fatalf("a new dump offered while the window's ruling was unanswered ended with %v; it printed:\n%s", err, &tc.out)
	}
	st = tc.stateNow()
	if len(st.Dumps) != before+1 || len(st.WindowRulings) != 0 {
		t.Fatalf("the offered dump left %d dumps and window rulings %v, want dump %d with the window still unanswered",
			len(st.Dumps), st.WindowRulings, before+1)
	}
	for _, j := range st.Jobs {
		if j.Role == campaignRoleShape && j.Dump == before+1 && j.Shape == "large-48" {
			t.Errorf("the unanswered window created held shape large-48's %s run %s on dump %d", j.Kind, j.Name, j.Dump)
		}
	}
	for _, name := range tc.cluster.creates {
		if j := jobOfName(st, name); j.Role == campaignRoleShape && j.Dump == before+1 && j.Shape == "large-48" {
			t.Errorf("the unanswered window started held shape large-48's clone Job %s on dump %d", name, j.Dump)
		}
	}
	ruled := "large-48=stop:dispatch://example/comment/2"
	if err := resume("-window-ruling", ruled); !testInputTaken(err) {
		t.Fatalf("-resume -window-ruling %s ended with %v", ruled, err)
	}
	if err := resume("-window-ruling", "large-48=first:dispatch://example/comment/3"); err == nil || !strings.Contains(err.Error(), "large-48") {
		t.Errorf("a second -window-ruling on large-48's one hold sent there ended with %v, want its refusal", err)
	}
	if st := tc.stateNow(); !slices.Equal(st.HeldRulings, []string{sent}) || !slices.Equal(st.WindowRulings, []string{ruled}) {
		t.Errorf("the state keeps the rulings %v and the window's %v, want %s and %s", st.HeldRulings, st.WindowRulings, sent, ruled)
	}
}

func TestCampaignCarriesAHeldShapesWindowRulingThroughShapesReport(t *testing.T) {
	t.Parallel()
	tc := testHeldCampaign(t, nil)
	const held, window = "large-48=window:dispatch://example/comment/to-the-window", "large-48=first:dispatch://example/comment/window-first"
	for _, args := range [][]string{{"-held-ruling", held}, {"-window-ruling", window}} {
		if err := tc.run(append([]string{"-state", tc.state, "-resume"}, args...)...); !testInputTaken(err) {
			t.Fatalf("-resume %v ended with %v; it printed:\n%s", args, err, &tc.out)
		}
	}
	last := tc.tools.reports[len(tc.tools.reports)-1]
	if argAfter(last, "-held-ruling") != held || argAfter(last, "-window-ruling") != window {
		t.Errorf("the last shapes-report took %v, want -held-ruling %s and -window-ruling %s", last, held, window)
	}
	rep, err := (&campaign{st: tc.stateNow()}).latestReport()
	if err != nil || len(rep.NextDump) == 0 || rep.NextDump[0].Shape != "large-48" {
		t.Errorf("the last report owes the next dump %+v (%v), want large-48's run first", rep.NextDump, err)
	}
}

func TestCampaignTakesARulingIntoTheReportAtOnce(t *testing.T) {
	t.Parallel()
	tc := testHeldCampaign(t, nil)
	before := len(tc.tools.reports)
	const ruling = "large-48=first:dispatch://example/comment/held-first"
	if err := tc.run("-state", tc.state, "-resume", "-held-ruling", ruling); !testInputTaken(err) {
		t.Fatalf("-resume -held-ruling %s ended with %v; it printed:\n%s", ruling, err, &tc.out)
	}
	if len(tc.tools.reports) == before || !slices.Contains(tc.tools.reports[before], ruling) {
		t.Errorf("after the ruling shapes-report ran %v, want it run at once with -held-ruling %s", tc.tools.reports[before:], ruling)
	}
}
