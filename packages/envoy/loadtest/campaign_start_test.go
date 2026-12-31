package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

// refusesStart runs the start and wants it to end with an error that names each of the words, before
// the campaign makes its records, a state or a Job.
func refusesStart(t *testing.T, tc *testCampaign, args []string, words ...string) {
	t.Helper()
	err := tc.run(args...)
	if err == nil {
		t.Errorf("the start was taken, want a refusal that names %q", words)
		return
	}
	for _, word := range words {
		if !strings.Contains(err.Error(), word) {
			t.Errorf("the start ended with %v, want a refusal that names %q", err, word)
		}
	}
	if _, err := os.Stat(filepath.Join(tc.state, campaignStateFile)); len(tc.cluster.creates) != 0 || tc.records.made || !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the refused start made the Jobs %v, its records %t and a state (%v)", tc.cluster.creates, tc.records.made, err)
	}
}

func TestCampaignTakesItsNameAtItsStartAndASecondStartMakesNothing(t *testing.T) {
	t.Parallel()
	tc := newTestCampaign(t, nil)
	start := append(tc.start, "-campaign", "c9502")
	tc.cluster.crashAt = 2
	if err := tc.run(start...); !errors.Is(err, errFakeCampaignCrash) {
		t.Fatalf("the first start ended with %v, want the pod's loss; it printed:\n%s", err, &tc.out)
	}
	if st := tc.stateNow(); st.ID != "c9502" || tc.records.owner.Campaign != "c9502" || !strings.HasPrefix(tc.cluster.creates[0], "c9502-d1-c1") {
		t.Fatalf("the campaign is %s, its records %s and its first Job %s, want each named by c9502", st.ID, tc.records.owner.Campaign, tc.cluster.creates[0])
	}
	if err := os.Rename(tc.state, tc.state+"-lost"); err != nil {
		t.Fatal(err)
	}
	made := slices.Clone(tc.cluster.creates)
	err := tc.run(start...)
	if err == nil || !strings.Contains(err.Error(), "makes no Job") || !strings.Contains(err.Error(), "c9502-records") ||
		!strings.Contains(err.Error(), campaignResumeCommand(tc.state, "example-namespace", "c9502")) {
		t.Errorf("the second start ended with %v, want it to say that it makes no Job, to name the claim and to give the command that takes the campaign up", err)
	}
	if !slices.Equal(tc.cluster.creates, made) {
		t.Errorf("the second start made the Jobs %v beside %v", tc.cluster.creates, made)
	}
	if _, err := os.Stat(filepath.Join(tc.state, campaignStateFile)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the second start left a state (%v)", err)
	}
	for _, name := range []string{"example", "9502", "c950", "c95022", "c950g", "C9502", ""} {
		tc := newTestCampaign(t, nil)
		refusesStart(t, tc, append(tc.start, "-campaign", name), "-campaign")
	}
}

type viewedTools struct {
	*fakeCampaignTools
	calls [][]string
}

func (v *viewedTools) Loadgen(ctx context.Context, args []string) (int, error) {
	if args[0] == "judge" || args[0] == "search-times" {
		v.calls = append(v.calls, slices.Clone(args))
	}
	return v.fakeCampaignTools.Loadgen(ctx, args)
}

func TestCampaignReadsItsJobsLogsThroughItsViewAndNumbersEachRun(t *testing.T) {
	t.Parallel()
	tc := newTestCampaign(t, nil)
	tools := &viewedTools{fakeCampaignTools: tc.tools}
	tc.cluster.crashAt = 6
	if err := tc.runOn(tc.cluster, tools, tc.start...); !errors.Is(err, errFakeCampaignCrash) {
		t.Fatalf("the campaign ended with %v, want the pod's loss; it printed:\n%s", err, &tc.out)
	}
	tc.cluster.crashAt = 0
	if err := tc.runOn(tc.cluster, tools, "-state", tc.state, "-resume"); err != nil {
		t.Fatalf("the resumed campaign ended with %v; it printed:\n%s", err, &tc.out)
	}
	read := map[string]bool{}
	for _, args := range tools.calls {
		read[args[0]] = true
		if argAfter(args, "-view") != testLogView || argAfter(args, "-project") != "example-project" {
			t.Errorf("%s ran as %v, want -project and -view %s", args[0], args, testLogView)
		}
	}
	if !read["judge"] || !read["search-times"] {
		t.Errorf("the campaign ran %v alone, want judge and search-times", read)
	}
	fetch := kubeCampaignCluster{cfg: tc.stateNow().Config}.fetchArgs("example-run", testCampaignSnapshot, testCampaignSnapshot.Add(time.Hour), "example-dir")
	if argAfter(fetch, "-view") != testLogView || argAfter(fetch, "-project") != "example-project" || argAfter(fetch, "-job") != "example-run" {
		t.Errorf("a Job's files are fetched with %v, want its project, its name and -view %s", fetch, testLogView)
	}
	number := regexp.MustCompile(`^i0002-[0-9]{1,6}$`)
	held := map[string]string{}
	counted := 0
	for _, j := range tc.stateNow().Jobs {
		made := tc.cluster.jobs[j.Name]
		if made != nil && made.logRun != j.LogRun {
			t.Errorf("the %s Job %s was made with the number %q, and the state records %q", j.Role, j.Name, made.logRun, j.LogRun)
		}
		if !slices.Contains([]string{campaignRolePrepare, campaignRoleDerive, campaignRoleShape}, j.Role) {
			if j.LogRun != "" {
				t.Errorf("the %s Job %s has the number %q", j.Role, j.Name, j.LogRun)
			}
			continue
		}
		counted++
		if other, twice := held[j.LogRun]; twice || !number.MatchString(j.LogRun) {
			t.Errorf("the %s Job %s has the number %q, want one of the form %s that no other Job has (%s)", j.Role, j.Name, j.LogRun, number, other)
		}
		held[j.LogRun] = j.Name
	}
	if counted < 6 {
		t.Errorf("the campaign numbered %d Jobs, want each copy and run", counted)
	}
}

func TestCampaignRefusesAStartWithNoViewOrNoNumber(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name  string
		start func(args []string) []string
		words []string
	}{
		{"no view", func(a []string) []string { return dropFlags(a, "-log-view") }, []string{"-log-view", "required"}},
		{"a view that is no view's name", func(a []string) []string { return append(a, "-log-view", "example-view") }, []string{"-log-view", "example-view"}},
		{"a bucket's name", func(a []string) []string {
			return append(a, "-log-view", strings.TrimSuffix(testLogView, "/views/example-view"))
		}, []string{"-log-view"}},
		{"no issue", func(a []string) []string { return dropFlags(a, "-issue") }, []string{"-issue", "required"}},
		{"an issue of no key", func(a []string) []string { return append(a, "-issue", "EXAMPLE") }, []string{"-issue", "EXAMPLE"}},
		{"an issue over four digits", func(a []string) []string { return append(a, "-issue", "EXAMPLE-10000") }, []string{"-issue", "EXAMPLE-10000"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			tc := newTestCampaign(t, nil)
			refusesStart(t, tc, test.start(tc.start), test.words...)
		})
	}
}

func testFolderText(t *testing.T, dir string) string {
	t.Helper()
	var out strings.Builder
	if err := filepath.WalkDir(dir, func(path string, e os.DirEntry, err error) error {
		if err != nil || e.IsDir() {
			return err
		}
		b, err := os.ReadFile(path)
		fmt.Fprintf(&out, "%s %s\n", path, sha256Hex(b))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return out.String()
}

func (tc *testCampaign) runWithItsOwnStage(args ...string) error {
	tc.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), testCampaignBound)
	defer cancel()
	tc.read = publicProjects{}
	tc.readPublic()
	return campaignCommand(ctx, args, campaignDeps{out: &tc.out, tools: tc.tools, now: tc.clock.now, sleep: tc.sleep,
		kube: func(campaignConfig) campaignCluster { return tc.cluster }, records: tc.recordsStore, monitoring: tc.monitoring.url, storage: tc.store.url, tokens: cloudsqlTestTokens})
}

func testStageFolder(t *testing.T, start []string) (dir, stage string) {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	command := argAfter(start, "-recall-command")
	content, files, err := preparedRecallFiles(command, checkArgs(start, "-recall-input"))
	if err != nil {
		t.Fatal(err)
	}
	stage = filepath.Join(dir, testFullServerCommit+"-"+recallVersionHash(files)+"-amd64")
	built, _ := testPreparedRecallExecutable(&campaignRecallVersion{ContentVersion: content, Files: files}, testFullServerCommit, testBaseCommit, stage)
	for name, data := range built {
		writeRecallRetention(t, filepath.Join(stage, strings.TrimPrefix(name, "executable/")), data, 0o600)
	}
	for _, name := range []string{"meaning_recall_check_test.go", "meaning_recall_contract_test.go"} {
		writeRecallRetention(t, filepath.Join(stage, "packages/envoy/internal/dispatch/api", name), []byte("package api\n"), 0o600)
	}
	return dir, stage
}

func TestCampaignTakesTheFinishedRecallCheckFromAFolder(t *testing.T) {
	t.Parallel()
	tc := newTestCampaign(t, nil)
	start := dropFlags(testDryRunStart(tc.start), "-recall-build-lock")
	dir, stage := testStageFolder(t, start)
	before := testFolderText(t, dir)
	tc.cluster.loseAt = func(j *campaignJob, before bool) bool { return j.Role == campaignRolePrepare && before }
	if err := tc.runWithItsOwnStage(append(start, "-recall-stages", dir)...); !errors.Is(err, errFakeCampaignCrash) {
		t.Fatalf("the start ended with %v, want the pod lost before the first copy; it printed:\n%s", err, &tc.out)
	}
	tc.losePod()
	if err := os.Rename(dir, dir+"-away"); err != nil {
		t.Fatal(err)
	}
	if err := tc.runWithItsOwnStage(tc.resume()...); err == nil || !strings.Contains(err.Error(), "-recall-stages "+dir) || len(tc.cluster.creates) != 0 {
		t.Errorf("taken up with no folder of the check the campaign ended with %v and made %v, want -recall-stages named and no Job", err, tc.cluster.creates)
	}
	if err := os.Rename(dir+"-away", dir); err != nil {
		t.Fatal(err)
	}
	if err := tc.runWithItsOwnStage(tc.resume()...); err != nil {
		t.Fatalf("taken up with the folder the campaign ended with %v; it printed:\n%s", err, &tc.out)
	}
	checks := 0
	for _, name := range tc.cluster.creates {
		if j := tc.cluster.jobs[name]; j.role == campaignRoleRecall {
			checks++
			if got := argAfter(j.args, "--check-stage"); got != stage {
				t.Errorf("the check %s runs the stage %s, want %s", name, got, stage)
			}
		}
	}
	if checks == 0 {
		t.Error("the campaign ran no check")
	}
	if after := testFolderText(t, dir); after != before {
		t.Errorf("the folder holds\n%s\nafter the campaign, and held\n%s", after, before)
	}
	if _, err := os.Stat(filepath.Join(tc.state, "recall-stages")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the state holds a folder of the check too (%v)", err)
	}
}

func TestCampaignRefusesAFolderWithoutItsFinishedRecallCheck(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(t *testing.T, stage string){
		"built for another base": func(t *testing.T, stage string) {
			writeRecallRetention(t, filepath.Join(stage, "recall-main.txt"), []byte(testOlderMainCommit+"\n"), 0o600)
		},
		"a changed executable": func(t *testing.T, stage string) {
			writeRecallRetention(t, filepath.Join(stage, "meaning-recall.test"), []byte("another executable\n"), 0o600)
		},
		"no build of the server commit": func(t *testing.T, stage string) {
			if err := os.Rename(stage, strings.Replace(stage, testFullServerCommit, testOlderMainCommit, 1)); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			tc := newTestCampaign(t, nil)
			start := dropFlags(testDryRunStart(tc.start), "-recall-build-lock")
			dir, stage := testStageFolder(t, start)
			change(t, stage)
			before := testFolderText(t, dir)
			if err := tc.runWithItsOwnStage(append(start, "-recall-stages", dir)...); err == nil || !strings.Contains(err.Error(), "-recall-stages") || !strings.Contains(err.Error(), stage) || len(tc.cluster.creates) != 0 {
				t.Errorf("the campaign ended with %v and made %v, want the folder and the stage %s named and no Job", err, tc.cluster.creates, stage)
			}
			if after := testFolderText(t, dir); after != before {
				t.Errorf("the campaign changed the folder from\n%s\nto\n%s", before, after)
			}
		})
	}
	tc := newTestCampaign(t, nil)
	dir, _ := testStageFolder(t, tc.start)
	refusesStart(t, tc, append(tc.start, "-recall-stages", dir), "-recall-stages", "-recall-build-lock")
	under := newTestCampaign(t, nil)
	refusesStart(t, under, append(dropFlags(under.start, "-recall-build-lock"), "-recall-stages", filepath.Join(under.state, "stages")), "-recall-stages", "-state")
}
