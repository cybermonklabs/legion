package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestCampaignDryRunPostsEachSearchRoutesDegradedShareByCause(t *testing.T) {
	t.Parallel()
	tc := newTestCampaign(t, nil)
	tc.start = testDryRunStart(tc.start)
	const related = "GET /api/v1/issues/{key}/related"
	cold := searchDegradedMeaningPartial + ".graph_cold"
	tc.tools.searchLines = map[string][]measure{
		"prod-32": slices.Concat(testSearchRouteLines(testDegradedRoute, 1000, map[string]float64{searchClassBusy: 30, searchClassEmbedderUnavailable: 12, cold: 3}),
			testSearchRouteLines(related, 500, map[string]float64{searchClassEmbedderUnavailable: 1})),
		"alone-32": testSearchRouteLines(testDegradedRoute, 2000, map[string]float64{searchClassBusy: 4, searchClassEmbedderUnavailable: 6, cold: 20}),
	}
	if err := tc.run(tc.start...); err != nil {
		t.Fatalf("the dry run ended with %v; it printed:\n%s", err, &tc.out)
	}
	st := tc.stateNow()
	type want struct {
		count, answers  int64
		shape           string
		outside, spends bool
	}
	wants := map[string]map[string]want{
		testDegradedRoute: {searchClassBusy: {30, 1000, "prod-32", true, true}, searchClassEmbedderUnavailable: {12, 1000, "prod-32", true, true},
			cold: {20, 2000, "alone-32", true, true}},
		related: {searchClassEmbedderUnavailable: {1, 500, "prod-32", true, false}},
	}
	posted, _, err := readStepFile[campaignDegraded](filepath.Join(tc.state, campaignDegradedFile), "degraded causes", "a degraded-causes.json", false)
	if err != nil || len(posted.Routes) != len(wants) {
		t.Fatalf("the dry run posted %+v (%v), want each of the routes %v", posted, err, slices.Sorted(maps.Keys(wants)))
	}
	for _, r := range posted.Routes {
		if len(r.Causes) != len(wants[r.Route]) {
			t.Errorf("the dry run posted %s's causes %+v, want %v", r.Route, r.Causes, wants[r.Route])
		}
		for _, e := range r.Causes {
			w, ok := wants[r.Route][e.Cause]
			if j := jobOfState(st, w.shape, shapeKindFirst); !ok || e.Count != w.count || e.Answers != w.answers || j == nil || e.Run != j.Name ||
				e.Share != float64(w.count)/float64(w.answers) || (e.Outside != "") != w.outside || e.SpendsP99 != w.spends {
				t.Errorf("the dry run posted %s's %s as %+v, want %d of %d answers from %s's first run, outside the shape %t, spending the p99 budget %t",
					r.Route, e.Cause, e, w.count, w.answers, w.shape, w.outside, w.spends)
			}
		}
	}
	if !strings.Contains(tc.out.String(), "-degraded-ruling") {
		t.Errorf("the dry run did not post that a campaign waits for the database owner's ruling on the causes outside the shape; it printed:\n%s", &tc.out)
	}
}

func TestCampaignStartsNoRunUntilTheOwnerRulesOnACauseOutsideTheShape(t *testing.T) {
	t.Parallel()
	const ruling = "dispatch://example/comment/degraded-ruling"
	for _, tc := range []struct {
		name   string
		counts map[string]int64
		waits  bool
	}{
		{"the stub embedder's timing", map[string]int64{searchClassEmbedderUnavailable: 12, searchClassBusy: 3}, true},
		{"the harness", map[string]int64{searchDegradedMeaningPartial + ".graph_cold": 10}, true},
		{"the want of a search slot", map[string]int64{searchClassBusy: 22}, true},
		{"the shape's own causes", map[string]int64{searchClassBusy: 9, searchClassMeaningTimeout: 20, searchClassEmbedderUnavailable: 9,
			searchDegradedMeaningPartial + ".graph_missing": 9}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newTestCampaign(t, nil)
			testDegradedCauses(t, filepath.Dir(argAfter(c.start, "-dry-run-shared")), tc.counts)
			err := c.run(c.start...)
			if !tc.waits {
				if err != nil || len(c.cluster.creates) == 0 {
					t.Fatalf("the campaign ended with %v and made %v, want its runs made; it printed:\n%s", err, c.cluster.creates, &c.out)
				}
				if err := c.run("-state", c.state, "-resume", "-degraded-ruling", ruling); err == nil || !strings.Contains(err.Error(), "-degraded-ruling") {
					t.Errorf("-degraded-ruling with no cause waiting for it ended with %v, want its refusal", err)
				}
				return
			}
			var exit exitStatusError
			if !errors.As(err, &exit) || exit.status != campaignExitWaits || !strings.Contains(err.Error(), testDegradedRoute) || len(c.cluster.creates) != 0 {
				t.Fatalf("the campaign ended with %v and made %v, want it to wait, naming %s, before any create; it printed:\n%s", err, c.cluster.creates, testDegradedRoute, &c.out)
			}
			if err := c.run("-state", c.state, "-resume"); !errors.As(err, &exit) || exit.status != campaignExitWaits || len(c.cluster.creates) != 0 {
				t.Fatalf("taken up with no ruling, the campaign ended with %v and made %v, want it to wait still", err, c.cluster.creates)
			}
			if err := c.run("-state", c.state, "-resume", "-degraded-ruling", " "); err == nil || !strings.Contains(err.Error(), "-degraded-ruling") {
				t.Errorf("an empty -degraded-ruling ended with %v, want its refusal", err)
			}
			if err := c.run("-state", c.state, "-resume", "-degraded-ruling", ruling); err != nil || len(c.cluster.creates) == 0 {
				t.Fatalf("with the database owner's ruling the campaign ended with %v and made %v, want its runs made; it printed:\n%s", err, c.cluster.creates, &c.out)
			}
			if st := c.stateNow(); st.DegradedRuling != ruling {
				t.Errorf("the state keeps the ruling %q, want %q", st.DegradedRuling, ruling)
			}
			if b, err := os.ReadFile(filepath.Join(c.state, campaignResultFile)); err != nil || !strings.Contains(string(b), ruling) {
				t.Errorf("the result does not post the database owner's ruling %s: %v\n%s", ruling, err, b)
			}
		})
	}
}

func TestBusySearchesSpendTheOutsideShapeBudget(t *testing.T) {
	t.Parallel()
	tc := newTestCampaign(t, nil)
	testDegradedCauses(t, filepath.Dir(argAfter(tc.start, "-dry-run-shared")), map[string]int64{searchClassBusy: 22})
	err := tc.run(tc.start...)
	var exit exitStatusError
	if !errors.As(err, &exit) || exit.status != campaignExitWaits || !strings.Contains(err.Error(), "busy") || len(tc.cluster.creates) != 0 {
		t.Fatalf("2.2%% busy: %v, creates %v, want the outside-shape wait before every create", err, tc.cluster.creates)
	}
}

func TestPaidCampaignNeedsSeedSharedsCountedRunAndEveryReading(t *testing.T) {
	t.Parallel()
	for _, broken := range []string{"complete", "missing", "not counted", "deciding reading", "void reading", "outside share", "no search route", "restarts without a record", "no planned step"} {
		t.Run(broken, func(t *testing.T) {
			t.Parallel()
			tc := newTestCampaign(t, nil)
			tc.start = dropFlags(tc.start, "-dry-run-shared")
			var flags []string
			dir := t.TempDir()
			lines := []measure{
				{ID: measureDBCPUP95, State: measureFail, Gated: true},
				{ID: measureDBCPUMax, State: measurePass, Gated: true},
				{ID: "family.search.read.p95", State: measurePass, Gated: true},
				{ID: "family.search.read.p99", State: measurePass, Gated: true},
				{ID: "family.search.read.5xx_rate", State: measurePass, Gated: true},
				{ID: "route.GET /api/v1/search.p95", State: measurePass, Gated: true},
				{ID: "route.GET /api/v1/search.p99", State: measurePass, Gated: true, Basis: &measureBasis{Total: 1000}},
				{ID: "route.GET /api/v1/search.5xx_rate", State: measurePass, Gated: true},
				{ID: "route.GET /api/v1/search.degraded.busy", State: measurePass, Value: new(0.0)},
				{ID: "void.disk.write_limit", State: measurePass},
				{ID: "void.search.graph_not_walkable", State: measurePass},
				{ID: "void.dispatch.server.cpu_p95", State: measurePass},
				{ID: "void.embed.query.p50", State: measurePass},
				{ID: "void.embed.query.p95", State: measurePass},
				{ID: "void.embed.query.p99", State: measurePass},
				{ID: "void.embed.vectors_dropped", State: measurePass},
				{ID: "void.search.cold_graph", State: measurePass},
				{ID: "void.server_metrics", State: measurePass},
				{ID: "void.search.GET /api/v1/search.request_lines", State: measurePass},
				{ID: "route.GET /api/v1/search.degraded.embedder_unavailable", State: measurePass, Value: new(0.0)},
				{ID: "route.GET /api/v1/search.degraded.meaning_timeout", State: measurePass, Value: new(0.0)},
				{ID: "route.GET /api/v1/search.degraded.other", State: measurePass, Value: new(0.0)},
			}
			switch broken {
			case "deciding reading":
				lines[2].State = measureUnmeasured
			case "void reading":
				lines[9].State = measureUnmeasured
			case "outside share":
				lines[8].Value = new(22.0)
			case "no search route":
				lines = slices.DeleteFunc(lines, func(m measure) bool { return strings.HasPrefix(m.ID, "route.") })
			}
			if err := writeIndentedJSON(filepath.Join(dir, reportFile), report{Measures: lines}); err != nil {
				t.Fatal(err)
			}
			run := shapeRun{Dir: dir, Counted: broken != "not counted", Record: shapeRunRecord{Kind: shapeKindFirst},
				Planned: []string{shapeRecordFile, afterHourFile, "prewarm-restart.json", "prewarm-restart-2.json"}}
			switch broken {
			case "restarts without a record":
				run.Lacks = run.Planned[2:]
			case "no planned step":
				run.Planned = nil
			}
			sum := shapesSummary{Shapes: []shapeResult{{Name: "seed-shared", Case: shapeShared, Runs: []shapeRun{run}}}, Recalls: []shapeRecall{{}}}
			file := filepath.Join(dir, shapesReportFile)
			if err := writeIndentedJSON(file, sum); err != nil {
				t.Fatal(err)
			}
			testDryRunFinalListing(t, file)
			if broken != "missing" {
				flags = append(flags, "-dry-run-shared", file)
			}
			err := tc.run(append(tc.start, flags...)...)
			if broken == "complete" {
				if err != nil || len(tc.cluster.creates) == 0 {
					t.Fatalf("counted fail with complete readings must allow runs: %v, %v", err, tc.cluster.creates)
				}
			} else if err == nil || len(tc.cluster.creates) != 0 {
				t.Fatalf("%s: %v, creates %v; want refusal before any create", broken, err, tc.cluster.creates)
			}
			for _, want := range map[string][]string{
				"missing":                   {"-dry-run-shared", "seed-shared", "shapes-report"},
				"not counted":               {"shared half", "seed-shared", "counted"},
				"deciding reading":          {"shared half", "seed-shared", "family.search.read.p95"},
				"void reading":              {"shared half", "seed-shared", "void.disk.write_limit"},
				"no search route":           {"shared half", "seed-shared", "route.*.p99"},
				"outside share":             {"shared", "seed-shared", "busy"},
				"restarts without a record": {"shared half", "seed-shared", "prewarm-restart.json, prewarm-restart-2.json"},
				"no planned step":           {"shared half", "seed-shared", "nothing names its planned steps"},
			}[broken] {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("%s: the refusal %q does not name %q", broken, err, want)
				}
			}
		})
	}
}

func TestCampaignKeepsItsDryRunReportsOutsideTheirSourceDirectories(t *testing.T) {
	t.Parallel()
	tc := newTestCampaign(t, nil)
	root := filepath.Dir(argAfter(tc.start, "-dry-run-shared"))
	testDegradedCauses(t, root, map[string]int64{searchClassBusy: 22})
	var exit exitStatusError
	if err := tc.run(tc.start...); !errors.As(err, &exit) || exit.status != campaignExitWaits {
		t.Fatalf("the outside-shape wait: %v", err)
	}
	st := tc.stateNow()
	if st.Config.RehearsalReport == argAfter(tc.start, "-rehearsal-report") || st.Config.DryRunShared == argAfter(tc.start, "-dry-run-shared") {
		t.Fatal("the campaign still depends on the dry-run reports' source files")
	}
	if err := os.RemoveAll(filepath.Join(root, "dry-run-shared")); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"dry-run-shared.json", "instances-after.json"} {
		if err := os.Remove(filepath.Join(root, name)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := readCampaignDryRunShared(st.Config.DryRunShared); err != nil {
		t.Fatalf("the campaign lost its stored dry-run readings: %v", err)
	}
}

func TestDryRunCompletenessRefusesAnOverScheduledMinuteWithoutVoidingIt(t *testing.T) {
	t.Parallel()
	for _, source := range []string{"replay", "neighbour"} {
		for _, share := range []float64{1.04, 1.06} {
			t.Run(fmt.Sprintf("%s/%.2f", source, share), func(t *testing.T) {
				t.Parallel()
				tc := newTestCampaign(t, nil)
				file := argAfter(tc.start, "-dry-run-shared")
				var sum shapesSummary
				if err := readJSONFile(file, &sum); err != nil {
					t.Fatal(err)
				}
				run := &sum.Shapes[0].Runs[0]
				var f map[string]any
				b, _ := json.Marshal(run)
				if err := json.Unmarshal(b, &f); err != nil {
					t.Fatal(err)
				}
				f["schedule_over"] = []map[string]any{{"source": source, "minute": 7, "share": share}}
				b, _ = json.Marshal(f)
				if err := json.Unmarshal(b, run); err != nil {
					t.Fatal(err)
				}
				if err := writeIndentedJSON(file, sum); err != nil {
					t.Fatal(err)
				}
				_, err := readCampaignDryRunShared(argAfter(tc.start, "-dry-run-shared"))
				if share == 1.04 {
					if err != nil {
						t.Fatal(err)
					}
				} else if err == nil || !strings.Contains(err.Error(), "shared") || !strings.Contains(err.Error(), "7") || !strings.Contains(err.Error(), "1.060") {
					t.Fatalf("over-scheduled minute: %v", err)
				}
			})
		}
	}
}

func TestDryRunCompletenessNeedsAFinalListingWithNoOwnInstance(t *testing.T) {
	t.Parallel()
	for _, broken := range []string{"none", "leftover", "other campaign", "failed listing", "before run", "before delete"} {
		t.Run(broken, func(t *testing.T) {
			t.Parallel()
			tc := newTestCampaign(t, nil)
			file := argAfter(tc.start, "-dry-run-shared")
			after := map[string]any{"listed_at": "2026-12-21T12:00:00Z", "last_instance_step_at": "2026-12-21T11:00:00Z",
				"completed": true, "campaign_instances": []any{}, "prefix": "example-scratch-campaign-", "names": []string{}, "instances": []any{}}
			switch broken {
			case "leftover":
				after["names"] = []string{"example-scratch-campaign-d1-c1-abcdef"}
				after["instances"] = []map[string]any{{"name": "example-scratch-campaign-d1-c1-abcdef", "delete_after": "2026-12-22T12:00:00Z"}}
				after["campaign_instances"], after["completed"] = after["instances"], false
			case "other campaign":
				after["names"] = []string{"example-scratch-other-d1-c1-abcdef"}
				after["instances"] = []map[string]any{{"name": "example-scratch-other-d1-c1-abcdef"}}
			case "failed listing":
				after["unmeasured"] = "Admin API refused the listing"
			case "before run":
				after["listed_at"] = "2026-12-01T11:00:00Z"
				var sum shapesSummary
				if err := readJSONFile(file, &sum); err != nil {
					t.Fatal(err)
				}
				runDir := sum.Shapes[0].Runs[0].Dir
				var rep report
				if err := readJSONFile(filepath.Join(runDir, reportFile), &rep); err != nil {
					t.Fatal(err)
				}
				rep.Run.Window.To = at(t, "2026-12-01T12:00:00Z")
				if err := writeIndentedJSON(filepath.Join(runDir, reportFile), rep); err != nil {
					t.Fatal(err)
				}
				after["last_instance_step_at"] = "2026-12-01T10:00:00Z"
			case "before delete":
				after["last_instance_step_at"] = "2026-12-21T13:00:00Z"
			}
			if err := writeIndentedJSON(filepath.Join(filepath.Dir(file), "instances-after.json"), after); err != nil {
				t.Fatal(err)
			}
			_, err := readCampaignDryRunShared(argAfter(tc.start, "-dry-run-shared"))
			if broken == "none" || broken == "other campaign" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), "instances-after") {
				t.Fatalf("%s: %v", broken, err)
			}
			if broken == "leftover" && (!strings.Contains(err.Error(), "example-scratch-campaign-d1-c1-abcdef") || !strings.Contains(err.Error(), "2026-12-22T12:00:00Z") || !strings.Contains(err.Error(), "resume the campaign after that time to list again")) {
				t.Fatalf("leftover and delete time not named: %v", err)
			}
		})
	}
}

func TestCampaignPostsSharedHalfIdentityBesideAnEmptyPaidColumn(t *testing.T) {
	t.Parallel()
	tc := newTestCampaign(t, nil)
	file := argAfter(tc.start, "-dry-run-shared")
	var sum shapesSummary
	if err := readJSONFile(file, &sum); err != nil {
		t.Fatal(err)
	}
	run := &sum.Shapes[0].Runs[0]
	run.Record.SQLProxy = &shapeSQLProxy{Image: "example.invalid/proxy:2.26.2" + testDigest}
	if err := writeIndentedJSON(file, sum); err != nil {
		t.Fatal(err)
	}
	var rep report
	if err := readJSONFile(filepath.Join(run.Dir, reportFile), &rep); err != nil {
		t.Fatal(err)
	}
	rep.Run.HarnessImageRef, rep.Run.HarnessCommit, rep.Run.ServerCommit = "example.invalid/half"+testDigest, "harness-source", "server-source"
	rep.Run.Multiples.Rate = 10
	rep.Fleet = &reportFleet{Peers: []fleetPeer{{Build: "dispatch-half"}}}
	if err := writeIndentedJSON(filepath.Join(run.Dir, reportFile), rep); err != nil {
		t.Fatal(err)
	}
	if err := tc.run(tc.start...); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"First paid run (fill by hand)", "example.invalid/half", "harness-source", "server-source", "dispatch-half", "| Rate multiple | 10 |", "example.invalid/proxy"} {
		if !strings.Contains(testCampaignResult(t, tc), want) {
			t.Errorf("shared-half comparison lacks %q", want)
		}
	}
}

// A table without a shared shape compares no run with the dry run's shared one, so its start needs none.
func TestCampaignWithoutASharedShapeNeedsNoSharedDryRun(t *testing.T) {
	t.Parallel()
	tc := newTestCampaign(t, nil)
	table := testShapeTable()
	table["shapes"] = []any{testTableShapeAt(table, 2), testTableShapeAt(table, 3)}
	table["ladders"] = map[string]any{"alone": []any{}}
	delete(table, "ladder_disk_limits")
	tc.start[slices.Index(tc.start, "-table")+1] = writeShapeTable(t, t.TempDir(), table)
	tc.start = append(dropFlags(tc.start, "-dry-run-shared", "-neighbour-schema-args"), "-first-wave-waits", "n4-48")
	if err := tc.run(tc.start...); err != nil {
		t.Fatalf("the campaign of two shapes alone ended with %v; it printed:\n%s", err, &tc.out)
	}
	if made := testShapeRunsMade(tc); made < 2 {
		t.Errorf("the campaign of two shapes alone made %d runs", made)
	}
}

func TestCampaignTakesTheLaterStepsInTheRunsThatItsTableNames(t *testing.T) {
	t.Parallel()
	tc := newTestCampaign(t, nil)
	table := testShapeTable()
	alone, n4 := testTableShapeAt(table, 2), testTableShapeAt(table, 3)
	alone["later_steps"], n4["later_steps"] = []any{"second"}, []any{"first", "second"}
	table["shapes"] = []any{alone, n4}
	table["ladders"] = map[string]any{"alone": []any{}}
	delete(table, "ladder_disk_limits")
	tc.start[slices.Index(tc.start, "-table")+1] = writeShapeTable(t, t.TempDir(), table)
	tc.start = append(dropFlags(tc.start, "-dry-run-shared", "-neighbour-schema-args"), "-first-wave-waits", "n4-48")
	if err := tc.run(tc.start...); err != nil {
		t.Fatalf("the campaign ended with %v; it printed:\n%s", err, &tc.out)
	}
	got := map[string]string{}
	for _, j := range tc.cluster.jobs {
		if j.role == campaignRoleShape {
			got[j.shape+"/"+string(j.kind)] += argAfter(j.args, "--headroom") + " " + argAfter(j.args, "--prewarm") + ";"
		}
	}
	steps := "1.2,1.5 restart:DISPATCH_MEANING_PREWARM_SESSIONS=3;"
	if want := map[string]string{"alone-32/first": " ;", "n4-48/first": steps, "alone-32/second": steps, "alone-32/control": " ;", "alone-32/control-delay": " ;"}; !maps.Equal(got, want) {
		t.Errorf("the runs took the headroom and restart steps %q, want them where the table's later_steps names the run, and no run made again for a step that it had not to take: %q", got, want)
	}
}

// TestCampaignTakesTheLastRestartInTheSecondRunAlone: the second run takes it behind every other step, and the report
// misses its file in no other run.
func TestCampaignTakesTheLastRestartInTheSecondRunAlone(t *testing.T) {
	t.Parallel()
	tc := newTestCampaign(t, nil)
	table := testShapeTable()
	const last = "restart:" + tableVectorArmsEnv + "=off"
	alone := testTableShapeAt(table, 2)
	alone["later_steps"], alone["restarts"], alone["second_run_last_restart"] = []any{"first", "second"}, []any{"restart", last}, last
	table["shapes"] = []any{alone, testTableShapeAt(table, 3)}
	table["ladders"] = map[string]any{"alone": []any{}}
	delete(table, "ladder_disk_limits")
	path := writeShapeTable(t, t.TempDir(), table)
	tc.start[slices.Index(tc.start, "-table")+1] = path
	tc.start = append(dropFlags(tc.start, "-dry-run-shared", "-neighbour-schema-args"), "-first-wave-waits", "n4-48")
	if err := tc.run(tc.start...); err != nil {
		t.Fatalf("the campaign ended with %v; it printed:\n%s", err, &tc.out)
	}
	got := map[string]string{}
	for _, j := range tc.cluster.jobs {
		if j.role == campaignRoleShape && j.shape == "alone-32" {
			got[string(j.kind)] += argAfter(j.args, "--headroom") + " " + argAfter(j.args, "--prewarm") + " " + argAfter(j.args, "--prewarm-last") + ";"
		}
	}
	const sessions = "DISPATCH_MEANING_PREWARM_SESSIONS=3"
	if want := map[string]string{"first": "1.2,1.5 restart:" + sessions + " ;", "second": "1.2,1.5 restart:" + sessions + "," + last + "," + sessions + " restart-2;",
		"control": "  ;", "control-delay": "  ;"}; !maps.Equal(got, want) {
		t.Errorf("the runs of alone-32 took the headroom steps, the restarts and the last one %q, want the last one in the second run alone: %q", got, want)
	}
	read, err := readShapeTable(path)
	if err != nil {
		t.Fatal(err)
	}
	shape, _ := read.shape("alone-32")
	if kind := shape.longestRun(); kind != shapeKindSecond {
		t.Errorf("the run that holds an instance the longest is the %s one, want the second, which takes one restart more", kind)
	}
	for kind, want := range map[shapeRunKind][]string{shapeKindFirst: {"prewarm-restart.json"}, shapeKindSecond: {"prewarm-restart.json", "prewarm-restart-2.json"}} {
		if got := tableRestarts(read, shapeRunArg{Name: "alone-32", Case: shapeAlone}, kind); !slices.Equal(got, want) {
			t.Errorf("the report looks for the restarts %q in the %s run, want %q", got, kind, want)
		}
	}
}
