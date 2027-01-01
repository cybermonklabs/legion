package main

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestCampaignTakesARunStoppedPastItsStartByAsLate(t *testing.T) {
	t.Parallel()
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

func TestCampaignMakesARunWhosePlaceFreesInTimeWhateverItsPlannedPrewarm(t *testing.T) {
	t.Parallel()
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

func TestCampaignKeepsAStoppedShapesPostedResolution(t *testing.T) {
	t.Parallel()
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

func TestAFinishedCampaignListsItsInstancesAgainUntilNoneIsLeft(t *testing.T) {
	t.Parallel()
	tc := newTestCampaign(t, nil)
	if err := tc.run(testDryRunStart(tc.start)...); err != nil {
		t.Fatalf("the dry run ended with %v; it printed:\n%s", err, &tc.out)
	}
	reports := tc.stateNow().Reports
	listing := func() campaignInstancesAfter {
		t.Helper()
		after, _, err := readStepFile[campaignInstancesAfter](filepath.Join(reports[len(reports)-1], "instances-after.json"), "instances", "the listing beside the last report", false)
		if err != nil {
			t.Fatal(err)
		}
		return after
	}
	made := len(tc.cluster.creates)
	resume := func(after time.Duration) campaignInstancesAfter {
		t.Helper()
		if err := tc.clock.sleep(t.Context(), after); err != nil {
			t.Fatal(err)
		}
		if err := tc.run("-state", tc.state, "-resume"); err != nil {
			t.Fatalf("the finished dry run's resume ended with %v; it printed:\n%s", err, &tc.out)
		}
		if n := len(tc.cluster.creates); n != made {
			t.Fatalf("the finished dry run's resume made the Jobs %v", tc.cluster.creates[made:])
		}
		return listing()
	}
	first := listing()
	derived := 0
	for _, cp := range tc.stateNow().Dumps[0].Copies {
		if cp.Role == campaignRoleDerive {
			derived++
		}
	}
	if first.Completed || derived == 0 || len(first.CampaignInstances) != derived || first.CampaignInstances[0].DeleteAfter == "" {
		t.Fatalf("the listing at the dry run's end is %+v, want the %d copies made from its prepared one left, each with its delete time, and not completed", first, derived)
	}
	gone := resume(campaignDeleteAfter)
	if !gone.Completed || len(gone.CampaignInstances) != 0 || !gone.ListedAt.After(first.ListedAt) {
		t.Fatalf("the listing after the copies' delete time is %+v, want a new one, completed, with none left", gone)
	}
	if again := resume(time.Hour); !again.ListedAt.Equal(gone.ListedAt) {
		t.Errorf("a completed listing was taken again at %s, want the one of %s kept", again.ListedAt, gone.ListedAt)
	}
}

func TestCampaignTakenUpWithTheShapeTheArchitectTookRunsItsSecondRun(t *testing.T) {
	t.Parallel()
	tc := newTestCampaign(t, nil)
	if err := tc.run(tc.start...); err != nil {
		t.Fatalf("the campaign ended with %v; it printed:\n%s", err, &tc.out)
	}
	snapshot := tc.clock.now().Truncate(time.Second)
	noColumns := []string{"-state", tc.state, "-resume", "-dump-bucket", "example-dumps", "-dump-prefix", "dumps/" + snapshot.Format(time.RFC3339) + "/",
		"-dump-snapshot", snapshot.Format(time.RFC3339)}
	next := append(slices.Clone(noColumns), "-title-check-accept", "messages.body")
	for _, refused := range []struct {
		args  []string
		names string
	}{
		{append(slices.Clone(tc.start), "-taken", "ep-32-cache"), "-taken comes with -resume"},
		{[]string{"-state", tc.state, "-resume", "-taken", "ep-32-cache"}, "give the dump's flags"},
		{append(slices.Clone(next), "-taken", "db-huge-1"), "no shape or ladder run"},
		{append(noColumns, "-taken", "ep-32-cache"), "-title-check-accept is required with each dump"},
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
	for _, j := range st.Jobs {
		if want := map[int]string{1: testTitleColumns, 2: "messages.body"}[j.Dump]; j.Role == campaignRolePrepare && argAfter(tc.cluster.jobs[j.Name].args, "--title-check-accept") != want {
			t.Errorf("dump %d's copy %s accepts the columns %q, want its own dump's %q", j.Dump, j.Name, argAfter(tc.cluster.jobs[j.Name].args, "--title-check-accept"), want)
		}
	}
	if want := []string{"ep-32-cache/control", "ep-32-cache/control-delay", "ep-32-cache/second"}; st.Taken != "ep-32-cache" || !slices.Equal(dump2, want) {
		t.Errorf("the campaign took %q and ran %v on dump 2, want ep-32-cache and %v", st.Taken, dump2, want)
	}
	if b, err := os.ReadFile(filepath.Join(tc.state, campaignPostStorage)); err != nil || !strings.Contains(string(b), "## The runs at ep-32-cache, the shape the database's architect takes") {
		t.Errorf("the storage post does not mark ep-32-cache's runs: %v %s", err, b)
	}
}

func TestCampaignNamesTheJobsAfterAHostWithinRunJobsThirtyCharacters(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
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
