package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	testLaunchAttempt = "example-d1-c1-rc1"
	testLaunchHost    = "example-d1-c1"
	testLaunchClaim   = testLaunchAttempt + "-evidence"
)

type recallLaunchFixture struct {
	t     *testing.T
	root  string
	stage string
	seed  *campaignDump
	dump  *campaignDump
}

func newRecallLaunchFixture(t *testing.T) *recallLaunchFixture {
	t.Helper()
	f := &recallLaunchFixture{t: t, root: t.TempDir(), seed: &campaignDump{Index: 1, SeedManifest: "/example/seed.json"}, dump: &campaignDump{Index: 2}}
	f.stage = filepath.Join(f.root, "stage")
	bin := filepath.Join(f.root, "bin")
	testRecallWrite(t, filepath.Join(bin, "kubectl"), []byte(`#!/usr/bin/env bash
printf '%s\n' "$*" >>"$LAUNCH_ROOT/kubectl.log"
case " $* " in
  *" get resourcequota "*) echo '{"items":[]}' ;;
  *" get pvc -l "*) echo '{"items":[]}' ;;
  *" get pvc "*) [ ! -e "$LAUNCH_ROOT/claim" ] || echo persistentvolumeclaim/example ;;
  *" get job "*)
    [ -e "$LAUNCH_ROOT/job" ] || { echo 'Error from server (NotFound): jobs.batch not found' >&2; exit 1; }
    cat "$LAUNCH_ROOT/job" ;;
  *) exit 2 ;;
esac
`), 0o700)
	testRecallWrite(t, filepath.Join(f.root, "cluster.sh"), []byte(`#!/usr/bin/env bash
printf '%s\n' "$*" >>"$LAUNCH_ROOT/cluster.log"
printf '%s|%s|%s\n' "$LOADTEST_RUN_NAME" "$LOADTEST_CLUSTER_ROOT" "$LOADTEST_CLUSTER_LOADGEN" >>"$LAUNCH_ROOT/cluster.env"
if [[ " $* " == *" --contract "* ]]; then
  [ ! -e "$LAUNCH_ROOT/contract-fails" ] || { echo 'recall: the non-database contract did not pass' >&2; exit 1; }
  exit 0
fi
if [ -e "$LAUNCH_ROOT/refuses" ]; then
  echo 'recall: the staged binary differs' >&2
  exit 1
fi
if [ -e "$LAUNCH_ROOT/hangs" ]; then
  trap 'touch "$LAUNCH_ROOT/stopped"; exit 143' TERM
  until [ -e "$LAUNCH_ROOT/finish" ]; do sleep 0.05; done
  exit 0
fi
touch "$LAUNCH_ROOT/claim" "$LAUNCH_ROOT/started"
until [ -e "$LAUNCH_ROOT/finish" ]; do sleep 0.05; done
[ -e "$LAUNCH_ROOT/dies" ] && exit 1
dir=$LOADTEST_CLUSTER_ROOT/recall/$LOADTEST_RUN_NAME
mkdir -p "$dir"
echo '{"outcome":"no_result"}' >"$dir/recall.json"
: >"$dir/recall.log"
`), 0o700)
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	t.Setenv("LAUNCH_ROOT", f.root)
	t.Cleanup(f.end)
	return f
}

// end lets the launcher that the test left running finish, and returns once it has written its last file under the root.
func (f *recallLaunchFixture) end() {
	f.t.Helper()
	f.mark("finish")
	k := kubeCampaignCluster{dir: filepath.Join(f.root, "state")}
	testwait.UntilPolling(f.t, testwait.Poll, "the launcher that the test left running to end", func() (bool, bool) {
		runs, err := k.recallLauncherRuns(testLaunchAttempt)
		if err != nil {
			f.t.Fatal(err)
		}
		return runs, !runs
	})
}

func (f *recallLaunchFixture) mark(name string) {
	f.t.Helper()
	if err := os.WriteFile(filepath.Join(f.root, name), nil, 0o600); err != nil {
		f.t.Error(err)
	}
}

func (f *recallLaunchFixture) read(name string) string {
	b, _ := os.ReadFile(filepath.Join(f.root, name))
	return string(b)
}

func (f *recallLaunchFixture) job() *campaignJob {
	return &campaignJob{Name: testLaunchAttempt, Role: campaignRoleRecall, State: jobCreating, Host: testLaunchHost, Dir: filepath.Join(f.root, "runs", testLaunchAttempt),
		Args: []string{campaignRoleRecall, "--namespace", "example", "--check-stage", f.stage, "--check-claim", testLaunchClaim, "--check-claim-bytes", "1024",
			"--check-commit", testFullServerCommit, "--check-file-version", "example-version", "--check-binary-sha", "example-binary", "--deadline", "7200s"}}
}

func (f *recallLaunchFixture) campaign(dryRun bool, dumps ...*campaignDump) *campaign {
	cfg := campaignConfig{Namespace: "example", ClusterSh: filepath.Join(f.root, "cluster.sh"), Image: "example.invalid/loadtest" + testDigest,
		HarnessLoadgen: filepath.Join(f.root, "loadgen"), RecallCommand: "meaning-recall-check.sh", RecallLauncher: true, RecallGOARCH: "amd64",
		ServerCommit: testFullServerCommit, DryRun: dryRun}
	state := filepath.Join(f.root, "state")
	if err := os.MkdirAll(state, 0o700); err != nil {
		f.t.Fatal(err)
	}
	version := &campaignRecallVersion{Hash: "example-version", Command: "meaning-recall-check.sh", ContentVersion: "example-content"}
	return &campaign{dir: state, records: testRecordsOf(f.t, state, "example"), kube: kubeCampaignCluster{cfg: cfg, dir: state}, out: &bytes.Buffer{}, now: time.Now,
		st: &campaignState{Config: cfg, Dumps: dumps, RecallVersions: []*campaignRecallVersion{version},
			Jobs: []*campaignJob{{Name: testLaunchHost, Role: campaignRolePrepare, State: jobSucceeded, Args: []string{campaignRolePrepare, "--delete-after", stampUTC(time.Now().Add(30 * time.Hour))}}}},
		prepareRecall: func(context.Context, string, *campaignRecallVersion) (string, string, error) {
			return f.stage, "example-binary", nil
		}}
}

func TestCampaignRunsTheRecallCheckOnRealInstancesOnlyInADryRunOfTheSeed(t *testing.T) {
	for _, tc := range []struct {
		name    string
		dryRun  bool
		dumps   func(f *recallLaunchFixture) []*campaignDump
		allowed bool
	}{
		{name: "a dry run of the seed", dryRun: true, dumps: func(f *recallLaunchFixture) []*campaignDump { return []*campaignDump{f.seed} }, allowed: true},
		{name: "a counted campaign", dumps: func(f *recallLaunchFixture) []*campaignDump { return []*campaignDump{f.dump} }},
		{name: "a counted campaign of the seed", dumps: func(f *recallLaunchFixture) []*campaignDump { return []*campaignDump{f.seed} }},
		{name: "a dry run of a production dump", dryRun: true, dumps: func(f *recallLaunchFixture) []*campaignDump { return []*campaignDump{f.dump} }},
		{name: "a dry run of the seed with a later production dump", dryRun: true, dumps: func(f *recallLaunchFixture) []*campaignDump { return []*campaignDump{f.seed, f.dump} }},
		{name: "a dry run with no dump recorded", dryRun: true, dumps: func(*recallLaunchFixture) []*campaignDump { return nil }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newRecallLaunchFixture(t)
			c := f.campaign(tc.dryRun, tc.dumps(f)...)
			j := f.job()
			c.st.Jobs = append(c.st.Jobs, j)
			proved, created := c.provePreparedRecall(t.Context()), c.create(t.Context(), j)
			if tc.allowed {
				if proved != nil || created != nil || j.State != jobRunning {
					t.Fatalf("the seed's dry run: contract %v, launch %v, state %s", proved, created, j.State)
				}
				return
			}
			if !errors.Is(proved, errRecallCustody) || !errors.Is(created, errRecallCustody) {
				t.Errorf("the contract gave %v and the launch %v, want each held", proved, created)
			}
			if calls := f.read("cluster.log") + f.read("kubectl.log"); calls != "" || j.State != jobCreating {
				t.Errorf("a held campaign left the attempt %s and called %q", j.State, calls)
			}
		})
	}
	f := newRecallLaunchFixture(t)
	if err := (kubeCampaignCluster{cfg: f.campaign(true, f.seed).st.Config, dir: f.root}).Create(t.Context(), testLaunchAttempt, f.job().Args, ""); !errors.Is(err, errRecallCustody) {
		t.Errorf("an adapter that no campaign opened answered %v", err)
	}
}

func TestCampaignFollowsTheRecallLauncherThatRunsInTheIssuePod(t *testing.T) {
	f := newRecallLaunchFixture(t)
	c := f.campaign(true, f.seed)
	j := f.job()
	c.st.Jobs = append(c.st.Jobs, j)
	if err := c.create(t.Context(), j); err != nil {
		t.Fatal(err)
	}
	given := f.read("cluster.log")
	for _, want := range []string{"recall --namespace example --check-stage " + f.stage, "--name " + testLaunchAttempt, "--image example.invalid/loadtest" + testDigest} {
		if !strings.Contains(given, want) {
			t.Errorf("the launcher was given %q, want %q in it", given, want)
		}
	}
	root := filepath.Join(c.dir, "recall-local", testLaunchAttempt, "root")
	if env := f.read("cluster.env"); env != testLaunchAttempt+"|"+root+"|"+filepath.Join(f.root, "loadgen")+"\n" {
		t.Errorf("the launcher's run name, root and loadgen are %q", env)
	}
	resumed := kubeCampaignCluster{cfg: c.st.Config, dir: c.dir}
	resumed.bindRecallJobs(c.st.Jobs)
	for name, k := range map[string]campaignCluster{"the campaign": c.kube, "a resumed campaign": resumed} {
		if s, err := k.Status(t.Context(), testLaunchAttempt); err != nil || s.State != jobRunning {
			t.Errorf("%s reads the running launcher as %+v (%v)", name, s, err)
		}
	}
	f.mark("finish")
	s := testwait.UntilPolling(t, testwait.Poll, "the launcher ends", func() (campaignJobStatus, bool) {
		s, err := resumed.Status(t.Context(), testLaunchAttempt)
		if err != nil {
			t.Fatal(err)
		}
		return s, s.State != jobRunning
	})
	if s.State != jobSucceeded {
		t.Fatalf("the ended launcher reads %+v, want its record followed", s)
	}
	if err := os.MkdirAll(j.Dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := resumed.Fetch(t.Context(), testLaunchAttempt, time.Time{}, time.Time{}, j.Dir); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(j.Dir, campaignRecallFile)); err != nil {
		t.Error(err)
	}
	if n := strings.Count(f.read("cluster.log"), "\n"); n != 1 {
		t.Errorf("cluster.sh ran %d times, want the one launch", n)
	}
}

func TestCampaignLaunchThatMakesNoClaimIsACreateThatFailed(t *testing.T) {
	f := newRecallLaunchFixture(t)
	f.mark("refuses")
	c := f.campaign(true, f.seed)
	j := f.job()
	c.st.Jobs = append(c.st.Jobs, j)
	err := c.create(t.Context(), j)
	if err == nil || !strings.Contains(err.Error(), "the staged binary differs") || j.State != jobCreating {
		t.Fatalf("a launch refused before its claim gave %v and left the attempt %s", err, j.State)
	}
	if err := os.Remove(filepath.Join(f.root, "refuses")); err != nil {
		t.Fatal(err)
	}
	if err := c.create(t.Context(), j); err != nil || j.State != jobRunning {
		t.Fatalf("the same attempt launched again gave %v, state %s", err, j.State)
	}
}

func TestCampaignStopsALauncherThatMakesNoClaimWithinItsBound(t *testing.T) {
	f := newRecallLaunchFixture(t)
	f.mark("hangs")
	k := kubeCampaignCluster{cfg: f.campaign(true, f.seed).st.Config, dir: f.root}
	err := k.launchRecall(t.Context(), testLaunchAttempt, f.job().Args, 300*time.Millisecond)
	if err == nil || !strings.Contains(err.Error(), "made no claim") {
		t.Fatalf("a launcher that makes no claim gave %v", err)
	}
	testwait.UntilPolling(t, testwait.Poll, "the stopped launcher's end", func() (bool, bool) {
		runs, err := k.recallLauncherRuns(testLaunchAttempt)
		if err != nil {
			t.Fatal(err)
		}
		return runs, !runs
	})
	if !fileExists(filepath.Join(f.root, "stopped")) {
		t.Error("the launcher was not sent SIGTERM")
	}
	if s, err := k.recallStatus(t.Context(), testLaunchAttempt, f.job().Args); err != nil || s.State != jobAbsent {
		t.Errorf("an attempt with no launcher, Job or claim reads %+v (%v), want it absent so its create runs again", s, err)
	}
}

func TestCampaignLauncherLostAfterItsClaimLeavesTheAttemptToRecover(t *testing.T) {
	f := newRecallLaunchFixture(t)
	c := f.campaign(true, f.seed)
	j := f.job()
	c.st.Jobs = append(c.st.Jobs, j)
	if err := c.create(t.Context(), j); err != nil {
		t.Fatal(err)
	}
	f.mark("dies")
	f.mark("finish")
	s := testwait.UntilPolling(t, testwait.Poll, "the launcher dies", func() (campaignJobStatus, bool) {
		s, err := c.kube.Status(t.Context(), testLaunchAttempt)
		if err != nil {
			t.Fatal(err)
		}
		return s, s.State != jobRunning
	})
	if s.State != jobFailed || !strings.Contains(s.Reason, "retained claim") {
		t.Errorf("a launcher lost after its claim reads %+v", s)
	}
}

func TestCampaignRebuildsALostRecallStageOnlyAsTheRecordedExecutable(t *testing.T) {
	for _, tc := range []struct {
		name, stage, binary, want string
	}{
		{name: "the same executable", binary: "example-binary"},
		{name: "another executable", binary: "another-binary", want: "differs from the executable"},
		{name: "another stage", stage: "/example/another-stage", binary: "example-binary", want: "differs from the stage"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newRecallLaunchFixture(t)
			c := f.campaign(true, f.seed)
			var built []string
			c.prepareRecall = func(_ context.Context, server string, v *campaignRecallVersion) (string, string, error) {
				built = append(built, server+" "+v.Hash)
				if tc.stage != "" {
					return tc.stage, tc.binary, nil
				}
				return f.stage, tc.binary, nil
			}
			j := f.job()
			c.st.Jobs = append(c.st.Jobs, j)
			err := c.create(t.Context(), j)
			if !slices.Equal(built, []string{testFullServerCommit + " example-version"}) {
				t.Errorf("the launch built %q", built)
			}
			if tc.want == "" {
				if err != nil {
					t.Error(err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) || f.read("cluster.log") != "" {
				t.Errorf("a stage that is not the recorded one gave %v and ran %q", err, f.read("cluster.log"))
			}
		})
	}
}

func TestCampaignRecallContractNamesItsLoadgenAndItsFailure(t *testing.T) {
	f := newRecallLaunchFixture(t)
	c := f.campaign(true, f.seed)
	if err := c.provePreparedRecall(t.Context()); err != nil {
		t.Fatal(err)
	}
	if env := f.read("cluster.env"); !strings.HasSuffix(env, "|"+filepath.Join(f.root, "loadgen")+"\n") || !strings.Contains(env, "|"+c.dir) {
		t.Errorf("the contract's run name, root and loadgen are %q", env)
	}
	f.mark("contract-fails")
	if err := c.provePreparedRecall(t.Context()); err == nil || !strings.Contains(err.Error(), "the non-database contract did not pass") {
		t.Errorf("a failed contract gave %v, want cluster.sh's own words", err)
	}
}

func TestCampaignStartsNoRecallThatItsHostsInstanceCannotOutlive(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	attempt := &campaignJob{Name: "example-rc1", Role: campaignRoleRecall, Host: "example-c1", Args: []string{campaignRoleRecall, "--deadline", "7200s"}}
	for _, tc := range []struct {
		name    string
		deleted time.Time
		starts  bool
	}{
		{"an instance deleted as the attempt's bound ends", now.Add(2 * time.Hour), true},
		{"an instance deleted a minute sooner", now.Add(2*time.Hour - time.Minute), false},
	} {
		c := &campaign{now: func() time.Time { return now }, st: &campaignState{Config: campaignConfig{DryRun: true},
			Jobs: []*campaignJob{{Name: "example-c1", Role: campaignRolePrepare, Args: []string{campaignRolePrepare, "--delete-after", stampUTC(tc.deleted)}}, attempt}}}
		if err := c.recallOutlived(attempt); (err == nil) != tc.starts {
			t.Errorf("%s: the attempt's start ended with %v, want it started %t", tc.name, err, tc.starts)
		}
	}
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}
