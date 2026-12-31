package main

import (
	"errors"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// Each line of the namespace's quota holds two runs apart where it has room for one, whatever the others
// have free, in a dry run as in a counted campaign. The table is three shapes on one copy: a campaign whose
// runs go one at a time is long.
func TestCampaignRunWaitsForRoomOnEveryLineOfTheQuota(t *testing.T) {
	t.Parallel()
	plenty := campaignAsk{quotaCPU: 1000, quotaMemory: 2000 << 30, quotaEphemeral: 300 << 30, quotaPods: 150, quotaServices: 170}
	for name, tc := range map[string]struct {
		line    string
		hard    float64
		claims  float64
		reserve string
		dry     bool
		says    string
		peak    int
	}{
		"every line free":     {},
		"CPU":                 {line: quotaCPU, hard: 190, says: `requests\.cpu: it needs 100 CPUs, and \d+ CPUs is free for it \(the ResourceQuota example-quota's requests\.cpu`, peak: 1},
		"memory":              {line: quotaMemory, hard: 390 << 30, says: `requests\.memory: it needs 200Gi, and \d+Gi is free`, peak: 1},
		"ephemeral storage":   {line: quotaEphemeral, hard: 59 << 30, says: `requests\.ephemeral-storage: it needs 30Gi`, peak: 1},
		"pods":                {line: quotaPods, hard: 27, says: `pods: it needs 14, and \d+ is free`, peak: 1},
		"Services":            {line: quotaServices, hard: 31, says: `services: it needs 16, and \d+ is free`, peak: 1},
		"CPU kept for others": {line: quotaCPU, hard: 210, reserve: "cpu=21,memory=51Gi", says: `21 CPUs of it kept for others`, peak: 1},
		"CPU of two runs":     {line: quotaCPU, hard: 210, says: `requests\.cpu`, peak: 2},
		"CPU in a dry run":    {line: quotaCPU, hard: 190, dry: true, says: `requests\.cpu: it needs 100 CPUs`, peak: 1},
		"claims in a dry run": {claims: 6, dry: true, says: `persistentvolumeclaims: it needs 3, and 0 is free`, peak: 1},
		"claims":              {claims: 6, says: `^second run waits for room on persistentvolumeclaims: it needs 3, and 1 is free`, peak: 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := newTestCampaign(t, nil)
			c.cluster.lines, c.cluster.claims = maps.Clone(plenty), tc.claims
			if tc.line != "" {
				c.cluster.lines[tc.line] = tc.hard
			}
			table := testShapeTable()
			table["shapes"] = table["shapes"].([]any)[:3]
			start := dropFlags(c.start, "-aprime-sql")
			start[slices.Index(start, "-table")+1] = writeShapeTable(t, t.TempDir(), table)
			if tc.dry {
				start = testDryRunStart(start)
			}
			if tc.reserve != "" {
				start = append(start, "-room-reserve", tc.reserve)
			}
			err := c.run(start...)
			var status exitStatusError
			if err != nil && !(errors.As(err, &status) && status.status == campaignExitNextDump) {
				t.Fatalf("the campaign ended with %v; it printed:\n%s", err, &c.out)
			}
			if c.cluster.peak != tc.peak && (tc.says != "" || c.cluster.peak < 3) {
				t.Errorf("%d runs went at once at most, want %d, or 3 and more where every line has room", c.cluster.peak, tc.peak)
			}
			if waits := regexp.MustCompile(`\S+ run waits for room on .*`).FindAllString(c.out.String(), -1); (tc.says == "") != (len(waits) == 0) ||
				tc.says != "" && !slices.ContainsFunc(waits, regexp.MustCompile(tc.says).MatchString) {
				t.Errorf("the campaign said %q of the runs that wait, want a line that holds %q", waits, tc.says)
			}
		})
	}
}

func TestCampaignCountsEachRunUnderWayOnceInTheQuota(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		before, now, free float64
	}{
		"none has taken anything yet":     {before: 500, now: 500, free: 300},
		"one stands":                      {before: 500, now: 400, free: 300},
		"both stand":                      {before: 500, now: 300, free: 300},
		"both stand and others took more": {before: 500, now: 250, free: 250},
		"others gave up more than both":   {before: 500, now: 700, free: 500},
		"what was free before is unknown": {now: 400, free: 200},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := testStoreCampaign(t, testShapeTable())
			for _, run := range []string{"r1", "r2"} {
				c.st.Jobs = append(c.st.Jobs, &campaignJob{Name: run, Role: campaignRoleShape, Shape: "prod-32", Kind: shapeKindFirst, State: jobRunning,
					Asks: campaignAsk{quotaCPU: 100}, Planned: &campaignPlannedRun{Shape: "prod-32", Kind: shapeKindFirst}})
			}
			if tc.before > 0 {
				c.st.RoomBefore = campaignAsk{quotaCPU: tc.before}
			}
			room := campaignRoom{Lines: map[string]campaignRoomLine{quotaCPU: {Hard: 1000, Free: tc.now}}}
			next := &campaignJob{Name: "r3", Role: campaignRoleShape, Shape: "prod-32", Kind: shapeKindFirst, State: jobQueued}
			if short := c.shortOf(next, campaignAsk{quotaCPU: tc.free}, room); short != nil {
				t.Errorf("a run of %g CPUs lacks room: %s", tc.free, short)
			}
			if short := c.shortOf(next, campaignAsk{quotaCPU: tc.free + 1}, room); short == nil || short.Free != tc.free {
				t.Errorf("a run of %g CPUs has the shortage %+v, want %g CPUs free for it", tc.free+1, short, tc.free)
			}
		})
	}
}

func TestCampaignStopsWithTheReasonWhenEveryShapeAndBothLaddersFail(t *testing.T) {
	t.Parallel()
	fail := []string{"fail"}
	outcomes := map[string][]string{"shared-96/ladder": fail, "alone-64/ladder": fail, "alone-96/ladder": fail}
	for _, name := range []string{"prod-32", "large-48", "shared-64", "alone-32", "n4-48", "n4-48-inrow", "ep-32-cache"} {
		outcomes[name+"/first"] = fail
	}
	tc := newTestCampaign(t, outcomes)
	err := tc.run(tc.start...)
	var status exitStatusError
	if !errors.As(err, &status) || status.status != campaignExitStopped {
		t.Fatalf("the campaign ended with %v, want its stop's exit %d; it printed:\n%s", err, campaignExitStopped, &tc.out)
	}
	st := tc.stateNow()
	if st.Outcome == nil || st.Outcome.Named != "" || !strings.Contains(st.Outcome.Stopped, "shared case") || !strings.Contains(st.Outcome.Stopped, "alone case") ||
		!strings.Contains(err.Error(), st.Outcome.Stopped) {
		t.Fatalf("the outcome is %+v and the error %v, want the stop of no case naming a shape, its reason in both", st.Outcome, err)
	}
	if !strings.Contains(tc.out.String(), st.Outcome.Stopped) {
		t.Errorf("the campaign did not print the stop's reason for the architect:\n%s", &tc.out)
	}
	wave := map[string]int{}
	var ladder []string
	for _, j := range st.Jobs {
		if j.Role == campaignRoleShape && j.Kind == shapeKindLadder {
			ladder, wave[j.Shape] = append(ladder, j.Shape), j.Wave
			args := tc.cluster.jobs[j.Name].args
			tier, alone := map[string]string{"shared-96": "db-custom-96-638976", "alone-64": "db-custom-64-425984", "alone-96": "db-custom-96-638976"}[j.Shape], strings.HasPrefix(j.Shape, "alone")
			if argAfter(args, "--tier") != tier || slices.Contains(args, "--drop-neighbours") != alone {
				t.Errorf("the ladder run %s took --tier %s and --drop-neighbours %t, want %s and %t", j.Shape, argAfter(args, "--tier"), !alone, tier, alone)
			}
		}
	}
	slices.Sort(ladder)
	if want := []string{"alone-64", "alone-96", "shared-96"}; !slices.Equal(ladder, want) || wave["alone-96"] <= wave["alone-64"] {
		t.Errorf("after every shape failed the campaign ran the ladder runs %v in the waves %v, want %v, alone-96 after alone-64", ladder, wave, want)
	}
}

func TestCampaignRecordsAFailedJobRunsItAgainAndStopsItsShapeAfterTwo(t *testing.T) {
	t.Parallel()
	tc := newTestCampaign(t, map[string][]string{"large-48/first": {"job-fails"}, "large-48/rerun": {"job-fails"}})
	if err := tc.run(tc.start...); err != nil {
		t.Fatalf("the campaign ended with %v; it printed:\n%s", err, &tc.out)
	}
	st := tc.stateNow()
	first := jobOfState(st, "large-48", shapeKindFirst)
	if first == nil || first.State != jobFailed || !strings.Contains(first.Failure, "BackoffLimitExceeded") {
		t.Fatalf("large-48's first Job is recorded as %+v, want failed with its reason", first)
	}
	rerun := jobOfState(st, "large-48", shapeKindRerun)
	if rerun == nil || rerun.Wave <= first.Wave || !slices.Contains(tc.cluster.jobs[rerun.Name].args, "--prewarm") {
		t.Fatalf("large-48's run again is %+v, want a later wave's rerun with a first run's steps", rerun)
	}
	if st.FailureStops["large-48"] == "" || !strings.Contains(tc.out.String(), "large-48") {
		t.Errorf("large-48 is not stopped and told after its two failed Jobs: stops %v; it printed:\n%s", st.FailureStops, &tc.out)
	}
	if n := len(slices.DeleteFunc(shapeJobs(st, 0), func(s string) bool { return !strings.HasPrefix(s, "large-48/") })); n != 2 {
		t.Errorf("large-48 ran %d times, want its first run and one run again", n)
	}
	if st.Outcome == nil || st.Outcome.Named != "prod-32" {
		t.Errorf("the outcome is %+v, want prod-32 named once large-48 stopped", st.Outcome)
	}
}

// A run that fails before its measured step ends ships no instance.json, and one whose pod dies deletes
// nothing itself: the campaign finds each one's instance by the name its Job gave it, and deletes it.
func TestCampaignDeletesTheInstanceOfARunThatFailed(t *testing.T) {
	t.Parallel()
	tc := newTestCampaign(t, map[string][]string{"prod-32/first": {"pod-dies"}, "n4-48/first": {"pod-dies"}})
	tc.cluster.deleteFails = 1
	if err := tc.run(append(tc.start, "-one-recall-check", "-no-controls")...); err != nil {
		t.Fatalf("the campaign ended with %v; it printed:\n%s", err, &tc.out)
	}
	st := tc.stateNow()
	for shape, kept := range map[string]bool{"prod-32": true, "n4-48": false} {
		failed := jobOfState(st, shape, shapeKindFirst)
		if failed == nil || failed.State != jobFailed || slices.Contains(failed.Args, "--keep-instance") != kept {
			t.Fatalf("%s's first Job is %+v, want failed, and started with --keep-instance: %t", shape, failed, kept)
		}
		want := "example-scratch-" + failed.Name + "-a1b2c3"
		var states []string
		for _, j := range st.Jobs {
			if j.Role == campaignRoleDelete && j.Copy == want {
				states = append(states, j.State)
			}
		}
		if n := len(states); n == 0 || states[n-1] != jobSucceeded || slices.Contains(states[:n-1], jobSucceeded) {
			t.Errorf("the Jobs that delete %s, the instance %s's failed run left, ended %v, want one that succeeded after those that failed; the campaign printed:\n%s", want, shape, states, &tc.out)
		}
	}
}

// The report of a judged run is owed until it is written: a campaign taken up after its report failed
// writes it first, and makes no run again for want of it.
func TestCampaignTakenUpAfterItsReportFailedReportsBeforeItDecides(t *testing.T) {
	t.Parallel()
	tc := newTestCampaign(t, nil)
	tc.tools.reportFails = true
	if err := tc.run(testDryRunStart(tc.start)...); err == nil || !strings.Contains(err.Error(), "shapes-report exited 1") {
		t.Fatalf("the campaign whose report failed ended with %v", err)
	}
	if st := tc.stateNow(); len(st.Reports) != 0 || !st.ReportDue {
		t.Fatalf("the state holds the reports %v and one due: %t", st.Reports, st.ReportDue)
	}
	tc.tools.reportFails = false
	if err := tc.run("-state", tc.state, "-resume"); err != nil {
		t.Fatalf("the campaign taken up again ended with %v; it printed:\n%s", err, &tc.out)
	}
	for _, s := range shapeJobs(tc.stateNow(), 0) {
		if strings.HasSuffix(s, "/"+string(shapeKindRerun)) {
			t.Errorf("the campaign ran %s, whose first run was judged before the report failed", s)
		}
	}
}

// A copy's move that failed wrote no derive.json: the reports go on without it, and the shapes on the
// other copies are read.
func TestCampaignReportsPastAMoveThatFailed(t *testing.T) {
	t.Parallel()
	tc := newTestCampaign(t, map[string][]string{"derive-1": {"job-fails"}})
	err := tc.run(testDryRunStart(tc.start)...)
	st := tc.stateNow()
	if len(st.Reports) == 0 || !jobOfState(st, "prod-32", shapeKindFirst).Judged {
		t.Fatalf("the campaign whose move failed ended with %v and the reports %v; it printed:\n%s", err, st.Reports, &tc.out)
	}
	for _, args := range tc.tools.reports {
		if slices.Contains(args, "-derived") {
			t.Errorf("a report is given the derive.json of a move that failed: %v", args)
		}
	}
}

func TestCampaignRunsAShapeVoidForAServersCPUAgainOnTheLargerFleetInAWaveOfItsPlaces(t *testing.T) {
	t.Parallel()
	tc := newTestCampaign(t, map[string][]string{"large-48/first": {"void-cpu"}})
	if err := tc.run(tc.start...); err != nil {
		t.Fatalf("the campaign ended with %v; it printed:\n%s", err, &tc.out)
	}
	st := tc.stateNow()
	first, rerun := jobOfState(st, "large-48", shapeKindFirst), jobOfState(st, "large-48", shapeKindRerun)
	if rerun == nil {
		t.Fatalf("large-48, void for a server's CPU, did not run again: %v", shapeJobs(st, 0))
	}
	if args := tc.cluster.jobs[first.Name].args; argAfter(args, "--api-replicas") != "4" {
		t.Errorf("large-48's first run did not serve with the table's fleet: %v", args)
	}
	if args := tc.cluster.jobs[rerun.Name].args; argAfter(args, "--api-replicas") != "6" || rerun.Fleet != "larger" {
		t.Errorf("large-48's run again (fleet %q) did not serve with the larger fleet: %v", rerun.Fleet, args)
	}
	if tc.cluster.atOnce[strconv.Itoa(rerun.Wave)] > 4 {
		t.Errorf("the wave of the larger fleet's run ran %d at once, more than its 4 places", tc.cluster.atOnce[strconv.Itoa(rerun.Wave)])
	}
	if st.Outcome == nil || st.Outcome.Named != "prod-32" {
		t.Errorf("the outcome is %+v, want prod-32 named", st.Outcome)
	}
}

func TestCampaignGivesARunTheLargestStoreTheRoomHolds(t *testing.T) {
	t.Parallel()
	const gib = 1 << 30
	run := func(name string, state string, store *campaignRunStore) *campaignJob {
		return &campaignJob{Name: name, Role: campaignRoleShape, Shape: "prod-32", Kind: shapeKindFirst, State: state, Store: store,
			Planned: &campaignPlannedRun{Shape: "prod-32", Kind: shapeKindFirst, Headroom: true}}
	}
	held := &campaignRunStore{RoomBytes: 504 * gib}
	for _, tc := range []struct {
		name      string
		free      float64
		claims    float64
		others    []*campaignJob
		bound     map[string]campaignClaims
		want      float64
		cut, none bool
	}{
		{name: "a room for the full store", free: 1 << 40, want: 9600},
		{name: "a room for less than the full store", free: 564 * gib, want: 7182, cut: true},
		{name: "a room under the least store", free: 300 * gib, none: true},
		{name: "a queued run's least store beside the full store", free: 1200 * gib, others: []*campaignJob{run("r2", jobQueued, nil)}, want: 9600},
		{name: "a queued run's least store left no room for the full store", free: 1074 * gib, others: []*campaignJob{run("r2", jobQueued, nil)}, cut: true, want: 8046},
		{name: "a running copy's hub", free: 660 * gib, others: []*campaignJob{{Name: "c-copy", Role: campaignRolePrepare, State: jobRunning}}, cut: true, want: 8910},
		{name: "a running run's claims counted once", free: 1100*gib - 504*gib, others: []*campaignJob{run("r3", jobRunning, held)},
			bound: map[string]campaignClaims{"r3": {Bytes: 504 * gib, Count: 3}}, cut: true, want: 8622},
		{name: "no claim left", free: 1 << 40, claims: 2, none: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := testStoreCampaign(t, testShapeTable())
			c.st.Config.ColdReadRate = campaignPerShape{All: 7.5e8}
			j := run("r1", jobQueued, nil)
			c.st.Jobs = append([]*campaignJob{j}, tc.others...)
			room := campaignRoom{Storage: &tc.free, Bound: tc.bound}
			if tc.claims > 0 {
				room.Claims = &tc.claims
			}
			s, err := c.storeFor(j, room)
			switch {
			case err != nil:
				t.Fatal(err)
			case tc.none && s != nil:
				t.Errorf("the run takes the store %+v, want none: its least store does not fit", s)
			case tc.none:
			case s == nil:
				t.Errorf("the run takes no store, want %g s of step 4", tc.want)
			case s.Cut != tc.cut || s.Step4S < tc.want-100 || s.Step4S > tc.want || s.LeastS != 3600 || s.FullS != 9600:
				t.Errorf("the run takes %+v, want about %g s of step 4 (cut %t) between its least 3,600 s and its full 9,600 s", s, tc.want, tc.cut)
			}
		})
	}
}

func TestCampaignStartsASecondRunWhileOtherRunsAreUnderWay(t *testing.T) {
	t.Parallel()
	tc := newTestCampaign(t, map[string][]string{tableCopyAPrime: {"slow"}, "ep-32-cache/first": {"slow"}})
	if err := tc.run(tc.start...); err != nil {
		t.Fatalf("the campaign ended with %v; it printed:\n%s", err, &tc.out)
	}
	st := tc.stateNow()
	second, cache := jobOfState(st, "prod-32", shapeKindSecond), jobOfState(st, "ep-32-cache", shapeKindFirst)
	aprime := st.Dumps[0].Copies[slices.IndexFunc(st.Dumps[0].Copies, func(cp *campaignCopy) bool { return cp.Key == tableCopyAPrime })]
	if second == nil || cache == nil {
		t.Fatalf("the campaign ran %v, want prod-32's second run and ep-32-cache's first", shapeJobs(st, 0))
	}
	if made := tc.cluster.jobs[second.Name].createdAt; !made.Before(tc.cluster.jobs[aprime.Job].endedAt) || !made.Before(tc.cluster.jobs[cache.Name].endedAt) {
		t.Errorf("prod-32's second run was made at %s, not before the A' copy was ready (%s) and ep-32-cache's first run ended its step 1 (%s)",
			made, tc.cluster.jobs[aprime.Job].endedAt, tc.cluster.jobs[cache.Name].endedAt)
	}
}

func TestCampaignKeepsTheVerdictOfARunWhoseJobEndedAfterItsMeasuredStep(t *testing.T) {
	t.Parallel()
	ended := []string{"ends-after-measured"}
	tc := newTestCampaign(t, map[string][]string{"prod-32/first": {"last-ends-after-measured"}, "alone-32/first": ended, "alone-32/second": ended})
	err := tc.run(tc.start...)
	st := tc.stateNow()
	var endedArgs []string
	for _, args := range tc.tools.reports {
		for k, a := range args {
			if a == "-job-ended" && !slices.Contains(endedArgs, args[k+1]) {
				endedArgs = append(endedArgs, args[k+1])
			}
		}
	}
	for _, j := range []*campaignJob{jobOfState(st, "prod-32", shapeKindFirst), jobOfState(st, "alone-32", shapeKindFirst), jobOfState(st, "alone-32", shapeKindSecond)} {
		if j == nil || j.State != jobFailed || !j.Judged || !slices.ContainsFunc(endedArgs, func(v string) bool { return strings.HasPrefix(v, j.Dir+"=") }) {
			t.Fatalf("a run is %+v, want its Job failed after its measured step, judged, and given to shapes-report with -job-ended (%v); it printed:\n%s", j, endedArgs, &tc.out)
		}
	}
	if len(st.FailureStops) > 0 {
		t.Errorf("the campaign stopped %v, though each failed Job ended after its verdict", st.FailureStops)
	}
	var exit exitStatusError
	if !errors.As(err, &exit) || exit.status != campaignExitNextDump {
		t.Fatalf("the campaign ended with %v, want the next dump to owe prod-32's lost readings; it printed:\n%s", err, &tc.out)
	}
	snapshot := tc.clock.now().Truncate(time.Second)
	err = tc.run("-state", tc.state, "-resume", "-dump-bucket", "example-dumps", "-dump-prefix", "dumps/"+snapshot.Format(time.RFC3339)+"/",
		"-dump-snapshot", snapshot.Format(time.RFC3339), "-title-check-accept", testTitleColumns)
	st = tc.stateNow()
	for _, j := range st.Jobs {
		if j.Role != campaignRoleShape || j.Dump != 2 || j.Shape != "prod-32" || j.Kind != shapeKindFirst {
			continue
		}
		args := tc.cluster.jobs[j.Name].args
		if !slices.Equal(j.Planned.Steps, []string{"1", "2", "restart"}) || slices.Contains(args, "--headroom") ||
			argAfter(args, "--prewarm") != "restart:DISPATCH_MEANING_PREWARM_SESSIONS=3" {
			t.Errorf("prod-32's owed run on dump 2 runs the steps %v with %v, want 1, 2 and its restart alone", j.Planned.Steps, args)
		}
		if err != nil || st.Outcome == nil || st.Outcome.Named != "prod-32" {
			t.Errorf("dump 2 ended with %v and the outcome %+v, want prod-32 named; it printed:\n%s", err, st.Outcome, &tc.out)
		}
		return
	}
	t.Errorf("dump 2 ran %v (%v), want prod-32's owed first run; it printed:\n%s", shapeJobs(st, 0), err, &tc.out)
}

func TestCampaignDryRunMeasuresTheHubStoresGrowth(t *testing.T) {
	t.Parallel()
	dry := func(outcomes map[string][]string) (*testCampaign, error) {
		tc := newTestCampaign(t, outcomes)
		tc.start = append(testDryRunStart(tc.start), "-cold-read-rate", "7.5e8")
		kube := &hookedCampaignCluster{fakeCampaignCluster: tc.cluster, fetched: func(name, dir string) {
			if j := tc.cluster.jobs[name]; j.role != campaignRoleShape || j.outcome == "no-growth" {
				return
			}
			hub := testHubStreams(testHubGrowth)
			hub["streams"] = append(hub["streams"].([]any),
				map[string]any{"stream": "recent-events", "replicas": 3, "growth_bytes_per_hour": float64(testHubGrowth) / 4, "max_bytes": 6 << 30, "discard": "old"})
			hub["sizing"] = map[string]any{"need_bytes": 1 << 40, "claim_bytes": 1280 << 30}
			if err := writeIndentedJSON(filepath.Join(dir, campaignHubStoreFile), hub); err != nil {
				t.Fatal(err)
			}
		}}
		return tc, tc.runOn(kube, tc.tools, tc.start...)
	}
	tc, err := dry(nil)
	if err != nil {
		t.Fatalf("the dry run ended with %v; it printed:\n%s", err, &tc.out)
	}
	st := tc.stateNow()
	for _, j := range st.Jobs {
		if j.Role != campaignRoleShape {
			continue
		}
		args := tc.cluster.jobs[j.Name].args
		size := map[bool]string{true: "9600s", false: ""}[j.Kind.firstSteps()]
		if slices.Contains(args, "--hub-claim-bytes") || argAfter(args, "--prewarm-past-60-size") != size || j.Store != nil {
			t.Errorf("the dry run's %s %s run takes --hub-claim-bytes %q and --prewarm-past-60-size %q, want none and %q", j.Shape, j.Kind,
				argAfter(args, "--hub-claim-bytes"), argAfter(args, "--prewarm-past-60-size"), size)
		}
	}
	posted, _, err := readStepFile[campaignHubFile](filepath.Join(tc.state, campaignHubGrowthFile), "hub growth", "a hub-growth.json", false)
	if err != nil || len(posted.Streams) != 3 || *posted.Streams[1].GrowthBytesPerHour != testHubGrowth || posted.Streams[0].Discard != "new" ||
		posted.Streams[2].Stream != "recent-events" || *posted.Streams[2].GrowthBytesPerHour != float64(testHubGrowth)/4 || posted.Streams[2].MaxBytes != 6<<30 || posted.Streams[2].Discard != "old" {
		t.Errorf("the dry run posted %+v (%v), want each stream's growth, limit and discard", posted, err)
	}
	stores, _, err := readStepFile[struct {
		Runs []struct {
			Run      string `json:"run"`
			HubClaim struct {
				Basis   string  `json:"basis"`
				Bytes   float64 `json:"bytes"`
				ClaimGi int     `json:"claim_gi"`
			} `json:"hub_claim"`
			Window string         `json:"step_4_window"`
			Step4  *campaignStep4 `json:"step_4_plan"`
		} `json:"runs"`
		First []struct {
			Shape      string                `json:"shape"`
			Least      []campaignStreamBytes `json:"least"`
			LeastBytes float64               `json:"least_bytes"`
			Full       []campaignStreamBytes `json:"full"`
			FullBytes  float64               `json:"full_bytes"`
		} `json:"first_runs"`
		Room campaignRoom `json:"room"`
	}](filepath.Join(tc.state, "dry-run-stores.json"), "stores", "the dry run's stores", false)
	if err != nil || len(stores.Runs) != len(shapeJobs(st, 0)) || len(stores.First) != 7 || stores.Room.Storage == nil {
		t.Fatalf("the dry run posted the stores %+v (%v), want each of its %d runs, the 7 first runs and the room", stores, err, len(shapeJobs(st, 0)))
	}
	for _, r := range stores.Runs {
		if j := jobOfName(st, r.Run); r.HubClaim.Basis != "every_byte_sent" || r.HubClaim.Bytes != 1<<40 || r.HubClaim.ClaimGi != 1280 ||
			(j.Kind.firstSteps() && (r.Window != "9600s" || r.Step4 == nil || r.Step4.Rate != 7.5e8)) {
			t.Errorf("the dry run posted its run %s's store as %+v, want every byte sent (1 TiB, a 1,280 GiB claim), and on a first run the 9,600 s step-4 window at 750,000,000 B/s", r.Run, r)
		}
	}
	prod := stores.First[0]
	least := []campaignStreamBytes{{Stream: "revisions", Bytes: 10 << 30}, {Stream: "events", Bytes: float64(testHubGrowth) * 21690 / 3600}, {Stream: "recent-events", Bytes: 6 << 30}}
	full := []campaignStreamBytes{{Stream: "revisions", Bytes: 10 << 30}, {Stream: "events", Bytes: float64(testHubGrowth) * 24490 / 3600}, {Stream: "recent-events", Bytes: 6 << 30}}
	leastBytes, fullBytes := 136.5*testGiB, 10*testGiB+float64(testHubGrowth)*24490/3600+6*testGiB
	if prod.Shape != "prod-32" || !slices.Equal(prod.Least, least) || !slices.Equal(prod.Full, full) ||
		prod.LeastBytes != leastBytes || prod.FullBytes < fullBytes-1 || prod.FullBytes > fullBytes+1 {
		t.Errorf("the dry run posted prod-32's first run's stores as %+v, want the least %v (%.0f bytes) and the full %v (%.0f bytes)",
			prod, least, leastBytes, full, fullBytes)
	}
	counted := newTestCampaign(t, nil)
	table := testShapeTable()
	large := testTableShapeAt(table, 1)
	large["scope"], large["restarts"] = tableScopeRerank, []any{"restart:DISPATCH_MEANING_PREWARM_SCOPE=graphs"}
	counted.start = append(dropFlags(counted.start, "-hub-growth", "-table"), "-hub-growth", filepath.Join(tc.state, campaignHubGrowthFile),
		"-cold-read-rate", "7.5e8", "-prewarm-probe-ms", "0.1", "-table", writeShapeTable(t, t.TempDir(), table))
	if err := counted.run(counted.start...); err != nil {
		t.Fatalf("the campaign using the dry run's measured growth ended with %v; it printed:\n%s", err, &counted.out)
	}
	countedState := counted.stateNow()
	for _, want := range []struct {
		shape string
		full  float64
		bytes float64
	}{
		{"prod-32", 9600, 10*testGiB + float64(testHubGrowth)*27690/3600 + 6*testGiB},
		{"large-48", 3600, 136.5 * testGiB},
	} {
		j := jobOfState(countedState, want.shape, shapeKindFirst)
		if j == nil || j.Store == nil {
			t.Fatalf("the campaign recorded no first-run store for %s; it printed:\n%s", want.shape, &counted.out)
		}
		if s := j.Store; s.BeforeStep4S != 18090 || s.FullS != want.full || s.Step4S != want.full ||
			s.Bytes < want.bytes-1 || s.Bytes > want.bytes+1 || s.FullBytes < want.bytes-1 || s.FullBytes > want.bytes+1 {
			t.Errorf("%s's first run takes %+v, want 18,090 s before step 4 and its full %.0f s, %.0f bytes from measured growth, not the dry run's 1 TiB sent",
				want.shape, s, want.full, want.bytes)
		}
		if want.shape == "large-48" && (j.Step4 == nil || j.Step4.StepOneSessions != 1 || j.Step4.Sessions != 3 || j.Step4.Rate != 2.25e9) {
			t.Errorf("large-48's step 4 is %+v, want 3 sessions against step 1's 1 and the 750,000,000 B/s rate scaled to 2,250,000,000 B/s", j.Step4)
		}
	}
	cache := jobOfState(countedState, "ep-32-cache", shapeKindFirst)
	if cache == nil {
		t.Fatalf("the campaign ran %v, want ep-32-cache's first run", shapeJobs(countedState, 0))
	}
	cacheArgs := counted.cluster.jobs[cache.Name].args
	wantPrewarm := "stop:DISPATCH_MEANING_PREWARM_SCOPE=rerank,DISPATCH_MEANING_PREWARM_SESSIONS=1,restart:DISPATCH_MEANING_PREWARM_SESSIONS=1,restart:DISPATCH_MEANING_PREWARM_SCOPE=graphs,DISPATCH_MEANING_PREWARM_SESSIONS=3"
	production := checkArgs(cacheArgs, "--production-env")
	if argAfter(cacheArgs, "--prewarm") != wantPrewarm || argAfter(cacheArgs, "--prewarm-past-60") != "stop" ||
		!slices.Contains(production, "DISPATCH_MEANING_PREWARM_SCOPE=rerank") || !slices.Contains(production, "DISPATCH_MEANING_PREWARM_SESSIONS=1") ||
		cache.Step4 == nil || cache.Step4.Step != "stop" || cache.Step4.StepOneSessions != 1 || cache.Step4.Sessions != 1 {
		t.Errorf("ep-32-cache's first run takes %v and step 4 %+v, want step 1 in rerank with 1 session, then only stop-rerank (1), restart-rerank (1), restart-graphs (3), with the stop extended",
			cacheArgs, cache.Step4)
	}
	var cacheScopes []string
	var cacheSessions []int
	for _, s := range cache.PrewarmSessions {
		cacheScopes, cacheSessions = append(cacheScopes, s.Scope), append(cacheSessions, s.Sessions)
	}
	if !slices.Equal(cacheScopes, []string{tableScopeRerank, tableScopeRerank, "graphs"}) || !slices.Equal(cacheSessions, []int{1, 1, 3}) {
		t.Errorf("ep-32-cache records the restart scopes %v and sessions %v, want rerank, rerank, graphs at 1, 1, 3 sessions", cacheScopes, cacheSessions)
	}
	tc, err = dry(map[string][]string{"alone-32/first": {"no-growth"}})
	if err == nil || !strings.Contains(err.Error(), "measured no hub store growth by stream") || !strings.Contains(err.Error(), jobOfState(tc.stateNow(), "alone-32", shapeKindFirst).Name) {
		t.Errorf("the dry run whose alone-32 run measured no growth ended with %v, want its failure naming the run", err)
	}
	tc, err = dry(map[string][]string{tableCopyPrepared: {"job-fails", "job-fails"}})
	var exit exitStatusError
	if st := tc.stateNow(); !errors.As(err, &exit) || exit.status != campaignExitStopped || st.Outcome == nil ||
		!strings.Contains(err.Error(), st.Outcome.Stopped) || !strings.Contains(st.Outcome.Stopped, "copy prepared (Job ") {
		t.Errorf("the dry run whose copy failed before any run ended with %v and the outcome %+v, want the copy's failure as its stop", err, st.Outcome)
	}
	if _, err := os.Stat(filepath.Join(tc.state, campaignResultFile)); err != nil {
		t.Errorf("the dry run whose copy failed wrote no results: %v", err)
	}
}
