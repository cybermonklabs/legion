package main

import (
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestCampaignRunsTheFirstRunsThenTheSecondRunsWithTheirControlsAndNamesAShape(t *testing.T) {
	t.Parallel()
	tc := newTestCampaign(t, map[string][]string{"derive-1": {"fast"}})
	if err := tc.run(tc.start...); err != nil {
		t.Fatalf("the campaign ended with %v; it printed:\n%s", err, &tc.out)
	}
	st := tc.stateNow()
	if st.Outcome == nil || st.Outcome.Named != "prod-32" {
		t.Fatalf("the campaign's outcome is %+v, want prod-32 named; it printed:\n%s", st.Outcome, &tc.out)
	}
	first := shapeJobs(st, 1)
	slices.Sort(first)
	if want := []string{"alone-32/first", "ep-32-cache/first", "large-48/first", "n4-48-inrow/first", "n4-48/first", "prod-32/first", "shared-64/first"}; !slices.Equal(first, want) {
		t.Errorf("wave 1 ran %v, want both cases' first runs %v", first, want)
	}
	var wave1 []*campaignJob
	for _, name := range tc.cluster.creates {
		if j := slices.IndexFunc(st.Jobs, func(j *campaignJob) bool { return j.Name == name }); j >= 0 && st.Jobs[j].Role == campaignRoleShape && st.Jobs[j].Wave == 1 {
			wave1 = append(wave1, st.Jobs[j])
		}
	}
	if last := wave1[len(wave1)-1]; last.Shape != "n4-48" || last.Kind != shapeKindFirst || len(wave1) != 7 ||
		!slices.ContainsFunc(wave1[:6], func(j *campaignJob) bool { return j.Shape == "prod-32" }) {
		t.Errorf("wave 1's seventh run is %s's %s run, want n4-48's first, its copy ready after the wave's start, and prod-32's among the six at once", last.Shape, last.Kind)
	}
	if b, err := os.ReadFile(st.AloneExtra); err != nil || !strings.Contains(string(b), "monthly_usd") {
		t.Errorf("the campaign priced no neighbours' instance for the alone case (%q): %v %s", st.AloneExtra, err, b)
	}
	if j := jobOfState(st, "prod-32", shapeKindFirst); j.PlannedPrewarmS != 1800 {
		t.Errorf("prod-32's first run is planned at %g s, want 1,800, its scope at the dry run's rate", j.PlannedPrewarmS)
	}
	for _, j := range st.Jobs {
		if j.Role != campaignRoleShape {
			continue
		}
		args := tc.cluster.jobs[j.Name].args
		past := []string{argAfter(args, "--prewarm-past-60"), argAfter(args, "--prewarm-past-60-size"), argAfter(args, "--prewarm-scope-bytes")}
		want := []string{"", "", ""}
		if j.Kind.firstSteps() {
			want = []string{map[bool]string{true: "stop", false: "restart"}[j.Shape == "ep-32-cache"], "", "3600000000000"}
		}
		if !slices.Equal(past, want) {
			t.Errorf("%s's %s run takes --prewarm-past-60, --prewarm-past-60-size and --prewarm-scope-bytes %q, want %q", j.Shape, j.Kind, past, want)
		}
		if j.Store == nil || argAfter(args, "--hub-claim-bytes") != strconv.FormatInt(j.Store.ClaimBytes, 10) || j.Store.Cut {
			t.Errorf("%s's %s run takes --hub-claim-bytes %q, want its full store's claim %+v", j.Shape, j.Kind, argAfter(args, "--hub-claim-bytes"), j.Store)
		}
	}
	if len(tc.cluster.yields) == 0 {
		t.Errorf("no run was told to end its prewarm step, though n4-48's first run waited for a place")
	}
	for name, step := range tc.cluster.yields {
		if j := jobOfName(st, name); j.Yielded != step || step != "prewarm-"+argAfter(tc.cluster.jobs[name].args, "--prewarm-past-60") {
			t.Errorf("the run %s was told to end its step %s, and records %q, want its step past 60 minutes", name, step, j.Yielded)
		}
	}
	if j := jobOfState(st, "prod-32", shapeKindSecond); j.PlannedPrewarmS != 3200 {
		t.Errorf("prod-32's second run is planned at %g s, want 3,200, its scope at the rate its first run read", j.PlannedPrewarmS)
	}
	if tc.cluster.atOnce["1"] != 6 || len(first) != 7 {
		t.Errorf("wave 1 ran %d of its %d runs at once, want six and the seventh once a place freed", tc.cluster.atOnce["1"], len(first))
	}
	var second []string
	for _, j := range st.Jobs {
		if j.Role == campaignRoleShape && (j.Kind == shapeKindSecond || j.Kind.control()) {
			second = append(second, j.Shape+"/"+string(j.Kind))
		}
	}
	slices.Sort(second)
	if want := []string{"alone-32/control", "alone-32/control-delay", "alone-32/second", "prod-32/control", "prod-32/control-delay", "prod-32/second"}; !slices.Equal(second, want) {
		t.Errorf("the campaign ran %v after the first runs, want each case's cheapest passing shape's second run, each with its two controls: %v", second, want)
	}
	if all := shapeJobs(st, 0); len(all) != 13 {
		t.Errorf("the campaign ran %v, want the first runs and the second runs with their controls alone", all)
	}
	i := slices.IndexFunc(st.Decisions, func(x campaignDecision) bool {
		return slices.ContainsFunc(x.Runs, func(r campaignPlannedRun) bool { return r.Kind == shapeKindSecond })
	})
	later := 0
	for _, j := range st.Jobs {
		if j.Role != campaignRoleShape {
			continue
		}
		if !j.Measured || j.State != jobSucceeded || !j.Fetched {
			t.Errorf("the run %s is %s (measured %t, read %t), want measured and then followed to its end", j.Name, j.State, j.Measured, j.Fetched)
		}
		if ended := tc.cluster.jobs[j.Name].endedAt; i >= 0 && j.Kind == shapeKindFirst && ended.After(st.Decisions[i].At) {
			later++
		}
		if last := st.Decisions[len(st.Decisions)-1]; last.Ends == nil || tc.cluster.jobs[j.Name].endedAt.After(last.At) {
			t.Errorf("the campaign's last decision %+v came before the run %s ended", last, j.Name)
		}
	}
	if i < 0 || later == 0 {
		t.Errorf("the decisions %+v made no second run before a first run ended, want them once the first runs' measured steps ended", st.Decisions)
	}
	for _, j := range st.Jobs {
		args := tc.cluster.jobs[j.Name].args
		switch shape, _ := (&campaign{table: tc.table()}).shapeOf(j.Shape); {
		case j.Role == campaignRoleShape && slices.Contains(args, "--drop-neighbours") != (shape.Case == shapeAlone):
			t.Errorf("%s's %s run, of the %s case, takes --drop-neighbours %t", j.Shape, j.Kind, shape.Case, slices.Contains(args, "--drop-neighbours"))
		case j.Role == campaignRolePrepare && slices.Contains(args, "--neighbour-profile") != (j.Copy == tableCopyPrepared):
			t.Errorf("the copy %s's prepare takes --neighbour-profile %t, want it on the prepared copy alone", j.Copy, slices.Contains(args, "--neighbour-profile"))
		}
		if b, err := os.ReadFile(filepath.Join(j.Dir, shapeRunRecordFile)); j.Role == campaignRoleShape && j.State == jobSucceeded &&
			(err != nil || !strings.Contains(string(b), map[bool]string{true: `"layout": "A'"`, false: `"layout": "A"`}[j.Shape == "n4-48-inrow"])) {
			t.Errorf("%s's run.json holds no layout of its shape: %v %s", j.Shape, err, b)
		}
		if b, err := os.ReadFile(filepath.Join(j.Dir, shapeRunRecordFile)); j.Role == campaignRoleShape && j.State == jobSucceeded && j.Fleet == tc.table().Fleet.Name &&
			(err != nil || !strings.Contains(string(b), "a worker has more CPUs than production's")) {
			t.Errorf("%s's run.json holds no difference of its servers from production's: %v %s", j.Shape, err, b)
		}
	}
	prepares := 0
	for _, name := range tc.cluster.creates[:2] {
		if tc.cluster.jobs[name].args[0] == campaignRolePrepare {
			prepares++
		}
	}
	if prepares != 2 || tc.cluster.jobs[tc.cluster.creates[2]].args[0] != campaignRoleDerive {
		t.Errorf("the campaign made %v first, want both restores at once and then the move to Hyperdisk", tc.cluster.creates[:3])
	}
	for _, j := range st.Jobs {
		if j.Role != campaignRoleShape {
			continue
		}
		args := tc.cluster.jobs[j.Name].args
		for flag, want := range map[string]string{"--warmup": "1800s", "--duration": "3600s", "--prewarm-duration": "1200s", "--prewarm-at": "2100s", "--headroom-duration": "900s"} {
			if got := argAfter(args, flag); slices.Contains(args, flag) && got != want {
				t.Errorf("%s's %s run takes %s %q, want %q", j.Shape, j.Kind, flag, got, want)
			}
		}
		if kept := filepath.Join(tc.state, "inputs", testScheduleName); argAfter(args, "--schedule") != kept || argAfter(args, "--schedule-start-minute") != "0" {
			t.Errorf("%s's %s run takes --schedule %q from minute %q, want the kept %s from minute 0", j.Shape, j.Kind, argAfter(args, "--schedule"),
				argAfter(args, "--schedule-start-minute"), kept)
		}
		if shape, _ := (&campaign{table: tc.table()}).shapeOf(j.Shape); (argAfter(args, "--neighbour-start-minute") == "0") != (shape.Case == shapeShared) {
			t.Errorf("%s's %s run, of the %s case, takes --neighbour-start-minute %q, want 0 on a shared run alone", j.Shape, j.Kind, shape.Case,
				argAfter(args, "--neighbour-start-minute"))
		}
		if !slices.Contains(args, "--warmup") || (j.Kind == shapeKindFirst && (!slices.Contains(args, "--prewarm-at") || !slices.Contains(args, "--headroom-duration"))) {
			t.Errorf("%s's %s run takes no --warmup, or as a first run no --prewarm-at or --headroom-duration: %v", j.Shape, j.Kind, args)
		}
		steps := slices.Contains(args, "--headroom") || slices.Contains(args, "--prewarm")
		switch {
		case j.Kind == shapeKindFirst && !slices.Contains(args, "--prewarm"):
			t.Errorf("%s's first run takes no restarts: %v", j.Shape, args)
		case j.Kind == shapeKindFirst && !slices.Contains(args, "--headroom"):
			t.Errorf("%s's first run takes no headroom steps though the plan keeps them: %v", j.Shape, args)
		case j.Kind != shapeKindFirst && steps:
			t.Errorf("%s's %s run takes the headroom or restart steps of a first run: %v", j.Shape, j.Kind, args)
		case j.Kind == shapeKindControl && (!slices.Contains(args, "--base-build") ||
			argAfter(args, "--dispatch-image") != "ghcr.io/cybermonklabs/legion/envoy-"+testBaseCommit+testDigest):
			t.Errorf("%s's control is not the base's build: %v", j.Shape, args)
		case j.Kind == shapeKindControlDelay && argAfter(args, "--fault-delay") != "GET /api/v1/search=2s":
			t.Errorf("%s's delay control holds no 2 s delay on search: %v", j.Shape, args)
		}
		if j.Kind.firstSteps() {
			records := []string{"restart:DISPATCH_MEANING_PREWARM_SESSIONS=3"}
			wantScopes := []string{"graphs"}
			if j.Shape == "ep-32-cache" {
				records = []string{"stop:DISPATCH_MEANING_PREWARM_SCOPE=rerank,DISPATCH_MEANING_PREWARM_SESSIONS=3", "restart:DISPATCH_MEANING_PREWARM_SESSIONS=3",
					"restart:DISPATCH_MEANING_PREWARM_SCOPE=graphs,DISPATCH_MEANING_PREWARM_SESSIONS=3"}
				wantScopes = []string{tableScopeRerank, tableScopeRerank, "graphs"}
			}
			want := strings.Join(records, ",")
			var restarts, scopes []string
			for _, s := range j.PrewarmSessions {
				if s.Sessions != 3 || s.SessionMiBps != 87.67 || s.ProbeMs != 2 {
					t.Errorf("%s's restart %s records %+v, want 3 sessions from 87.67 MiB/s and 2 ms", j.Shape, s.Restart, s)
				}
				restarts, scopes = append(restarts, s.Restart), append(scopes, s.Scope)
			}
			if argAfter(args, "--prewarm") != want || !slices.Equal(restarts, records) || !slices.Equal(scopes, wantScopes) {
				t.Errorf("%s's first run takes --prewarm %q with the records %+v, want %q at the scopes %v", j.Shape, argAfter(args, "--prewarm"), j.PrewarmSessions, want, wantScopes)
			}
			if b, err := os.ReadFile(filepath.Join(j.Dir, shapeRunRecordFile)); err != nil || !strings.Contains(string(b), `"prewarm_sessions"`) ||
				!strings.Contains(string(b), `"rate_bytes_per_s": 2000000000`) || !strings.Contains(string(b), `"hub_store"`) {
				t.Errorf("%s's run.json holds no prewarm sessions, no step 4 planned at 2,000,000,000 B/s (step 1's sessions are step 4's), or no hub store: %v %s", j.Shape, err, b)
			}
		} else if j.PrewarmSessions != nil {
			t.Errorf("%s's %s run records prewarm sessions %+v, though it takes no restart", j.Shape, j.Kind, j.PrewarmSessions)
		}
		if j.Kind == shapeKindControl {
			var rec struct {
				BaseCommit    string `json:"base_commit"`
				BaseMergeBase string `json:"base_merge_base"`
			}
			b, err := os.ReadFile(filepath.Join(j.Dir, shapeRunRecordFile))
			if err == nil {
				err = json.Unmarshal(b, &rec)
			}
			if err != nil || rec.BaseCommit != testBaseCommit || rec.BaseMergeBase != testBaseCommit {
				t.Errorf("%s's control records the base %+v (%v), want the base commit and the merge base %s", j.Shape, rec, err, testBaseCommit)
			}
		}
		var bounds []string
		for k, a := range args {
			if a == "--graph-bound" {
				bounds = append(bounds, args[k+1])
			}
		}
		want := []string{"ask_part>10000", "issue>=5100"}
		if j.Kind == shapeKindControl {
			want = nil
		}
		if !slices.Equal(bounds, want) {
			t.Errorf("%s's %s run takes the graph bounds %v, want %v", j.Shape, j.Kind, bounds, want)
		}
		kindsFile := argAfter(args, "--graph-kinds")
		if j.Kind == shapeKindControl {
			if kindsFile != "" {
				t.Errorf("the base control takes graph kinds %s", kindsFile)
			}
		} else if raw, err := os.ReadFile(kindsFile); err != nil || !json.Valid(raw) || !strings.Contains(string(raw), `"bounds"`) {
			t.Errorf("%s's %s run has no carried graph-kinds record: %q (%v)", j.Shape, j.Kind, raw, err)
		}
	}
	if d := st.Dumps[0]; !slices.Equal(d.Bounds, []string{"ask_part>10000", "issue>=5100"}) || !json.Valid(d.BoundsRecord) {
		t.Errorf("the dump keeps the bounds %v and the record %s, want meaning-bounds'", d.Bounds, d.BoundsRecord)
	}
	for _, cp := range st.Dumps[0].Copies {
		args := tc.cluster.jobs[cp.Job].args
		if slices.Contains(args, "--neighbour-profile") && (st.NeighbourSchema == "" || argAfter(args, "--neighbour-schema") != st.NeighbourSchema) {
			t.Errorf("the copy %s makes the neighbour databases with no --neighbour-schema of the campaign's: %v", cp.Key, args)
		}
		if len(cp.StepMemory) == 0 || cp.StepMemory[0].MaxBytes == nil {
			t.Errorf("the copy %s keeps no highest memory of its steps: %+v", cp.Key, cp.StepMemory)
		}
	}
	for _, cp := range st.Dumps[0].Copies {
		rc := cp.Recall
		if rc == nil || rc.Passed == nil || !*rc.Passed || len(rc.Attempts) != 1 || rc.ServerCommit != testFullServerCommit || rc.Depths["issue_l"] != 3000 || len(rc.Depths) != 26 {
			t.Errorf("the copy %s's recall check is %+v, want one that passed on the head's commit at its depth", cp.Key, rc)
			continue
		}
		a := rc.Attempts[0]
		host, recall := tc.cluster.jobs[a.Host], tc.cluster.jobs[a.Job]
		switch {
		case host == nil || recall == nil:
			t.Errorf("the copy %s's recall check made the Jobs %+v", cp.Key, a)
		case !slices.Contains(host.args, "--pause-after-measured") || !(parseTestDuration(argAfter(host.args, "--pause-max")) >= 2*(20+30)*time.Minute+15*time.Minute) || argAfter(host.args, "--prepared") != cp.Instance:
			t.Errorf("the copy %s's recall host %s does not pause on its clone of the copy for two attempts of the check's 20 minutes and half an hour, and their start: %v", cp.Key, a.Host, host.args)
		case recall.args[0] != campaignRoleRecall || argAfter(recall.args, "--instance") != a.Instance || argAfter(recall.args, "--command-file") != st.Config.RecallCommand ||
			argAfter(recall.args, "--instance-file") != filepath.Join(jobOfName(st, a.Host).Dir, shapeInstanceFile):
			t.Errorf("the copy %s's recall Job %v does not run the command on the host's clone %s and its instance line", cp.Key, recall.args, a.Instance)
		case len(a.Job) > 30 || jobOfName(st, a.Job).Host != a.Host:
			t.Errorf("the copy %s's recall Job %s is over 30 characters or does not record its host %s", cp.Key, a.Job, a.Host)
		case host.ended && !host.endedAt.After(recall.endedAt) || tc.cluster.resumes[a.Host].Before(recall.endedAt):
			t.Errorf("the copy %s's host %s was resumed at %s or ended at %s, before its check ended at %s", cp.Key, a.Host, tc.cluster.resumes[a.Host], host.endedAt, recall.endedAt)
		}
		for _, j := range st.Jobs {
			if serving, _ := (&campaign{table: tc.table()}).copyOf(st.Dumps[0], j.Shape); j.Role == campaignRoleShape && serving.Key == cp.Key &&
				j.Kind != shapeKindControl && tc.cluster.jobs[j.Name].createdAt.Equal(host.createdAt) && tc.tools.judged[j.Name].After(tc.cluster.resumes[a.Host]) {
				t.Errorf("the copy %s's run %s was judged at %s, after its host %s was resumed at %s", cp.Key, j.Name, tc.tools.judged[j.Name], a.Host, tc.cluster.resumes[a.Host])
			}
		}
		if b, err := os.ReadFile(rc.File); err != nil || !strings.Contains(string(b), `"server_commit": "`+testFullServerCommit+`"`) {
			t.Errorf("the copy %s's -recall record lacks the server commit: %v %s", cp.Key, err, b)
		}
	}
	for _, j := range st.Jobs {
		args := tc.cluster.jobs[j.Name].args
		if j.Role != campaignRoleShape {
			continue
		}
		if slices.Contains(args, "--keep-instance") != slices.Contains(args, "--pause-after-measured") || (j.Kind == shapeKindControl && slices.Contains(args, "--pause-after-measured")) {
			t.Errorf("the run %s keeps its clone apart from its pause, or pauses as the base's control: %v", j.Name, args)
		}
		if !slices.Contains(args, "--keep-instance") {
			continue
		}
		inst, _ := readCampaignInstance(j.Dir)
		i := slices.IndexFunc(st.Jobs, func(o *campaignJob) bool { return o.Role == campaignRoleDelete && o.Host == j.Name })
		if i < 0 || st.Jobs[i].Args[len(st.Jobs[i].Args)-1] != inst.Name || st.Jobs[i].Args[0] != "instance" ||
			tc.cluster.jobs[st.Jobs[i].Name].createdAt.Before(tc.cluster.jobs[j.Name].endedAt) {
			t.Errorf("the run %s's kept clone %s was not deleted once the run ended: %v", j.Name, inst.Name, st.Jobs)
		}
	}
	if b, err := os.ReadFile(filepath.Join(tc.state, "instances-after.json")); err != nil || !strings.Contains(string(b), "example-scratch-left-behind") {
		t.Errorf("the campaign did not list the scratch instances once it ended: %v %s", err, b)
	}
	for _, refused := range []string{"-bound issue=5100\n{}", "-bound issue>=5100\nnot json", "-bound issue>1 -bound issue>=2\n{}",
		"-bound issue_part>1\n{}", "-bound ask_part>1,issue>2\n{}", "\n{}"} {
		if bounds, _, err := parseMeaningBounds(refused); err == nil {
			t.Errorf("meaning-bounds' output %q was read as %v", refused, bounds)
		}
	}
	for _, name := range []string{campaignResultFile, campaignPostDatabase, campaignPostStorage, campaignEstimateFile} {
		if _, err := os.Stat(filepath.Join(tc.state, name)); err != nil {
			t.Errorf("the campaign wrote no %s: %v", name, err)
		}
	}
	for _, args := range tc.tools.reports {
		if slices.Contains(args, "-rehearsal") {
			t.Errorf("a campaign that is no rehearsal ran shapes-report with -rehearsal: %v", args)
		}
		if kept := filepath.Join(tc.state, "inputs", testScheduleName); argAfter(args, "-schedule") != kept || argAfter(args, "-schedule-start-minute") != "0" {
			t.Errorf("a shapes report is not told the schedule that each run replays, the kept %s from minute 0: %v", kept, args)
		}
	}
	sched, err := readMixSchedule(filepath.Join(tc.state, "inputs", testScheduleName))
	if err != nil {
		t.Fatal(err)
	}
	result, err := os.ReadFile(filepath.Join(tc.state, campaignResultFile))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{testScheduleName, sched.sha256, "busiest minute 46 (200 requests)", "total 6100", "from minute 0", testScheduleFullCount} {
		if !strings.Contains(string(result), want) {
			t.Errorf("the result does not post the schedule's %q beside the full count of the hour:\n%s", want, result)
		}
	}
}

func TestCampaignRecordsEachRunsProductionSettingsAndTheirRules(t *testing.T) {
	t.Parallel()
	tc := newTestCampaign(t, map[string][]string{"derive-1": {"fast"}})
	step := judgeInputFixture(t)
	scraped := judgeProcessRecord{Pod: "dispatch-a", Address: "10.0.0.1:8080", StartTime: winStart.Add(-time.Hour)}
	for at := winStart.Add(-judgeScrapeInterval); !at.After(winStart.Add(30*time.Minute + judgeScrapeInterval)); at = at.Add(judgeScrapeInterval) {
		scraped.Scrapes = append(scraped.Scrapes, processScrape{At: at, Series: map[string]float64{"requests_count": float64(len(scraped.Scrapes) + 1)}})
	}
	if err := writeIndentedJSON(filepath.Join(step, judgeProcessesFile), scraped); err != nil {
		t.Fatal(err)
	}
	if err := runJudgeInput([]string{"-step", step}); err != nil {
		t.Fatal(err)
	}
	input, err := os.ReadFile(filepath.Join(step, judgeInputFile))
	if err != nil {
		t.Fatal(err)
	}
	kube := &hookedCampaignCluster{fakeCampaignCluster: tc.cluster, fetched: func(_, dir string) {
		if _, err := os.Stat(filepath.Join(dir, judgeInputFile)); err != nil {
			return
		}
		if err := os.WriteFile(filepath.Join(dir, judgeInputFile), input, 0o644); err != nil {
			t.Error(err)
		}
	}}
	if err := tc.runOn(kube, tc.tools, tc.start...); err != nil {
		t.Fatalf("the campaign ended with %v; it printed:\n%s", err, &tc.out)
	}
	st := tc.stateNow()
	last, _, err := readStepFile[shapesSummary](filepath.Join(st.Reports[len(st.Reports)-1], shapesReportFile), "report", "a shapes report", false)
	if err != nil {
		t.Fatal(err)
	}
	var reported []shapeRun
	for _, s := range last.Shapes {
		reported = append(reported, s.Runs...)
	}
	for _, c := range last.Controls {
		reported = append(reported, c.shapeRun)
	}
	for _, r := range reported {
		if r.Late {
			continue
		}
		if r.NotCounted != "" || !slices.ContainsFunc(r.Lines, func(l shapeLine) bool { return l.ID == measureVoidServerMetrics && l.State == measurePass }) {
			t.Errorf("the report of the %s run %s: not counted for %q, void for %q; want its version pass and its servers' metrics read from what the run recorded", r.Record.Kind, r.Dir, r.NotCounted, r.VoidReasons)
		}
	}
	recorded := map[shapeRunKind]int{}
	for _, j := range st.Jobs {
		if args := tc.cluster.jobs[j.Name].args; j.Role == campaignRolePrepare && argAfter(args, "--production-env") != "DISPATCH_VERSION_PASS=off" {
			t.Errorf("the copy %s was prepared with --production-env %q, want DISPATCH_VERSION_PASS=off: its servers would pack the versions its runs start from", j.Name, argAfter(args, "--production-env"))
		}
		if j.Role != campaignRoleShape || !j.Judged || j.State != jobSucceeded {
			continue
		}
		var rec struct {
			Settings []struct {
				Name  string `json:"name"`
				Value string `json:"value"`
				Rule  string `json:"rule"`
				Set   *bool  `json:"set"`
			} `json:"production_settings"`
			IndexUpkeep *struct {
				InBuild          bool `json:"in_build"`
				RebuilderStarted bool `json:"rebuilder_started"`
			} `json:"index_upkeep"`
		}
		b, err := os.ReadFile(filepath.Join(j.Dir, shapeRunRecordFile))
		if err == nil {
			err = json.Unmarshal(b, &rec)
		}
		if err != nil {
			t.Fatalf("%s's run.json: %v", j.Name, err)
		}
		if want := j.Kind != shapeKindControl; rec.IndexUpkeep == nil || rec.IndexUpkeep.InBuild != want || rec.IndexUpkeep.RebuilderStarted != want {
			t.Errorf("%s's run.json carries the index upkeep %+v, want shape.json's, in the build and its rebuilder started %t", j.Name, rec.IndexUpkeep, want)
		}
		want, settings := map[string]string{}, 2
		if j.Kind != shapeKindControl {
			settings = 6
		}
		args := tc.cluster.jobs[j.Name].args
		for k, a := range args {
			if a == "--production-env" {
				name, value, _ := strings.Cut(args[k+1], "=")
				want[name] = value
			}
		}
		got := map[string]string{}
		for _, s := range rec.Settings {
			got[s.Name] = s.Value
			if s.Rule == "" || s.Set == nil || !*s.Set {
				t.Errorf("%s records %s with the rule %q and set %v, want its rule and set true", j.Name, s.Name, s.Rule, s.Set)
			}
			if s.Name == "DISPATCH_VERSION_PASS" && s.Rule != "the value given with -version-pass" {
				t.Errorf("%s's version pass stands on the rule %q, want the flag that gave it: the campaign reads no value of production's", j.Name, s.Rule)
			}
			if j.Shape == "prod-32" && s.Name == "DISPATCH_MEANING_GRAPH_BUILD_MEMORY" && (!strings.Contains(s.Rule, "212992") || !strings.Contains(s.Rule, "70997")) {
				t.Errorf("%s's graph build memory rule %q names neither db-custom-32-212992's 212992 MiB nor its shared_buffers' 70997 MiB", j.Name, s.Rule)
			}
		}
		if len(want) != settings || got["DISPATCH_VERSION_PASS"] != "off" || !maps.Equal(got, want) {
			t.Errorf("%s records production's settings %v, want the %d its servers started with, %v, the version pass off among them", j.Name, got, settings, want)
		}
		recorded[j.Kind]++
	}
	if recorded[shapeKindFirst] == 0 || recorded[shapeKindSecond] == 0 || recorded[shapeKindControl] == 0 {
		t.Errorf("the runs recorded production's settings by kind %v, want first and second runs and the base's control among them", recorded)
	}
}

// No verdict reads the neighbours' own CPU, so a run whose load Cloud Monitoring holds in part is judged
// without it, and the campaign says how to read it later.
func TestCampaignGoesOnWithoutARunsNeighbourCPU(t *testing.T) {
	t.Parallel()
	tc := newTestCampaign(t, nil)
	tc.tools.loadFails = true
	if err := tc.run(tc.start...); err != nil {
		t.Fatalf("the campaign ended with %v; it printed:\n%s", err, &tc.out)
	}
	st := tc.stateNow()
	shared := jobOfState(st, "prod-32", shapeKindFirst)
	if st.Outcome == nil || st.Outcome.Named == "" || !shared.Judged {
		t.Fatalf("the campaign named %+v, prod-32's first run judged: %t", st.Outcome, shared.Judged)
	}
	if !strings.Contains(tc.out.String(), "loadgen neighbour-cpu -neighbour "+filepath.Join(shared.Dir, shapeNeighbourFile)) {
		t.Errorf("the campaign does not say how to read prod-32's neighbour CPU again; it printed:\n%s", &tc.out)
	}
}

func TestCampaignKeepsEachRunsSearchTimesAndGoesOnWithoutThem(t *testing.T) {
	t.Parallel()
	for _, fail := range []bool{false, true} {
		tc := newTestCampaign(t, nil)
		tc.tools.timesFail = fail
		if err := tc.run(tc.start...); err != nil {
			t.Fatalf("with search-times failing %v the campaign ended with %v; it printed:\n%s", fail, err, &tc.out)
		}
		st := tc.stateNow()
		if st.Outcome == nil || st.Outcome.Named == "" {
			t.Fatalf("with search-times failing %v the campaign named no shape: %+v", fail, st.Outcome)
		}
		for _, j := range st.Jobs {
			if j.Role != campaignRoleShape || !j.Judged {
				continue
			}
			_, err := os.Stat(filepath.Join(j.Dir, searchTimesFile))
			said := strings.Contains(tc.out.String(), "loadgen search-times -step "+j.Dir)
			if (err == nil) == fail || said != fail {
				t.Errorf("with search-times failing %v, %s holds its times: %v, and the campaign says how to read them again: %v", fail, j.Name, err == nil, said)
			}
		}
	}
}
