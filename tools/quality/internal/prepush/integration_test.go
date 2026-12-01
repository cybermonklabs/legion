package prepush

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/tools/quality/internal/run"
	"github.com/sjawhar/legion/tools/quality/internal/testgit"
)

// TestIntegrationExecutedCIParity holds the command to CI on one pull request head: it clones the
// repository at the head the CI run QUALITY_PARITY_RUN checked, runs prepush on the same merge (the
// target commit that run's checkout merged into), and requires every check to have run where CI
// ran it with CI's verdict (CompareParity), with QUALITY_PARITY_FULL_RUN, when set, a full run
// (a merge group's) that runs what CI holds back on the pull request, compared only when its
// head's tree is the tree this run checked. Then, select-only, its two
// post-selector controls: the same comparison must fail once a reusable workflow's input is
// dropped from its call, and once one check's condition is flipped. QUALITY_PARITY_OUT, when set,
// keeps the local result and CI's records as evidence.
func TestIntegrationExecutedCIParity(t *testing.T) {
	if os.Getenv("QUALITY_REQUIRE_TOOLS") != "1" {
		t.Skip("runs prepush against a CI run's record; set QUALITY_REQUIRE_TOOLS=1 and QUALITY_PARITY_RUN")
	}
	id, err := strconv.ParseInt(os.Getenv("QUALITY_PARITY_RUN"), 10, 64)
	if err != nil {
		t.Fatalf("QUALITY_PARITY_RUN names no run id: %v", err)
	}
	repo := os.Getenv("QUALITY_PARITY_REPO")
	if repo == "" {
		repo = "cybermonklabs/legion"
	}
	// QUALITY_PARITY_GH, when set, is the gh to read with: a records gh (recordedGHMain) in a
	// pod with no GitHub login.
	gh := os.Getenv("QUALITY_PARITY_GH")
	if gh == "" {
		if gh, err = exec.LookPath("gh"); err != nil {
			t.Fatal("no gh on PATH reads CI's record")
		}
	}
	ctx := context.Background()
	var meta struct {
		Event      string `json:"event"`
		Path       string `json:"path"`
		HeadSHA    string `json:"head_sha"`
		HeadBranch string `json:"head_branch"`
		CreatedAt  string `json:"created_at"`
		Pulls      []struct {
			Number int `json:"number"`
			Base   struct {
				Ref string `json:"ref"`
			} `json:"base"`
		} `json:"pull_requests"`
	}
	if err := ghRetry(ctx, gh, "repos/"+repo+"/actions/runs/"+strconv.FormatInt(id, 10), &meta); err != nil {
		t.Fatal(err)
	}
	if meta.Event == "merge_group" {
		mergeGroupParity(t, ctx, gh, repo, id, meta.HeadSHA, meta.HeadBranch)
		return
	}
	if meta.Event != "pull_request" {
		t.Fatalf("run %d is a %s run; the driver compares a pull request's or a merge group's", id, meta.Event)
	}
	base := "main"
	// The pull request as the run saw it: its labels then, which decide the lane rewrite.
	var pull *PullRequest
	// GitHub's runs API leaves pull_requests empty for older runs: QUALITY_PARITY_PR then names
	// the pull request (the frozen push's own record).
	number := 0
	if len(meta.Pulls) > 0 {
		number = meta.Pulls[0].Number
	} else if raw := os.Getenv("QUALITY_PARITY_PR"); raw != "" {
		if number, err = strconv.Atoi(raw); err != nil {
			t.Fatalf("QUALITY_PARITY_PR: %v", err)
		}
	}
	if number != 0 {
		if pull, err = pullAt(ctx, gh, repo, number, meta.CreatedAt); err != nil {
			t.Fatal(err)
		}
		base = pull.Base
		// CI skips a draft's work, and a local run is never a draft's: such a run is not compared.
		if draft, err := draftAt(ctx, gh, repo, number, meta.CreatedAt); err != nil {
			t.Fatal(err)
		} else if draft {
			t.Fatalf("UNKNOWN: run %d is of pull request #%d while it was a draft, whose work CI skips, and a local run is never a draft's", id, number)
		}
	}
	if os.Getenv("QUALITY_PARITY_LIVE") == "1" {
		// Today's pull request is read as GitHub holds it now: its title and labels.
		pull = nil
	}
	jobs, err := ReadRunJobs(ctx, gh, repo, id)
	if err != nil {
		t.Fatal(err)
	}
	head, target, err := ReadMergeTarget(ctx, gh, repo, jobs, strings.Fields(os.Getenv("QUALITY_PARITY_GH_ARGS"))...)
	if err != nil {
		t.Fatal(err)
	}
	if head != meta.HeadSHA {
		t.Fatalf("run %d's checkout merged %s, and the run names head %s", id, head, meta.HeadSHA)
	}
	// QUALITY_PARITY_PREFETCH=1: only the reads a run makes of GitHub before its steps (these
	// above, and the repository's variables), through a recording gh, for a pod to replay.
	// Each other root workflow the push started, and each pull_request_target one, has a run of
	// its own: the head's latest completed run of each is that workflow's CI record (compareRun).
	headJobs := map[string][]CIJob{}
	for _, event := range []string{"pull_request", "pull_request_target"} {
		runs, err := HeadRuns(ctx, gh, repo, head, event)
		if err != nil {
			t.Fatal(err)
		}
		for file, rid := range runs {
			if rid == id || (event == "pull_request" && file == meta.Path) {
				continue
			}
			// A run GitHub started no job of is a record of no job.
			var none *NoJobsError
			if headJobs[event+"|"+file], err = ReadRunJobs(ctx, gh, repo, rid); err != nil && !errors.As(err, &none) {
				t.Fatal(err)
			}
		}
	}
	if os.Getenv("QUALITY_PARITY_PREFETCH") == "1" {
		if _, err := ReadVariables(ctx, gh, repo); err != nil {
			t.Fatal(err)
		}
		if _, err := ReadRepositoryID(ctx, gh, repo); err != nil {
			t.Fatal(err)
		}
		t.Logf("prefetched run %d: head %s into %s %s", id, head, base, target)
		return
	}
	var full []CIJob
	var fullTree string
	if raw := os.Getenv("QUALITY_PARITY_FULL_RUN"); raw != "" {
		fid, err := strconv.ParseInt(raw, 10, 64)
		if err != nil {
			t.Fatalf("QUALITY_PARITY_FULL_RUN: %v", err)
		}
		if full, err = ReadRunJobs(ctx, gh, repo, fid); err != nil {
			t.Fatal(err)
		}
		var run struct {
			HeadCommit struct {
				TreeID string `json:"tree_id"`
			} `json:"head_commit"`
		}
		if err := ghJSON(ctx, gh, fmt.Sprintf("repos/%s/actions/runs/%d", repo, fid), &run); err != nil {
			t.Fatal(err)
		}
		fullTree = run.HeadCommit.TreeID
	}

	// A run recorded before the markers tests definitions that carry none: QUALITY_PARITY_OVERLAY=1
	// takes each step's class from this tree's definitions (overlayLoader), and each target
	// pull_request_target workflow's from this tree's (overlayTargetLoader).
	var load, loadTarget func(context.Context, string) (run.CIPlan, error)
	var unclassified, unclassifiedTarget []string
	if os.Getenv("QUALITY_PARITY_OVERLAY") == "1" {
		marked, err := Load(ctx, repoRoot(t))
		if err != nil {
			t.Fatal(err)
		}
		load = overlayLoader(marked, &unclassified)
		markedTarget, err := LoadTarget(ctx, repoRoot(t))
		if err != nil {
			t.Fatal(err)
		}
		loadTarget = overlayTargetLoader(markedTarget, &unclassifiedTarget)
	}
	// A blobless clone at the run's head, on its branch.
	dir := filepath.Join(t.TempDir(), "legion")
	testgit.Git(t, filepath.Dir(dir), "clone", "-q", "--no-checkout", "--filter=blob:none", "https://github.com/"+repo, dir)
	if err := baseHeld(ctx, dir, id, base); err != nil {
		t.Fatal(err)
	}
	testgit.Git(t, dir, "fetch", "-q", "origin", head)
	testgit.Git(t, dir, "checkout", "-q", "-B", meta.HeadBranch, head)
	// QUALITY_PARITY_SECRET=<name>: the private-name rule's rows, on a machine whose broker holds
	// the term list. Only the jobs holding a step that reads the secret run, in the pull request's
	// workflows and the target's pull_request_target ones, with the jobs they need
	// (KeepSecretJobs), and only those steps are compared; the family's own controls follow.
	secretName := os.Getenv("QUALITY_PARITY_SECRET")
	secretSteps := map[string]bool{}
	var keepSecret func(*run.CIPlan) error
	if secretName != "" {
		keepSecret = func(p *run.CIPlan) error {
			kept, err := KeepSecretJobs(p, secretName)
			maps.Copy(secretSteps, kept)
			return err
		}
	}

	runAt := func(selectOnly bool, mutate func(*run.CIPlan) error) run.CIResult {
		t.Helper()
		var stdout, stderr bytes.Buffer
		res, err := Run(ctx, Options{Repo: dir, Target: base, targetCommit: target, GH: gh, selectOnly: selectOnly, mutate: mutate, load: load, loadTarget: loadTarget, mutateTarget: keepSecret, pull: pull}, &stdout, &stderr)
		if err != nil {
			t.Fatalf("prepush: %v\n%s", err, stderr.String())
		}
		if res.Selection.Head != head || res.Selection.Target != target {
			t.Fatalf("the local run checked %s into %s, and CI %s into %s: a different input", res.Selection.Head, res.Selection.Target, head, target)
		}
		return res
	}
	// compareRun holds a local result to CI: the pull request's workflows' steps to this run's
	// record, and each pull_request_target workflow's to that workflow's own run of the head,
	// which is UNKNOWN when the head has none. A part with no step is not compared in the secret
	// mode, where the pull request's workflows can hold none.
	compareRun := func(res run.CIResult) []string {
		if why, ok := routerUnreplayable(res); ok {
			return []string{why}
		}
		if why, ok := ciRouterCancelled(jobs); ok {
			return []string{why}
		}
		var findings []string
		for root, part := range byRoot(res) {
			if root == meta.Path {
				if secretName == "" || len(part.Steps) > 0 {
					findings = append(findings, CompareParity(part, jobs, full)...)
				}
				continue
			}
			event := "pull_request"
			if slices.Contains(res.TargetWorkflows, root) {
				event = "pull_request_target"
			}
			record, ok := headJobs[event+"|"+root]
			if !ok {
				if ranAny(part) {
					findings = append(findings, fmt.Sprintf("UNKNOWN: %s ran here, and head %s has no completed %s run of it", root, head, event))
				}
				continue
			}
			findings = append(findings, CompareParity(part, record, nil)...)
		}
		return append(findings, unclassifiedFindings(append(slices.Clone(unclassified), unclassifiedTarget...))...)
	}

	// QUALITY_PARITY_TIME=1 (c-local-time): the warm state is the preceding pushed version of the
	// same change, QUALITY_PARITY_WARM_RUN's head merged into that run's own target, run first in
	// this checkout, so in the same execution tree; then this run's head is checked out again and
	// the command's run is timed. With no warm run the row is a bootstrap. The row goes to
	// QUALITY_PARITY_OUT/time.json.
	timing := map[string]any{}
	if os.Getenv("QUALITY_PARITY_TIME") == "1" {
		timing["run"], timing["head"], timing["target"] = id, head, target
		if raw := os.Getenv("QUALITY_PARITY_WARM_RUN"); raw != "" {
			wid, err := strconv.ParseInt(raw, 10, 64)
			if err != nil {
				t.Fatalf("QUALITY_PARITY_WARM_RUN: %v", err)
			}
			var wmeta struct {
				CreatedAt  string `json:"created_at"`
				HeadBranch string `json:"head_branch"`
			}
			if err := ghRetry(ctx, gh, "repos/"+repo+"/actions/runs/"+raw, &wmeta); err != nil {
				t.Fatal(err)
			}
			// The warm state is a version of the same change: a run of the same branch.
			if wmeta.HeadBranch != meta.HeadBranch {
				t.Fatalf("the warm run %d is of %s, not of the measured run's branch %s", wid, wmeta.HeadBranch, meta.HeadBranch)
			}
			wjobs, err := ReadRunJobs(ctx, gh, repo, wid)
			if err != nil {
				t.Fatal(err)
			}
			wHead, wTarget, err := ReadMergeTarget(ctx, gh, repo, wjobs, strings.Fields(os.Getenv("QUALITY_PARITY_GH_ARGS"))...)
			if err != nil {
				t.Fatal(err)
			}
			wpull := pull
			if pull != nil {
				if wpull, err = pullAt(ctx, gh, repo, pull.Number, wmeta.CreatedAt); err != nil {
					t.Fatal(err)
				}
			}
			if err := baseHeld(ctx, dir, wid, wpullBase(wpull, base)); err != nil {
				t.Fatal(err)
			}
			testgit.Git(t, dir, "fetch", "-q", "origin", wHead)
			testgit.Git(t, dir, "checkout", "-q", "-B", meta.HeadBranch, wHead)
			var stdout, stderr bytes.Buffer
			start := time.Now()
			wres, err := Run(ctx, Options{Repo: dir, Target: wpullBase(wpull, base), targetCommit: wTarget, GH: gh, load: load, pull: wpull}, &stdout, &stderr)
			if err != nil {
				t.Fatalf("the warm run: %v\n%s", err, stderr.String())
			}
			timing["warm_run"], timing["warm_head"], timing["warm_branch"], timing["warm_merge"] = wid, wHead, wmeta.HeadBranch, wres.Selection.Merge
			timing["warm_seconds"], timing["warm_verdict"] = time.Since(start).Seconds(), wres.Verdict
			testgit.Git(t, dir, "checkout", "-q", "-B", meta.HeadBranch, head)
		} else {
			timing["bootstrap"] = true
		}
	}
	// With replayed records, each read of GitHub the records cannot answer is a finding of this
	// run, whatever the step that made it did with the refusal.
	missesFile := ""
	if os.Getenv(recordsEnv) != "" {
		missesFile = filepath.Join(t.TempDir(), "misses")
		t.Setenv(recordsMissesEnv, missesFile)
	}
	start := time.Now()
	res := runAt(false, keepSecret)
	if secretName != "" {
		// A head older than the step that reads the secret has no row of its rule: CI ran none.
		if len(secretSteps) == 0 {
			t.Logf("run %d (head %s): no step of its workflows reads %s, so the rule that reads it has no row here", id, head, secretName)
			return
		}
		if res = onlySteps(res, secretSteps); len(res.Steps) == 0 {
			t.Fatalf("UNKNOWN: the run holds no result of the %d steps that read %s", len(secretSteps), secretName)
		}
	}
	misses := readMisses(t, missesFile)
	if len(timing) > 0 {
		timing["seconds"], timing["merge"], timing["verdict"] = time.Since(start).Seconds(), res.Selection.Merge, res.Verdict
		// The window the command's own reads of GitHub fall in, in the records gh's calls log.
		timing["started"], timing["ended"] = start.UTC().Format(time.RFC3339Nano), time.Now().UTC().Format(time.RFC3339Nano)
		timing["branch"] = meta.HeadBranch
	}
	// QUALITY_PARITY_LIVE=1: the run is today's pull request's latest, and only the checks that
	// read GitHub's state now are held to it (CompareLive).
	if os.Getenv("QUALITY_PARITY_LIVE") == "1" {
		findings := slices.Clone(misses)
		for root, part := range byRoot(res) {
			if root == meta.Path {
				findings = append(findings, CompareLive(part, jobs)...)
				continue
			}
			event := "pull_request"
			if slices.Contains(res.TargetWorkflows, root) {
				event = "pull_request_target"
			}
			record, ok := headJobs[event+"|"+root]
			if !ok {
				if ranAny(part) {
					findings = append(findings, fmt.Sprintf("UNKNOWN: %s ran here, and head %s has no completed %s run of it", root, head, event))
				}
				continue
			}
			findings = append(findings, CompareLive(part, record)...)
		}
		writeParityEvidence(t, res, id, jobs, findings, nil)
		for _, f := range findings {
			t.Errorf("parity: %s", f)
		}
		t.Logf("pull request run %d (head %s into %s %s): its live checks compared, %d findings", id, head, base, target, len(findings))
		return
	}
	// A full run holds the lane rewrite's checks to CI only when it tested this run's tree.
	if full != nil && fullOfTree(res, full, fullTree) == nil {
		t.Logf("the full run's tree %s is not this run's merge tree %s, so the lane-only checks are not compared", fullTree, res.Selection.TreeID)
	}
	full = fullOfTree(res, full, fullTree)
	findings := append(compareRun(res), misses...)
	if out := os.Getenv("QUALITY_PARITY_OUT"); out != "" {
		if err := os.MkdirAll(out, 0o755); err != nil {
			t.Fatal(err)
		}
		raw, _ := json.MarshalIndent(res, "", "  ")
		writes := map[string][]byte{"local.json": raw, "ci-jobs.json": evidence(id, jobs), "findings.txt": []byte(strings.Join(findings, "\n") + "\n"), "not-compared.txt": []byte(strings.Join(NotCompared(res, jobs), "\n") + "\n")}
		for name, data := range writes {
			if err := os.WriteFile(filepath.Join(out, name), data, 0o644); err != nil {
				t.Fatal(err)
			}
		}
		// The step logs, which the test's state home takes with it.
		if err := os.CopyFS(filepath.Join(out, "logs"), os.DirFS(res.Logs)); err != nil {
			t.Fatal(err)
		}
	}
	for _, f := range findings {
		t.Errorf("parity: %s", f)
	}
	t.Logf("run %d (head %s into %s %s): %d checks compared, %d findings", id, head, base, target, countCompared(res), len(findings))

	// The secret mode's controls, each run whole, for the family once and not for every run
	// (QUALITY_PARITY_SECRET_CONTROLS=1): the broker's list with one more term the tree holds in a
	// few files (termTheTreeHolds) must fail a step CI passed, a verdict and not an UNKNOWN, and a
	// broker that refuses the secret must leave each step incomplete, never passed.
	if secretName != "" && os.Getenv("QUALITY_PARITY_SECRET_CONTROLS") != "1" {
		return
	}
	if secretName != "" {
		real, err := exec.LookPath("agent-secrets")
		if err != nil {
			t.Fatalf("UNKNOWN: no agent-secrets is on PATH, so the %s steps had no list", secretName)
		}
		passedOnCI := false
		for _, r := range res.Steps {
			record := jobs
			if tj, ok := headJobs["pull_request_target|"+strings.SplitN(r.Identity, "#", 2)[0]]; ok {
				record = tj
			}
			if ci, ok := ciStepAt(latest(record)[r.Job], r.Index); ok && ci.Conclusion == "success" && !isLive(r) {
				passedOnCI = true
			}
		}
		term, err := termTheTreeHolds(ctx, dir)
		if err != nil {
			t.Fatal(err)
		}
		added := t.TempDir()
		if _, err := addedTermBroker(added, real, secretName, term); err != nil {
			t.Fatal(err)
		}
		refusing := t.TempDir()
		if _, err := refusingBroker(refusing); err != nil {
			t.Fatal(err)
		}
		path := os.Getenv("PATH")
		t.Setenv("PATH", added+string(os.PathListSeparator)+path)
		broken := compareRun(onlySteps(runAt(false, keepSecret), secretSteps))
		switch fresh := verdictFindings(newFindings(findings, broken)); {
		case !passedOnCI:
			t.Logf("control: no %s step passed on CI, so the added term has no pass to break", secretName)
		case len(fresh) == 0:
			t.Errorf("control: with a term the tree holds added to %s, the comparison found no new verdict (all: %q)", secretName, newFindings(findings, broken))
		default:
			t.Logf("control: adding a term the tree holds to %s adds %d findings, the first %s", secretName, len(fresh), fresh[0])
		}
		t.Setenv("PATH", refusing+string(os.PathListSeparator)+path)
		refused := onlySteps(runAt(false, keepSecret), secretSteps).Steps
		if err := noneRefusedPassed(refused); err != nil {
			t.Errorf("control: %v", err)
		} else {
			t.Logf("control: a broker that refuses %s leaves its %d results unpassed", secretName, len(refused))
		}
		return
	}
	// A timing row is held to CI as above, and carries its findings; the post-selector controls
	// are the parity runs'.
	if len(timing) > 0 {
		timing["findings"] = findings
		if out := os.Getenv("QUALITY_PARITY_OUT"); out != "" {
			raw, _ := json.MarshalIndent(timing, "", "  ")
			if err := os.WriteFile(filepath.Join(out, "time.json"), raw, 0o644); err != nil {
				t.Fatal(err)
			}
		}
		return
	}
	// The post-selector controls, select-only: each must add a finding the unchanged definitions
	// do not have.
	baseline := runAt(true, nil)
	before := CompareParity(baseline, jobs, full)
	loadPlan := Load
	if load != nil {
		loadPlan = load
	}
	plan, err := loadPlan(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	file, call, input, ok := pickCallInput(plan, baseline)
	if !ok {
		t.Fatal("UNKNOWN: no reusable workflow call passes an input a decided check reads, so the dropped-input control has nothing to drop")
	}
	dropped := CompareParity(runAt(true, func(p *run.CIPlan) error { return DropCallInput(p, file, call, input) }), jobs, full)
	if added := newFindings(before, dropped); len(added) == 0 {
		t.Errorf("control: with %s dropped from the call %s, the comparison found nothing new", input, call)
	} else {
		t.Logf("control: dropping %s from %s adds %d findings, the first %s", input, call, len(added), added[0])
	}
	identity, ok := pickFlip(baseline, jobs, before)
	if !ok {
		t.Fatal("UNKNOWN: no decided check of the run has a condition to flip")
	}
	flipped := CompareParity(runAt(true, func(p *run.CIPlan) error { return FlipCondition(p, identity) }), jobs, full)
	if added := newFindings(before, flipped); len(added) == 0 {
		t.Errorf("control: with %s's condition flipped, the comparison found nothing new", identity)
	} else {
		t.Logf("control: flipping %s adds %d findings, the first %s", identity, len(added), added[0])
	}
}

func countCompared(res run.CIResult) int {
	n := 0
	for _, r := range res.Steps {
		if r.Index >= 0 && (r.Class == string(run.ClassCheck) || r.Class == string(run.ClassCompletion)) {
			n++
		}
	}
	return n
}

func newFindings(before, after []string) []string {
	var out []string
	for _, f := range after {
		if !slices.Contains(before, f) {
			out = append(out, f)
		}
	}
	return out
}

// planIdentity is the definition's identity of a job step's result: the part after the last `>`.
func planIdentity(r run.StepResult) string {
	return r.Identity[strings.LastIndex(r.Identity, ">")+1:]
}

// pickCallInput is a reusable workflow call of the run and one input it passes that a decided
// check of the called workflow reads in its condition.
func pickCallInput(plan run.CIPlan, res run.CIResult) (file, call, input string, ok bool) {
	decided := map[string]bool{}
	for _, r := range res.Steps {
		if r.Index >= 0 && (r.Status == run.StepSelected || r.Status == run.StepNotApplicable) {
			decided[planIdentity(r)] = true
		}
	}
	for _, wf := range plan.Roots {
		for _, j := range wf.Jobs {
			if j.Called == nil {
				continue
			}
			for _, k := range slices.Sorted(maps.Keys(j.With)) {
				for _, s := range plan.Steps {
					if s.Marker.Class == run.ClassCheck && s.File == j.Called.Path && decided[s.Identity] && strings.Contains(s.If, "inputs."+k) {
						return wf.Path, j.ID, k, true
					}
				}
			}
		}
	}
	return "", "", "", false
}

// pickFlip is a check the run selected that the comparison holds to CI with no finding (CI ran
// the same step), by its definition's identity: flipping its condition must add a finding.
func pickFlip(res run.CIResult, jobs []CIJob, before []string) (string, bool) {
	byJob := latest(jobs)
	for _, r := range res.Steps {
		if r.Index < 0 || r.Class != string(run.ClassCheck) || r.Status != run.StepSelected || isLive(r) {
			continue
		}
		job := byJob[r.Job]
		name := fmt.Sprintf("%s: %s (step %d)", r.Job, r.Name, ciNumber(job, r.Index))
		if slices.ContainsFunc(before, func(f string) bool { return strings.HasPrefix(f, name) }) {
			continue
		}
		if s, ok := ciStepAt(job, r.Index); ok && sameStep(r, s) && s.ran() {
			return planIdentity(r), true
		}
	}
	return "", false
}

// mergeGroupParity holds prepush to a merge group's run: it runs the command on the group's own
// head merged into the group's base (the head's parent), whose tree is the group's by
// construction, and compares every check that ran here with the group's verdicts, the lane-only
// ones among them (CompareWithMergeGroup). A head GitHub no longer serves is UNKNOWN.
func mergeGroupParity(t *testing.T, ctx context.Context, gh, repo string, id int64, head, branch string) {
	m := regexp.MustCompile(`^gh-readonly-queue/([^/]+)/pr-([0-9]+)-[0-9a-f]{40}$`).FindStringSubmatch(branch)
	if m == nil {
		t.Fatalf("run %d's branch %q is no merge queue branch", id, branch)
	}
	base := m[1]
	jobs, err := ReadRunJobs(ctx, gh, repo, id)
	if err != nil {
		t.Fatal(err)
	}
	var load func(context.Context, string) (run.CIPlan, error)
	var unclassified []string
	if os.Getenv("QUALITY_PARITY_OVERLAY") == "1" {
		marked, err := Load(ctx, repoRoot(t))
		if err != nil {
			t.Fatal(err)
		}
		load = overlayLoader(marked, &unclassified)
	}
	dir := filepath.Join(t.TempDir(), "legion")
	testgit.Git(t, filepath.Dir(dir), "clone", "-q", "--no-checkout", "--filter=blob:none", "https://github.com/"+repo, dir)
	if out, err := exec.Command("git", "-C", dir, "fetch", "-q", "origin", head).CombinedOutput(); err != nil {
		t.Fatalf("UNKNOWN: GitHub no longer serves the merge group's head %s: %v %s", head, err, out)
	}
	testgit.Git(t, dir, "checkout", "-q", "-B", "pr-"+m[2], head)
	target := strings.TrimSpace(testgit.Git(t, dir, "rev-parse", head+"^1"))
	var stdout, stderr bytes.Buffer
	res, err := Run(ctx, Options{Repo: dir, Target: base, targetCommit: target, GH: gh, load: load}, &stdout, &stderr)
	if err != nil {
		t.Fatalf("prepush: %v\n%s", err, stderr.String())
	}
	tree := strings.TrimSpace(testgit.Git(t, dir, "rev-parse", head+"^{tree}"))
	if res.Selection.TreeID != tree {
		t.Fatalf("the local run checked the tree %s, and the merge group %s", res.Selection.TreeID, tree)
	}
	findings, lane := CompareWithMergeGroup(res, jobs)
	findings = append(findings, unclassifiedFindings(unclassified)...)
	if out := os.Getenv("QUALITY_PARITY_OUT"); out != "" {
		if err := os.MkdirAll(out, 0o755); err != nil {
			t.Fatal(err)
		}
		raw, _ := json.MarshalIndent(res, "", "  ")
		for name, data := range map[string][]byte{"local.json": raw, "ci-jobs.json": evidence(id, jobs), "findings.txt": []byte(strings.Join(findings, "\n") + "\n"), "lane-compared.txt": []byte(strings.Join(lane, "\n") + "\n")} {
			if err := os.WriteFile(filepath.Join(out, name), data, 0o644); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.CopyFS(filepath.Join(out, "logs"), os.DirFS(res.Logs)); err != nil {
			t.Fatal(err)
		}
	}
	for _, f := range findings {
		t.Errorf("parity: %s", f)
	}
	t.Logf("merge group run %d (head %s on %s): %d lane-only checks compared: %s", id, head, target, len(lane), strings.Join(lane, "; "))
}

// writeParityEvidence keeps, under QUALITY_PARITY_OUT when set, the local result, CI's record,
// the findings, what was not compared and the step logs.
func writeParityEvidence(t *testing.T, res run.CIResult, id int64, jobs []CIJob, findings, notCompared []string) {
	t.Helper()
	out := os.Getenv("QUALITY_PARITY_OUT")
	if out == "" {
		return
	}
	if err := os.MkdirAll(out, 0o755); err != nil {
		t.Fatal(err)
	}
	raw, _ := json.MarshalIndent(res, "", "  ")
	for name, data := range map[string][]byte{"local.json": raw, "ci-jobs.json": evidence(id, jobs), "findings.txt": []byte(strings.Join(findings, "\n") + "\n"), "not-compared.txt": []byte(strings.Join(notCompared, "\n") + "\n")} {
		if err := os.WriteFile(filepath.Join(out, name), data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.CopyFS(filepath.Join(out, "logs"), os.DirFS(res.Logs)); err != nil {
		t.Fatal(err)
	}
}

// wpullBase is the base branch of the warm run's pull request, else base.
func wpullBase(p *PullRequest, base string) string {
	if p != nil && p.Base != "" {
		return p.Base
	}
	return base
}

// readMisses is a finding for each read of GitHub the records could not answer but a live job's
// (missFindings), from the misses file the records gh wrote ("" is none).
func readMisses(t *testing.T, path string) []string {
	t.Helper()
	if path == "" {
		return nil
	}
	raw, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	return missFindings(string(raw))
}
