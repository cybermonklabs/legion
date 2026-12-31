package main

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

const testLogView = "projects/example-project/locations/global/buckets/example-bucket/views/example-view"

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
	start := append(tc.start, "-campaign", "example-1")
	tc.cluster.crashAt = 2
	if err := tc.run(start...); !errors.Is(err, errFakeCampaignCrash) {
		t.Fatalf("the first start ended with %v, want the pod's loss; it printed:\n%s", err, &tc.out)
	}
	if st := tc.stateNow(); st.ID != "example-1" || tc.records.owner.Campaign != "example-1" || !strings.HasPrefix(tc.cluster.creates[0], "example-1-d1-c1") {
		t.Fatalf("the campaign is %s, its records %s and its first Job %s, want each named by example-1", st.ID, tc.records.owner.Campaign, tc.cluster.creates[0])
	}
	if err := os.Rename(tc.state, tc.state+"-lost"); err != nil {
		t.Fatal(err)
	}
	made := slices.Clone(tc.cluster.creates)
	err := tc.run(start...)
	if !errors.Is(err, errCampaignRecordsExist) || !strings.Contains(err.Error(), "makes no Job") || !strings.Contains(err.Error(), "example-1-records") ||
		!strings.Contains(err.Error(), campaignResumeCommand(tc.state, "example-namespace", "example-1")) {
		t.Errorf("the second start ended with %v, want it to say that it makes no Job, to name the claim and to give the command that takes the campaign up", err)
	}
	if !slices.Equal(tc.cluster.creates, made) {
		t.Errorf("the second start made the Jobs %v beside %v", tc.cluster.creates, made)
	}
	if _, err := os.Stat(filepath.Join(tc.state, campaignStateFile)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the second start left a state (%v)", err)
	}
	for _, name := range []string{"Example", "1a", "a_b", "a-", "a2345678901234567", ""} {
		tc := newTestCampaign(t, nil)
		refusesStart(t, tc, append(tc.start, "-campaign", name), "-campaign")
	}
}

func TestCampaignsLongestNameKeepsEachJobsNameWithinARunsLength(t *testing.T) {
	t.Parallel()
	tc := newTestCampaign(t, map[string][]string{"recall/prepared": {"recall-no_proof"}})
	const name = "a234567890123456"
	_ = tc.run(append(tc.start, "-campaign", name)...)
	runName := regexp.MustCompile(`^` + name + `-[-a-z0-9]{0,12}[a-z0-9]$`)
	roles := map[string]bool{}
	for _, job := range tc.cluster.creates {
		roles[tc.cluster.jobs[job].role] = true
		if !runName.MatchString(job) {
			t.Errorf("the Job %s of the campaign %s is no run's name of at most 30 characters", job, name)
		}
	}
	if !roles[campaignRolePrepare] || !roles[campaignRoleDerive] || !roles[campaignRoleShape] || !roles[campaignRoleRecall] {
		t.Errorf("the campaign made Jobs of the roles %v alone; it printed:\n%s", roles, &tc.out)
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
	if err := tc.runOn(tc.cluster, tools, append(tc.start, "-log-view", testLogView)...); !errors.Is(err, errFakeCampaignCrash) {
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
		{"an issue over four digits", func(a []string) []string { return append(a, "-issue", "EXAMPLE-10000") }, []string{"-issue", "EXAMPLE-10000"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			tc := newTestCampaign(t, nil)
			refusesStart(t, tc, test.start(append(tc.start, "-log-view", testLogView)), test.words...)
		})
	}
}

func testSeedFolder(t *testing.T) string {
	t.Helper()
	seed, dir := writeRestoreTestSeedParts(t, []byte("a seed's dump")), t.TempDir()
	for i, name := range seed.names {
		if err := os.WriteFile(filepath.Join(dir, name), seed.parts[i], 0o444); err != nil {
			t.Fatal(err)
		}
	}
	return dir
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

func TestCampaignTakesTheSeedsPartsFromAFolder(t *testing.T) {
	t.Parallel()
	tc := newTestCampaign(t, nil)
	_, start := testSeedStart(t, tc)
	parts := testSeedFolder(t)
	before := testFolderText(t, parts)
	tc.cluster.loseAt = func(j *campaignJob, before bool) bool { return j.Role == campaignRolePrepare && before }
	if err := tc.run(append(start, "-seed-parts", parts)...); !errors.Is(err, errFakeCampaignCrash) {
		t.Fatalf("the start ended with %v, want the pod lost before the first copy; it printed:\n%s", err, &tc.out)
	}
	tc.losePod()
	if err := os.Rename(parts, parts+"-away"); err != nil {
		t.Fatal(err)
	}
	if err := tc.run(tc.resume()...); err == nil || !strings.Contains(err.Error(), "-seed-parts "+parts) || len(tc.cluster.creates) != 0 {
		t.Errorf("taken up with no folder of parts the campaign ended with %v and made %v, want -seed-parts named and no Job", err, tc.cluster.creates)
	}
	if err := os.Rename(parts+"-away", parts); err != nil {
		t.Fatal(err)
	}
	part := filepath.Join(parts, "linux-replay-seed-0114.dump.part01")
	good, err := os.ReadFile(part)
	if err != nil {
		t.Fatal(err)
	}
	change := func(b []byte) {
		t.Helper()
		if err := errors.Join(os.Remove(part), os.WriteFile(part, b, 0o444)); err != nil {
			t.Fatal(err)
		}
	}
	change([]byte("a wrong part"))
	if err := tc.run(tc.resume()...); err == nil || !strings.Contains(err.Error(), filepath.Base(part)) || len(tc.cluster.creates) != 0 {
		t.Errorf("taken up with a wrong part the campaign ended with %v and made %v, want the part named and no Job", err, tc.cluster.creates)
	}
	change(good)
	if err := tc.run(tc.resume()...); err != nil {
		t.Fatalf("taken up with the folder the campaign ended with %v; it printed:\n%s", err, &tc.out)
	}
	if len(tc.tools.seedFetches) != 0 {
		t.Errorf("the campaign fetched the seed's parts %+v beside the folder", tc.tools.seedFetches)
	}
	if len(tc.tools.carryDirs) == 0 || slices.ContainsFunc(tc.tools.carryDirs, func(dir string) bool { return dir != parts }) {
		t.Errorf("the seed's carriers read %q, want %s", tc.tools.carryDirs, parts)
	}
	if after := testFolderText(t, parts); after != before {
		t.Errorf("the folder holds\n%s\nafter the campaign, and held\n%s", after, before)
	}
	if _, err := os.Stat(filepath.Join(tc.state, campaignSeedDir)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the state holds a folder of parts too (%v)", err)
	}
}

func TestCampaignRefusesAFolderOfPartsThatIsNotTheSeed(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name   string
		change func(t *testing.T, tc *testCampaign, dir string) string
		words  []string
	}{
		{"a part missing", func(t *testing.T, _ *testCampaign, dir string) string {
			if err := os.Remove(filepath.Join(dir, "linux-replay-seed-0114.dump.part02")); err != nil {
				t.Fatal(err)
			}
			return dir
		}, []string{"-seed-parts", "part02"}},
		{"a part cut short", func(t *testing.T, _ *testCampaign, dir string) string {
			if err := os.WriteFile(filepath.Join(dir, "cut"), nil, 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.Rename(filepath.Join(dir, "cut"), filepath.Join(dir, "linux-replay-seed-0114.dump.part00")); err != nil {
				t.Fatal(err)
			}
			return dir
		}, []string{"-seed-parts", "part00", "0 bytes"}},
		{"no folder", func(_ *testing.T, _ *testCampaign, dir string) string { return dir + "-none" }, []string{"-seed-parts"}},
		{"a folder under the state", func(_ *testing.T, tc *testCampaign, _ string) string { return filepath.Join(tc.state, "seed-parts") }, []string{"-seed-parts", "-state"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			tc := newTestCampaign(t, nil)
			_, start := testSeedStart(t, tc)
			refusesStart(t, tc, append(start, "-seed-parts", test.change(t, tc, testSeedFolder(t))), test.words...)
		})
	}
	tc := newTestCampaign(t, nil)
	refusesStart(t, tc, append(tc.start, "-seed-parts", testSeedFolder(t)), "-seed-parts", "-seed-manifest")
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

func TestCampaignRecordsThatExistAreNamedSoByTheirClaim(t *testing.T) {
	k, dir := fakeRecordsKubectl(t)
	owner := campaignRecordsOwner{Campaign: k.campaign, Issue: "EXAMPLE-2", StateDir: "/example/state", Image: "example.invalid/loadtest" + testDigest}
	if err := k.Make(t.Context(), owner); err != nil {
		t.Fatal(err)
	}
	if err := k.Make(t.Context(), owner); !errors.Is(err, errCampaignRecordsExist) {
		t.Errorf("a second make of the records in %s ended with %v, want %v", dir, err, errCampaignRecordsExist)
	}
	k.campaign = "Not_A_Name"
	if err := k.Make(t.Context(), owner); err == nil || errors.Is(err, errCampaignRecordsExist) {
		t.Errorf("the records of no name ended with %v, want another refusal than %v", err, errCampaignRecordsExist)
	}
}

var _ = maps.Keys[map[string]int]
