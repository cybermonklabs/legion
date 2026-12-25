package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestShapeTableReadsEachShapeAndEachCasesLadder(t *testing.T) {
	table, err := readShapeTable(writeShapeTable(t, t.TempDir(), testShapeTable()))
	if err != nil {
		t.Fatal(err)
	}
	if len(table.Shapes) != 7 {
		t.Fatalf("read %d shapes, want 7", len(table.Shapes))
	}
	cache, ok := table.shape("ep-32-cache")
	if !ok || cache.DataCacheGB != 1500 || cache.Scope != "rerank" || len(cache.Restarts) != 3 || cache.Case != shapeAlone {
		t.Fatalf("ep-32-cache read as %+v (found %v), want an alone shape with its data cache, scope and three prewarm steps", cache, ok)
	}
	n4, _ := table.shape("n4-48")
	if n4.Derive == nil || n4.Derive.DiskType != "HYPERDISK_BALANCED" || n4.IOPS != 70000 {
		t.Fatalf("n4-48 read as %+v, want its derive onto Hyperdisk and its IOPS", n4)
	}
	for _, want := range []struct {
		c          shapeCase
		tier, name string
		base       string
	}{{shapeShared, "db-custom-96-638976", "shared-96", "prod-32"}, {shapeAlone, "db-custom-64-425984", "alone-64", "alone-32"}, {shapeAlone, "db-custom-96-638976", "alone-96", "alone-32"}} {
		ladder, err := table.ladderShape(want.c, want.tier)
		base, _ := table.shape(want.base)
		if err != nil || ladder.Name != want.name || ladder.Tier != want.tier || ladder.Case != want.c || ladder.Copy != tableCopyPrepared ||
			ladder.DiskType != "PD_SSD" || ladder.ReadLimitIOPS != table.LadderDiskLimits[want.tier].ReadLimitIOPS || ladder.ReadLimitIOPS == base.ReadLimitIOPS {
			t.Errorf("the %s ladder's %s read as %+v (%v), want %s's shape at the tier with the tier's own disk limits, named %s", want.c, want.tier, ladder, err, want.base, want.name)
		}
		if found, ok := table.ladderRun(want.name); !ok || found.Tier != want.tier {
			t.Errorf("the ladder run %s read as %+v (%v)", want.name, found, ok)
		}
	}
	if table.Fleet.Larger == nil || table.Fleet.Larger.Places != 4 {
		t.Fatalf("the fleet read as %+v, want its larger fleet of 4 places", table.Fleet)
	}
}

func TestShapeTableRefusesAMissingFieldOrAnUnknownValueByName(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(map[string]any)
		names  []string
	}{
		{"a missing scope", func(m map[string]any) { delete(testTableShapeAt(m, 1), "scope") }, []string{"large-48", "scope"}},
		{"a missing tier", func(m map[string]any) { delete(testTableShapeAt(m, 0), "tier") }, []string{"prod-32", "tier"}},
		{"an unknown case", func(m map[string]any) { testTableShapeAt(m, 2)["case"] = "together" }, []string{"alone-32", "case", "together"}},
		{"an unknown copy", func(m map[string]any) { testTableShapeAt(m, 0)["copy"] = "fresh" }, []string{"prod-32", "copy", "fresh"}},
		{"an unknown restart", func(m map[string]any) { testTableShapeAt(m, 5)["restarts"] = []any{"reboot"} }, []string{"ep-32-cache", "reboot"}},
		{"a restart setting the session count", func(m map[string]any) {
			testTableShapeAt(m, 0)["restarts"] = []any{"restart:DISPATCH_MEANING_PREWARM_SESSIONS=4"}
		}, []string{"prod-32", "DISPATCH_MEANING_PREWARM_SESSIONS"}},
		{"a dispatch_env setting the session count", func(m map[string]any) {
			testTableShapeAt(m, 1)["dispatch_env"] = map[string]any{"DISPATCH_MEANING_PREWARM_SESSIONS": "4"}
		}, []string{"large-48", "DISPATCH_MEANING_PREWARM_SESSIONS"}},
		{"a dispatch_env setting the graph builds' memory", func(m map[string]any) {
			testTableShapeAt(m, 0)["dispatch_env"] = map[string]any{"DISPATCH_MEANING_GRAPH_BUILD_MEMORY": "8GB"}
		}, []string{"prod-32", "DISPATCH_MEANING_GRAPH_BUILD_MEMORY"}},
		{"a dispatch_env naming the gauge", func(m map[string]any) {
			testTableShapeAt(m, 2)["dispatch_env"] = map[string]any{"DISPATCH_DATABASE_GAUGE": "example-project:us-west1:x"}
		}, []string{"alone-32", "DISPATCH_DATABASE_GAUGE"}},
		{"a restart setting the upkeep's tables", func(m map[string]any) {
			testTableShapeAt(m, 0)["restarts"] = []any{"restart:DISPATCH_INDEX_UPKEEP_TABLES=public.meaning_vectors"}
		}, []string{"prod-32", "DISPATCH_INDEX_UPKEEP_TABLES"}},
		{"a tier whose memory the campaign does not know", func(m map[string]any) {
			testTableShapeAt(m, 5)["tier"] = "db-perf-optimized-N-6"
		}, []string{"ep-32-cache", "db-perf-optimized-N-6", "memory"}},
		{"an unknown field", func(m map[string]any) { testTableShapeAt(m, 3)["throughput_mbps"] = 1200 }, []string{"n4-48", "throughput_mbps"}},
		{"Hyperdisk with no IOPS", func(m map[string]any) { delete(testTableShapeAt(m, 4), "iops") }, []string{"n4-48-inrow", "iops"}},
		{"a derived copy with no derive", func(m map[string]any) { delete(testTableShapeAt(m, 3), "derive") }, []string{"n4-48", "derive"}},
		{"an unknown ladder tier", func(m map[string]any) { m["ladders"].(map[string]any)["alone"] = []any{"db-huge-1"} }, []string{"alone", "ladder", "db-huge-1"}},
		{"a case with no ladder", func(m map[string]any) { delete(m["ladders"].(map[string]any), "shared") }, []string{"shared", "ladder"}},
		{"a ladder of a case no shape has", func(m map[string]any) { m["ladders"].(map[string]any)["together"] = []any{} }, []string{"together"}},
		{"the one ladder of before", func(m map[string]any) { m["ladder"] = []any{"db-custom-96-638976"} }, []string{"ladder"}},
		{"a ladder tier named as a shape", func(m map[string]any) { testTableShapeAt(m, 6)["name"] = "shared-96" }, []string{"shared-96"}},
		{"a layout of neither A nor A'", func(m map[string]any) { testTableShapeAt(m, 5)["layout"] = "B" }, []string{"ep-32-cache", "layout", "B"}},
		{"a fleet with no larger one", func(m map[string]any) { delete(m["fleet"].(map[string]any), "larger") }, []string{"fleet", "larger"}},
		{"a missing write limit", func(m map[string]any) { delete(testTableShapeAt(m, 0), "write_limit_mibps") }, []string{"prod-32", "write_limit_mibps"}},
		{"a ladder tier with no disk limits", func(m map[string]any) {
			delete(m["ladder_disk_limits"].(map[string]any), "db-custom-96-638976")
		}, []string{"ladder_disk_limits", "db-custom-96-638976"}},
		{"a fleet flag that is not the fleet's", func(m map[string]any) {
			m["fleet"].(map[string]any)["args"] = []any{"--dispatch-image", "example.invalid/x@sha256:00"}
		}, []string{"fleet", "--dispatch-image"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			table := testShapeTable()
			tc.change(table)
			_, err := readShapeTable(writeShapeTable(t, t.TempDir(), table))
			if err == nil {
				t.Fatalf("the table with %s was read", tc.name)
			}
			for _, name := range tc.names {
				if !strings.Contains(err.Error(), name) {
					t.Errorf("the refusal %q does not name %s", err, name)
				}
			}
		})
	}
}

func TestCampaignRunsTheFirstRunsThenTheSecondRunsWithTheirControlsAndNamesAShape(t *testing.T) {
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
		for flag, want := range map[string]string{"--warmup": "1800s", "--duration": "3600s", "--prewarm-duration": "1200s", "--prewarm-at": "300s", "--headroom-duration": "900s"} {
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
		if rc == nil || rc.Passed == nil || !*rc.Passed || len(rc.Attempts) != 1 || rc.ServerCommit != "0123456789abcdef" || rc.Depths["issue_l"] != 3000 || len(rc.Depths) != 26 {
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
		if b, err := os.ReadFile(rc.File); err != nil || !strings.Contains(string(b), `"server_commit": "0123456789abcdef"`) {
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

// Each run at the head's build records in run.json each setting production's deployment sets for its
// shape: the value its servers started with (the gauge's as cluster.sh composed it for the clone),
// the rule that gave it and whether its build took it. The base's control records none.
func TestCampaignRecordsEachRunsProductionSettingsAndTheirRules(t *testing.T) {
	tc := newTestCampaign(t, map[string][]string{"derive-1": {"fast"}})
	if err := tc.run(tc.start...); err != nil {
		t.Fatalf("the campaign ended with %v; it printed:\n%s", err, &tc.out)
	}
	st := tc.stateNow()
	recorded := map[shapeRunKind]int{}
	for _, j := range st.Jobs {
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
		if j.Kind == shapeKindControl {
			if len(rec.Settings) != 0 {
				t.Errorf("the base's control %s records production's settings %+v", j.Name, rec.Settings)
			}
			continue
		}
		inst, err := readCampaignInstance(j.Dir)
		if err != nil {
			t.Fatal(err)
		}
		want := map[string]string{"DISPATCH_DATABASE_GAUGE": "example-project:example-zone:" + inst.Name}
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
			if j.Shape == "prod-32" && s.Name == "DISPATCH_MEANING_GRAPH_BUILD_MEMORY" && (!strings.Contains(s.Rule, "212992") || !strings.Contains(s.Rule, "70997")) {
				t.Errorf("%s's graph build memory rule %q names neither db-custom-32-212992's 212992 MiB nor its shared_buffers' 70997 MiB", j.Name, s.Rule)
			}
		}
		if len(want) != 7 || !maps.Equal(got, want) {
			t.Errorf("%s records production's settings %v, want the 7 its servers started with, %v", j.Name, got, want)
		}
		recorded[j.Kind]++
	}
	if recorded[shapeKindFirst] == 0 || recorded[shapeKindSecond] == 0 {
		t.Errorf("the runs recorded production's settings by kind %v, want first and second runs among them", recorded)
	}
}

// A wave's runs match campaign-plan's, which come in its own order: each run campaign-plan's of its
// shape and kind.
func TestCampaignMatchesAWavesRunsToCampaignPlansByShapeAndKind(t *testing.T) {
	var runs []campaignPlannedRun
	for _, shape := range []string{"prod-32", "alone-32"} {
		for _, kind := range []shapeRunKind{shapeKindSecond, shapeKindControl, shapeKindControlDelay} {
			runs = append(runs, campaignPlannedRun{Shape: shape, Kind: kind})
		}
	}
	planned := []campaignPlanReadRun{{Name: "alone-32", Kind: shapeKindControlDelay}, {Name: "alone-32", Kind: shapeKindSecond},
		{Name: "alone-32", Kind: shapeKindControl}, {Name: "prod-32", Kind: shapeKindControl}, {Name: "prod-32", Kind: shapeKindSecond},
		{Name: "prod-32", Kind: shapeKindControlDelay}}
	at, err := planIndex(runs, planned)
	if want := []int{4, 3, 5, 1, 2, 0}; err != nil || !slices.Equal(at, want) {
		t.Errorf("the runs match campaign-plan's %v (%v), want %v", at, err, want)
	}
	if _, err := planIndex(append(slices.Clone(runs), campaignPlannedRun{Shape: "n4-48", Kind: shapeKindFirst}), planned); err == nil {
		t.Error("a wave with a run campaign-plan did not plan was matched")
	}
}

// A case a held shape leaves with nothing to name waits for the architect once the other case is
// decided, and the held shape's runs stop, its failed control's run again included.
func TestCampaignWaitsForTheArchitectOnABlockedCaseAndRunsNoHeldShape(t *testing.T) {
	table, err := readShapeTable(writeShapeTable(t, t.TempDir(), testShapeTable()))
	if err != nil {
		t.Fatal(err)
	}
	c := &campaign{table: table, st: &campaignState{Jobs: []*campaignJob{
		{Name: "r1", Role: campaignRoleShape, Shape: "prod-32", Kind: shapeKindControl, State: jobFailed, Failure: "BackoffLimitExceeded"}}}}
	var shapes []map[string]any
	for _, s := range table.Shapes {
		shape := map[string]any{"name": s.Name}
		if s.Name == "prod-32" {
			shape["stopped"], shape["held"] = "held: late on two dumps in a row", true
		}
		shapes = append(shapes, shape)
	}
	b, err := json.Marshal(map[string]any{"shapes": shapes, "cases": []any{
		map[string]any{"case": shapeShared, "blocked": "prod-32 is held, and no other shared shape can be named"},
		map[string]any{"case": shapeAlone, "named": "alone-32"}}})
	var rep campaignReport
	if err == nil {
		err = json.Unmarshal(b, &rep)
	}
	if err != nil {
		t.Fatal(err)
	}
	runs, outcome, done := c.decide(&rep, &campaignDump{Index: 1}, false)
	if len(runs) != 0 || done != "" || outcome == nil || !strings.Contains(outcome.Stopped, "the shared case is blocked: prod-32 is held") ||
		!strings.Contains(outcome.Stopped, "the alone case names alone-32") || !strings.Contains(outcome.Stopped, "waits for the architect") {
		t.Fatalf("the decision is runs %v, done %q, outcome %+v, want a wait for the architect naming the blocked case and the decided one", runs, done, outcome)
	}
}

// A held shape ruled first, by the database owner or by the window's ruling, leads the next dump's
// owed runs, every owed run ahead of the rest. -held-ruling takes SHAPE=RULING:REFERENCE alone,
// RULING stop, first or window, and -window-ruling SHAPE=first|stop:REFERENCE: no ruling sends a
// shape to a person.
func TestCampaignPutsAHeldShapeRuledFirstAheadOfTheOwedRuns(t *testing.T) {
	table, err := readShapeTable(writeShapeTable(t, t.TempDir(), testShapeTable()))
	if err != nil {
		t.Fatal(err)
	}
	c := &campaign{table: table, st: &campaignState{}}
	var shapes []map[string]any
	for _, s := range table.Shapes {
		shapes = append(shapes, map[string]any{"name": s.Name})
	}
	b, err := json.Marshal(map[string]any{"shapes": shapes, "rerun": []string{"alone-32"}, "next_dump": []any{
		map[string]any{"shape": "large-48", "kind": "first", "waiting_since": "2026-12-19T06:00:00Z"},
		map[string]any{"shape": "prod-32", "kind": "rerun", "waiting_since": "2026-12-20T06:00:00Z", "held_ruling": "first"},
		map[string]any{"shape": "shared-64", "kind": "rerun", "waiting_since": "2026-12-21T06:00:00Z", "held_ruling": "first"}}})
	var rep campaignReport
	if err == nil {
		err = json.Unmarshal(b, &rep)
	}
	if err != nil {
		t.Fatal(err)
	}
	runs, outcome, _ := c.decide(&rep, &campaignDump{Index: 1}, true)
	if outcome != nil || len(runs) != 4 || runs[0].Shape != "prod-32" || runs[1].Shape != "shared-64" || runs[2].Shape != "large-48" ||
		!runs[0].Owed || !runs[1].Owed || !runs[2].Owed || runs[3].Owed {
		t.Errorf("the next dump's runs are %+v (outcome %+v), want prod-32's and shared-64's ruled first ahead, then large-48's, all owed, then alone-32's rerun", runs, outcome)
	}
	for _, refused := range []string{"prod-32=first", "prod-32=later:dispatch://example/1", "db-huge-1=stop:dispatch://example/1", "prod-32",
		"prod-32=person:dispatch://example/1"} {
		if _, err := campaignHeldRuling(table, refused); err == nil {
			t.Errorf("-held-ruling %q was taken", refused)
		}
	}
	for _, taken := range []string{"prod-32=first:dispatch://example/comment/1", "prod-32=window:dispatch://example/comment/1"} {
		if shape, err := campaignHeldRuling(table, taken); err != nil || shape != "prod-32" {
			t.Errorf("-held-ruling %s gave %q, %v", taken, shape, err)
		}
	}
	for _, refused := range []string{"prod-32=first", "prod-32=window:dispatch://example/1", "prod-32=person:dispatch://example/1",
		"db-huge-1=stop:dispatch://example/1", "prod-32=stop:"} {
		if _, err := campaignWindowRuling(table, refused); err == nil {
			t.Errorf("-window-ruling %q was taken", refused)
		}
	}
	for _, taken := range []string{"prod-32=first:dispatch://example/comment/2", "prod-32=stop:dispatch://example/comment/2"} {
		if shape, err := campaignWindowRuling(table, taken); err != nil || shape != "prod-32" {
			t.Errorf("-window-ruling %s gave %q, %v", taken, shape, err)
		}
	}
}

// A run that waits for a place ends the prewarm step a running run's runner is in, an unjudged one
// too: ep-32-cache's default-scope restart after its judged line, which then skips the steps after it.
func TestCampaignEndsAnUnjudgedStepForARunWaitingForAPlace(t *testing.T) {
	tc := newTestCampaign(t, nil)
	table := testShapeTable()
	table["shapes"] = slices.Delete(table["shapes"].([]any), 3, 4)
	table["fleet"].(map[string]any)["places"] = 4
	tc.start[slices.Index(tc.start, "-table")+1] = writeShapeTable(t, t.TempDir(), table)
	tc.cluster.steps = map[string]string{"prod-32": "", "large-48": "", "alone-32": "", "n4-48-inrow": "", "shared-64": "", "ep-32-cache": "prewarm-restart-2"}
	if err := tc.run(tc.start...); err != nil {
		t.Fatalf("the campaign ended with %v; it printed:\n%s", err, &tc.out)
	}
	if j := jobOfState(tc.stateNow(), "ep-32-cache", shapeKindFirst); j == nil || j.Yielded != "prewarm-restart-2" {
		t.Errorf("ep-32-cache's first run, its runner in its unjudged default-scope restart, was told to end %q, want prewarm-restart-2 (yields %v)", j.Yielded, tc.cluster.yields)
	}
}

// A queued run's 24 hours run from its copy's ready time, n4-48's from its prepared copy's, its move
// holding no place. Past them, it is late for want of a place only where no place with room for its
// store was free in time for its clone and patch, the runs ahead of it holding them; where one was,
// and its own copy (n4-48's move) was not ready in time, it is late from its own steps. A run whose
// copy's life ends before its clone could be made goes to the next dump with the copy gone, its
// plan unmarked (shapes-report's -copy-died moves it, counting toward no stop and no hold); one whose
// move is gone is late from its own steps. A run whose copy was ready in time is held unmade until
// legion_sandbox's load is read and, where it has load, until the ruling on it: a read not done in
// time for its clone and patch, the campaign's own step, makes it late from its own steps, and a
// ruling not come in time makes it late for that ruling (late_cause for_sandbox_ruling). A run of
// a copy whose search index build broke the rule, or of a move of it, is held unmade until
// INFRA-7302's fix, and a fix not come in time makes it late for that fix (late_cause
// for_search_index_fix).
func TestCampaignClassesALateRunByItsPlaceOrItsOwnStart(t *testing.T) {
	ready := testCampaignSnapshot.Add(3 * time.Hour)
	after := func(d time.Duration) *time.Duration { return &d }
	for _, tc := range []struct {
		name                string
		shape               string
		kind                shapeRunKind
		now, life, moveLife time.Duration
		move, place, queued *time.Duration
		sandbox             string
		read                time.Duration
		unread              bool
		ruled               *time.Duration
		indexHeld           bool
		fixed               *time.Duration
		noHoldWait          bool
		late                bool
		copyFits, cloneFits bool
		dead, recallWait    bool
		lateCause           string
	}{
		{name: "no place freed in time", shape: "prod-32", now: 23*time.Hour + 55*time.Minute, late: true, copyFits: true},
		{name: "its move still under way in time", shape: "n4-48", now: 23*time.Hour + 40*time.Minute, copyFits: true, cloneFits: true},
		{name: "its move ready too late, a place free since", shape: "n4-48", now: 23*time.Hour + 55*time.Minute, move: after(23*time.Hour + 55*time.Minute), place: after(time.Hour), late: true},
		{name: "its move not ready in time, a place free since", shape: "n4-48", now: 23*time.Hour + 55*time.Minute, place: after(time.Hour), late: true},
		{name: "its copy's life ending before its clone", shape: "prod-32", now: 2 * time.Hour, life: 2*time.Hour + 5*time.Minute, late: true, copyFits: true, cloneFits: true, dead: true},
		{name: "its move's life ending before its clone", shape: "n4-48", now: 2 * time.Hour, move: after(time.Hour), moveLife: 2*time.Hour + 5*time.Minute, late: true, dead: true},
		{name: "a second run queued too late by its verdicts' wait", shape: "prod-32", kind: shapeKindSecond, now: 23*time.Hour + 55*time.Minute, queued: after(23*time.Hour + 55*time.Minute), late: true},
		{name: "a second run queued too late by a recall check that counts toward no hold", shape: "prod-32", kind: shapeKindSecond, now: 23*time.Hour + 55*time.Minute,
			queued: after(23*time.Hour + 55*time.Minute), noHoldWait: true, late: true, recallWait: true},
		{name: "held in its window for the ruling on legion_sandbox's load", shape: "prod-32", now: 2 * time.Hour, sandbox: "load", copyFits: true, cloneFits: true},
		{name: "held past its window for the ruling on legion_sandbox's load", shape: "prod-32", now: 23*time.Hour + 55*time.Minute, sandbox: "load", late: true, copyFits: true,
			lateCause: "for_sandbox_ruling"},
		{name: "ruled on legion_sandbox's load too late for its clone", shape: "prod-32", now: 23*time.Hour + 55*time.Minute, sandbox: "load", ruled: after(23*time.Hour + 52*time.Minute),
			late: true, copyFits: true, lateCause: "for_sandbox_ruling"},
		{name: "ruled on legion_sandbox's load in time, then no place freed in time", shape: "prod-32", now: 23*time.Hour + 55*time.Minute, sandbox: "load", ruled: after(time.Hour),
			late: true, copyFits: true},
		{name: "held for the ruling on legion_sandbox's load, its move not ready in time", shape: "n4-48", now: 23*time.Hour + 55*time.Minute, sandbox: "load", late: true},
		{name: "held in its window with legion_sandbox's load not read yet", shape: "prod-32", now: 2 * time.Hour, unread: true, copyFits: true, cloneFits: true},
		{name: "legion_sandbox's load never read past its window", shape: "prod-32", now: 23*time.Hour + 55*time.Minute, unread: true, late: true},
		{name: "legion_sandbox's idle load read too late for its clone", shape: "prod-32", now: 23*time.Hour + 55*time.Minute, read: 23*time.Hour + 52*time.Minute, late: true},
		{name: "legion_sandbox's load read too late for its clone, then ruled", shape: "prod-32", now: 23*time.Hour + 55*time.Minute, sandbox: "load",
			read: 23*time.Hour + 52*time.Minute, ruled: after(23*time.Hour + 53*time.Minute), late: true},
		{name: "held in its window for INFRA-7302's fix of its copy's search index build", shape: "prod-32", now: 2 * time.Hour, indexHeld: true, copyFits: true, cloneFits: true},
		{name: "held past its window for INFRA-7302's fix of its copy's search index build", shape: "prod-32", now: 23*time.Hour + 55*time.Minute, indexHeld: true, late: true,
			copyFits: true, lateCause: "for_search_index_fix"},
		{name: "INFRA-7302's fix come too late for its clone", shape: "prod-32", now: 23*time.Hour + 55*time.Minute, indexHeld: true, fixed: after(23*time.Hour + 52*time.Minute),
			late: true, copyFits: true, lateCause: "for_search_index_fix"},
		{name: "INFRA-7302's fix come in time, then no place freed in time", shape: "prod-32", now: 23*time.Hour + 55*time.Minute, indexHeld: true, fixed: after(time.Hour),
			late: true, copyFits: true},
		{name: "its move held past its window with its prepared copy for INFRA-7302's fix", shape: "n4-48", now: 23*time.Hour + 55*time.Minute, place: after(time.Hour),
			indexHeld: true, late: true, copyFits: true, lateCause: "for_search_index_fix"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := testStoreCampaign(t, testShapeTable())
			clock := &fakeCampaignClock{at: ready.Add(tc.now)}
			c.dir, c.now, c.out = t.TempDir(), clock.now, io.Discard
			c.kube = &fakeCampaignCluster{t: t, jobs: map[string]*fakeCampaignJob{}}
			c.st.Config.Clone = campaignDuration(10 * time.Minute)
			prepared := &campaignCopy{Key: tableCopyPrepared, Role: campaignRolePrepare, Shapes: []string{"prod-32"}, Job: "c1a2c-d1-c1", Instance: "example-scratch-p",
				Ready: &ready}
			move := &campaignCopy{Key: "derive-1", Role: campaignRoleDerive, Shapes: []string{"n4-48"}, Job: "c1a2c-d1-c2"}
			if tc.move != nil {
				at := ready.Add(*tc.move)
				move.Ready, move.Instance = &at, "example-scratch-m"
			}
			prepared.Recall = &campaignCopyRecall{WaitedNoHold: tc.noHoldWait}
			if tc.indexHeld {
				prepared.SearchIndex = &campaignSearchIndexHold{Read: "search_items_search " + testMainSearchIndex, Breaks: "search_items_search is not the head's definition"}
				if tc.fixed != nil {
					at := ready.Add(*tc.fixed)
					prepared.SearchIndex.Fix, prepared.SearchIndex.FixedAt = "dispatch://example/comment/search-index-fix", &at
				}
			}
			c.st.Dumps = []*campaignDump{{Index: 1, Snapshot: testCampaignSnapshot, Copies: []*campaignCopy{prepared, move}}}
			load := &campaignInstanceLoad{Sandbox: cmp.Or(tc.sandbox, "idle")}
			if !tc.unread {
				at := ready.Add(cmp.Or(tc.read, -time.Hour))
				load.ReadAt = &at
			}
			if tc.ruled != nil {
				at := ready.Add(*tc.ruled)
				load.Ruling, load.RuledAt = "dispatch://example/comment/sandbox", &at
			}
			c.st.InstanceLoad = load
			kind := cmp.Or(tc.kind, shapeKindFirst)
			run := &campaignJob{Name: "c1a2c-d1-w1-r1", Role: campaignRoleShape, Dump: 1, Wave: 1, Shape: tc.shape, Kind: kind, State: jobQueued, CreatedAt: ready,
				Planned: &campaignPlannedRun{Shape: tc.shape, Kind: kind, Job: "c1a2c-d1-w1-r1", Fits: true}}
			if tc.queued != nil {
				run.CreatedAt = ready.Add(*tc.queued)
			}
			if tc.place != nil {
				at := ready.Add(*tc.place)
				run.PlaceAt = &at
			}
			c.st.Jobs = []*campaignJob{
				{Name: prepared.Job, Role: campaignRolePrepare, Dump: 1, Copy: prepared.Key, State: jobSucceeded, Fetched: true, Args: []string{"--delete-after", stampUTC(ready.Add(cmp.Or(tc.life, 30*time.Hour)))}},
				{Name: move.Job, Role: campaignRoleDerive, Dump: 1, Copy: move.Key, State: jobRunning, Args: []string{"--delete-after", stampUTC(ready.Add(cmp.Or(tc.moveLife, 30*time.Hour)))}},
				run}
			plan := filepath.Join(c.dir, "plan-wave-1.json")
			if err := os.WriteFile(plan, []byte(`{"waves": [{"runs": [{"name": "`+tc.shape+`", "copy_fits": true, "clone_fits": true}]}]}`), 0o644); err != nil {
				t.Fatal(err)
			}
			c.st.Waves = []*campaignWaveState{{Dump: 1, Wave: 1, Runs: []campaignPlannedRun{*run.Planned}, Plan: plan}}
			free := float64(1 << 40)
			made, err := c.makeRun(context.Background(), run, campaignRoom{Storage: &free})
			if err != nil || made {
				t.Fatalf("makeRun made %t with %v, want the run not made", made, err)
			}
			var fits struct {
				Waves []struct {
					Runs []struct {
						CopyFits   bool   `json:"copy_fits"`
						CloneFits  bool   `json:"clone_fits"`
						RecallWait bool   `json:"recall_wait"`
						LateCause  string `json:"late_cause"`
					} `json:"runs"`
				} `json:"waves"`
			}
			b, err := os.ReadFile(plan)
			if err == nil {
				err = json.Unmarshal(b, &fits)
			}
			if err != nil {
				t.Fatal(err)
			}
			r := fits.Waves[0].Runs[0]
			serving, _ := c.copyOf(c.st.Dumps[0], tc.shape)
			if (run.State == jobLate) != tc.late || r.CopyFits != tc.copyFits || r.CloneFits != tc.cloneFits || (serving.Dead != "") != tc.dead || r.RecallWait != tc.recallWait ||
				r.LateCause != tc.lateCause {
				t.Errorf("the run is %s (%s), copy_fits %t, clone_fits %t, recall_wait %t and late_cause %q, its copy gone %q; want late %t, copy_fits %t, clone_fits %t, recall_wait %t, late_cause %q, gone %t",
					run.State, run.Late, r.CopyFits, r.CloneFits, r.RecallWait, r.LateCause, serving.Dead, tc.late, tc.copyFits, tc.cloneFits, tc.recallWait, tc.lateCause, tc.dead)
			}
		})
	}
}

// -case-none takes CASE=REFERENCE alone, on -resume; the state keeps the last for each case, and
// every shapes-report after it takes it.
func TestCampaignGivesShapesReportTheCasesTheOwnersSpecNamesNone(t *testing.T) {
	for _, refused := range []string{"alone", "alone=", "both=dispatch://example/1"} {
		if _, err := campaignCaseNone(refused); err == nil {
			t.Errorf("-case-none %q was taken", refused)
		}
	}
	tc := newTestCampaign(t, map[string][]string{"recall/prepared": {"recall-miss"}})
	if err := tc.run(append(slices.Clone(tc.start), "-case-none", "alone=dispatch://example/1")...); err == nil || !strings.Contains(err.Error(), "-case-none comes with -resume") {
		t.Errorf("-case-none on a new campaign's start ended with %v, want its refusal", err)
	}
	var exit exitStatusError
	if err := tc.run(tc.start...); !errors.As(err, &exit) || exit.status != campaignExitNextDump {
		t.Fatalf("the campaign ended with %v, want the next dump to owe the rest; it printed:\n%s", err, &tc.out)
	}
	snapshot := tc.clock.now().Truncate(time.Second)
	const head = "fedcba9876543210"
	tc.tools.depths[head] = 4000
	before := len(tc.tools.reports)
	err := tc.run("-state", tc.state, "-resume", "-dump-bucket", "example-dumps", "-dump-prefix", "dumps/"+snapshot.Format(time.RFC3339)+"/",
		"-dump-snapshot", snapshot.Format(time.RFC3339), "-server-commit", head, "-base-commit", testBaseCommit, "-dispatch-image", "example.invalid/envoy-next"+testDigest,
		"-case-none", "alone=dispatch://example/1", "-case-none", "alone=dispatch://example/2")
	if st := tc.stateNow(); err != nil || !slices.Equal(st.CaseNone, []string{"alone=dispatch://example/2"}) || len(tc.tools.reports) == before {
		t.Fatalf("-resume -case-none ended with %v, the state keeping %v after %d reports, want alone's last and a report; it printed:\n%s", err, st.CaseNone, len(tc.tools.reports)-before, &tc.out)
	}
	for _, args := range tc.tools.reports[before:] {
		if argAfter(args, "-case-none") != "alone=dispatch://example/2" {
			t.Errorf("shapes-report ran with %v, want -case-none alone=dispatch://example/2", args)
		}
	}
}

// A second run and its two controls go to the next dump together where any of the three is late, a
// late control's second run and other control included, and the plan shapes-report reads says so.
func TestCampaignMovesASecondRunAndItsControlsTogether(t *testing.T) {
	var runs []campaignPlannedRun
	for _, shape := range []string{"prod-32", "alone-32", "shared-64"} {
		for _, kind := range []shapeRunKind{shapeKindSecond, shapeKindControl, shapeKindControlDelay} {
			runs = append(runs, campaignPlannedRun{Shape: shape, Kind: kind})
		}
	}
	runs = append(runs, campaignPlannedRun{Shape: "large-48", Kind: shapeKindRerun}, campaignPlannedRun{Shape: "n4-48", Kind: shapeKindFirst})
	fits := []bool{true, true, false, false, true, true, true, true, true, false, true}
	if got, want := trioFits(runs, fits), []bool{false, false, false, false, false, false, true, true, true, false, true}; !slices.Equal(got, want) {
		t.Errorf("the runs fit %v, want %v: each late run's second run and controls moved with it, the rest as planned", got, want)
	}
	path := filepath.Join(t.TempDir(), "plan.json")
	if err := writeIndentedJSON(path, map[string]any{"headroom": true, "waves": []any{map[string]any{"runs": []any{
		map[string]any{"name": "prod-32", "clone_fits": true, "replay_fits": true}, map[string]any{"name": "prod-32", "clone_fits": true, "replay_fits": true}}}}}); err != nil {
		t.Fatal(err)
	}
	if err := markPlanUnfit(path, []int{1}, runLateOwnSteps, true); err != nil {
		t.Fatal(err)
	}
	plan, _, err := readStepFile[campaignPlanRead](path, "plan", "a campaign-plan output", false)
	if err != nil || !plan.Headroom || len(plan.Waves) != 1 || !plan.Waves[0].Runs[0].CloneFits || plan.Waves[0].Runs[1].CloneFits || !plan.Waves[0].Runs[1].ReplayFits {
		t.Errorf("the plan reads %+v (%v), want its second run marked as not fitting and the rest kept", plan, err)
	}
	raw, _, _ := readStepFile[struct {
		Waves []struct {
			Runs []map[string]any `json:"runs"`
		} `json:"waves"`
	}](path, "plan", "a campaign-plan output", false)
	if r := raw.Waves[0].Runs; r[1]["copy_fits"] != false || r[1]["recall_wait"] != true || r[0]["recall_wait"] != nil {
		t.Errorf("the plan's runs read %v, want the second late from its own steps with recall_wait, the first unmarked", r)
	}
}

// A run whose planned prewarm puts its replay past the dump's 24 hours is still made once a place
// frees in time for its clone and patch, so its lateness is measured, not assumed.
func TestCampaignMakesARunWhosePlaceFreesInTimeWhateverItsPlannedPrewarm(t *testing.T) {
	tc := newTestCampaign(t, nil)
	tc.start = append(tc.start, "-scope-bytes", "ep-32-cache=1e15")
	_ = tc.run(tc.start...)
	st := tc.stateNow()
	j := jobOfState(st, "ep-32-cache", shapeKindFirst)
	if j.Name == "" || !slices.Contains(tc.cluster.creates, j.Name) || j.PlannedPrewarmS < 24*3600 {
		t.Fatalf("ep-32-cache's first run is %+v, created %t, want a run made though planned past 24 hours; it printed:\n%s", j, slices.Contains(tc.cluster.creates, j.Name), &tc.out)
	}
	if s := j.Store; s == nil || s.FullS != 111600 || s.Step4S != s.FullS {
		t.Errorf("ep-32-cache's first run's store is %+v, want its full store with 111,600 s of step 4, its instance's life less an hour", s)
	}
	for _, w := range st.Waves {
		for _, r := range w.Runs {
			if r.Shape == "ep-32-cache" && r.Kind == shapeKindFirst && !r.Fits {
				t.Errorf("wave %d records ep-32-cache's first run as not fitting: %+v", w.Wave, r)
			}
		}
	}
}

// -stop-resolution takes SHAPE=REFERENCE alone, on -resume, and the state keeps the last for each shape.
func TestCampaignKeepsAStoppedShapesPostedResolution(t *testing.T) {
	table, err := readShapeTable(writeShapeTable(t, t.TempDir(), testShapeTable()))
	if err != nil {
		t.Fatal(err)
	}
	for _, refused := range []string{"prod-32", "prod-32=", "db-huge-1=dispatch://example/1"} {
		if _, err := campaignStopResolution(table, refused); err == nil {
			t.Errorf("-stop-resolution %q was taken", refused)
		}
	}
	tc := newTestCampaign(t, nil)
	if err := tc.run(tc.start...); err != nil {
		t.Fatalf("the campaign ended with %v; it printed:\n%s", err, &tc.out)
	}
	if err := tc.run(append(slices.Clone(tc.start), "-stop-resolution", "large-48=dispatch://example/1")...); err == nil || !strings.Contains(err.Error(), "-stop-resolution comes with -resume") {
		t.Errorf("-stop-resolution on a new campaign's start ended with %v, want its refusal", err)
	}
	resume := []string{"-state", tc.state, "-resume", "-stop-resolution", "large-48=dispatch://example/1", "-stop-resolution", "large-48=dispatch://example/2"}
	if err := tc.run(resume...); err != nil {
		t.Fatalf("-resume -stop-resolution ended with %v", err)
	}
	if st := tc.stateNow(); !slices.Equal(st.StopResolutions, []string{"large-48=dispatch://example/2"}) {
		t.Errorf("the state keeps the resolutions %v, want large-48's last", st.StopResolutions)
	}
}

// The database's architect takes a shape with no second run: -resume with -taken and the next dump
// runs that shape's second run and its controls, and the result posts its runs as the layout and
// search-check runs.
func TestCampaignTakenUpWithTheShapeTheArchitectTookRunsItsSecondRun(t *testing.T) {
	tc := newTestCampaign(t, nil)
	if err := tc.run(tc.start...); err != nil {
		t.Fatalf("the campaign ended with %v; it printed:\n%s", err, &tc.out)
	}
	snapshot := tc.clock.now().Truncate(time.Second)
	next := []string{"-state", tc.state, "-resume", "-dump-bucket", "example-dumps", "-dump-prefix", "dumps/" + snapshot.Format(time.RFC3339) + "/",
		"-dump-snapshot", snapshot.Format(time.RFC3339)}
	for _, refused := range []struct {
		args  []string
		names string
	}{
		{append(slices.Clone(tc.start), "-taken", "ep-32-cache"), "-taken comes with -resume"},
		{[]string{"-state", tc.state, "-resume", "-taken", "ep-32-cache"}, "give the dump's flags"},
		{append(slices.Clone(next), "-taken", "db-huge-1"), "no shape or ladder run"},
	} {
		if err := tc.run(refused.args...); err == nil || !strings.Contains(err.Error(), refused.names) {
			t.Errorf("%v ended with %v, want a refusal naming %s", refused.args, err, refused.names)
		}
	}
	if err := tc.run(append(next, "-taken", "ep-32-cache")...); err != nil {
		t.Fatalf("-resume -taken ep-32-cache ended with %v; it printed:\n%s", err, &tc.out)
	}
	st := tc.stateNow()
	var dump2 []string
	for _, j := range st.Jobs {
		if j.Role == campaignRoleShape && j.Dump == 2 {
			dump2 = append(dump2, j.Shape+"/"+string(j.Kind))
		}
	}
	slices.Sort(dump2)
	if want := []string{"ep-32-cache/control", "ep-32-cache/control-delay", "ep-32-cache/second"}; st.Taken != "ep-32-cache" || !slices.Equal(dump2, want) {
		t.Errorf("the campaign took %q and ran %v on dump 2, want ep-32-cache and %v", st.Taken, dump2, want)
	}
	if b, err := os.ReadFile(filepath.Join(tc.state, campaignPostStorage)); err != nil || !strings.Contains(string(b), "## The runs at ep-32-cache, the shape the database's architect takes") {
		t.Errorf("the storage post does not mark ep-32-cache's runs: %v %s", err, b)
	}
}

// run-job's own names hold 30 characters: a host's recall Jobs fit beside the longest host name,
// and two hosts' recall Jobs, or one host's two attempts, differ.
func TestCampaignNamesTheJobsAfterAHostWithinRunJobsThirtyCharacters(t *testing.T) {
	c := &campaign{st: &campaignState{ID: "c1a2c"}}
	host := "c1a2c-d10-w12-r6-" + strings.Repeat("x", 13)
	if len(host) != 30 {
		t.Fatalf("the test's host %q is %d characters, want 30", host, len(host))
	}
	names := map[string]bool{}
	for _, h := range []string{host, host[:29] + "y"} {
		for _, suffix := range []string{"rc1", "rc12"} {
			name := c.followName(h, suffix)
			if len(name) > 30 || names[name] {
				t.Errorf("the Job after %s (%s) is %q: over 30 characters, or another host's", h, suffix, name)
			}
			names[name] = true
		}
	}
}

func TestCampaignTakenUpAfterACrashMidWaveFollowsItsJobsAndMakesNoneTwice(t *testing.T) {
	tc := newTestCampaign(t, nil)
	tc.cluster.crashAt = 6
	if err := tc.run(tc.start...); !errors.Is(err, errFakeCampaignCrash) {
		t.Fatalf("the first run ended with %v, want the crash", err)
	}
	crashed := tc.cluster.creates[5]
	tc.cluster.crashAt = 0
	if err := tc.run("-state", tc.state, "-resume"); err != nil {
		t.Fatalf("the campaign taken up again ended with %v; it printed:\n%s", err, &tc.out)
	}
	st := tc.stateNow()
	if st.Outcome == nil || st.Outcome.Named != "prod-32" {
		t.Fatalf("the campaign's outcome is %+v, want prod-32 named", st.Outcome)
	}
	made := map[string]int{}
	for _, name := range tc.cluster.creates {
		made[name]++
	}
	for _, j := range st.Jobs {
		if made[j.Name] != 1 {
			t.Errorf("the Job %s (%s) was made %d times, want once", j.Name, j.what(), made[j.Name])
		}
	}
	if len(tc.cluster.creates) != len(st.Jobs) {
		t.Errorf("the namespace holds %d Jobs and the state %d", len(tc.cluster.creates), len(st.Jobs))
	}
	if j := slices.IndexFunc(st.Jobs, func(j *campaignJob) bool { return j.Name == crashed }); j < 0 || !st.Jobs[j].Judged {
		t.Errorf("the Job %s made before the crash was not followed to its end and judged", crashed)
	}
	if tc.tools.catalogs != 1 || st.Catalog == nil || st.Catalog.FetchedAt.IsZero() {
		t.Errorf("the campaign fetched Cloud SQL's SKUs %d times (state %+v), want once, kept with its fetched_at", tc.tools.catalogs, st.Catalog)
	}
}

// Every shape failing, each case climbs its own ladder, alone and shared each in its own tenancy,
// and with both ladders spent no case names a shape: the campaign stops.
func TestCampaignStopsWithTheReasonWhenEveryShapeAndBothLaddersFail(t *testing.T) {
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

func TestCampaignRunsAShapeVoidForAServersCPUAgainOnTheLargerFleetInAWaveOfItsPlaces(t *testing.T) {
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

// A run's store: its full store where the room holds it beside the other queued runs' least stores;
// else the largest store the room holds there, at least its least; none where its least does not
// fit. The room counts each claim once: the namespace's free storage with the campaign's own
// Jobs' PVCs given back, less the whole claims of every campaign Job running, a copy's hub among them.
func TestCampaignGivesARunTheLargestStoreTheRoomHolds(t *testing.T) {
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
		{name: "a room for less than the full store", free: 450 * gib, want: 7110, cut: true},
		{name: "a room under the least store", free: 300 * gib, none: true},
		{name: "a queued run's least store beside the full store", free: 1000 * gib, others: []*campaignJob{run("r2", jobQueued, nil)}, want: 9600},
		{name: "a queued run's least store left no room for the full store", free: 850 * gib, others: []*campaignJob{run("r2", jobQueued, nil)}, cut: true, want: 8118},
		{name: "a running copy's hub", free: 540 * gib, others: []*campaignJob{{Name: "c-copy", Role: campaignRolePrepare, State: jobRunning}}, cut: true, want: 8550},
		{name: "a running run's claims counted once", free: 1000*gib - 504*gib, others: []*campaignJob{run("r3", jobRunning, held)},
			bound: map[string]campaignClaims{"r3": {Bytes: 504 * gib, Count: 3}}, cut: true, want: 9270},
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

// No run waits for another's verdict: the shared case's second run starts once its cheapest first
// run passes, while the A' copy is not ready and ep-32-cache's first run is in its step 1.
func TestCampaignStartsASecondRunWhileOtherRunsAreUnderWay(t *testing.T) {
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

// A Job that ends after its measured step keeps its verdict and counts toward no stop: shapes-report
// takes it with -job-ended, also where it is the dump's last Job to end. alone-32's two Jobs ending
// so stop nothing; prod-32, the named shape, owes the readings its first run's Job lost, run on the
// next dump with only the steps that lost them.
func TestCampaignKeepsTheVerdictOfARunWhoseJobEndedAfterItsMeasuredStep(t *testing.T) {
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
		"-dump-snapshot", snapshot.Format(time.RFC3339))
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

// The dry run's runs size their hub claims from every byte sent (--prewarm-past-60-size, twice the
// planned step-4 end, no --hub-claim-bytes); each run that replayed measures the hub store's growth by
// stream, posted in hub-growth.json, and a run that measured none fails the dry run.
func TestCampaignDryRunMeasuresTheHubStoresGrowth(t *testing.T) {
	dry := func(outcomes map[string][]string) (*testCampaign, error) {
		tc := newTestCampaign(t, outcomes)
		tc.start = append(testDryRunStart(tc.start), "-cold-read-rate", "7.5e8")
		return tc, tc.run(tc.start...)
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
	if err != nil || len(posted.Streams) != 2 || *posted.Streams[1].GrowthBytesPerHour != testHubGrowth || posted.Streams[0].Discard != "new" {
		t.Errorf("the dry run posted %+v (%v), want each stream's growth, limit and discard", posted, err)
	}
	stores, _, err := readStepFile[struct {
		Runs []struct {
			Run      string `json:"run"`
			HubClaim struct {
				Basis string `json:"basis"`
			} `json:"hub_claim"`
			Window string         `json:"step_4_window"`
			Step4  *campaignStep4 `json:"step_4_plan"`
		} `json:"runs"`
		First []struct {
			Shape string                `json:"shape"`
			Least []campaignStreamBytes `json:"least"`
			Full  []campaignStreamBytes `json:"full"`
		} `json:"first_runs"`
		Room campaignRoom `json:"room"`
	}](filepath.Join(tc.state, "dry-run-stores.json"), "stores", "the dry run's stores", false)
	if err != nil || len(stores.Runs) != len(shapeJobs(st, 0)) || len(stores.First) != 7 || stores.Room.Storage == nil {
		t.Fatalf("the dry run posted the stores %+v (%v), want each of its %d runs, the 7 first runs and the room", stores, err, len(shapeJobs(st, 0)))
	}
	for _, r := range stores.Runs {
		if j := jobOfName(st, r.Run); r.HubClaim.Basis != "every_byte_sent" || (j.Kind.firstSteps() && (r.Window != "9600s" || r.Step4 == nil || r.Step4.Rate != 7.5e8)) {
			t.Errorf("the dry run posted its run %s's store as %+v, want every byte sent, and on a first run the 9,600 s step-4 window at 750,000,000 B/s", r.Run, r)
		}
	}
	prod := stores.First[0]
	least := []campaignStreamBytes{{Stream: "revisions", Bytes: 10 << 30}, {Stream: "events", Bytes: float64(testHubGrowth) * 16290 / 3600}}
	full := []campaignStreamBytes{{Stream: "revisions", Bytes: 10 << 30}, {Stream: "events", Bytes: float64(testHubGrowth) * 19090 / 3600}}
	if prod.Shape != "prod-32" || !slices.Equal(prod.Least, least) || !slices.Equal(prod.Full, full) {
		t.Errorf("the dry run posted prod-32's first run's stores as %+v, want the least %v and the full %v", prod, least, full)
	}
	tc, err = dry(map[string][]string{"alone-32/first": {"no-growth"}})
	if err == nil || !strings.Contains(err.Error(), "measured no hub store growth by stream") || !strings.Contains(err.Error(), jobOfState(tc.stateNow(), "alone-32", shapeKindFirst).Name) {
		t.Errorf("the dry run whose alone-32 run measured no growth ended with %v, want its failure naming the run", err)
	}
}

// After an attempt cut at its bound, the check runs once more on its host given what the host's
// instance's life leaves after its later steps, more than the bound.
func TestCampaignGivesARerunAfterACutAttemptWhatItsHostsLifeLeaves(t *testing.T) {
	tc := newTestCampaign(t, map[string][]string{"recall/prepared": {"recall-cut"}})
	if err := tc.run(tc.start...); err != nil {
		t.Fatalf("the campaign ended with %v; it printed:\n%s", err, &tc.out)
	}
	rc := tc.stateNow().Dumps[0].Copies[0].Recall
	if len(rc.Attempts) != 2 || rc.Attempts[0].Host != rc.Attempts[1].Host || rc.Passed == nil || !*rc.Passed {
		t.Fatalf("the prepared copy's check is %+v, want a cut attempt and a pass on the same host", rc)
	}
	first, again := rc.Attempts[0], rc.Attempts[1]
	host := tc.cluster.jobs[first.Host]
	deleteAfter, _ := time.Parse(time.RFC3339, argAfter(host.args, "--delete-after"))
	made := tc.cluster.jobs[again.Job].createdAt
	if again.Deadline <= first.Deadline || made.Add(time.Duration(again.Deadline)).After(deleteAfter.Add(-campaignLifeMargin)) ||
		argAfter(tc.cluster.jobs[again.Job].args, "--deadline") != clusterSeconds(again.Deadline) {
		t.Errorf("the rerun after the cut attempt (bound %s) is bounded at %s (--deadline %q), made at %s, want more than the bound within its host's life to %s",
			time.Duration(first.Deadline), time.Duration(again.Deadline), argAfter(tc.cluster.jobs[again.Job].args, "--deadline"), made, deleteAfter)
	}
}

// A rerun never runs past its host's pause, which must still hold its start.
func TestCampaignBoundsARerunWithinItsHostsPause(t *testing.T) {
	table, err := readShapeTable(writeShapeTable(t, t.TempDir(), testShapeTable()))
	if err != nil {
		t.Fatal(err)
	}
	now := testCampaignSnapshot.Add(5 * time.Hour)
	paused := now.Add(-10 * time.Minute)
	c := &campaign{table: table, now: func() time.Time { return now }, st: &campaignState{Config: campaignConfig{RecallTime: campaignDuration(20 * time.Minute),
		Warmup: campaignDuration(30 * time.Minute), PrewarmDuration: campaignDuration(20 * time.Minute)},
		RecallVersions: []*campaignRecallVersion{{Hash: "v1", Time: campaignDuration(20 * time.Minute)}}}}
	host := &campaignJob{Name: "c1a2c-d1-w1-r1", Shape: "prod-32", Kind: shapeKindFirst, PausedAt: &paused,
		Args: []string{"--delete-after", stampUTC(now.Add(30 * time.Hour)), "--pause-max", "3600s"}, Planned: &campaignPlannedRun{Shape: "prod-32", Kind: shapeKindFirst}}
	for _, cut := range []bool{true, false} {
		if bound, err := c.rerunBound(host, cut); err != nil || bound != 35*time.Minute {
			t.Errorf("a rerun (after a cut %t) of a host paused 10 minutes of its hour is bounded at %s (%v), want the 35 minutes its pause leaves less 15 to start it", cut, bound, err)
		}
	}
}

// A fix named once the host's instance's life no longer holds a full bound never runs on that
// instance: it goes to the next run of the copy at the head's build to end its step 2, and with none
// left the copy's runs on the dump go to the next dump.
func TestCampaignSendsAFixTheHostsLifeNoLongerHoldsToTheNextHost(t *testing.T) {
	tc := newTestCampaign(t, map[string][]string{"recall/prepared": {"recall-invalid"}})
	preparedOf := func(st *campaignState) *campaignCopy {
		return st.Dumps[0].Copies[slices.IndexFunc(st.Dumps[0].Copies, func(cp *campaignCopy) bool { return cp.Key == tableCopyPrepared })]
	}
	tc.cluster.crashWhen = func(st *campaignState) bool {
		rc := preparedOf(st).Recall
		return rc != nil && rc.Held == shapeRecallInvalid && jobOfName(st, rc.Attempts[0].Host).Resumed
	}
	if err := tc.run(tc.start...); !errors.Is(err, errFakeCampaignCrash) {
		t.Fatalf("the campaign ended with %v, want the pod replaced once the invalid check's host was resumed; it printed:\n%s", err, &tc.out)
	}
	prepared := preparedOf(tc.stateNow())
	first := prepared.Recall.Attempts[0]
	deleteAfter, _ := time.Parse(time.RFC3339, argAfter(tc.cluster.jobs[first.Host].args, "--delete-after"))
	tc.clock.at = deleteAfter.Add(-campaignLifeMargin - 40*time.Minute)
	const ref = "dispatch://example/comment/fix-late"
	if err := tc.run("-state", tc.state, "-resume", "-recall-fix", prepared.Instance+"@"+stampUTC(testCampaignSnapshot)+"="+ref); errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("the campaign taken up with the fix spun past %s without ending its dump: %v; it printed:\n%s", testCampaignBound, err, &tc.out)
	}
	rc := preparedOf(tc.stateNow()).Recall
	if slices.ContainsFunc(rc.Attempts, func(a *campaignRecallAttempt) bool { return a.Fix == ref && a.Host == first.Host }) {
		t.Errorf("the fix ran on the host %s's instance, whose life no longer held a full bound: %+v", first.Host, rc.Attempts)
	}
	if !slices.ContainsFunc(rc.Attempts, func(a *campaignRecallAttempt) bool { return a.Fix == ref && a.Job != "" }) && rc.HostLost == "" {
		t.Errorf("the prepared copy's check is %+v, want the fix run on the copy's next host or its runs moved to the next dump; it printed:\n%s", rc, &tc.out)
	}
}

// A host whose invalid check has a fix named and not yet run ends its step 4 once a later end would
// leave the fix less than a full bound after step 5 within its instance's life, and not before.
func TestCampaignEndsAHostsStepFourWhereANamedFixWouldNoLongerFit(t *testing.T) {
	clock := &fakeCampaignClock{at: testCampaignSnapshot}
	deleteAfter := testCampaignSnapshot.Add(campaignDeleteAfter)
	threshold := deleteAfter.Add(-campaignLifeMargin - 50*time.Minute - campaignRecallStart)
	cluster := &fakeCampaignCluster{t: t, clock: clock, yields: map[string]string{}, fixRooms: map[string]string{}, steps: map[string]string{}, jobs: map[string]*fakeCampaignJob{
		"c1a2c-d1-w1-r1": {args: []string{"--prewarm", "restart:DISPATCH_MEANING_PREWARM_SESSIONS=3"}, reads: 1, outcome: "pass"}}}
	c := &campaign{dir: t.TempDir(), kube: cluster, now: clock.now, out: io.Discard, st: &campaignState{Schema: campaignSchema,
		Config:         campaignConfig{RecallTime: campaignDuration(20 * time.Minute)},
		RecallVersions: []*campaignRecallVersion{{Hash: "v1", Time: campaignDuration(20 * time.Minute)}},
		RecallFixes:    []string{"example-scratch-copy@" + stampUTC(testCampaignSnapshot) + "=dispatch://example/comment/fix-1"},
		Dumps: []*campaignDump{{Index: 1, Snapshot: testCampaignSnapshot, Copies: []*campaignCopy{{Key: tableCopyPrepared, Instance: "example-scratch-copy",
			Recall: &campaignCopyRecall{Held: shapeRecallInvalid, Attempts: []*campaignRecallAttempt{{Host: "c1a2c-d1-w1-r1", Instance: "example-scratch-host", Job: "c1a2c-0a1b2c3d-rc1"}}}}}}},
		Jobs: []*campaignJob{{Name: "c1a2c-d1-w1-r1", Role: campaignRoleShape, Dump: 1, State: jobRunning, Args: []string{"--delete-after", stampUTC(deleteAfter)}},
			{Name: "c1a2c-0a1b2c3d-rc1", Role: campaignRoleRecall, Dump: 1, State: jobSucceeded, Fetched: true}}}}
	for _, at := range []time.Time{threshold.Add(-time.Minute), threshold} {
		clock.at = at
		if err := c.cutForFixes(context.Background()); err != nil {
			t.Fatal(err)
		}
		if yielded := cluster.fixRooms["c1a2c-d1-w1-r1"] != ""; yielded != !at.Before(threshold) || len(cluster.yields) != 0 || (yielded && c.st.Jobs[0].Yielded != "prewarm-restart") {
			t.Errorf("at %s, %s before its instance's life ends, the host's step 4 ended %t (recorded %q), want it ended from %s on",
				at, deleteAfter.Sub(at), yielded, c.st.Jobs[0].Yielded, threshold)
		}
	}
}

// A fix whose version takes an input no dry run passed waits for that version's dry run, counting
// toward no stop and no hold: no attempt runs it, its check's invalid record leaves the reports, the
// copy's runs wait, and the host keeps its instance. Once the dry run's record, naming every input,
// comes, the fix takes a named fix's route: on the host's kept instance, given the new input.
func TestCampaignHoldsAFixWithANewInputUntilItsDryRun(t *testing.T) {
	tc := newTestCampaign(t, map[string][]string{"recall/prepared": {"recall-invalid"}})
	_ = tc.run(tc.start...)
	cp := copyOfState(tc.stateNow(), 1, tableCopyPrepared)
	host := cp.Recall.Attempts[0].Host
	command, inputs := testRecallVersion(t, "v3")
	const ref = "dispatch://example/comment/fix-v3"
	key := cp.Instance + "@" + stampUTC(testCampaignSnapshot)
	reports := len(tc.tools.reports)
	err := tc.run("-state", tc.state, "-resume", "-recall-fix", key+"="+ref, "-recall-version-command", command, "-recall-version-input", inputs[0],
		"-recall-version-input", inputs[1], "-recall-version-commit", "7302730273027302730273027302730273027304", "-recall-value", "window_rows=500")
	st := tc.stateNow()
	rc := copyOfState(st, 1, tableCopyPrepared).Recall
	var exit exitStatusError
	switch {
	case !errors.As(err, &exit) || exit.status != campaignExitWaits:
		t.Errorf("the campaign with a fix that waits for its version's dry run ended with %v, want it waiting for an input; it printed:\n%s", err, &tc.out)
	case len(st.RecallVersions) != 2 || !slices.Equal(st.RecallVersions[1].Unproven, []string{"window_rows"}):
		t.Fatalf("the campaign keeps the versions %+v, want the fix's waiting for a dry run that passed window_rows", st.RecallVersions)
	case len(rc.Attempts) != 1 || rc.Awaiting == "" || rc.HostLost != "" || !strings.Contains(tc.out.String(), "-recall-version-dry-run"):
		t.Fatalf("the prepared copy's check is %+v, want no attempt at the unproven version, its invalid record set aside, its runs not moved, and the dry run asked for; it printed:\n%s", rc, &tc.out)
	case len(tc.tools.reports) == reports:
		t.Fatalf("no shapes-report followed the fix that waits for its dry run")
	}
	last := tc.tools.reports[len(tc.tools.reports)-1]
	if !slices.Contains(last, cp.Instance+"="+rc.File) || slices.Contains(last, "-host-lost") || string(testRecallRecord(t, rc.File)["fault"]) != `"awaiting_dry_run"` {
		t.Errorf("the last shapes-report took %v, want the copy's record %s marked awaiting_dry_run, which holds nothing and counts toward no stop, and no -host-lost", last, rc.File)
	}
	if slices.ContainsFunc(st.Jobs, func(j *campaignJob) bool { return j.Role == campaignRoleDelete && j.Host == host }) {
		t.Errorf("the host %s's instance was deleted while its fix waits for its dry run", host)
	}
	v := st.RecallVersions[1]
	unproven := filepath.Join(t.TempDir(), campaignDryRunCheckFile)
	b, _ := json.Marshal(campaignCheckProof{Version: v.Files, Inputs: recallVersionInputs(false, st.RecallVersions[0]), RecallTime: v.Time, RecallOnly: true})
	if err := os.WriteFile(unproven, b, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := tc.run("-state", tc.state, "-resume", "-recall-version-dry-run", unproven); err == nil || !strings.Contains(err.Error(), "window_rows") {
		t.Errorf("a dry run that passed no window_rows was taken for the version with %v, want it refused naming it", err)
	}
	for _, waits := range []campaignCheckProof{
		{Failure: "has no result: the check exited 3", InputFault: "it refused the input window_rows"},
		{SetupStop: "pass_index:search_items(project_key,kind,issue_key)"},
	} {
		waits.Version, waits.Inputs, waits.RecallTime, waits.RecallOnly = v.Files, recallVersionInputs(false, v), v.Time, true
		path := filepath.Join(t.TempDir(), campaignDryRunCheckFile)
		b, _ = json.Marshal(waits)
		if err := os.WriteFile(path, b, 0o644); err != nil {
			t.Fatal(err)
		}
		err := tc.run("-state", tc.state, "-resume", "-recall-version-dry-run", path)
		st := tc.stateNow()
		if w, rc := st.RecallVersions[1], copyOfState(st, 1, tableCopyPrepared).Recall; len(w.Unproven) == 0 || w.Failed != "" || rc.Awaiting == "" || len(rc.Attempts) != 1 {
			t.Errorf("after the dry run %+v the version is %+v and the check %+v (the campaign ended with %v), want the version still waiting and failed by none", waits, w, rc, err)
		}
		if posted := cmp.Or(waits.SetupStop, waits.InputFault); !testInputTaken(err) || !strings.Contains(tc.out.String(), posted) {
			t.Errorf("the dry run %+v ended the campaign with %v, want it taken and %q posted; it printed:\n%s", waits, err, posted, &tc.out)
		}
	}
	proof := filepath.Join(t.TempDir(), campaignDryRunCheckFile)
	b, _ = json.Marshal(campaignCheckProof{Version: v.Files, Inputs: recallVersionInputs(false, v), RecallTime: v.Time, RecallOnly: true})
	if err := os.WriteFile(proof, b, 0o644); err != nil {
		t.Fatal(err)
	}
	err = tc.run("-state", tc.state, "-resume", "-recall-version-dry-run", proof)
	rc = copyOfState(tc.stateNow(), 1, tableCopyPrepared).Recall
	again := rc.Attempts[len(rc.Attempts)-1]
	if len(rc.Attempts) != 2 || again.Fix != ref || again.Host != host || again.Version != v.Hash ||
		!slices.Contains(checkArgs(tc.cluster.jobs[again.Job].args, "--check-arg"), "window_rows=500") || rc.Passed == nil || !*rc.Passed {
		t.Errorf("after the version's dry run the check is %+v, want the fix run once on its host %s at %s given window_rows=500, and passed; the campaign ended with %v and printed:\n%s",
			rc, host, v.Hash, err, &tc.out)
	}
}

// A test-only fix of the Go test takes the test's files from the fix's commit into a build of the runs'
// server commit, once for that commit and the files' version, and runs with that commit's HEAD_SHA and
// depths; its record names both commits and the files' hash. A fixed test that does not build at the
// runs' commit is a server-code fix, refused as a test-only one.
func TestCampaignBuildsATestOnlyFixIntoTheRunsServerCommit(t *testing.T) {
	tc := newTestGoTestCampaign(t, map[string][]string{"recall/prepared": {"recall-invalid"}}, testGoTestServer)
	_ = tc.run(tc.start...)
	cp := copyOfState(tc.stateNow(), 1, tableCopyPrepared)
	key := cp.Instance + "@" + stampUTC(testCampaignSnapshot)
	const fixAt, serverCode = "f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1", "5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e"
	tc.tools.testFiles[fixAt] = maps.Clone(testRecallTestFiles)
	tc.tools.testFiles[fixAt][campaignRecallTestFiles[0]] = "func TestMeaningRecallCheck(t *testing.T) { t.Log(\"fixed\") }\n"
	tc.tools.testFiles[serverCode] = maps.Clone(testRecallTestFiles)
	tc.tools.testFiles[serverCode][campaignRecallTestFiles[0]] = "func TestMeaningRecallCheck(t *testing.T) { _ = meaningVectorWalkDepthV2 }\n"
	tc.tools.unbuildable[serverCode] = true
	resume := []string{"-state", tc.state, "-resume", "-recall-fix"}
	if err := tc.run(append(slices.Clone(resume), key+"=dispatch://example/comment/needs-the-server", "-recall-version-commit", serverCode)...); err == nil ||
		!strings.Contains(err.Error(), "server-code fix") {
		t.Errorf("a fixed test that does not build at the runs' server commit was taken with %v, want it refused as a server-code fix", err)
	}
	if n := len(tc.stateNow().RecallVersions); n != 1 {
		t.Fatalf("the refused fix left %d versions", n)
	}
	const ref = "dispatch://example/comment/test-only-fix"
	err := tc.run(append(resume, key+"="+ref, "-recall-version-commit", fixAt)...)
	st := tc.stateNow()
	v := st.RecallVersions[len(st.RecallVersions)-1]
	if len(st.RecallVersions) != 2 || v.Commit != fixAt || v.Fix != key+"="+ref {
		t.Fatalf("the campaign keeps the versions %+v, want the test's files at %s after the first; it ended with %v and printed:\n%s", st.RecallVersions, fixAt, err, &tc.out)
	}
	binary := filepath.Join(tc.state, "inputs", "recall-"+testGoTestServer+"-"+v.Hash[:12]+"-arm64.test")
	if !slices.ContainsFunc(tc.tools.builds, func(b []string) bool { return b[1] == testGoTestServer && b[2] == fixAt && b[7] == binary }) ||
		slices.ContainsFunc(tc.tools.builds, func(b []string) bool { return b[1] != testGoTestServer }) {
		t.Errorf("the check's test was built %v, want the fix's files from %s built into the runs' server commit %s as %s, and no build at another commit", tc.tools.builds, fixAt, testGoTestServer, binary)
	}
	rc := copyOfState(st, 1, tableCopyPrepared).Recall
	again := rc.Attempts[len(rc.Attempts)-1]
	args := tc.cluster.jobs[again.Job].args
	env := checkArgs(args, "--check-env")
	if again.Fix != ref || again.Version != v.Hash || argAfter(args, "--check-binary") != binary || argAfter(args, "--check-commit") != testGoTestServer ||
		!slices.Contains(env, "CB_RECALL_HEAD_SHA="+testGoTestServer) || !slices.Contains(env, "CB_RECALL_ISSUE_L=3000") {
		t.Errorf("the fix's check is %+v and took %q, want the fix's binary %s run at the runs' commit %s with its HEAD_SHA and depths", again, args, binary, testGoTestServer)
	}
	rec := testRecallRecord(t, rc.File)
	if string(rec["server_commit"]) != `"`+testGoTestServer+`"` || string(rec["check_commit"]) != `"`+fixAt+`"` || string(rec["check_version"]) != `"`+v.Hash+`"` ||
		rc.Passed == nil || !*rc.Passed {
		t.Errorf("the fix's check record names server_commit %s, check_commit %s and check_version %s (passed %v), want %s, %s, %s and a pass",
			rec["server_commit"], rec["check_commit"], rec["check_version"], rc.Passed, testGoTestServer, fixAt, v.Hash)
	}
}

// The dry run posts each search route's answers marked degraded, by class and meaning_partial
// cause, each cause's largest share of the route's answers among its runs, in degraded-causes.json,
// naming the causes outside the shape and those that alone spend the route's p99 budget.
func TestCampaignDryRunPostsEachSearchRoutesDegradedShareByCause(t *testing.T) {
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
		testDegradedRoute: {searchClassBusy: {30, 1000, "prod-32", false, true}, searchClassEmbedderUnavailable: {12, 1000, "prod-32", true, true},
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

// A cause outside the shape whose answers alone spend a search route's p99 budget in the dry run,
// the stub embedder's timing or the harness, holds every create until -resume -degraded-ruling
// brings the database owner's ruling; causes of the shape's own, or outside causes each within the
// budget, hold none.
func TestCampaignStartsNoRunUntilTheOwnerRulesOnACauseOutsideTheShape(t *testing.T) {
	const ruling = "dispatch://example/comment/degraded-ruling"
	for _, tc := range []struct {
		name   string
		counts map[string]int64
		waits  bool
	}{
		{"the stub embedder's timing", map[string]int64{searchClassEmbedderUnavailable: 12, searchClassBusy: 3}, true},
		{"the harness", map[string]int64{searchDegradedMeaningPartial + ".graph_cold": 10}, true},
		{"the shape's own causes", map[string]int64{searchClassBusy: 50, searchClassMeaningTimeout: 20, searchClassEmbedderUnavailable: 9,
			searchDegradedMeaningPartial + ".graph_missing": 9}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newTestCampaign(t, nil)
			testDegradedCauses(t, filepath.Dir(argAfter(c.start, "-degraded-causes")), tc.counts)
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

func testShapeRunsMade(tc *testCampaign) int {
	n := 0
	for _, j := range tc.cluster.jobs {
		if j.role == campaignRoleShape {
			n++
		}
	}
	return n
}

func testCampaignResult(t *testing.T, tc *testCampaign) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(tc.state, campaignResultFile))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func testLoadedSandbox(tc *testCampaign) {
	for _, metric := range []string{testTransactionsMetric, testStatementsMetric} {
		tc.monitoring.series[metric]["legion_sandbox"] = testHourPoints(0, 4)
	}
}

// The campaign reads each database's transaction_count and statements_executed_count of
// production's instance from Cloud Monitoring over exactly the hour that ends at the first dump's
// snapshot, every page of them, and stores the pages and that window in its inputs; with the
// listing, each listed database is load where either series counts any, idle where both count
// none, no series where neither has one, and a database with series but not listed is named too.
func TestCampaignStoresEachDatabasesSeriesOfTheHourToTheFirstSnapshot(t *testing.T) {
	tc := newTestCampaign(t, nil)
	for _, metric := range []string{testTransactionsMetric, testStatementsMetric} {
		tc.monitoring.series[metric]["legion_unlisted"] = testHourPoints(0, 2)
	}
	if err := tc.run(tc.start...); err != nil {
		t.Fatalf("the campaign ended with %v; it printed:\n%s", err, &tc.out)
	}
	dir := filepath.Join(tc.state, "inputs", "instance-load")
	var window map[string]string
	b, err := os.ReadFile(filepath.Join(dir, "fetch.json"))
	if err == nil {
		err = json.Unmarshal(b, &window)
	}
	if err != nil || window["start"] != "2026-12-20T05:00:00Z" || window["end"] != "2026-12-20T06:00:00Z" {
		t.Errorf("fetch.json reads %v (%v), want the hour from 2026-12-20T05:00:00Z to the snapshot 2026-12-20T06:00:00Z", window, err)
	}
	for _, name := range []string{"database-transaction_count.jsonl", "database-statements_executed_count.jsonl"} {
		b, err := os.ReadFile(filepath.Join(dir, name))
		pages := strings.Split(strings.TrimSuffix(string(b), "\n"), "\n")
		if err != nil || len(pages) != 2 || !strings.Contains(pages[0], `"dispatch"`) || !strings.Contains(pages[1], `"legion_sandbox"`) {
			t.Errorf("%s holds %d lines (%v), want Cloud Monitoring's two pages as it answered them, one a line:\n%s", name, len(pages), err, b)
		}
	}
	if reads := tc.monitoring.requested(); !slices.Equal(reads, []string{testTransactionsMetric, testTransactionsMetric, testStatementsMetric, testStatementsMetric}) {
		t.Errorf("the campaign read %v, want each series' two pages once", reads)
	}
	want := []campaignDatabaseLoad{{Name: "dispatch", Load: "load", Transactions: 200, Statements: 200}, {Name: "legion_infra", Load: "load", Transactions: 3, Statements: 3},
		{Name: "legion_sandbox", Load: "idle"}, {Name: "postgres", Load: "no series"}, {Name: "legion_unlisted", Load: "load", Transactions: 2, Statements: 2, Unlisted: true}}
	if l := tc.stateNow().InstanceLoad; l == nil || l.Dir != dir || l.ReadAt == nil || !slices.Equal(l.Databases, want) || l.Sandbox != "idle" {
		t.Errorf("the state keeps the load %+v, want it read into %s, legion_sandbox idle and the listing %v", l, dir, want)
	}
}

// A read of Cloud Monitoring that fails holds the counted runs but not the copies; each later
// advance reads again and says why each read failed, and the read that holds stores its pages once.
func TestCampaignHoldsItsRunsNotItsCopiesUntilTheLoadIsRead(t *testing.T) {
	tc := newTestCampaign(t, nil)
	tc.monitoring.fails[testStatementsMetric] = 6
	if err := tc.run(tc.start...); err != nil {
		t.Fatalf("the campaign ended with %v; it printed:\n%s", err, &tc.out)
	}
	st := tc.stateNow()
	l := st.InstanceLoad
	if l == nil || l.ReadAt == nil || len(st.Decisions) == 0 || !st.Decisions[0].At.Before(*l.ReadAt) {
		t.Fatalf("the state keeps the load %+v and the decisions %+v, want the load read after the first wave was planned", l, st.Decisions)
	}
	copied := false
	for _, name := range tc.cluster.creates {
		switch j := jobOfName(st, name); {
		case j.Role == campaignRolePrepare && j.CreatedAt.Before(*l.ReadAt):
			copied = true
		case j.Role == campaignRoleShape && j.CreatedAt.Before(*l.ReadAt):
			t.Errorf("the run %s was made at %s, before the load was read at %s", name, stampUTC(j.CreatedAt), stampUTC(*l.ReadAt))
		}
	}
	if !copied {
		t.Errorf("no copy was made before the load was read at %s: copies wait for no read", stampUTC(*l.ReadAt))
	}
	if failed := strings.Count(tc.out.String(), "answered 500"); failed != 6 {
		t.Errorf("the campaign said why a read failed %d times, want each of the 6 failed reads; it printed:\n%s", failed, &tc.out)
	}
	if reads := slices.DeleteFunc(tc.monitoring.requested(), func(m string) bool { return m != testStatementsMetric }); len(reads) != 8 {
		t.Errorf("the campaign read statements_executed_count %d times, want the 6 that failed and the read's two pages", len(reads))
	}
	for _, name := range []string{"database-transaction_count.jsonl", "database-statements_executed_count.jsonl"} {
		b, err := os.ReadFile(filepath.Join(tc.state, "inputs", "instance-load", name))
		if pages := strings.Count(string(b), "\n"); err != nil || pages != 2 {
			t.Errorf("%s holds %d pages (%v), want the two pages of the read that held, each once", name, pages, err)
		}
	}
}

// A campaign that starts within 165 s of the first dump's snapshot, before Cloud Monitoring shows
// the hour's last points, reads nothing until then and reads the hour once after it.
func TestCampaignReadsTheLoadOnceCloudMonitoringHoldsTheHour(t *testing.T) {
	tc := newTestCampaign(t, nil)
	tc.clock.at = testCampaignSnapshot.Add(time.Minute)
	if err := tc.run(tc.start...); err != nil {
		t.Fatalf("the campaign ended with %v; it printed:\n%s", err, &tc.out)
	}
	if l := tc.stateNow().InstanceLoad; l == nil || l.ReadAt == nil || l.ReadAt.Before(testCampaignSnapshot.Add(165*time.Second)) {
		t.Errorf("the state keeps the load %+v, want it read no sooner than 2026-12-20T06:02:45Z, 165 s after the snapshot", l)
	}
	if reads := tc.monitoring.requested(); len(reads) != 4 {
		t.Errorf("the campaign read %v, want each series' two pages once", reads)
	}
}

// Where legion_sandbox's series count any transaction or statement in the hour to the first dump's
// snapshot, with no listing given, the copies are made but no counted run starts until -resume
// -sandbox-ruling brings INFRA-7170's architect's ruling, which the state keeps and the result
// posts; a -resume before it reads nothing again.
func TestCampaignHoldsItsCountedRunsUntilTheRulingOnALoadedLegionSandbox(t *testing.T) {
	const ruling = "dispatch://example/comment/sandbox-ruling"
	tc := newTestCampaign(t, nil)
	testLoadedSandbox(tc)
	err := tc.run(dropFlags(tc.start, "-instance-load")...)
	var exit exitStatusError
	if !errors.As(err, &exit) || exit.status != campaignExitWaits || !strings.Contains(err.Error(), "-sandbox-ruling") || testShapeRunsMade(tc) != 0 || len(tc.cluster.creates) == 0 {
		t.Fatalf("with legion_sandbox's load the campaign ended with %v and made %v, want its copies made, no run, and a wait for -sandbox-ruling; it printed:\n%s", err, tc.cluster.creates, &tc.out)
	}
	if !strings.Contains(tc.out.String(), "FOR INFRA-7170'S ARCHITECT") {
		t.Errorf("the campaign did not post legion_sandbox's load for INFRA-7170's architect; it printed:\n%s", &tc.out)
	}
	if result := testCampaignResult(t, tc); !strings.Contains(result, "legion_sandbox has load") || !strings.Contains(result, "-sandbox-ruling") {
		t.Errorf("the result does not post legion_sandbox's load and the wait for its ruling:\n%s", result)
	}
	reads := len(tc.monitoring.requested())
	if err := tc.run("-state", tc.state, "-resume"); !errors.As(err, &exit) || exit.status != campaignExitWaits || testShapeRunsMade(tc) != 0 {
		t.Fatalf("taken up with no ruling, the campaign ended with %v and made %v, want it to wait still", err, tc.cluster.creates)
	}
	if again := tc.monitoring.requested()[reads:]; len(again) != 0 {
		t.Errorf("taken up, the campaign read Cloud Monitoring's %v again", again)
	}
	if err := tc.run("-state", tc.state, "-resume", "-sandbox-ruling", " "); err == nil || !strings.Contains(err.Error(), "-sandbox-ruling") {
		t.Errorf("an empty -sandbox-ruling ended with %v, want its refusal", err)
	}
	if err := tc.run("-state", tc.state, "-resume", "-sandbox-ruling", ruling); !errors.As(err, &exit) || exit.status != campaignExitWaits || testShapeRunsMade(tc) == 0 {
		t.Fatalf("with the ruling the campaign ended with %v and made %v, want its runs made and its end waiting for the listing; it printed:\n%s", err, tc.cluster.creates, &tc.out)
	}
	if l := tc.stateNow().InstanceLoad; l == nil || l.Ruling != ruling || l.RuledAt == nil || l.Sandbox != "load" {
		t.Errorf("the state keeps %+v, want legion_sandbox's load with the ruling %s", l, ruling)
	}
	if result := testCampaignResult(t, tc); !strings.Contains(result, ruling) {
		t.Errorf("the result does not post the ruling %s:\n%s", ruling, result)
	}
}

// A copy prepare made, the prepared copy or the A' copy, whose search index build breaks the rule
// (the build failed, search_items_search is not the head's USING gin (project_key, kind, search)
// WITH (fastupdate=off), or search_items_search_next or search_items_search_old is left) makes no
// clone: no derive and no run of it is made, while the other copy, which keeps the rule, is cloned
// with its own prepare.json alone. The campaign posts the copy with its read for INFRA-7302's and
// INFRA-7170's architects, in its output and its result, and waits for -resume -search-index-fix
// COPY@SNAPSHOT=REFERENCE, which comes with -resume alone and names a copy that waits; with the fix
// its derive and its runs clone it, each given its prepare.json and the fix.
func TestCampaignMakesNoCloneOfACopyWhoseSearchIndexBuildBreaksTheRule(t *testing.T) {
	const fix = "dispatch://example/comment/search-index-fix"
	for _, c := range []struct{ copy, shape, outcome, breaks string }{
		{tableCopyPrepared, "prod-32", "search-build-failed", "dispatch-fill's search index build failed: " + testSearchFailedLine},
		{tableCopyPrepared, "prod-32", "search-index-main", "search_items_search is " + testMainSearchIndex + ", not one ending with the head's USING gin (project_key, kind, search) WITH (fastupdate=off)"},
		{tableCopyPrepared, "prod-32", "search-index-next", "search_items_search_next is left"},
		{tableCopyPrepared, "prod-32", "search-index-old", "search_items_search_old is left"},
		{tableCopyAPrime, "n4-48-inrow", "search-index-next", "search_items_search_next is left"},
	} {
		t.Run(c.copy+"/"+c.outcome, func(t *testing.T) {
			tc := newTestCampaign(t, map[string][]string{c.copy: {c.outcome}})
			err := tc.run(tc.start...)
			st := tc.stateNow()
			kept := map[string]string{tableCopyPrepared: tableCopyAPrime, tableCopyAPrime: tableCopyPrepared}[c.copy]
			held, other := copyOfState(st, 1, c.copy), copyOfState(st, 1, kept)
			key := held.Instance + "@" + stampUTC(testCampaignSnapshot)
			var exit exitStatusError
			if !errors.As(err, &exit) || exit.status != campaignExitWaits || !strings.Contains(err.Error(), "-search-index-fix "+key+"=REFERENCE") ||
				len(testClonesOf(tc, held.Instance)) != 0 {
				t.Fatalf("the campaign ended with %v and cloned the copy in %v, want no clone of it and a wait for -search-index-fix %s=REFERENCE; it printed:\n%s",
					err, testClonesOf(tc, held.Instance), key, &tc.out)
			}
			if j := jobOfState(st, c.shape, shapeKindFirst); j == nil || j.State != jobQueued {
				t.Errorf("%s's first run is %+v, want it queued, held for INFRA-7302's fix", c.shape, j)
			}
			if h := held.SearchIndex; h == nil || h.Breaks != c.breaks || h.Fix != "" || other.SearchIndex != nil {
				t.Errorf("the state keeps the copy's hold %+v and the other copy's %+v, want the copy breaking the rule as %q, with no fix, and the other held to nothing",
					h, other.SearchIndex, c.breaks)
			}
			out := tc.out.String()
			if !strings.Contains(out, "FOR INFRA-7302'S ARCHITECT AND INFRA-7170'S ARCHITECT: dump 1's copy "+c.copy+" on "+held.Instance+" makes no clone: "+c.breaks+".") ||
				!strings.Contains(out, "Its read before the freeze: search_items_search ") {
				t.Errorf("the campaign did not post the copy, its read and why it makes no clone for INFRA-7302's and INFRA-7170's architects; it printed:\n%s", out)
			}
			if result := testCampaignResult(t, tc); !strings.Contains(result, "for INFRA-7302's architect and INFRA-7170's architect") || !strings.Contains(result, c.breaks) ||
				!strings.Contains(result, "-search-index-fix "+key+"=REFERENCE") {
				t.Errorf("the result does not post the copy, why it makes no clone and the wait for INFRA-7302's fix:\n%s", result)
			}
			own := testClonesOf(tc, other.Instance)
			if !slices.ContainsFunc(own, func(name string) bool { return tc.cluster.jobs[name].role == campaignRoleShape }) {
				t.Errorf("the copy %s, which keeps the rule, was cloned in %v, want its runs made", kept, own)
			}
			for _, name := range own {
				if a := tc.cluster.jobs[name].args; argAfter(a, "--prepare-record") != filepath.Join(tc.state, "dumps", "1", "copies", kept, "prepare.json") || slices.Contains(a, "--search-index-fix") {
					t.Errorf("the clone %s of the copy %s takes --prepare-record %q and --search-index-fix %q, want its own prepare.json alone", name, kept, argAfter(a, "--prepare-record"), argAfter(a, "--search-index-fix"))
				}
			}
			if err := tc.run(append(slices.Clone(tc.start), "-search-index-fix", key+"="+fix)...); err == nil || !strings.Contains(err.Error(), "comes with -resume") {
				t.Errorf("-search-index-fix without -resume ended with %v, want its refusal", err)
			}
			for _, refused := range []string{"example-scratch-none@" + stampUTC(testCampaignSnapshot) + "=" + fix, other.Instance + "@" + stampUTC(testCampaignSnapshot) + "=" + fix, key + "= "} {
				if err := tc.run("-state", tc.state, "-resume", "-search-index-fix", refused); err == nil || !strings.Contains(err.Error(), "-search-index-fix") {
					t.Errorf("-search-index-fix %s ended with %v, want its refusal", refused, err)
				}
			}
			if len(testClonesOf(tc, held.Instance)) != 0 {
				t.Fatalf("a refused -search-index-fix cloned the copy: %v", testClonesOf(tc, held.Instance))
			}
			_ = tc.run("-state", tc.state, "-resume", "-search-index-fix", key+"="+fix)
			if h := copyOfState(tc.stateNow(), 1, c.copy).SearchIndex; h == nil || h.Fix != fix || h.FixedAt == nil {
				t.Errorf("the state keeps the copy's hold %+v, want INFRA-7302's fix %s with its time", h, fix)
			}
			clones, record := testClonesOf(tc, held.Instance), filepath.Join(tc.state, "dumps", "1", "copies", c.copy, "prepare.json")
			if !slices.ContainsFunc(clones, func(name string) bool { return tc.cluster.jobs[name].role == campaignRoleShape }) ||
				(c.copy == tableCopyPrepared && !slices.ContainsFunc(clones, func(name string) bool { return tc.cluster.jobs[name].role == campaignRoleDerive })) {
				t.Fatalf("with INFRA-7302's fix the campaign cloned the copy in %v, want its runs, and the prepared copy's derive; it printed:\n%s", clones, &tc.out)
			}
			for _, name := range clones {
				if a := tc.cluster.jobs[name].args; argAfter(a, "--prepare-record") != record || argAfter(a, "--search-index-fix") != fix {
					t.Errorf("the clone %s takes --prepare-record %q and --search-index-fix %q, want %s and %s", name, argAfter(a, "--prepare-record"), argAfter(a, "--search-index-fix"), record, fix)
				}
			}
			if err := tc.run("-state", tc.state, "-resume", "-search-index-fix", key+"="+fix); err == nil || !strings.Contains(err.Error(), "-search-index-fix") {
				t.Errorf("a second -search-index-fix of the fixed copy ended with %v, want its refusal", err)
			}
		})
	}
}

func testClonesOf(tc *testCampaign, instance string) []string {
	var out []string
	for name, j := range tc.cluster.jobs {
		if argAfter(j.args, "--prepared") == instance {
			out = append(out, name)
		}
	}
	slices.Sort(out)
	return out
}

// Where legion_sandbox's series count nothing in the hour, or it has none, the copies and the runs
// go on with no listing given, and -sandbox-ruling answers no wait.
func TestCampaignMakesItsCopiesAndRunsWithNoListingWhereLegionSandboxHasNoLoad(t *testing.T) {
	for _, tc := range []struct {
		name    string
		series  bool
		sandbox string
	}{{"idle", true, "idle"}, {"absent", false, "no series"}} {
		t.Run(tc.name, func(t *testing.T) {
			c := newTestCampaign(t, nil)
			if !tc.series {
				for _, metric := range []string{testTransactionsMetric, testStatementsMetric} {
					delete(c.monitoring.series[metric], "legion_sandbox")
				}
			}
			err := c.run(dropFlags(c.start, "-instance-load")...)
			var exit exitStatusError
			if !errors.As(err, &exit) || exit.status != campaignExitWaits || !strings.Contains(err.Error(), "-instance-load") || testShapeRunsMade(c) == 0 {
				t.Fatalf("the campaign ended with %v and made %v, want its runs made and its end waiting for the listing; it printed:\n%s", err, c.cluster.creates, &c.out)
			}
			if l := c.stateNow().InstanceLoad; l == nil || l.Sandbox != tc.sandbox {
				t.Errorf("the state keeps %+v, want legion_sandbox %s", l, tc.sandbox)
			}
			if err := c.run("-state", c.state, "-resume", "-sandbox-ruling", "dispatch://example/comment/sandbox"); err == nil || !strings.Contains(err.Error(), "-sandbox-ruling") {
				t.Errorf("-sandbox-ruling with no load waiting for it ended with %v, want its refusal", err)
			}
		})
	}
}

// Without INFRA's controller's listing the result posts neither the neighbour comparison nor
// production's databases but names the listing owed, and the campaign writes no post and does not
// finish; with -resume -instance-load it posts them, naming the files to attach.
func TestCampaignPostsTheComparisonAndFinishesOnlyWithTheListing(t *testing.T) {
	tc := newTestCampaign(t, nil)
	listing := argAfter(tc.start, "-instance-load")
	err := tc.run(dropFlags(tc.start, "-instance-load")...)
	var exit exitStatusError
	if !errors.As(err, &exit) || exit.status != campaignExitWaits || !strings.Contains(err.Error(), "-instance-load") || !strings.Contains(err.Error(), "databases.txt") ||
		testShapeRunsMade(tc) == 0 {
		t.Fatalf("with no listing the campaign ended with %v and made %v, want its runs made and its end waiting for -instance-load's databases.txt; it printed:\n%s", err, tc.cluster.creates, &tc.out)
	}
	result := testCampaignResult(t, tc)
	if strings.Contains(result, "## The neighbour load beside its targets") || strings.Contains(result, "| Database | Load |") || !strings.Contains(result, "-instance-load") {
		t.Errorf("with no listing the result posts the comparison or production's databases, or names no listing owed:\n%s", result)
	}
	if _, err := os.Stat(filepath.Join(tc.state, campaignPostDatabase)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("with no listing the campaign wrote %s (%v)", campaignPostDatabase, err)
	}
	if _, err := os.Stat(filepath.Join(tc.state, campaignPostStorage)); err != nil {
		t.Errorf("with no listing the campaign wrote no %s, which needs no listing: %v", campaignPostStorage, err)
	}
	if err := tc.run("-state", tc.state, "-resume", "-instance-load", listing); err != nil {
		t.Fatalf("with the listing the campaign ended with %v, want it finished; it printed:\n%s", err, &tc.out)
	}
	dir := filepath.Join(tc.state, "inputs", "instance-load")
	attach := []string{filepath.Join(dir, "database-transaction_count.jsonl"), filepath.Join(dir, "database-statements_executed_count.jsonl"),
		filepath.Join(dir, "fetch.json"), filepath.Join(dir, "databases.txt")}
	result = testCampaignResult(t, tc)
	for _, want := range append([]string{"## The neighbour load beside its targets", "| legion_sandbox | idle | 0 | 0 |", "| postgres | no series | 0 | 0 |"}, attach...) {
		if !strings.Contains(result, want) {
			t.Errorf("with the listing the result does not post %q:\n%s", want, result)
		}
	}
	b, err := os.ReadFile(filepath.Join(tc.state, campaignPostDatabase))
	for _, path := range attach {
		if err != nil || !strings.Contains(string(b), path) {
			t.Errorf("%s does not name %s to attach (%v):\n%s", campaignPostDatabase, path, err, b)
		}
	}
	if _, err := os.Stat(filepath.Join(tc.state, campaignPostStorage)); err != nil {
		t.Errorf("with the listing the campaign wrote no %s: %v", campaignPostStorage, err)
	}
	if err := tc.run("-state", tc.state, "-resume", "-instance-load", listing); err == nil || !strings.Contains(err.Error(), "-instance-load") {
		t.Errorf("a second -instance-load ended with %v, want its refusal", err)
	}
}

// The dry run and a rehearsal start no counted run, so neither reads Cloud Monitoring for
// production's databases, holds a run for them, or waits for the listing before its posts.
func TestCampaignWaitsForNoListingInTheDryRunOrARehearsal(t *testing.T) {
	for name, change := range map[string]func([]string) []string{
		"the dry run": testDryRunStart,
		"a rehearsal": func(start []string) []string {
			return append(dropFlags(testDryRunStart(start), "-schedule", "-schedule-full-count"), "-rehearsal", "no schedule yet")
		},
	} {
		t.Run(name, func(t *testing.T) {
			tc := newTestCampaign(t, nil)
			testLoadedSandbox(tc)
			if err := tc.run(change(tc.start)...); err != nil || testShapeRunsMade(tc) == 0 {
				t.Fatalf("%s ended with %v and made %v, want its runs made; it printed:\n%s", name, err, tc.cluster.creates, &tc.out)
			}
			if reads := tc.monitoring.requested(); len(reads) != 0 {
				t.Errorf("%s read Cloud Monitoring's %v", name, reads)
			}
			if _, err := os.Stat(filepath.Join(tc.state, campaignPostDatabase)); err != nil {
				t.Errorf("%s wrote no %s: %v", name, campaignPostDatabase, err)
			}
		})
	}
}

// A held shape's window sent to the window's ruling takes its basis at ten times from
// -ten-times-steps' record where given, beside the dry run's at multiple 1, and posts each step's
// start and end beside the question.
func TestCampaignPostsTheWindowsQuestionWithItsStepsAtOneAndTenTimes(t *testing.T) {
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

// The database owner sends a held shape's window to the window's ruling: the question is posted
// with its basis, and -window-ruling answers it, one for each hold sent there; a window sent for a
// shape the last report holds not, a window's ruling with no hold waiting for it, and a person's
// answer are refused, and none of them is kept.
func TestCampaignSendsAHeldShapesWindowToTheWindowsRuling(t *testing.T) {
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

// A real hold, large-48 late from its own steps on two dumps in a row, sent by the database owner to
// the window's ruling, then ruled first there: shapes-report takes both rulings, and the report owes
// large-48's run to the next dump first.
func TestCampaignCarriesAHeldShapesWindowRulingThroughShapesReport(t *testing.T) {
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

// A run that shape stopped past its start-by, before any load, is a late run: shapes-report takes it
// with its run directory, never as a Job that ended after its measured step, and its failed Job counts
// toward no stop.
func TestCampaignTakesARunStoppedPastItsStartByAsLate(t *testing.T) {
	tc := newTestCampaign(t, map[string][]string{"alone-32/first": {"late-at-start"}})
	err := tc.run(tc.start...)
	st := tc.stateNow()
	j := jobOfState(st, "alone-32", shapeKindFirst)
	if j == nil || j.State != jobFailed || !j.Judged || !testShapeStoppedLate(t, j) {
		t.Fatalf("alone-32's first run is %+v, want its failed Job read, its shape.json late; the campaign ended with %v and printed:\n%s", j, err, &tc.out)
	}
	for _, args := range tc.tools.reports {
		if slices.ContainsFunc(args, func(a string) bool { return strings.HasPrefix(a, j.Dir+"=") }) {
			t.Errorf("shapes-report took %v, want alone-32's late run not named a Job that ended", args)
		}
	}
	if st.FailureStops["alone-32"] != "" {
		t.Errorf("alone-32 was stopped (%s) for a run late from its own steps", st.FailureStops["alone-32"])
	}
}
