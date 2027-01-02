package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

const (
	recordsCanaryLogin = "PRIVATE_CANARY_INSTANCE_LOGIN"
	recordsCanaryDSN   = "PRIVATE_CANARY_SEED_DSN"
)

func (tc *testCampaign) resume(args ...string) []string {
	return append([]string{"-state", tc.state, "-resume", "-namespace", "example-namespace", "-context", testKubeContext, "-campaign", tc.records.owner.Campaign}, args...)
}

func (tc *testCampaign) losePod() {
	tc.t.Helper()
	keep := []string{"cluster.sh", "loadgen", "repository", "seed.dsn"}
	entries, err := os.ReadDir(filepath.Dir(tc.state))
	if err != nil {
		tc.t.Fatal(err)
	}
	for _, e := range entries {
		if !slices.Contains(keep, e.Name()) {
			if err := os.RemoveAll(filepath.Join(filepath.Dir(tc.state), e.Name())); err != nil {
				tc.t.Fatal(err)
			}
		}
	}
	for _, flag := range []string{"-catalog-snapshots", "-recall-command"} {
		dir := argAfter(tc.start, flag)
		if flag == "-recall-command" {
			dir = filepath.Dir(dir)
		}
		if err := os.RemoveAll(dir); err != nil {
			tc.t.Fatal(err)
		}
	}
}

func recordsLossProblems(tc *testCampaign) []string {
	var problems []string
	err := tc.run(tc.resume()...)
	if err != nil {
		problems = append(problems, fmt.Sprintf("the campaign taken up from its records ended with %v", err))
	}
	st, err := readCampaignState(tc.state)
	if err != nil {
		return append(problems, fmt.Sprintf("the restored state: %v", err))
	}
	made := map[string]int{}
	for _, name := range tc.cluster.creates {
		made[name]++
	}
	for _, j := range st.Jobs {
		if want := map[bool]int{true: 0, false: 1}[j.State == jobLate]; made[j.Name] != want {
			problems = append(problems, fmt.Sprintf("the Job %s (%s) was made %d times, not %d", j.Name, j.what(), made[j.Name], want))
		}
		delete(made, j.Name)
	}
	for _, name := range slices.Sorted(maps.Keys(made)) {
		problems = append(problems, fmt.Sprintf("the Job %s was made and the state lost it", name))
	}
	if st.Outcome == nil || st.Outcome.Named != "prod-32" {
		problems = append(problems, fmt.Sprintf("the campaign's outcome is %+v, not prod-32 named", st.Outcome))
	}
	return problems
}

func TestCampaignTakenUpFromItsRecordsAfterALostPodLosesNoRunAndMakesNoneTwice(t *testing.T) {
	t.Parallel()
	for _, role := range []string{campaignRolePrepare, campaignRoleDerive, campaignRoleShape, campaignRoleRecall, campaignRoleDelete} {
		for _, when := range []string{"before its create", "after its create"} {
			t.Run("a "+role+" Job lost "+when, func(t *testing.T) {
				t.Parallel()
				tc := newTestCampaign(t, nil)
				tc.cluster.loseAt = func(j *campaignJob, before bool) bool {
					return j.Role == role && before == (when == "before its create")
				}
				if err := tc.run(tc.start...); !errors.Is(err, errFakeCampaignCrash) {
					t.Fatalf("the first run ended with %v, want the pod lost; it printed:\n%s", err, &tc.out)
				}
				tc.losePod()
				for _, problem := range recordsLossProblems(tc) {
					t.Errorf("%s; it printed:\n%s", problem, &tc.out)
				}
			})
		}
	}
}

type stoppedPlanTools struct {
	*fakeCampaignTools
	stopAt  string
	stopped bool
}

func (s *stoppedPlanTools) Loadgen(ctx context.Context, args []string) (int, error) {
	if args[0] == "campaign-plan" && !s.stopped && s.stopAt != "" && filepath.Base(argAfter(args, "-out")) == s.stopAt {
		s.stopped = true
		return 0, errFakeCampaignCrash
	}
	return s.fakeCampaignTools.Loadgen(ctx, args)
}

// The run that goes alone is the campaign's first money on a run, and nobody is asked again before it is
// made. So a campaign that loses its pod at any moment of that wave, and is taken up, makes the run once
// with every step it was planned with, neither none nor a second.
func TestCampaignLostInTheWaveOfTheRunThatGoesAloneMakesItOnce(t *testing.T) {
	t.Parallel()
	start := func(tc *testCampaign) []string { return append(slices.Clone(tc.start), "-first-alone", "prod-32") }
	made := func(tc *testCampaign) (names []string, args []string) {
		for _, name := range tc.cluster.creates {
			if j := tc.cluster.jobs[name]; j.role == campaignRoleShape {
				names, args = append(names, name), j.args
			}
		}
		return names, args
	}
	whole := newTestCampaign(t, nil)
	var exit exitStatusError
	if err := whole.run(start(whole)...); !errors.As(err, &exit) || exit.status != campaignExitWaits {
		t.Fatalf("the campaign that lost nothing ended with %v, want its wait for -first-passed; it printed:\n%s", err, &whole.out)
	}
	_, planned := made(whole)
	if argAfter(planned, "--headroom") == "" {
		t.Fatalf("the run that goes alone was planned with no headroom step, so its loss would not show: %v", planned)
	}
	for _, c := range []struct {
		name   string
		stopAt string
		loseAt func(j *campaignJob, before bool) bool
	}{
		{name: "before the dump's plan is kept", stopAt: "plan.json"},
		{name: "between the dump's plan and the wave", stopAt: "plan-wave-1.json"},
		{name: "before the run's Job is made", loseAt: func(j *campaignJob, before bool) bool { return j.Role == campaignRoleShape && before }},
		{name: "after the run's Job is made, before the state says so", loseAt: func(j *campaignJob, before bool) bool { return j.Role == campaignRoleShape && !before }},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			tc := newTestCampaign(t, nil)
			tc.cluster.loseAt = c.loseAt
			tools := &stoppedPlanTools{fakeCampaignTools: tc.tools, stopAt: c.stopAt}
			if err := tc.runOn(tc.cluster, tools, start(tc)...); !errors.Is(err, errFakeCampaignCrash) {
				t.Fatalf("the first run ended with %v, want the pod lost; it printed:\n%s", err, &tc.out)
			}
			tc.losePod()
			for range 2 {
				var exit exitStatusError
				if err := tc.runOn(tc.cluster, tools, tc.resume()...); !errors.As(err, &exit) || exit.status != campaignExitWaits {
					t.Fatalf("taken up, the campaign ended with %v, want its wait for -first-passed; it printed:\n%s", err, &tc.out)
				}
			}
			names, args := made(tc)
			if len(names) != 1 || argAfter(args, "--headroom") != argAfter(planned, "--headroom") {
				t.Fatalf("taken up twice, the campaign made the runs %v with the headroom steps %q, want one run with %q", names, argAfter(args, "--headroom"), argAfter(planned, "--headroom"))
			}
			if j := jobOfName(tc.stateNow(), names[0]); j.Shape != "prod-32" || !j.Judged {
				t.Errorf("the run made is %+v, want prod-32's, followed to its verdict", j)
			}
		})
	}
}

func TestCampaignLossTestFailsWithoutTheOffPodWrite(t *testing.T) {
	t.Parallel()
	tc := newTestCampaign(t, nil)
	tc.cluster.loseAt = func(j *campaignJob, before bool) bool { return j.Role == campaignRoleShape && !before }
	tc.cluster.records = nil
	tc.records.fault = func(int) string { return "drop" }
	if err := tc.run(tc.start...); !errors.Is(err, errFakeCampaignCrash) {
		t.Fatalf("the first run ended with %v, want the pod lost", err)
	}
	tc.losePod()
	if problems := recordsLossProblems(tc); len(problems) == 0 {
		t.Error("a campaign whose writes never reached the claim passed the loss test, which so proves nothing")
	}
}

func TestCampaignActsOnlyOnWhatItsRecordsHold(t *testing.T) {
	t.Parallel()
	for name, fault := range map[string]func(*testCampaign) func(int) string{
		"a refused write": func(tc *testCampaign) func(int) string {
			return func(int) string {
				if slices.ContainsFunc(tc.stateNow().Jobs, func(j *campaignJob) bool { return j.Role == campaignRoleShape && j.State == jobCreating }) {
					return "refuse"
				}
				return ""
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			tc := newTestCampaign(t, nil)
			tc.records.fault = fault(tc)
			err := tc.run(tc.start...)
			if err == nil || !strings.Contains(err.Error(), "the claim takes no write") {
				t.Fatalf("the campaign ended with %v, want the refused write's error", err)
			}
			if n := testShapeRunsMade(tc); n != 0 {
				t.Errorf("the campaign made %d runs its records do not hold", n)
			}
		})
	}
	for _, fault := range []string{"lose answer", "lose pod"} {
		t.Run("goes on after a write that did "+fault, func(t *testing.T) {
			t.Parallel()
			tc := newTestCampaign(t, nil)
			tc.records.fault = func(n int) string {
				if n%7 == 0 {
					return fault
				}
				return ""
			}
			if err := tc.run(tc.start...); err != nil {
				t.Fatalf("the campaign ended with %v; it printed:\n%s", err, &tc.out)
			}
			if st := tc.stateNow(); st.Outcome == nil || st.Outcome.Named != "prod-32" || len(tc.cluster.creates) != len(st.Jobs) {
				t.Errorf("the campaign ended at %+v with %d creates of %d Jobs, want prod-32 named and each Job made once", st.Outcome, len(tc.cluster.creates), len(st.Jobs))
			}
			if fault == "lose pod" && tc.records.podsMade < 3 {
				t.Errorf("the helper pod was made %d times, want again after each loss", tc.records.podsMade)
			}
		})
	}
}

func recordsLeaks(files map[string][]byte) []string {
	canaries := []string{recordsCanaryLogin, recordsCanaryDSN, recallRetentionRow, recallRetentionVector, recallRetentionStdout, recallRetentionStderr}
	var out []string
	for name, b := range files {
		for _, canary := range canaries {
			if bytes.Contains(b, []byte(canary)) {
				out = append(out, name+" holds "+canary)
			}
		}
		if filepath.Base(name) == "evidence.jsonl" {
			out = append(out, name+" is an attempt's private evidence")
		}
	}
	slices.Sort(out)
	return out
}

func TestCampaignRecordsHoldNoSecretAndNoPrivateRow(t *testing.T) {
	t.Parallel()
	tc := newTestCampaign(t, nil)
	recordsTestWrite(t, argAfter(tc.start, "-rules-seed-dsn-file"), "postgres://"+recordsCanaryDSN+"@example.invalid/seed\n", 0o600)
	kube := &hookedCampaignCluster{fakeCampaignCluster: tc.cluster, fetched: func(name, _ string) {
		if tc.cluster.jobs[name].role == campaignRoleRecall {
			recordsTestWrite(t, filepath.Join(tc.state, "recall-local", name, "root", "login.env"), recordsCanaryLogin, 0o600)
		}
	}}
	if err := tc.runOn(kube, tc.tools, tc.start...); err != nil {
		t.Fatalf("the campaign ended with %v; it printed:\n%s", err, &tc.out)
	}
	planted := map[string]bool{}
	size := 0
	if err := filepath.WalkDir(tc.state, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := os.ReadFile(path)
		for _, canary := range []string{recordsCanaryLogin, recallRetentionRow, recallRetentionStderr} {
			planted[canary] = planted[canary] || bytes.Contains(b, []byte(canary))
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if len(planted) != 3 || slices.Contains(slices.Collect(maps.Values(planted)), false) {
		t.Fatalf("the state holds the canaries %v, want each planted where a real campaign has it", planted)
	}
	files := tc.records.files(t)
	for _, b := range files {
		size += len(b)
	}
	t.Logf("the simulated campaign's records: %d files, %d bytes, %d writes, %d Jobs", len(files), size, tc.records.writes, len(tc.stateNow().Jobs))
	for _, leak := range recordsLeaks(files) {
		t.Errorf("the stored %s", leak)
	}
	attempt := ""
	for _, j := range tc.stateNow().Jobs {
		if j.Role == campaignRoleRecall {
			attempt = j.Name
		}
	}
	private, err := os.ReadFile(filepath.Join(tc.state, "recall-private", attempt, "output", "evidence.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	recordsTestWrite(t, filepath.Join(tc.state, "runs", attempt, "evidence.jsonl"), string(private), 0o600)
	if err := tc.run("-state", tc.state, "-resume"); err != nil {
		t.Fatal(err)
	}
	if leaks := recordsLeaks(tc.records.files(t)); len(leaks) < 2 {
		t.Errorf("with one private file stored the check names %v, so it proves nothing", leaks)
	}
}

func TestCampaignRecordsHoldEachFileOfTheStateOrLeaveItOutByRule(t *testing.T) {
	t.Parallel()
	left := []string{"seed-parts/", "recall-private/", "recall-stages/", "recall-local/", "inputs/catalog-snapshots/", campaignRecordsMarkerFile}
	for _, dry := range []bool{false, true} {
		t.Run(fmt.Sprintf("dry run %t", dry), func(t *testing.T) {
			t.Parallel()
			tc := newTestCampaign(t, nil)
			if dry {
				tc.start = testDryRunStart(tc.start)
			}
			if err := tc.run(tc.start...); err != nil {
				t.Fatalf("the campaign ended with %v; it printed:\n%s", err, &tc.out)
			}
			stored := tc.records.files(t)
			if err := filepath.WalkDir(tc.state, func(path string, d fs.DirEntry, err error) error {
				if err != nil || d.IsDir() {
					return err
				}
				rel, err := filepath.Rel(tc.state, path)
				if err != nil {
					return err
				}
				b, err := os.ReadFile(path)
				out := slices.ContainsFunc(left, func(p string) bool { return strings.HasPrefix(rel, p) })
				if held, ok := stored[rel]; ok == out || (ok && !bytes.Equal(held, b)) {
					t.Errorf("%s is stored %t (same bytes %t), want it stored %t", rel, ok, bytes.Equal(held, b), !out)
				}
				return err
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// TestCampaignMakesNothingInAnotherClusterThanItsOwn has kubectl's current context name another cluster, at the
// start, at a resume from the campaign's own state and at one from its claim.
func TestCampaignMakesNothingInAnotherClusterThanItsOwn(t *testing.T) {
	t.Parallel()
	tc := newTestCampaign(t, nil)
	elsewhere := func(what string, args []string) {
		t.Helper()
		const another = "example-build-manager"
		tc.tools.context = another
		pods, writes, made := tc.records.podsMade, tc.records.writes, len(tc.cluster.creates)
		err := tc.run(args...)
		if err == nil || !strings.Contains(err.Error(), another) || !strings.Contains(err.Error(), testKubeContext) ||
			tc.records.podsMade != pods || tc.records.writes != writes || len(tc.cluster.creates) != made {
			t.Fatalf("%s in another cluster ended with %v, made %d pods and %d Jobs and wrote %d records, want a refusal that names both contexts and nothing made",
				what, err, tc.records.podsMade-pods, len(tc.cluster.creates)-made, tc.records.writes-writes)
		}
		tc.tools.context = testKubeContext
	}
	elsewhere("the start", tc.start)
	tc.cluster.loseAt = func(j *campaignJob, before bool) bool { return j.Role == campaignRolePrepare && before }
	if err := tc.run(tc.start...); !errors.Is(err, errFakeCampaignCrash) {
		t.Fatalf("the start in its own cluster ended with %v, want the pod lost", err)
	}
	elsewhere("a resume from its state", []string{"-state", tc.state, "-resume"})
	tc.losePod()
	elsewhere("a resume from its claim", tc.resume())
}

func TestCampaignRestoreRefuses(t *testing.T) {
	t.Parallel()
	stopped := func(t *testing.T) *testCampaign {
		tc := newTestCampaign(t, nil)
		tc.cluster.loseAt = func(j *campaignJob, before bool) bool { return j.Role == campaignRolePrepare && before }
		if err := tc.run(tc.start...); !errors.Is(err, errFakeCampaignCrash) {
			t.Fatalf("the first run ended with %v, want the pod lost", err)
		}
		return tc
	}
	for _, c := range []struct {
		name  string
		args  func(*testCampaign) []string
		names func(*testCampaign) []string
	}{
		{"an empty directory with no campaign named", func(tc *testCampaign) []string {
			tc.losePod()
			return []string{"-state", tc.state, "-resume"}
		}, func(*testCampaign) []string { return []string{"-campaign", "-namespace"} }},
		{"another path than the records'", func(tc *testCampaign) []string {
			args := tc.resume()
			args[1] = filepath.Join(filepath.Dir(tc.state), "elsewhere")
			return args
		}, func(tc *testCampaign) []string { return []string{tc.state} }},
		{"each input outside the state that is gone", func(tc *testCampaign) []string {
			tc.losePod()
			for _, name := range []string{"cluster.sh", "loadgen", "repository", "seed.dsn"} {
				if err := os.RemoveAll(filepath.Join(filepath.Dir(tc.state), name)); err != nil {
					tc.t.Fatal(err)
				}
			}
			return tc.resume()
		}, func(tc *testCampaign) []string {
			root := filepath.Dir(tc.state)
			return []string{"-cluster-sh " + filepath.Join(root, "cluster.sh"), "-harness-loadgen " + filepath.Join(root, "loadgen"), "-repo " + filepath.Join(root, "repository"),
				"-rules-seed-dsn-file " + filepath.Join(root, "seed.dsn")}
		}},
		{"a state whose claim is ahead", func(tc *testCampaign) []string {
			var m campaignRecordsManifest
			if err := json.Unmarshal(tc.records.manifest, &m); err != nil {
				tc.t.Fatal(err)
			}
			m.Generation, m.Writer = m.Generation+3, "another"
			b, err := json.Marshal(m)
			if err != nil {
				tc.t.Fatal(err)
			}
			tc.records.manifest = b
			return []string{"-state", tc.state, "-resume"}
		}, func(tc *testCampaign) []string { return []string{"move " + tc.state + " away", "-campaign"} }},
		{"a state of another campaign than the one named", func(tc *testCampaign) []string {
			args := tc.resume()
			args[len(args)-1] = "cffff"
			return args
		}, func(*testCampaign) []string { return []string{"cffff"} }},
		{"a directory that holds other files", func(tc *testCampaign) []string {
			tc.losePod()
			recordsTestWrite(tc.t, filepath.Join(tc.state, "notes.txt"), "mine\n", 0o644)
			return tc.resume()
		}, func(*testCampaign) []string { return []string{campaignStateFile} }},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			tc := stopped(t)
			held := string(tc.records.manifest)
			args := c.args(tc)
			if strings.Contains(c.name, "ahead") {
				held = string(tc.records.manifest)
			}
			err := tc.run(args...)
			for _, want := range c.names(tc) {
				if err == nil || !strings.Contains(err.Error(), want) {
					t.Errorf("the resume ended with %v, want a refusal naming %q", err, want)
				}
			}
			if len(tc.cluster.creates) != 0 || string(tc.records.manifest) != held {
				t.Errorf("the refused resume made %v or changed the records", tc.cluster.creates)
			}
			entries, readErr := os.ReadDir(filepath.Dir(tc.state))
			if readErr != nil || slices.ContainsFunc(entries, func(e fs.DirEntry) bool { return strings.Contains(e.Name(), ".restore-") || e.Name() == "elsewhere" }) {
				t.Errorf("the refused resume left %v (%v)", entries, readErr)
			}
		})
	}
}

func TestCampaignEndsWithItsRecordsClaimAloneAndNamesIt(t *testing.T) {
	t.Parallel()
	tc := newTestCampaign(t, nil)
	if err := tc.run(tc.start...); err != nil {
		t.Fatalf("the campaign ended with %v; it printed:\n%s", err, &tc.out)
	}
	id := tc.records.owner.Campaign
	claim, remove := id+"-records", "loadgen campaign-records -namespace example-namespace -campaign "+id+" -delete"
	if tc.records.pod || !tc.records.made {
		t.Errorf("at the campaign's end the records' pod runs %t and the claim stays %t, want the claim alone", tc.records.pod, tc.records.made)
	}
	var after struct {
		Left []struct{ Kind, Name, Why, Delete string } `json:"left"`
	}
	b, err := os.ReadFile(filepath.Join(tc.state, "instances-after.json"))
	if err == nil {
		err = json.Unmarshal(b, &after)
	}
	claims := slices.DeleteFunc(after.Left, func(l struct{ Kind, Name, Why, Delete string }) bool { return l.Kind != "PersistentVolumeClaim" })
	if err != nil || len(claims) != 1 || claims[0].Name != claim || claims[0].Why == "" || claims[0].Delete != remove {
		t.Errorf("instances-after.json names as left the claims %+v (%v), want %s alone with why and %q", claims, err, claim, remove)
	}
	for what, text := range map[string]string{"output": tc.out.String(), "result": testCampaignResult(t, tc)} {
		if !strings.Contains(text, claim) || !strings.Contains(text, remove) {
			t.Errorf("the campaign's %s names no claim %s with %q", what, claim, remove)
		}
	}
	resume := "loadgen campaign -resume -state " + tc.state + " -namespace example-namespace -context " + testKubeContext + " -campaign " + id
	if start, _, _ := strings.Cut(tc.out.String(), "created the Job"); !strings.Contains(start, claim) || !strings.Contains(start, resume) {
		t.Errorf("before its first Job the campaign printed no claim %s with %q:\n%s", claim, resume, start)
	}
	if lacks := tc.records.lacks(t, tc.state); len(lacks) != 0 {
		t.Errorf("the ended campaign's records lack %v", lacks)
	}
}

func TestCampaignNamesEachInstanceItLeavesWithItsEndAndItsDeleteCommand(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		outcomes map[string][]string
		start    func([]string) []string
		roles    []string
	}{
		"a dry run":                             {start: testDryRunStart},
		"a dry run whose prepared copy failed":  {outcomes: map[string][]string{tableCopyPrepared: {"job-fails"}}, start: testDryRunStart, roles: []string{campaignRolePrepare, campaignRolePrepare}},
		"a run's clone kept for a check's fix":  {outcomes: map[string][]string{"recall/aprime": {"recall-invalid"}}, start: slices.Clone[[]string], roles: []string{campaignRoleShape}},
		"the dry run's recall part on one copy": {start: func(start []string) []string { return append(testDryRunStart(start), "-recall-only") }},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			tc := newTestCampaign(t, c.outcomes)
			err := tc.run(c.start(tc.start)...)
			after, _, readErr := readStepFile[struct {
				Names []string `json:"names"`
				Left  []struct {
					Kind        string `json:"kind"`
					Name        string `json:"name"`
					Why         string `json:"why"`
					DeleteAfter string `json:"delete_after"`
					Delete      string `json:"delete"`
				} `json:"left"`
			}](filepath.Join(tc.state, "instances-after.json"), "instances", "the instances after a campaign", false)
			if readErr != nil {
				t.Fatalf("%v; the campaign ended with %v and printed:\n%s", readErr, err, &tc.out)
			}
			var roles, left []string
			for _, l := range after.Left {
				if l.Kind == "PersistentVolumeClaim" {
					continue
				}
				left = append(left, l.Name)
				i := slices.IndexFunc(tc.stateNow().Jobs, func(j *campaignJob) bool {
					return l.Name == "example-scratch-"+argAfter(j.Args, "--instance-part")+"-a1b2c3"
				})
				if i < 0 {
					t.Errorf("the campaign names as left %s, which none of its Jobs made", l.Name)
					continue
				}
				j := tc.stateNow().Jobs[i]
				roles = append(roles, j.Role)
				remove := "cluster.sh instance --namespace example-namespace --instance-prefix example-scratch- --tool-configmap " + argAfter(tc.start, "-tool-configmap") +
					" --tool-key " + argAfter(tc.start, "-tool-key") + " delete " + l.Name
				if life := argAfter(j.Args, "--delete-after"); l.Why == "" || l.DeleteAfter != life || l.Delete != remove {
					t.Errorf("the campaign names %s as left with %+v, want why, its end %s and %q", l.Name, l, life, remove)
				}
				if !slices.ContainsFunc(strings.Split(tc.out.String(), "\n"), func(line string) bool {
					return strings.Contains(line, l.DeleteAfter) && strings.HasSuffix(line, remove)
				}) {
					t.Errorf("the campaign printed no line with %s's end %s and %q", l.Name, l.DeleteAfter, remove)
				}
			}
			slices.Sort(roles)
			slices.Sort(left)
			if !slices.Equal(roles, c.roles) {
				t.Errorf("the campaign, which ended with %v, names as left the instances of %v, want of %v", err, roles, c.roles)
			}
			if want := slices.DeleteFunc(after.Names, func(n string) bool { return n == "example-scratch-left-behind" }); !slices.Equal(left, want) {
				t.Errorf("the campaign names as left %v, want the listed instances that it made, %v", left, want)
			}
		})
	}
}

func TestCampaignRoomCountsTheRecordsClaim(t *testing.T) {
	t.Parallel()
	room := func(id *campaignRecordsClaim) (float64, float64) {
		c := testStoreCampaign(t, testShapeTable())
		c.st.Records, c.st.Config.StorageCap = id, 100*testGiB
		storage := 4000.0 * testGiB
		free, _, whole, _ := c.roomLeft(campaignRoom{Storage: &storage})
		return free, whole
	}
	free, whole := room(&campaignRecordsClaim{Name: "c1a2b-records", Bytes: campaignRecordsClaimBytes})
	if want := 100.0*testGiB - campaignRecordsClaimBytes; free != want || whole != want {
		t.Errorf("under a cap of 100 GiB the records claim leaves %.0f free of %.0f bytes, want %.0f", free, whole, want)
	}
}

func TestCampaignKeepsTheFilesItsJobsCarry(t *testing.T) {
	t.Parallel()
	tc := newTestCampaign(t, nil)
	root := filepath.Dir(tc.state)
	costs, chat := filepath.Join(root, "costs", "table.json"), filepath.Join(root, "samples", "chat.json")
	table, err := os.ReadFile(testGraphQLCosts(t))
	if err != nil {
		t.Fatal(err)
	}
	recordsTestWrite(t, costs, string(table), 0o644)
	recordsTestWrite(t, chat, recordsChatSample, 0o644)
	args, err := json.Marshal([]string{"--listener-image", "example.invalid/listener" + testDigest, "--runner-compute-class", "example-class", "--github-fake", "0", "--github-fake-graphql-costs", costs, "--chat-sample", chat})
	if err != nil {
		t.Fatal(err)
	}
	recordsTestWrite(t, argAfter(tc.start, "-up-args"), string(args), 0o644)
	if err := tc.run(tc.start...); err != nil {
		t.Fatalf("the campaign ended with %v; it printed:\n%s", err, &tc.out)
	}
	cfg := tc.stateNow().Config
	stored := tc.records.files(t)
	for _, c := range []struct {
		args       []string
		flag, base string
	}{{cfg.UpArgs, "--github-fake-graphql-costs", "table.json"}, {cfg.UpArgs, "--chat-sample", "chat.json"}, {cfg.ReplayArgs, "--mix", "mix.json"}} {
		kept := argAfter(c.args, c.flag)
		rel, err := filepath.Rel(tc.state, kept)
		if err != nil || !filepath.IsLocal(rel) || !strings.HasPrefix(rel, "inputs/") || filepath.Base(kept) != c.base || stored[rel] == nil {
			t.Errorf("%s names %s (%v), want a stored copy under -state's inputs named %s", c.flag, kept, err, c.base)
		}
		if strings.Contains(string(stored[rel]), "PRIVATE_CANARY_SAMPLE") {
			t.Errorf("the kept %s holds a field no stand-in reads: %s", c.flag, stored[rel])
		}
	}
}

func TestCampaignFileFlagsAreRunJobs(t *testing.T) {
	t.Parallel()
	b, err := os.ReadFile(filepath.Join("cluster", "cluster.sh"))
	if err != nil {
		t.Fatal(err)
	}
	listed := regexp.MustCompile(`(?s)\n      (--mix \| --schedule \|[^)]*)\)\n        flag=`).FindSubmatch(b)
	if listed == nil {
		t.Fatal("cluster.sh's run-job holds no case of the flags that name files")
	}
	want := regexp.MustCompile(`--[a-z0-9-]+`).FindAllString(string(listed[1]), -1)
	got := slices.Clone(campaignFileFlags)
	slices.Sort(want)
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Errorf("the campaign keeps the files of %v, and run-job carries those of %v", got, want)
	}
}

func TestCampaignKeepsTheSearchProfileItsJobsCarry(t *testing.T) {
	t.Parallel()
	raw := `{"version":2,"sample":1,"counts":[1,2,3]}`
	src := filepath.Join(t.TempDir(), "profile.json")
	recordsTestWrite(t, src, raw, 0o600)
	args := []string{"--search-profile", src}
	into := t.TempDir()
	if err := keepArgFiles(into, args); err != nil {
		t.Fatal(err)
	}
	if args[1] == src || args[1] != filepath.Join(into, "search-profile", "profile.json") {
		t.Fatalf("search profile was not kept under the campaign's inputs: %v", args)
	}
	got, err := os.ReadFile(args[1])
	if err != nil || string(got) != raw {
		t.Fatalf("kept search profile changed: %q %v", got, err)
	}
	if err := keepArgFiles(into, []string{"--search-profile", filepath.Join(t.TempDir(), "absent.json")}); err == nil {
		t.Fatal("campaign silently lost its missing search profile")
	}
}

const recordsChatSample = `{"day":"2026-11-30","source":"a test","lines":["time=2026-11-30T12:00:00Z msg=\"going: the short answer's steps\" steps=\"model 0-150 drew 7 spent 5\" question=PRIVATE_CANARY_SAMPLE"]}` + "\n"

type stoppedSchemaTools struct {
	*fakeCampaignTools
	stopped bool
}

func (s *stoppedSchemaTools) Loadgen(ctx context.Context, args []string) (int, error) {
	if args[0] == "neighbour-schema" && !s.stopped {
		s.stopped = true
		return 0, errFakeCampaignCrash
	}
	return s.fakeCampaignTools.Loadgen(ctx, args)
}

func TestCampaignRestoredBeforeItsNeighbourSchemaReadsTheKeptCatalogPairAgain(t *testing.T) {
	t.Parallel()
	for _, changed := range []bool{false, true} {
		t.Run(fmt.Sprintf("changed since %t", changed), func(t *testing.T) {
			t.Parallel()
			tc := newTestCampaign(t, nil)
			tc.store.put(t, "catalog/", testCatalogPair()...)
			tc.start = append(dropFlags(tc.start, "-catalog-snapshots"), "-catalog-store", "gs://example-bucket/catalog")
			tools := &stoppedSchemaTools{fakeCampaignTools: tc.tools}
			if err := tc.runOn(tc.cluster, tools, tc.start...); !errors.Is(err, errFakeCampaignCrash) {
				t.Fatalf("the first run ended with %v, want it stopped before its neighbour schema", err)
			}
			if err := os.RemoveAll(tc.state); err != nil {
				t.Fatal(err)
			}
			tc.store.put(t, "catalog/", testCatalogSnapshotAt(testCatalogNewer.Add(10*time.Minute), 99))
			object := "catalog/snapshots/" + catalogTestFileName(testCatalogOlder)
			if changed {
				tc.store.objects[object] = []byte("{}")
			}
			err := tc.runOn(tc.cluster, tools, tc.resume()...)
			if changed {
				if err == nil || !strings.Contains(err.Error(), catalogTestFileName(testCatalogOlder)) || len(tc.cluster.creates) != 0 {
					t.Errorf("a pair changed in the store ended with %v and %v made, want it refused by name", err, tc.cluster.creates)
				}
				return
			}
			if err != nil {
				t.Fatalf("the restored campaign ended with %v; it printed:\n%s", err, &tc.out)
			}
			for _, s := range tc.stateNow().CatalogPair.Snapshots {
				if b, err := os.ReadFile(s.File); err != nil || campaignRecordsSHA(b) != s.SHA256 {
					t.Errorf("the pair's %s was not read again as kept (%v)", s.File, err)
				}
			}
		})
	}
}

func TestCampaignRestoredAfterAResumedPauseGoesOn(t *testing.T) {
	t.Parallel()
	tc := newTestCampaign(t, nil)
	tc.cluster.loseResume = true
	if err := tc.run(tc.start...); !errors.Is(err, errFakeCampaignCrash) {
		t.Fatalf("the first run ended with %v, want the pod lost as a run was resumed", err)
	}
	tc.losePod()
	for _, problem := range recordsLossProblems(tc) {
		t.Errorf("%s; it printed:\n%s", problem, &tc.out)
	}
}

func TestCampaignRefusesADSNFileUnderItsState(t *testing.T) {
	t.Parallel()
	tc := newTestCampaign(t, nil)
	dsn := filepath.Join(tc.state, "seed.dsn")
	recordsTestWrite(t, dsn, "postgres://example.invalid/seed\n", 0o600)
	tc.start[slices.Index(tc.start, "-rules-seed-dsn-file")+1] = dsn
	if err := tc.run(tc.start...); err == nil || !strings.Contains(err.Error(), "-rules-seed-dsn-file") || tc.records.made {
		t.Errorf("a DSN file under -state ended with %v, want it refused before the records claim", err)
	}
}
