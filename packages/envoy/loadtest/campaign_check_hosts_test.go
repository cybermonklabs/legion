package main

import (
	"context"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
)

// A missed recall check ends its dump; the next dump runs only at a new head, and only at one whose
// depth is higher than the missed commit's.
func TestCampaignEndsTheDumpOnAMissedRecallCheckAndTakesUpOnlyAHigherHead(t *testing.T) {
	tc := newTestCampaign(t, map[string][]string{"recall/prepared": {"recall-miss"}})
	var exit exitStatusError
	if err := tc.run(tc.start...); !errors.As(err, &exit) || exit.status != campaignExitNextDump {
		t.Fatalf("the campaign ended with %v, want the next dump to owe the rest; it printed:\n%s", err, &tc.out)
	}
	st := tc.stateNow()
	d := st.Dumps[0]
	if !d.RecallMissed || !strings.Contains(d.Done, "recall check missed on server commit 0123456789abcdef (copy prepared)") || st.Outcome != nil {
		t.Fatalf("dump 1 ended %q (recall missed %t), outcome %+v, want it ended by the prepared copy's missed check", d.Done, d.RecallMissed, st.Outcome)
	}
	snapshot := tc.clock.now().Truncate(time.Second)
	next := []string{"-state", tc.state, "-resume", "-dump-bucket", "example-dumps", "-dump-prefix", "dumps/" + snapshot.Format(time.RFC3339) + "/",
		"-dump-snapshot", snapshot.Format(time.RFC3339)}
	const head = "fedcba9876543210"
	newHead := append(slices.Clone(next), "-server-commit", head, "-base-commit", testBaseCommit, "-dispatch-image", "example.invalid/envoy-next"+testDigest)
	for _, refused := range []struct {
		name  string
		depth int64
		args  []string
		names string
	}{
		{"the next dump at the missed head", 0, next, "-server-commit"},
		{"a new head at the missed depth", 3000, newHead, "raises no depth"},
		{"a new head at a lower depth", 2000, newHead, "lowers the depth ask_d (api.ask_d)"},
		{"a new head on the dump that missed", 4000, append(slices.Clone(newHead[:3]), newHead[9:]...), "only on the next dump"},
	} {
		tc.tools.depths[head] = refused.depth
		if err := tc.run(refused.args...); err == nil || !strings.Contains(err.Error(), refused.names) {
			t.Errorf("%s: -resume ended with %v, want a refusal naming %s", refused.name, err, refused.names)
		}
		if after := tc.stateNow(); len(after.Dumps) != 1 || after.Config.ServerCommit != "0123456789abcdef" {
			t.Errorf("%s: the refused -resume left %d dumps at server commit %s", refused.name, len(after.Dumps), after.Config.ServerCommit)
		}
	}
	tc.tools.depths[head] = 4000
	err := tc.run(newHead...)
	st = tc.stateNow()
	if len(st.Dumps) != 2 || st.Dumps[1].ServerCommit != head || st.Config.DispatchImage != "example.invalid/envoy-next"+testDigest {
		t.Fatalf("-resume at a higher head ended with %v and the dumps %+v, config %+v; it printed:\n%s", err, st.Dumps, st.Config, &tc.out)
	}
	for _, cp := range st.Dumps[1].Copies {
		if rc := cp.Recall; rc == nil || rc.Passed == nil || !*rc.Passed || rc.ServerCommit != head || rc.Depths["issue_l"] != 4000 {
			t.Errorf("dump 2's copy %s's recall check is %+v, want one that passed on %s at depth 4000", cp.Key, cp.Recall, head)
		}
	}
	if err != nil || st.Outcome == nil || st.Outcome.Named != "prod-32" {
		t.Errorf("the campaign at the new head ended with %v and the outcome %+v, want prod-32 named; it printed:\n%s", err, st.Outcome, &tc.out)
	}
}

// The first run of a copy at the head's build to pause after its measured step hosts the copy's
// recall check; a check with no result runs once more on that host while it pauses, and then, or
// where the host is gone, the next run of the copy to pause hosts it; where no run is left, the
// copy's runs on the dump go to the next dump (-host-lost), counting toward no stop.
func TestCampaignHostsARecallCheckOnTheNextRunWhereItsHostGaveNoResult(t *testing.T) {
	for _, tc := range []struct {
		name     string
		outcomes map[string][]string
		hosts    []string
		lost     bool
	}{
		{"no result twice on the host, then a pass on the next", map[string][]string{"recall/prepared": {"recall-none", "recall-none"}, "large-48/first": {"measures-late"}},
			[]string{"alone-32", "alone-32", "large-48"}, false},
		{"the host gone, then a pass on the next", map[string][]string{"recall/prepared": {"recall-absent"}, "alone-32/first": {"ends-paused"}, "large-48/first": {"measures-late"}},
			[]string{"alone-32", "large-48"}, false},
		{"the host gone and none left", map[string][]string{"recall/prepared": {"recall-absent"}, "alone-32/first": {"ends-paused"}},
			[]string{"alone-32"}, true},
		{"an M line naming another head, then a pass on the host", map[string][]string{"recall/prepared": {"recall-other-head"}},
			[]string{"alone-32", "alone-32"}, false},
		{"a non-zero exit with no V line, then a pass on the host, no miss", map[string][]string{"recall/prepared": {"recall-none"}},
			[]string{"alone-32", "alone-32"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newTestCampaign(t, tc.outcomes)
			err := c.run(c.start...)
			st := c.stateNow()
			rc := st.Dumps[0].Copies[0].Recall
			var hosts []string
			for _, a := range rc.Attempts {
				hosts = append(hosts, jobOfName(st, a.Host).Shape)
			}
			if !slices.Equal(hosts, tc.hosts) {
				t.Errorf("the prepared copy's check was hosted by %v, want %v; it printed:\n%s", hosts, tc.hosts, &c.out)
			}
			var exit exitStatusError
			if tc.lost {
				if !errors.As(err, &exit) || exit.status != campaignExitWaits || rc.Held != shapeRecallNoResult || rc.HostLost != "" {
					t.Fatalf("the campaign ended with %v and the check %+v, want it waiting for a fix on its host's kept instance; it printed:\n%s", err, rc, &c.out)
				}
				deleteAfter, _ := time.Parse(time.RFC3339, argAfter(c.cluster.jobs[rc.Attempts[0].Host].args, "--delete-after"))
				c.clock.at = deleteAfter.Add(-campaignLifeMargin - 40*time.Minute)
				err = c.run("-state", c.state, "-resume")
				st = c.stateNow()
				rc = st.Dumps[0].Copies[0].Recall
			}
			var lost []string
			for _, args := range c.tools.reports {
				if v := argAfter(args, "-host-lost"); v != "" {
					lost = append(lost, v)
				}
			}
			switch {
			case tc.lost && (rc.HostLost == "" || !slices.Contains(lost, st.Dumps[0].Copies[0].Instance+"@"+stampUTC(testCampaignSnapshot))):
				t.Errorf("the check's host is lost %q, and shapes-report took -host-lost %v, want the prepared copy's on dump 1 once its host's life held no bound", rc.HostLost, lost)
			case tc.lost && (!errors.As(err, &exit) || exit.status != campaignExitNextDump || st.FailureStops["alone-32"] != ""):
				t.Errorf("the campaign ended with %v and the stops %v, want the copy's runs owed to the next dump and no stop", err, st.FailureStops)
			case !tc.lost && (err != nil || rc.Passed == nil || !*rc.Passed):
				t.Errorf("the campaign ended with %v and the check %+v, want it passed on its last host", err, rc)
			}
		})
	}
}

func TestCampaignChecksTheFirstHeadRunToEndItsMeasuredStep(t *testing.T) {
	tc := newTestCampaign(t, map[string][]string{"alone-32/first": {"measures-late"}})
	var firstCreated, firstMeasured string
	hosted := false
	kube := &hookedCampaignCluster{fakeCampaignCluster: tc.cluster, created: func(name string) {
		st := tc.stateNow()
		j := jobOfName(st, name)
		cp := copyOfState(st, 1, tableCopyPrepared)
		if j.Role == campaignRoleShape && j.Kind == shapeKindFirst && slices.Contains(cp.Shapes, j.Shape) && firstCreated == "" {
			firstCreated = name
		}
		if j.Role != campaignRoleRecall || j.Copy != tableCopyPrepared {
			return
		}
		hosted = true
		if firstMeasured == "" || j.Host != firstMeasured || j.Host == firstCreated ||
			jobOfName(st, firstCreated).Shape != "alone-32" || jobOfName(st, j.Host).Shape != "large-48" ||
			tc.cluster.jobs[firstCreated].measured() {
			t.Errorf("the recall host is %s, first created %s and first measured %s, want large-48, measured before the earlier-created alone-32; it printed:\n%s",
				j.Host, firstCreated, firstMeasured, &tc.out)
		}
	}, statused: func(name string) {
		st := tc.stateNow()
		j := jobOfName(st, name)
		cp := copyOfState(st, 1, tableCopyPrepared)
		if firstMeasured == "" && j.Role == campaignRoleShape && j.Kind == shapeKindFirst &&
			slices.Contains(cp.Shapes, j.Shape) && tc.cluster.jobs[name].measured() {
			firstMeasured = name
		}
	}}
	if err := tc.runOn(kube, tc.tools, tc.start...); err != nil || !hosted {
		t.Fatalf("the campaign ended with %v (prepared check hosted %t), want a check on the first head run to finish step 2; it printed:\n%s", err, hosted, &tc.out)
	}
}

// Every run at the head's build of a copy whose check on the dump has not run pauses after its
// measured step, a second run or a delay control made on a dump that owes it as well as a first
// run, and so does one made while the check holds the copy's runs for a fix, which may then run on
// it; the base's control never does, nor any run once the check has a record or does not run.
func TestCampaignPausesTheHeadBuildsRunsUntilTheCopysCheckRuns(t *testing.T) {
	c := &campaign{st: &campaignState{Config: campaignConfig{RecallCommand: "recall.sh"}}}
	d := &campaignDump{Index: 1, ServerCommit: "0123456789abcdef"}
	for _, tc := range []struct {
		name   string
		recall *campaignCopyRecall
		kind   shapeRunKind
		want   bool
	}{
		{"a first run, the check not run", nil, shapeKindFirst, true},
		{"a second run, the check not run", nil, shapeKindSecond, true},
		{"a delay control, the check not run", nil, shapeKindControlDelay, true},
		{"the base's control, the check not run", nil, shapeKindControl, false},
		{"a second run, the check recorded", &campaignCopyRecall{File: "recall-record.json"}, shapeKindSecond, false},
		{"a first run, the check held invalid", &campaignCopyRecall{File: "recall-record.json", Held: shapeRecallInvalid}, shapeKindFirst, true},
		{"the base's control, the check held invalid", &campaignCopyRecall{File: "recall-record.json", Held: shapeRecallInvalid}, shapeKindControl, false},
		{"a first run, the host lost", &campaignCopyRecall{HostLost: "no run left"}, shapeKindFirst, false},
	} {
		if got := c.pausesForCheck(d, &campaignCopy{Key: tableCopyPrepared, Recall: tc.recall}, tc.kind); got != tc.want {
			t.Errorf("%s: pauses %t, want %t", tc.name, got, tc.want)
		}
	}
}

// Each attempt at the check is bounded at its given time and 30 minutes, past 2 hours where the
// given time is, and names the commit its script came from; a run that may host it pauses for all
// its instance's life leaves the check, which holds an attempt, its rerun and their start.
func TestCampaignBoundsEachRecallAttemptAtTheGivenTimeAndHalfAnHour(t *testing.T) {
	tc := newTestCampaign(t, nil)
	tc.start[slices.Index(tc.start, "-recall-time")+1] = "3h30m"
	if err := tc.run(tc.start...); err != nil {
		t.Fatalf("the campaign ended with %v; it printed:\n%s", err, &tc.out)
	}
	st := tc.stateNow()
	for _, cp := range st.Dumps[0].Copies {
		a := cp.Recall.Attempts[0]
		args := tc.cluster.jobs[a.Job].args
		if argAfter(args, "--deadline") != "14400s" || a.Deadline != campaignDuration(4*time.Hour) || argAfter(args, "--check-commit") != testRecallCommit {
			t.Errorf("the copy %s's check took --deadline %q (%s) and --check-commit %q, want 14400s, the given 3h30m and 30 minutes, and %s",
				cp.Key, argAfter(args, "--deadline"), time.Duration(a.Deadline), argAfter(args, "--check-commit"), testRecallCommit)
		}
		if argAfter(args, "--ready-max") != "1800s" || slices.Contains(args, "--dry-run") {
			t.Errorf("the copy %s's check took --ready-max %q (--dry-run %t), want the campaign's 30 minutes and no dry run", cp.Key, argAfter(args, "--ready-max"), slices.Contains(args, "--dry-run"))
		}
		if most, err := time.ParseDuration(argAfter(tc.cluster.jobs[a.Host].args, "--pause-max")); err != nil || most < 9*time.Hour+15*time.Minute {
			t.Errorf("the copy %s's check's host pauses for --pause-max %q, want at least two attempts of 4 hours, each with its 30-minute wait for the copy, and 15 minutes to start them", cp.Key, argAfter(tc.cluster.jobs[a.Host].args, "--pause-max"))
		}
	}
}

// A copy with no frozen_at in its record has no check: its start is refused, naming the copy.
func TestCampaignRefusesACheckWithoutItsCopysFrozenAt(t *testing.T) {
	c := &campaign{st: &campaignState{Config: campaignConfig{RecallCommand: "meaning-recall-check.sh"}}}
	host := &campaignJob{Name: "c1a2c-d1-w1-r1", Dir: t.TempDir()}
	_, err := c.recallArgs(context.Background(), &campaignDump{Index: 1}, &campaignCopy{Key: tableCopyAPrime}, host, "example-scratch-x", time.Hour, nil)
	if err == nil || !strings.Contains(err.Error(), "copy aprime") || !strings.Contains(err.Error(), "frozen_at") {
		t.Errorf("a check of a copy with no frozen_at started with %v, want it refused naming the copy", err)
	}
}

// The Go test is built once at the dump's server commit and its own files' version for the recall
// pod's architecture, under the build lock, and run as the check with its DSN alone, its test's name
// and the given time, and its inputs in its env under their names in capitals with CB_RECALL_.
func TestCampaignBuildsTheGoTestAtTheServerCommitAndRunsItAlone(t *testing.T) {
	tc := newTestGoTestCampaign(t, nil, testGoTestServer)
	if err := tc.run(tc.start...); err != nil {
		t.Fatalf("the campaign ended with %v; it printed:\n%s", err, &tc.out)
	}
	st := tc.stateNow()
	v := st.RecallVersions[0]
	binary := filepath.Join(tc.state, "inputs", "recall-"+testGoTestServer+"-"+v.Hash[:12]+"-arm64.test")
	if want := [][]string{{st.Config.Repo, testGoTestServer, testGoTestServer, strings.Join(campaignRecallTestFiles, ","), "github.com/sjawhar/envoy/internal/dispatch/api", "arm64",
		st.Config.RecallBuildLock, binary}}; !slices.EqualFunc(tc.tools.builds, want, slices.Equal) {
		t.Errorf("the check's test was built %v, want once %v", tc.tools.builds, want)
	}
	for _, cp := range st.Dumps[0].Copies {
		args := tc.cluster.jobs[cp.Recall.Attempts[0].Job].args
		env := checkArgs(args, "--check-env")
		if argAfter(args, "--check-binary") != binary || argAfter(args, "--check-commit") != testGoTestServer || argAfter(args, "--check-dsn-env") != campaignGoTestDSNEnv ||
			!slices.Equal(checkArgs(args, "--check-arg"), []string{"-test.run=^(" + testGoTestName + ")$", "-test.timeout=1200s", "-test.v"}) ||
			slices.Contains(args, "--command-file") || !slices.Contains(env, "CB_RECALL_NEIGHBOUR_PREFIX=example_neighbour_") ||
			!slices.Contains(env, "CB_RECALL_HEAD_SHA="+testGoTestServer) || !slices.Contains(env, "CB_RECALL_MAIN_SHA="+testBaseCommit) || !slices.Contains(env, "COPY_MULTIPLE=10") ||
			!slices.Contains(env, "CB_RECALL_ISSUE_L=3000") || !slices.Contains(env, "CB_RECALL_FROZEN_AT="+cp.FrozenAt.UTC().Format(time.RFC3339Nano)) ||
			!slices.Equal(checkInputNames(args), recallVersionInputs(true, v)) {
			t.Errorf("the copy %s's check took %q, want the binary built at %s with its DSN alone, its test and the given time", cp.Key, args, testGoTestServer)
		}
		for _, kv := range []string{"CB_RECALL_DOCUMENT_T=3000", "CB_RECALL_DOCUMENT_CAP=3000", "CB_RECALL_DOCUMENT_R=3000",
			"CB_RECALL_COMMENT_T=3000", "CB_RECALL_COMMENT_CAP=3000", "CB_RECALL_COMMENT_R=3000"} {
			if !slices.Contains(env, kv) {
				t.Errorf("the copy %s's check took the env %q, want %s, the server build's value", cp.Key, env, kv)
			}
		}
		if len(env) != 36 {
			t.Errorf("the copy %s's check took %d env variables %q, want 36: the check's five, its DSN's apart, HEAD_SHA and MAIN_SHA after CB_RECALL_, and the 29 -v names after it", cp.Key, len(env), env)
		}
	}
}

// A recall check of a test binary is cluster.sh recall run in the issue pod, under the run name, with
// the loadtest image and the harness loadgen; its record and log are read from its CLUSTER_ROOT, and
// a cluster.sh that exits non-zero ends the check failed, naming the exit.
func TestCampaignRunsABinaryCheckThroughClusterShRecallInThePod(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "cluster.sh")
	if err := os.WriteFile(script, []byte(`#!/bin/bash
printf '%s\n' "$@" >"$LOADTEST_CLUSTER_ROOT.args"
d=$LOADTEST_CLUSTER_ROOT/recall/$LOADTEST_RUN_NAME-recall-0a0b0c0d
mkdir -p "$d"
printf '{"outcome": "pass", "loadgen": "%s"}\n' "$LOADTEST_CLUSTER_LOADGEN" >"$d/recall.json"
echo "V|pass" >"$d/recall.log"
[ "${FAKE_EXIT:-0}" = 0 ] || echo "recall: the check did not run"
exit "${FAKE_EXIT:-0}"
`), 0o755); err != nil {
		t.Fatal(err)
	}
	k := kubeCampaignCluster{cfg: campaignConfig{ClusterSh: script, Image: "example.invalid/loadtest" + testDigest, HarnessLoadgen: "/example/loadgen"}, dir: dir}
	args := []string{campaignRoleRecall, "--namespace", "example-namespace", "--instance", "example-scratch-x", "--check-binary", "/example/recall.test"}
	await := func(name string) campaignJobStatus {
		return testwait.Until(t, "cluster.sh recall of "+name+" to end", func() (campaignJobStatus, bool) {
			s, err := k.Status(context.Background(), name)
			if err != nil {
				t.Fatal(err)
			}
			return s, s.State != jobRunning
		})
	}
	if err := k.Create(context.Background(), "c1a2c-0a1b2c3d-rc1", args); err != nil {
		t.Fatal(err)
	}
	if s := await("c1a2c-0a1b2c3d-rc1"); s.State != jobSucceeded {
		t.Errorf("cluster.sh recall that exited 0 ended %+v", s)
	}
	out := t.TempDir()
	if err := k.Fetch(context.Background(), "c1a2c-0a1b2c3d-rc1", time.Time{}, time.Time{}, out); err != nil {
		t.Fatal(err)
	}
	rec, _ := os.ReadFile(filepath.Join(out, campaignRecallFile))
	given, _ := os.ReadFile(filepath.Join(k.recallDir("c1a2c-0a1b2c3d-rc1"), "root.args"))
	if !strings.Contains(string(rec), `"loadgen": "/example/loadgen"`) || !strings.HasSuffix(string(given), "--name\nc1a2c-0a1b2c3d-rc1\n--image\nexample.invalid/loadtest"+testDigest+"\n") {
		t.Errorf("cluster.sh recall ran with %q and gave the record %q, want the check's args, its run name and image, and the harness loadgen", given, rec)
	}
	t.Setenv("FAKE_EXIT", "1")
	if err := k.Create(context.Background(), "c1a2c-0a1b2c3d-rc2", args); err != nil {
		t.Fatal(err)
	}
	if s := await("c1a2c-0a1b2c3d-rc2"); s.State != jobFailed || !strings.Contains(s.Reason, "exited 1: recall: the check did not run") {
		t.Errorf("cluster.sh recall that exited 1 ended %+v, want failed naming its exit and last line", s)
	}
}

// The dry run runs the check through its route on its copies, at the head's depths where they are
// mapped, else at none, the command's defaults, saying which; its records gate no verdict, so an
// invalid or no_proof check on the seed fails nothing. A check with no result (a non-zero exit, no V
// line, a verdict word other than pass, miss, no_proof and invalid, depths other than those passed),
// readings that walked a slice without its graph, or a copy whose guard did not refuse it before its
// mark, fail the dry run.
func TestCampaignDryRunRunsTheCheckThroughItsRoute(t *testing.T) {
	dry := func(outcomes map[string][]string, change func(*testCampaign)) (*testCampaign, error) {
		tc := newTestCampaign(t, outcomes)
		tc.start = testDryRunStart(tc.start)
		if change != nil {
			change(tc)
		}
		return tc, tc.run(tc.start...)
	}
	tc, err := dry(map[string][]string{"recall/prepared": {"recall-invalid"}, "recall/aprime": {"recall-no_proof"}}, nil)
	st := tc.stateNow()
	if err != nil || st.Outcome == nil || st.Outcome.Named == "" {
		t.Fatalf("the dry run with an invalid and a no_proof check ended with %v and the outcome %+v, want a named shape; it printed:\n%s", err, st.Outcome, &tc.out)
	}
	if !slices.ContainsFunc(tc.tools.reports, func(a []string) bool { return slices.Contains(a, "-recall-not-gating") }) {
		t.Errorf("no shapes-report of the dry run took -recall-not-gating: %v", tc.tools.reports)
	}
	for _, cp := range st.Dumps[0].Copies {
		if b, err := os.ReadFile(cp.Recall.File); err != nil || !strings.Contains(string(b), `"issue_l": "head"`) || strings.Contains(string(b), `"stand-in"`) {
			t.Errorf("the dry run's copy %s's check record says %s (%v), want every value's source the head", cp.Key, b, err)
		}
	}
	standIns := func(tc *testCampaign) {
		tc.start = dropFlags(tc.start, "-depth-constant")
		for _, name := range testCheckNames {
			value := "1000"
			switch {
			case strings.HasSuffix(name, "_cap"):
				value = "6488"
			case strings.HasSuffix(name, "_t"), strings.HasSuffix(name, "_r"):
				value = "9617"
			}
			tc.start = append(tc.start, "-dry-run-stand-in", name+"="+value)
		}
	}
	tc, err = dry(nil, standIns)
	if err != nil {
		t.Fatalf("the dry run with stand-ins ended with %v; it printed:\n%s", err, &tc.out)
	}
	for _, cp := range tc.stateNow().Dumps[0].Copies {
		args := tc.cluster.jobs[cp.Recall.Attempts[0].Job].args
		b, _ := os.ReadFile(cp.Recall.File)
		passed := checkArgs(args, "--check-arg")
		for _, kv := range []string{"document_t=9617", "document_cap=6488", "document_r=9617", "comment_t=9617", "comment_cap=6488", "comment_r=9617"} {
			if !slices.Contains(passed, kv) {
				t.Errorf("the dry run's copy %s's check with stand-ins took %q, want %s passed", cp.Key, passed, kv)
			}
		}
		if len(passed) != 58 || !strings.Contains(string(b), `"document_t": "stand-in"`) || !strings.Contains(string(b), `"comment_cap": "stand-in"`) {
			t.Errorf("the dry run's copy %s's check with stand-ins took %q and recorded %s, want each stand-in passed and named its source", cp.Key, passed, b)
		}
	}
	if c, err := dry(nil, func(tc *testCampaign) { tc.start = dropFlags(tc.start, "-depth-constant") }); err == nil || !strings.Contains(err.Error(), "-dry-run-stand-in") {
		t.Errorf("the dry run with neither the head's constants nor stand-ins ended with %v, want it refused; it printed:\n%s", err, &c.out)
	}
	for _, tc := range []struct {
		outcomes map[string][]string
		names    string
	}{
		{map[string][]string{"recall/prepared": {"recall-none"}}, "has no result: the check exited 2"},
		{map[string][]string{"recall/prepared": {"recall-other-depths"}}, "has no result: readings at depths other than those passed"},
		{map[string][]string{"recall/prepared": {"recall-unknown-verdict"}}, `has no result: the verdict "maybe"`},
		{map[string][]string{"recall/prepared": {"recall-walked-without-graph"}}, "walked a slice without its graph"},
		{map[string][]string{tableCopyPrepared: {"guard-open"}}, "guard_before"},
	} {
		if c, err := dry(tc.outcomes, nil); err == nil || !strings.Contains(err.Error(), tc.names) || !strings.Contains(err.Error(), "dry run's") {
			t.Errorf("the dry run with %v ended with %v, want it failed naming %q; it printed:\n%s", tc.outcomes, err, tc.names, &c.out)
		}
	}
}

// A fix of a check that holds its copy's runs, named once its host's pause is over while the host's
// instance lives, runs the check again on that instance only once the host's later steps have ended,
// never in them, with a full attempt's bound: the check owner's fix of an invalid check, the fixed
// rerun its architect decides on a check that had no proof, and the fix of a second no result where
// no other run of the copy at the head's build is left. The host kept its instance for it, and
// deletes it after. A pass there lets the copy's runs count.
func TestCampaignRunsAFixedCheckOnItsHostsKeptInstanceAfterItsLastStep(t *testing.T) {
	for _, c := range []struct {
		name, copy, held string
		outcomes         map[string][]string
	}{
		{"an invalid check's fix", tableCopyPrepared, shapeRecallInvalid, map[string][]string{"recall/prepared": {"recall-invalid"}}},
		{"the fixed rerun decided on a check that had no proof", tableCopyPrepared, shapeRecallControlNeverFalls, map[string][]string{"recall/prepared": {"recall-no_proof"}}},
		{"a second no result's fix, no other run of the copy left", tableCopyAPrime, shapeRecallNoResult,
			map[string][]string{"recall/aprime": {"recall-none", "recall-none"}, "n4-48-inrow/first": {"long-later-steps"}}},
	} {
		t.Run(c.name, func(t *testing.T) {
			tc := newTestCampaign(t, c.outcomes)
			copyOf := func(st *campaignState) *campaignCopy {
				if i := slices.IndexFunc(st.Dumps[0].Copies, func(cp *campaignCopy) bool { return cp.Key == c.copy }); i >= 0 {
					return st.Dumps[0].Copies[i]
				}
				return &campaignCopy{}
			}
			tc.cluster.crashWhen = func(st *campaignState) bool {
				rc := copyOf(st).Recall
				return rc != nil && rc.Held == c.held && jobOfName(st, lastHosted(rc).Host).Resumed
			}
			if err := tc.run(tc.start...); !errors.Is(err, errFakeCampaignCrash) {
				t.Fatalf("the campaign ended with %v, want the pod replaced once the held check's host was resumed; it printed:\n%s", err, &tc.out)
			}
			cp := copyOf(tc.stateNow())
			first, attempts := lastHosted(cp.Recall), len(cp.Recall.Attempts)
			host := tc.cluster.jobs[first.Host]
			if host.ended {
				t.Fatalf("the host %s ended before the fix was named; the test wants it in its later steps", first.Host)
			}
			const ref = "dispatch://example/comment/fix-1"
			err := tc.run("-state", tc.state, "-resume", "-recall-fix", cp.Instance+"@"+stampUTC(testCampaignSnapshot)+"="+ref)
			st := tc.stateNow()
			rc := copyOf(st).Recall
			again := rc.Attempts[len(rc.Attempts)-1]
			if len(rc.Attempts) != attempts+1 || again.Fix != ref || again.Job == "" || again.Host != first.Host || again.Instance != first.Instance {
				t.Fatalf("the copy %s's check is %+v, want it run once more for the fix on its host's instance %s; the campaign ended with %v and printed:\n%s", c.copy, rc, first.Instance, err, &tc.out)
			}
			ran := tc.cluster.jobs[again.Job]
			if ran.createdAt.Before(host.endedAt) || again.Deadline != campaignDuration(50*time.Minute) || argAfter(ran.args, "--deadline") != "3000s" {
				t.Errorf("the fix's check was made at %s bounded at %s, its host in its later steps until %s, want it after them with the full bound of 50 minutes",
					ran.createdAt, time.Duration(again.Deadline), host.endedAt)
			}
			if rc.Passed == nil || !*rc.Passed || rc.Held != "" {
				t.Errorf("the copy %s's check after the fix is %+v, want it passed", c.copy, rc)
			}
			if last := tc.tools.reports[len(tc.tools.reports)-1]; !slices.Contains(last, cp.Instance+"="+filepath.Join(tc.state, "runs", again.Job, "recall-record.json")) {
				t.Errorf("the last shapes-report took %v, want the fix's check record as the copy's -recall", last)
			}
			i := slices.IndexFunc(st.Jobs, func(o *campaignJob) bool { return o.Role == campaignRoleDelete && o.Host == first.Host })
			if i < 0 || st.Jobs[i].Args[len(st.Jobs[i].Args)-1] != first.Instance || tc.cluster.jobs[st.Jobs[i].Name].createdAt.Before(ran.endedAt) {
				t.Errorf("the host's kept instance %s was not deleted once the fix's check ended at %s", first.Instance, ran.endedAt)
			}
			if err := tc.run("-state", tc.state, "-resume", "-recall-fix", "example-scratch-none@"+stampUTC(testCampaignSnapshot)+"="+ref); err == nil {
				t.Errorf("a -recall-fix of no copy of the campaign was taken")
			}
		})
	}
}

// A check that had no proof holds the copy, its host's instance kept for the decision, with no rerun
// and no raise; the decision, a pass, is recorded with its reference as the copy's check there.
func TestCampaignAppliesTheDecisionOnACheckThatHadNoProof(t *testing.T) {
	tc := newTestCampaign(t, map[string][]string{"recall/prepared": {"recall-no_proof"}})
	_ = tc.run(tc.start...)
	st := tc.stateNow()
	cp := st.Dumps[0].Copies[slices.IndexFunc(st.Dumps[0].Copies, func(cp *campaignCopy) bool { return cp.Key == tableCopyPrepared })]
	host := cp.Recall.Attempts[0].Host
	switch {
	case len(cp.Recall.Attempts) != 1 || cp.Recall.Held != shapeRecallControlNeverFalls || st.Dumps[0].RecallMissed:
		t.Fatalf("the check that had no proof is %+v (dump missed %t), want it held once, with no rerun and no raise", cp.Recall, st.Dumps[0].RecallMissed)
	case slices.ContainsFunc(st.Jobs, func(j *campaignJob) bool { return j.Role == campaignRoleDelete && j.Host == host }):
		t.Errorf("the host %s's instance was deleted while its check waited for the decision", host)
	}
	const ref = "dispatch://example/comment/no-proof-ruled-a-pass"
	_ = tc.run("-state", tc.state, "-resume", "-recall-decision", cp.Instance+"@"+stampUTC(testCampaignSnapshot)+"=pass:"+ref)
	st = tc.stateNow()
	rc := st.Dumps[0].Copies[slices.IndexFunc(st.Dumps[0].Copies, func(cp *campaignCopy) bool { return cp.Key == tableCopyPrepared })].Recall
	b, _ := os.ReadFile(rc.File)
	if rc.Passed == nil || !*rc.Passed || rc.Held != "" || len(rc.Attempts) != 1 || !strings.Contains(string(b), `"decided_by": "`+ref+`"`) ||
		!strings.Contains(string(b), `"outcome": "pass"`) || !strings.Contains(string(b), `"verdict": "no_proof"`) {
		t.Errorf("after the decision the check is %+v with the record %s, want it passed by the decision, recorded with its reference", rc, b)
	}
}

// A raise's commit runs the Go test version it carries: test files that changed there, taking the
// same inputs, run from then on with no dry run of their own, each attempt bounded at the time posted
// with the raise and 30 minutes.
func TestCampaignRunsTheGoTestVersionARaisesCommitCarries(t *testing.T) {
	tc := newTestGoTestCampaign(t, map[string][]string{"recall/prepared": {"recall-miss"}}, testGoTestServer)
	var exit exitStatusError
	if err := tc.run(tc.start...); !errors.As(err, &exit) || exit.status != campaignExitNextDump {
		t.Fatalf("the campaign ended with %v, want the next dump to owe the rest; it printed:\n%s", err, &tc.out)
	}
	const head = "fedcba9876543210fedcba9876543210fedcba98"
	tc.tools.depths[head] = 4000
	tc.tools.testFiles[head] = maps.Clone(testRecallTestFiles)
	tc.tools.testFiles[head][campaignRecallTestFiles[1]+"queries.json"] = "[\"a deeper query\"]\n"
	snapshot := tc.clock.now().Truncate(time.Second)
	err := tc.run("-state", tc.state, "-resume", "-dump-bucket", "example-dumps", "-dump-prefix", "dumps/"+snapshot.Format(time.RFC3339)+"/",
		"-dump-snapshot", snapshot.Format(time.RFC3339), "-server-commit", head, "-base-commit", testBaseCommit, "-dispatch-image", "example.invalid/envoy-next"+testDigest,
		"-recall-version-time", "1h")
	st := tc.stateNow()
	if len(st.RecallVersions) != 2 || st.RecallVersions[1].Commit != head || len(st.RecallVersions[1].Unproven) != 0 {
		t.Fatalf("the campaign keeps the versions %+v, want the test's files at the raise's commit %s after the first; it ended with %v and printed:\n%s", st.RecallVersions, head, err, &tc.out)
	}
	v := st.RecallVersions[1]
	binary := filepath.Join(tc.state, "inputs", "recall-"+head+"-"+v.Hash[:12]+"-arm64.test")
	for _, cp := range st.Dumps[1].Copies {
		a := cp.Recall.Attempts[0]
		if args := tc.cluster.jobs[a.Job].args; a.Version != v.Hash || argAfter(args, "--check-binary") != binary || argAfter(args, "--deadline") != "5400s" ||
			!slices.Contains(checkArgs(args, "--check-arg"), "-test.timeout=3600s") {
			t.Errorf("dump 2's copy %s's check ran %s (%q) bounded at %q, want the raise's version %s built as %s, bounded at its hour and 30 minutes", cp.Key, a.Version,
				argAfter(args, "--check-binary"), argAfter(args, "--deadline"), v.Hash, binary)
		}
	}
	if err != nil || st.Outcome == nil || st.Outcome.Named == "" {
		t.Errorf("the campaign at the raise ended with %v and the outcome %+v, want a named shape; it printed:\n%s", err, st.Outcome, &tc.out)
	}
}

// The dry run's recall part alone (-dry-run -recall-only) makes the prepared copy only, marked and
// frozen, runs its check on that copy's own instance with every input, the one given directly among
// them, and no run; it fetches no catalog and posts no estimate. Its dry-run-check.json, the record
// -resume -recall-version-dry-run takes, is written whether or not the check passed.
func TestCampaignDryRunsTheRecallPartAlone(t *testing.T) {
	recallOnly := func(outcomes map[string][]string) (*testCampaign, error) {
		tc := newTestCampaign(t, outcomes)
		tc.start = append(testDryRunStart(tc.start), "-recall-only", "-recall-value", "window_rows=500")
		return tc, tc.run(tc.start...)
	}
	tc, err := recallOnly(nil)
	if err != nil {
		t.Fatalf("the recall part's dry run ended with %v; it printed:\n%s", err, &tc.out)
	}
	st := tc.stateNow()
	var roles []string
	for _, j := range st.Jobs {
		roles = append(roles, j.Role)
	}
	proof, perr := readRecallOnlyProof(filepath.Join(tc.state, campaignDryRunCheckFile))
	cp := st.Dumps[0].Copies[0]
	switch {
	case !slices.Equal(roles, []string{campaignRolePrepare, campaignRoleRecall}) || len(st.Dumps[0].Copies) != 1:
		t.Errorf("the recall part's dry run made %v of the copies %+v, want the prepared copy and its check alone", roles, st.Dumps[0].Copies)
	case cp.Recall.Attempts[0].Host != cp.Job || cp.Recall.Attempts[0].Instance != cp.Instance:
		t.Errorf("the copy's check ran on %+v, want the copy's own instance %s", cp.Recall.Attempts[0], cp.Instance)
	case perr != nil || proof.Failure != "" || !slices.Contains(proof.Inputs, "window_rows") || !maps.Equal(proof.Version, st.RecallVersions[0].Files):
		t.Errorf("the recall part's record is %+v (%v), want the check version it ran with every input, window_rows among them", proof, perr)
	case tc.tools.catalogs != 0 || st.Estimate != nil:
		t.Errorf("the recall part's dry run fetched %d catalogs and posted the estimate %+v, want neither", tc.tools.catalogs, st.Estimate)
	case !slices.Contains(tc.cluster.jobs[cp.Recall.Attempts[0].Job].args, "--dry-run") || argAfter(tc.cluster.jobs[cp.Recall.Attempts[0].Job].args, "--ready-max") != "":
		t.Errorf("the recall part's check took %q, want --dry-run and no wait for the copy to be ready", tc.cluster.jobs[cp.Recall.Attempts[0].Job].args)
	}
	tc, err = recallOnly(map[string][]string{"recall/prepared": {"recall-none"}})
	proof, perr = readRecallOnlyProof(filepath.Join(tc.state, campaignDryRunCheckFile))
	if err == nil || perr != nil || !strings.Contains(proof.Failure, "the check exited 2") || proof.InputFault != "" {
		t.Errorf("the recall part's dry run whose check exited 2 ended with %v and left the record %+v (%v), want it failed and its failure recorded", err, proof, perr)
	}
	tc, err = recallOnly(map[string][]string{"recall/prepared": {"recall-input-fault"}})
	proof, perr = readRecallOnlyProof(filepath.Join(tc.state, campaignDryRunCheckFile))
	if err == nil || perr != nil || proof.Failure == "" || !strings.Contains(proof.InputFault, "document_cap") {
		t.Errorf("the recall part's dry run whose check refused the documents' cap it was passed ended with %v and left the record %+v (%v), want it failed and the refused input recorded", err, proof, perr)
	}
	st = tc.stateNow()
	routed := false
	for _, line := range strings.Split(tc.out.String(), "\n") {
		if strings.Contains(line, "document_cap") && strings.Contains(line, "architect") {
			routed = true
		}
		if strings.Contains(line, "for the check's owner") && !strings.Contains(line, "not the check's owner") {
			t.Errorf("the recall-only input refusal went to the check's owner: %s", line)
		}
	}
	if !routed {
		t.Errorf("the recall-only refusal of document_cap was not emitted for the architect; it printed:\n%s", &tc.out)
	}
	if st.Outcome != nil || len(st.Stops) != 0 || len(st.FailureStops) != 0 || st.Dumps[0].RecallMissed {
		t.Errorf("the recall-only input refusal left outcome %+v, stops %+v, failure stops %v and a recall miss %t, want no stop counted",
			st.Outcome, st.Stops, st.FailureStops, st.Dumps[0].RecallMissed)
	}
	tc, err = recallOnly(map[string][]string{"recall/prepared": {"recall-setup-stop"}})
	proof, perr = readRecallOnlyProof(filepath.Join(tc.state, campaignDryRunCheckFile))
	if err == nil || perr != nil || proof.Failure != "" || !strings.Contains(proof.SetupStop, "pass_index:") {
		t.Errorf("the recall part's dry run whose check stopped at setup ended with %v and left the record %+v (%v), want no pass, no failure and its setup stop recorded", err, proof, perr)
	}
}

// A raise whose check version takes an input no dry run passed waits for that version's dry run, as
// a named fix with a new input does: no check runs, with no fall back to the version before it, and
// the first run of each copy to end its step 2 goes on and keeps its instance for the check. Once
// the recall part's dry run passed, the check runs there, given the new input.
func TestCampaignHoldsARaisesHostsWhileItsNewInputWaitsForItsDryRun(t *testing.T) {
	tc := newTestCampaign(t, map[string][]string{"recall/prepared": {"recall-miss"}})
	var exit exitStatusError
	if err := tc.run(tc.start...); !errors.As(err, &exit) || exit.status != campaignExitNextDump {
		t.Fatalf("the campaign ended with %v, want the next dump to owe the rest; it printed:\n%s", err, &tc.out)
	}
	const head = "fedcba9876543210"
	tc.tools.depths[head] = 4000
	snapshot := tc.clock.now().Truncate(time.Second)
	err := tc.run("-state", tc.state, "-resume", "-dump-bucket", "example-dumps", "-dump-prefix", "dumps/"+snapshot.Format(time.RFC3339)+"/",
		"-dump-snapshot", snapshot.Format(time.RFC3339), "-server-commit", head, "-base-commit", testBaseCommit, "-dispatch-image", "example.invalid/envoy-next"+testDigest,
		"-recall-value", "window_rows=500")
	st := tc.stateNow()
	v := st.RecallVersions[len(st.RecallVersions)-1]
	if !errors.As(err, &exit) || exit.status != campaignExitWaits || len(st.Dumps) != 2 || !slices.Equal(v.Unproven, []string{"window_rows"}) {
		t.Fatalf("the raise with a new input ended with %v, dumps %d and the version %+v, want it waiting for the version's dry run; it printed:\n%s", err, len(st.Dumps), v, &tc.out)
	}
	hosts := map[string]string{}
	for _, cp := range st.Dumps[1].Copies {
		rc := cp.Recall
		if rc == nil || len(rc.Attempts) != 0 || rc.WaitHost == "" || rc.HostLost != "" ||
			slices.ContainsFunc(st.Jobs, func(j *campaignJob) bool { return j.Role == campaignRoleDelete && j.Host == rc.WaitHost }) {
			t.Fatalf("dump 2's copy %s's check is %+v, want no attempt, a run keeping its instance for it, and its runs not moved", cp.Key, rc)
		}
		hosts[cp.Key] = rc.WaitHost
	}
	err = tc.run("-state", tc.state, "-resume", "-recall-version-dry-run", testRecallOnlyProof(t, v, "", ""))
	st = tc.stateNow()
	for _, cp := range st.Dumps[1].Copies {
		rc := cp.Recall
		if len(rc.Attempts) != 1 || rc.Attempts[0].Host != hosts[cp.Key] || rc.Attempts[0].Version != v.Hash ||
			!slices.Contains(checkArgs(tc.cluster.jobs[rc.Attempts[0].Job].args, "--check-arg"), "window_rows=500") || rc.Passed == nil || !*rc.Passed {
			t.Errorf("dump 2's copy %s's check after the dry run is %+v, want one attempt at %s on its kept host %s, given window_rows=500, passed", cp.Key, rc, v.Hash, hosts[cp.Key])
		}
	}
	if err != nil || st.Outcome == nil || st.Outcome.Named == "" {
		t.Errorf("the campaign after the version's dry run ended with %v and the outcome %+v, want a named shape; it printed:\n%s", err, st.Outcome, &tc.out)
	}
}
