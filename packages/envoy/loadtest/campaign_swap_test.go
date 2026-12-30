package main

import (
	"cmp"
	"context"
	"io"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

const testSwapHost = "c1a2c-d1-w1-r5"

func testSwapCampaign(t *testing.T, at time.Time) (*campaign, *fakeCampaignCluster) {
	t.Helper()
	clock := &fakeCampaignClock{at: at}
	cluster := &fakeCampaignCluster{t: t, clock: clock, yields: map[string]string{}, fixRooms: map[string]string{}, steps: map[string]string{},
		jobs: map[string]*fakeCampaignJob{testSwapHost: {args: []string{"--swap-index", swapModeSwap}, reads: 2, outcome: "swap-built", swapAsked: true}}}
	host := &campaignJob{Name: testSwapHost, Role: campaignRoleShape, Dump: 1, Shape: campaignSwapShape, Kind: shapeKindFirst, State: jobRunning, Measured: true,
		Args: []string{"--delete-after", stampUTC(testCampaignSnapshot.Add(campaignDeleteAfter)), "--swap-index", swapModeSwap}, Swap: &campaignSwap{Mode: swapModeSwap}}
	dir := t.TempDir()
	c := &campaign{dir: dir, records: testRecordsOf(t, dir, "c1a2c"), kube: cluster, now: clock.now, out: io.Discard, st: &campaignState{Schema: campaignSchema,
		Dumps: []*campaignDump{{Index: 1, Snapshot: testCampaignSnapshot, Copies: []*campaignCopy{
			{Key: tableCopyPrepared, Role: campaignRolePrepare, Instance: "example-scratch-prep"},
			{Key: tableCopyAPrime, Role: campaignRolePrepare, Instance: "example-scratch-aprime", Shapes: []string{campaignSwapShape},
				Recall: &campaignCopyRecall{Passed: new(true), File: "recall.json"}}}}},
		Jobs: []*campaignJob{host}}}
	return c, cluster
}

func testSwapAnswer(t *testing.T, c *campaign, cluster *fakeCampaignCluster) string {
	t.Helper()
	if err := c.answerSwap(context.Background(), c.st.Jobs[0], c.st.Jobs); err != nil {
		t.Fatal(err)
	}
	got := cluster.jobs[testSwapHost].swapAnswer
	if s := c.st.Jobs[0].Swap; got == "" || s.Answer != strings.TrimSuffix(strings.Fields(got)[0], ":") {
		t.Fatalf("the host was answered %q and records %+v, want one answer recorded as given", got, s)
	}
	return got
}

// The swap starts only where its host's life, less the hour every run keeps, still holds the
// servers' start's own bound (15 minutes) and the 2 hours that count from putting main's index
// back: at that last minute it goes; a minute later it is refused, and the next host takes it.
func TestCampaignStartsTheSwapOnlyWhereItsHostsLifeHoldsTheServersStartAndTwoHours(t *testing.T) {
	t.Parallel()
	last := testCampaignSnapshot.Add(campaignDeleteAfter - campaignLifeMargin - 15*time.Minute - 2*time.Hour)
	for _, at := range []time.Time{last, last.Add(time.Minute)} {
		c, cluster := testSwapCampaign(t, at)
		got := testSwapAnswer(t, c, cluster)
		if want := at.Equal(last); (got == swapGo) != want || (!want && !strings.Contains(got, "instance's life")) {
			t.Errorf("at %s, %s before the host's instance's life ends, the swap was answered %q, want go %t, else refused for its life",
				at, testCampaignSnapshot.Add(campaignDeleteAfter).Sub(at), got, want)
		}
	}
}

// The swap starts only where no run waits for a place: with a queued run of a made copy it is
// refused, so the host ends and frees its place; with none it goes.
func TestCampaignRefusesTheSwapWhileARunWaitsForAPlace(t *testing.T) {
	t.Parallel()
	at := testCampaignSnapshot.Add(10 * time.Hour)
	for _, waits := range []bool{true, false} {
		c, cluster := testSwapCampaign(t, at)
		if waits {
			c.st.Jobs = append(c.st.Jobs, &campaignJob{Name: "c1a2c-d1-w2-r1", Role: campaignRoleShape, Dump: 1, Shape: "prod-32", Kind: shapeKindSecond, State: jobQueued})
		}
		if got := testSwapAnswer(t, c, cluster); (got == swapGo) == waits || (waits && !strings.Contains(got, "waits for a place")) {
			t.Errorf("with a run waiting for a place %t, the swap was answered %q", waits, got)
		}
	}
}

type swapAnswerWatch struct {
	*fakeCampaignCluster
	seen func(name string)
}

func (w swapAnswerWatch) SwapAnswer(ctx context.Context, name, answer string) error {
	w.seen(name)
	return w.fakeCampaignCluster.SwapAnswer(ctx, name, answer)
}

// In a counted campaign the second runs, planned once first runs passed, wait for the places that the
// other first runs still hold: the swap's host among those is refused for them, and ends. The state saved
// before the answer names the runs that wait, since the times of the ask and of a freed place can be equal.
func TestCampaignRefusesTheSwapWhileASecondRunWaitsForAPlace(t *testing.T) {
	t.Parallel()
	tc := newTestCampaign(t, map[string][]string{"n4-48-inrow/first": {"swap-early"}})
	queued := map[string][]string{}
	watch := swapAnswerWatch{tc.cluster, func(name string) {
		for _, j := range tc.stateNow().Jobs {
			if j.Role == campaignRoleShape && j.State == jobQueued {
				queued[name] = append(queued[name], j.Shape+"/"+string(j.Kind))
			}
		}
	}}
	if err := tc.runOn(watch, tc.tools, tc.start...); err != nil {
		t.Fatalf("the campaign ended with %v; it printed:\n%s", err, &tc.out)
	}
	host := jobOfState(tc.stateNow(), campaignSwapShape, shapeKindFirst)
	if host == nil || host.Swap == nil || host.Swap.Answer != swapSkip || !strings.Contains(host.Swap.Why, "a run waits for a place") {
		t.Fatalf("n4-48-inrow's first run is %+v, want its swap refused for a run that waits for a place", host)
	}
	if !slices.ContainsFunc(queued[host.Name], func(run string) bool { return strings.HasSuffix(run, "/"+string(shapeKindSecond)) }) {
		t.Errorf("the runs %v waited when n4-48-inrow's swap was refused, want a second run among them; the campaign printed:\n%s", queued[host.Name], &tc.out)
	}
}

// The swap starts only after its host's owed recall attempt and where no recall result of its copy
// waits for INFRA-7302's fix or decision.
func TestCampaignRefusesTheSwapWhileItsCopysCheckIsOwedOrWaitsForAFix(t *testing.T) {
	t.Parallel()
	at := testCampaignSnapshot.Add(10 * time.Hour)
	for _, tc := range []struct {
		name string
		set  func(c *campaign, rc *campaignCopyRecall)
		want string
	}{
		{"the host's attempt runs", func(c *campaign, rc *campaignCopyRecall) {
			rc.File, rc.Passed = "", nil
			rc.Attempts = []*campaignRecallAttempt{{Host: testSwapHost, Instance: "example-scratch-host", Job: "c1a2c-0a1b2c3d-rc1"}}
			c.st.Jobs = append(c.st.Jobs, &campaignJob{Name: "c1a2c-0a1b2c3d-rc1", Role: campaignRoleRecall, Dump: 1, State: jobRunning})
		}, "recall check"},
		{"an invalid check waits for its fix", func(_ *campaign, rc *campaignCopyRecall) { rc.Held = shapeRecallInvalid }, "fix or decision"},
		{"a check with no proof waits for its decision", func(_ *campaign, rc *campaignCopyRecall) { rc.Held = shapeRecallControlNeverFalls }, "fix or decision"},
		{"a named fix waits for a host", func(_ *campaign, rc *campaignCopyRecall) { rc.FixWaits = "dispatch://example/comment/fix-1" }, "fix or decision"},
		{"the check passed", func(*campaign, *campaignCopyRecall) {}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c, cluster := testSwapCampaign(t, at)
			tc.set(c, c.st.Dumps[0].Copies[1].Recall)
			got := testSwapAnswer(t, c, cluster)
			if (got == swapGo) != (tc.want == "") || !strings.Contains(got, tc.want) {
				t.Errorf("the swap was answered %q, want %q", got, cmp.Or(tc.want, swapGo))
			}
		})
	}
}

// The swap runs once in the campaign: a later host is refused once one swap has started, unless
// INFRA-7302's architect asked for one more (-swap-again), which the next host then runs, once.
func TestCampaignRunsTheSwapOnceUnlessItsArchitectAsksAgain(t *testing.T) {
	t.Parallel()
	at := testCampaignSnapshot.Add(10 * time.Hour)
	ran := &campaignJob{Name: "c1a2c-d1-w1-r4", Role: campaignRoleShape, Dump: 1, Shape: campaignSwapShape, Kind: shapeKindFirst, State: jobSucceeded,
		Swap: &campaignSwap{Mode: swapModeSwap, Answer: swapGo}}
	for _, again := range []string{"", "dispatch://example/comment/swap-again-1"} {
		c, cluster := testSwapCampaign(t, at)
		c.st.Jobs = append(c.st.Jobs, ran)
		if again != "" {
			c.st.SwapAgain = []string{again}
		}
		got := testSwapAnswer(t, c, cluster)
		if (got == swapGo) != (again != "") || (again == "" && !strings.Contains(got, ran.Name)) || c.st.Jobs[0].Swap.Again != again {
			t.Errorf("after %s's swap, with the architect's request %q, the next host was answered %q and records %+v", ran.Name, again, got, c.st.Jobs[0].Swap)
		}
	}
}

// A started swap ends at its yield file once a run comes to wait for a place, as step 4 does, also
// where the host's step 4 ended at its own yield before the swap started; a host whose step 4
// yielded and that runs no swap frees a place and is told nothing more.
func TestCampaignEndsAStartedSwapForARunWaitingForAPlace(t *testing.T) {
	t.Parallel()
	at := testCampaignSnapshot.Add(10 * time.Hour)
	for _, tc := range []struct {
		name          string
		waits         bool
		step4, answer string
		want          string
		cloning       bool
	}{
		{"a run waits", true, "", swapGo, campaignSwapStep, false},
		{"a run waits for another's clone of its copy", true, "", swapGo, "", true},
		{"a run waits after the host's step 4 yielded", true, "prewarm-restart", swapGo, campaignSwapStep, false},
		{"no run waits", false, "", swapGo, "", false},
		{"the host's step 4 yielded and it runs no swap", true, "prewarm-restart", "skip", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c, cluster := testSwapCampaign(t, at)
			host := c.st.Jobs[0]
			host.Yielded, host.Swap.Answer = tc.step4, tc.answer
			cluster.jobs[testSwapHost].swapAnswer = tc.answer
			jobs := slices.Clone(c.st.Jobs)
			if tc.waits {
				jobs = append(jobs, &campaignJob{Name: "c1a2c-d1-w2-r1", Role: campaignRoleShape, Dump: 1, Shape: "prod-32", Kind: shapeKindSecond, State: jobQueued})
			}
			if tc.cloning {
				const name, copied = "c1a2c-d1-w1-r2", "example-scratch-prep"
				cluster.cloneTakes = time.Hour
				cluster.jobs[name] = &fakeCampaignJob{args: []string{"--prepared", copied}, createdAt: at}
				c.st.Jobs = append(c.st.Jobs, &campaignJob{Name: name, Role: campaignRoleShape, Dump: 1, Shape: "shared-64", Kind: shapeKindFirst, State: jobRunning, Args: []string{"--prepared", copied}})
			}
			if err := c.yield(context.Background(), jobs); err != nil {
				t.Fatal(err)
			}
			if got := cluster.yields[testSwapHost]; got != tc.want || (tc.want != "" && (host.Swap.Ended != "yield" || host.Yielded != tc.step4)) {
				t.Errorf("the host was told to end %q and records the swap's end %q and step 4's %q, want %q", got, host.Swap.Ended, host.Yielded, tc.want)
			}
		})
	}
}

// While the swap is owed, a first or second run of n4-48-inrow at the head's build takes the swap's
// bytes, the dry run's growth of each stream over 2 hours, beside its full store, and is given
// --swap-index swap with them, only where the room holds both after the runs running and the least
// stores of the runs waiting; where it holds the full store alone, the run takes that and is no
// host. The test's hub grows its events stream 20 GiB an hour and holds its revisions stream at its
// 10 GiB cap, so the swap's 2 hours take 40 GiB.
func TestCampaignGivesTheSwapsBytesOnlyToAHostWhoseRoomHoldsThemBesideItsFullStore(t *testing.T) {
	t.Parallel()
	const gib = 1 << 30
	c := testStoreCampaign(t, testShapeTable())
	r := campaignPlannedRun{Shape: campaignSwapShape, Kind: shapeKindFirst, Headroom: true}
	plan, err := c.storePlan(r)
	if err != nil {
		t.Fatal(err)
	}
	room := func(bytes float64) float64 { return 3 * math.Ceil(math.Ceil(bytes/0.8)/gib) * gib }
	full := 10*gib + 20*gib*(plan.BeforeStep4S+plan.FullS)/3600
	both := full + 40*gib
	if room(both)-gib < room(full) {
		t.Fatalf("the test's rooms %g and %g do not part the full store from the full store and the swap", room(full), room(both))
	}
	for _, tc := range []struct {
		name string
		free float64
		swap bool
	}{
		{"the room holds both", room(both), true},
		{"the room holds the full store alone", room(both) - gib, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			j := &campaignJob{Name: "r1", Role: campaignRoleShape, Shape: campaignSwapShape, Kind: shapeKindFirst, State: jobQueued, Planned: &r}
			c.st.Jobs = []*campaignJob{j}
			s, err := c.storeFor(j, campaignRoom{Storage: &tc.free})
			if err != nil || s == nil {
				t.Fatalf("the run takes %+v (%v), want a store", s, err)
			}
			args := c.swapArgs(r, s)
			want := []string(nil)
			if tc.swap {
				want = []string{"--swap-index", swapModeSwap, "--swap-index-bytes", strconv.FormatInt(40*gib, 10)}
			}
			near := func(a, b float64) bool { return math.Abs(a-b) < 1 }
			if !slices.Equal(args, want) || s.Cut || s.Step4S != plan.FullS || near(s.SwapBytes, 40*gib) != tc.swap || !near(s.Bytes, map[bool]float64{true: both, false: full}[tc.swap]) {
				t.Errorf("the run takes %+v and is given %q, want its full store of %g bytes for %g s of step 4 and %q", s, args, full, plan.FullS, want)
			}
		})
	}
}

// A control is never the swap's host, neither the base's nor the head's 2 s-delay control, nor is a
// run of another shape; a first and a second run of n4-48-inrow are, until the swap ran. The dry run
// gives its host the swap's first commands, with no bytes.
func TestCampaignChoosesNoControlAsTheSwapsHost(t *testing.T) {
	t.Parallel()
	c := testStoreCampaign(t, testShapeTable())
	free := float64(100 << 40)
	for _, tc := range []struct {
		shape string
		kind  shapeRunKind
		host  bool
	}{
		{campaignSwapShape, shapeKindFirst, true},
		{campaignSwapShape, shapeKindSecond, true},
		{campaignSwapShape, shapeKindControl, false},
		{campaignSwapShape, shapeKindControlDelay, false},
		{"prod-32", shapeKindFirst, false},
	} {
		r := campaignPlannedRun{Shape: tc.shape, Kind: tc.kind, Headroom: true}
		j := &campaignJob{Name: "r1", Role: campaignRoleShape, Shape: tc.shape, Kind: tc.kind, State: jobQueued, Planned: &r}
		c.st.Jobs = []*campaignJob{j}
		s, err := c.storeFor(j, campaignRoom{Storage: &free})
		if err != nil || s == nil {
			t.Fatalf("%s's %s run takes %+v (%v), want a store", tc.shape, tc.kind, s, err)
		}
		if args := c.swapArgs(r, s); (len(args) > 0) != tc.host || (s.SwapS > 0) != tc.host {
			t.Errorf("%s's %s run is given %q with the store %+v, want it the swap's host %t", tc.shape, tc.kind, args, s, tc.host)
		}
	}
	c.st.Config.DryRun = true
	for _, kind := range []shapeRunKind{shapeKindFirst, shapeKindControl} {
		r := campaignPlannedRun{Shape: campaignSwapShape, Kind: kind}
		want := []string(nil)
		if kind == shapeKindFirst {
			want = []string{"--swap-index", swapModeFirst}
		}
		if args := c.swapArgs(r, nil); !slices.Equal(args, want) {
			t.Errorf("the dry run's %s run of %s is given %q, want %q", kind, campaignSwapShape, args, want)
		}
	}
}

// The result posts the swap's record: what it read and when, how it ended, a cut build's lower
// bound, item 4's lines for the step; or each host that did not run it and why. None of it is a
// verdict.
func TestCampaignPostsTheSwapsRecord(t *testing.T) {
	t.Parallel()
	tc := newTestCampaign(t, map[string][]string{"n4-48-inrow/first": {"swap-failed"}})
	if err := tc.run(tc.start...); err != nil {
		t.Fatalf("the campaign ended with %v; it printed:\n%s", err, &tc.out)
	}
	st := tc.stateNow()
	host := jobOfState(st, campaignSwapShape, shapeKindFirst)
	if host == nil || host.Swap == nil || host.Swap.Answer != swapGo || argAfter(tc.cluster.jobs[host.Name].args, "--swap-index-bytes") != strconv.FormatInt(40<<30, 10) {
		t.Fatalf("n4-48-inrow's first run is %+v, want it given the swap's bytes and answered go", host)
	}
	for _, j := range st.Jobs {
		if j != host && j.Role == campaignRoleShape && tc.cluster.jobs[j.Name] != nil && argAfter(tc.cluster.jobs[j.Name].args, "--swap-index") != "" &&
			(j.Swap == nil || j.Swap.Answer == swapGo) {
			t.Errorf("%s's %s run was given --swap-index and answered %+v, want none or refused once the swap ran", j.Shape, j.Kind, j.Swap)
		}
	}
	b, err := os.ReadFile(filepath.Join(tc.state, campaignResultFile))
	if err != nil {
		t.Fatal(err)
	}
	result := string(b)
	for _, want := range []string{"## The index swap under load", "None of it changes a run's verdict or the named shape", host.Name,
		"main's gin (search) put back from", "the build's start line at", testSwapStartLine, "its failure line at", testSwapFailedLine,
		"ended at the build's failure line", "cut: the build took at least 3300 s", "pg_get_indexdef(search_items_search) " + testMainSearchIndex,
		"search_items_search_next none, search_items_search_old left", "item 4 kept 42 lines for the step"} {
		if !strings.Contains(result, want) {
			t.Errorf("%s posts no %q:\n%s", campaignResultFile, want, result)
		}
	}
}

// The dry run's host runs the swap's first commands alone, and the result posts what they read.
func TestCampaignDryRunPostsTheSwapsFirstCommands(t *testing.T) {
	t.Parallel()
	tc := newTestCampaign(t, map[string][]string{"n4-48-inrow/first": {"swap-first"}})
	if err := tc.run(testDryRunStart(tc.start)...); err != nil {
		t.Fatalf("the dry run ended with %v; it printed:\n%s", err, &tc.out)
	}
	host := jobOfState(tc.stateNow(), campaignSwapShape, shapeKindFirst)
	if host == nil || argAfter(tc.cluster.jobs[host.Name].args, "--swap-index") != swapModeFirst || argAfter(tc.cluster.jobs[host.Name].args, "--swap-index-bytes") != "" {
		t.Fatalf("the dry run's n4-48-inrow first run is %+v, want it given the swap's first commands with no bytes", host)
	}
	b, err := os.ReadFile(filepath.Join(tc.state, campaignResultFile))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"the swap's first commands with no replay", "main's gin (search) put back from", "pg_get_indexdef(search_items_search) " + testMainSearchIndex} {
		if !strings.Contains(string(b), want) {
			t.Errorf("%s posts no %q:\n%s", campaignResultFile, want, b)
		}
	}
}

// A dry run whose host of the swap's first commands is refused them (here, with one place, a run waits
// for it when the host asks) fails at its end, naming the host and its refusal, as it fails on a mark
// at item 2's bound; its result still posts the refusal.
func TestCampaignDryRunFailsWhereNoHostRanTheSwapsFirstCommands(t *testing.T) {
	t.Parallel()
	tc := newTestCampaign(t, map[string][]string{"n4-48-inrow/first": {"swap-early"}})
	table := testShapeTable()
	table["shapes"] = []any{testTableShapeAt(table, 0), testTableShapeAt(table, 2), testTableShapeAt(table, 4)}
	table["fleet"].(map[string]any)["places"] = 1
	table["fleet"].(map[string]any)["larger"].(map[string]any)["places"] = 1
	tc.start[slices.Index(tc.start, "-table")+1] = writeShapeTable(t, t.TempDir(), table)
	err := tc.run(testDryRunStart(tc.start)...)
	host := jobOfState(tc.stateNow(), campaignSwapShape, shapeKindFirst)
	if host == nil || err == nil || !strings.Contains(err.Error(), "the dry run fails") || !strings.Contains(err.Error(), host.Name) ||
		!strings.Contains(err.Error(), "a run waits for a place") {
		t.Fatalf("the dry run whose n4-48-inrow host was refused the swap's first commands ended with %v, want it to fail naming the host and why; it printed:\n%s", err, &tc.out)
	}
	b, err := os.ReadFile(filepath.Join(tc.state, campaignResultFile))
	if err != nil || !strings.Contains(string(b), host.Name+" ("+host.what()+"): ran no swap: a run waits for a place") {
		t.Errorf("%s posts no refusal of %s (%v):\n%s", campaignResultFile, host.Name, err, b)
	}
}

func TestCampaignDryRunEndsWithNoSwapWhereItsTableHoldsNoShapeToHostIt(t *testing.T) {
	t.Parallel()
	tc := newTestCampaign(t, nil)
	table := testShapeTable()
	table["shapes"] = slices.DeleteFunc(table["shapes"].([]any), func(s any) bool { return s.(map[string]any)["name"] == campaignSwapShape })
	tc.start[slices.Index(tc.start, "-table")+1] = writeShapeTable(t, t.TempDir(), table)
	err := tc.run(append(dropFlags(testDryRunStart(tc.start), "-aprime-sql"), "-one-recall-check", "-no-controls")...)
	st := tc.stateNow()
	if err != nil || st.Outcome == nil || st.Outcome.Ended == "" {
		t.Fatalf("the dry run with no %s ended with %v and %+v, want its runs ended; it printed:\n%s", campaignSwapShape, err, st.Outcome, &tc.out)
	}
	if b, err := os.ReadFile(filepath.Join(tc.state, campaignResultFile)); err != nil || strings.Contains(string(b), campaignSwapShape) {
		t.Errorf("%s names a shape its table does not hold (%v):\n%s", campaignResultFile, err, b)
	}
}

// A dry run's recall checks gate no verdict, so nothing in it waits for INFRA-7302's fix or decision:
// a check of the host's copy that ended invalid or no_proof still lets its n4-48-inrow host run the
// swap's first commands, whose reads c-dry-run posts.
func TestCampaignDryRunRunsTheSwapsFirstCommandsBesideAnInvalidOrNoProofCheck(t *testing.T) {
	t.Parallel()
	tc := newTestCampaign(t, map[string][]string{"recall/prepared": {"recall-invalid"}, "recall/aprime": {"recall-no_proof"}})
	if err := tc.run(testDryRunStart(tc.start)...); err != nil {
		t.Fatalf("the dry run with an invalid and a no_proof check ended with %v, want its n4-48-inrow host to run the swap's first commands; it printed:\n%s", err, &tc.out)
	}
	host := jobOfState(tc.stateNow(), campaignSwapShape, shapeKindFirst)
	if host == nil || host.Swap == nil || host.Swap.Answer != swapGo {
		t.Fatalf("the dry run's n4-48-inrow first run is %+v, want its ask for the swap's first commands answered go", host)
	}
	b, err := os.ReadFile(filepath.Join(tc.state, campaignResultFile))
	if err != nil || !strings.Contains(string(b), "pg_get_indexdef(search_items_search) "+testMainSearchIndex) {
		t.Errorf("%s posts no read of the swap's first commands (%v):\n%s", campaignResultFile, err, b)
	}
}
