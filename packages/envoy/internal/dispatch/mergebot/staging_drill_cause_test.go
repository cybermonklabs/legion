package mergebot_test

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/githubapptest"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotgithub"
	"github.com/sjawhar/envoy/internal/githubtest"
)

// The recorded drill (mergebotgithub/testdata/drill, its README) is a real merge-bot staging push
// of ci.yaml whose added test, //tools/bazelci/cmd/failed-targets/testdata/drill:drill_test,
// fails, beside legs that failed for reasons of their own: GitHub's attempt-1 jobs of the run
// (jobs.json), its artifact listing (artifacts.json) and each failed leg's
// bazel-failed-<check run id> zip. These tests serve it, as run 100, to the bot's real reader, and
// judge it through the staging loop.
const (
	drillDir    = "mergebotgithub/testdata/drill"
	drillScript = "tools/bazelci/cmd/failed-targets/testdata/drill/drill_test.sh"
	// The two steps that write and keep a leg's failed-target file; a ci.yaml without the writer
	// has neither.
	drillWriteStep = "Write this leg's failed targets for the merge bot"
	drillKeepStep  = "Keep this leg's failed targets for the merge bot"
	// A setup step of every test leg, which recovery restarts.
	drillSetupStep = "Set up Bazel"
	// drillLoadedStarlark is the macro file the drill test's BUILD file loads (harness_test).
	drillLoadedStarlark = "bazel/sh/defs.bzl"
	// drillUnloadedStarlark is a macro file of one package, which no failed target of the drill
	// loads and MODULE.bazel does not load.
	drillUnloadedStarlark = "packages/envoy/cmd/listener/test_groups.bzl"
)

// drillShape is what a scenario serves of the recorded run. Every shape but drillWholeRun serves
// each job that failed for a reason of its own (a test leg's own test, a native envoy-go leg,
// ci-ok's verdict over them) as passed, and drops those legs' failed-target files, so each
// scenario judges the drill leg's failure alone; drillWholeRun is the control that the run as
// recorded, with native legs that keep no failed-target file, splits the group.
type drillShape int

const (
	// drillAsRecorded serves the drill leg as ci.yaml with the writer ran it.
	drillAsRecorded drillShape = iota
	// drillWithoutWriter serves the drill leg as a ci.yaml without the writer would have left it:
	// its steps without the writer's two, and no bazel-failed artifact.
	drillWithoutWriter
	// drillSetupFailure serves the drill leg as one that failed in its setup step: that step and
	// the verdict, which runs always(), failed, every step between them was skipped, so the
	// ordinary run left no BEP and the leg uploaded no failed-target file.
	drillSetupFailure
	// drillWholeRun serves the run as recorded.
	drillWholeRun
)

// drillRecord is the recorded run: its jobs and artifacts as GitHub listed them, the zip of each
// bazel-failed artifact by its id (failed.zip is the drill leg's, artifact-<id>.zip each other
// failed leg's), and the drill leg's check run id, which names its artifact.
type drillRecord struct {
	jobs      []map[string]any
	artifacts []map[string]any
	zips      map[string][]byte
	drillLeg  string
}

func readDrill(t *testing.T) drillRecord {
	t.Helper()
	read := func(name string, into any) []byte {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(drillDir, name))
		if err != nil {
			t.Fatalf("the recorded drill's %s: %v", name, err)
		}
		if into != nil {
			if err := json.Unmarshal(data, into); err != nil {
				t.Fatalf("the recorded drill's %s: %v", name, err)
			}
		}
		return data
	}
	var jobs struct {
		Jobs []map[string]any `json:"jobs"`
	}
	var artifacts struct {
		Artifacts []map[string]any `json:"artifacts"`
	}
	read("jobs.json", &jobs)
	read("artifacts.json", &artifacts)
	failed := read("failed.zip", nil)
	zips := map[string][]byte{}
	drillLeg := ""
	for _, a := range artifacts.Artifacts {
		name, _ := a["name"].(string)
		if !strings.HasPrefix(name, mergebot.FailedTargetsArtifactPrefix) {
			continue
		}
		id := strconv.FormatInt(int64(a["id"].(float64)), 10)
		if a["digest"] == fmt.Sprintf("sha256:%x", sha256.Sum256(failed)) {
			zips[id], drillLeg = failed, strings.TrimPrefix(name, mergebot.FailedTargetsArtifactPrefix)
		} else {
			zips[id] = read("artifact-"+id+".zip", nil)
		}
	}
	if drillLeg == "" {
		t.Fatal("the recorded drill lists no artifact whose digest is failed.zip's")
	}
	return drillRecord{jobs: jobs.Jobs, artifacts: artifacts.Artifacts, zips: zips, drillLeg: drillLeg}
}

// isDrillLeg reports whether job is the drill's leg, by the check run its URL names.
func (d drillRecord) isDrillLeg(job map[string]any) bool {
	url, _ := job["check_run_url"].(string)
	return strings.HasSuffix(url, "/check-runs/"+d.drillLeg)
}

func stepsOf(job map[string]any) []map[string]any {
	raw, _ := job["steps"].([]any)
	steps := make([]map[string]any, 0, len(raw))
	for _, s := range raw {
		if step, ok := s.(map[string]any); ok {
			steps = append(steps, step)
		}
	}
	return steps
}

// passed is a copy of job as one that passed: each failed step succeeded.
func passed(job map[string]any) {
	job["conclusion"] = "success"
	steps := stepsOf(job)
	out := make([]any, len(steps))
	for i, step := range steps {
		copied := map[string]any{}
		for k, v := range step {
			copied[k] = v
		}
		if copied["conclusion"] == "failure" {
			copied["conclusion"] = "success"
		}
		out[i] = copied
	}
	job["steps"] = out
}

// shaped is the recorded run as shape serves it: a copy of its jobs and artifacts.
func (d drillRecord) shaped(t *testing.T, shape drillShape) ([]map[string]any, []map[string]any) {
	t.Helper()
	jobs := make([]map[string]any, len(d.jobs))
	drill := -1
	for i, job := range d.jobs {
		copied := make(map[string]any, len(job))
		for k, v := range job {
			copied[k] = v
		}
		jobs[i] = copied
		if d.isDrillLeg(job) {
			drill = i
		}
	}
	if drill < 0 || jobs[drill]["conclusion"] != "failure" {
		t.Fatalf("the recorded drill has no failed job of check run %s", d.drillLeg)
	}
	artifacts := slices.Clone(d.artifacts)
	if shape == drillWholeRun {
		return jobs, artifacts
	}
	for i, job := range jobs {
		if i != drill && job["conclusion"] == "failure" {
			passed(job)
		}
	}
	keep := mergebot.FailedTargetsArtifactPrefix + d.drillLeg
	if shape != drillAsRecorded {
		keep = ""
	}
	artifacts = slices.DeleteFunc(artifacts, func(a map[string]any) bool {
		name, _ := a["name"].(string)
		return strings.HasPrefix(name, mergebot.FailedTargetsArtifactPrefix) && name != keep
	})
	if shape == drillAsRecorded {
		return jobs, artifacts
	}
	steps := stepsOf(jobs[drill])
	out := make([]any, 0, len(steps))
	setup := false
	for _, step := range steps {
		name, _ := step["name"].(string)
		if name == drillWriteStep || name == drillKeepStep {
			continue
		}
		copied := map[string]any{}
		for k, v := range step {
			copied[k] = v
		}
		if shape == drillSetupFailure {
			switch {
			case name == drillSetupStep:
				copied["conclusion"], setup = "failure", true
			case name == mergebot.FailedTargetsStep:
				copied["conclusion"] = "failure"
			case setup:
				copied["conclusion"] = "skipped"
			}
		}
		out = append(out, copied)
	}
	if shape == drillSetupFailure && !setup {
		t.Fatalf("the recorded drill leg has no step %q", drillSetupStep)
	}
	jobs[drill]["steps"] = out
	return jobs, artifacts
}

// drillReads is the bot's staging reads with run 100 served from the recorded drill through the
// real reader, each member's change from changes, and, where blind, a reader that returns each
// failed job with no file and no setup evidence (the planted fault).
type drillReads struct {
	mergebot.StagingReads
	evidence mergebotgithub.Reads
	changes  map[int][]string
	blind    bool
}

func (g *drillReads) RunJobs(ctx context.Context, repo string, run int64) ([]mergebot.RunJob, error) {
	if run != 100 {
		return g.StagingReads.RunJobs(ctx, repo, run)
	}
	return g.evidence.RunJobs(ctx, repo, run)
}

func (g *drillReads) FailedTargets(ctx context.Context, repo string, run mergebot.GroupRun) (mergebot.RunFailures, error) {
	failures, err := g.evidence.FailedTargets(ctx, repo, run)
	if g.blind {
		for i := range failures.Jobs {
			failures.Jobs[i].TargetsFile, failures.Jobs[i].SetupOnly = nil, false
		}
	}
	return failures, err
}

func (g *drillReads) Changes(_ context.Context, _ string, n int, _ string) (mergebot.MemberChange, error) {
	files, ok := g.changes[n]
	if !ok {
		files = []string{fmt.Sprintf("other/%d.go", n)}
	}
	return mergebot.MemberChange{Number: n, Files: files}, nil
}

func drillRig(t *testing.T, shape drillShape, changes map[int][]string, blind bool) *stagingRig {
	t.Helper()
	r := newStagingRig(t)
	holdRecoveryPushes(r)
	record := readDrill(t)
	jobs, artifacts := record.shaped(t, shape)
	var base string
	base = githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, req *http.Request) {
		permissions := map[string]string{"actions": "read", "checks": "read", "contents": "read", "metadata": "read", "pull_requests": "read"}
		switch {
		case req.URL.Path == "/repos/"+stagingRepo+"/installation", req.URL.Path == "/app/installations/1":
			_ = json.NewEncoder(w).Encode(map[string]any{"id": 1, "permissions": permissions})
		case req.URL.Path == "/app/installations/1/access_tokens":
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"token": "ghs_read", "expires_at": time.Now().Add(time.Hour).Format(time.RFC3339), "permissions": permissions})
		case req.URL.Path == "/repos/"+stagingRepo+"/actions/runs/100/attempts/1/jobs":
			_ = json.NewEncoder(w).Encode(map[string]any{"total_count": len(jobs), "jobs": jobs})
		case req.URL.Path == "/repos/"+stagingRepo+"/actions/runs/100/artifacts":
			_ = json.NewEncoder(w).Encode(map[string]any{"total_count": len(artifacts), "artifacts": artifacts})
		case strings.HasPrefix(req.URL.Path, "/repos/"+stagingRepo+"/check-runs/") && strings.HasSuffix(req.URL.Path, "/annotations"):
			_, _ = w.Write([]byte("[]"))
		case strings.HasPrefix(req.URL.Path, "/repos/"+stagingRepo+"/actions/artifacts/") && strings.HasSuffix(req.URL.Path, "/zip"):
			id := strings.TrimSuffix(strings.TrimPrefix(req.URL.Path, "/repos/"+stagingRepo+"/actions/artifacts/"), "/zip")
			if record.zips[id] == nil {
				t.Errorf("the drill read artifact %s, which the recording holds no zip of", id)
				http.NotFound(w, req)
				return
			}
			http.Redirect(w, req, base+"/storage/"+id, http.StatusFound)
		case strings.HasPrefix(req.URL.Path, "/storage/") && record.zips[strings.TrimPrefix(req.URL.Path, "/storage/")] != nil:
			_, _ = w.Write(record.zips[strings.TrimPrefix(req.URL.Path, "/storage/")])
		default:
			t.Errorf("unexpected drill read: %s", req.URL.Path)
			http.Error(w, "unexpected request", http.StatusBadRequest)
		}
	}})
	_, pem := githubapptest.Key(t)
	client, err := githubapp.New(&auth.AppConfig{ClientID: "Iv1.drill", PEM: pem}, base)
	if err != nil {
		t.Fatal(err)
	}
	r.b.StagingGitHub = &drillReads{StagingReads: r.g, evidence: mergebotgithub.New(client).ForStaging(r.b.Log), changes: changes, blind: blind}
	if r.d.ended == nil {
		r.d.ended = map[int64]string{}
	}
	r.d.ended[100] = "failure"
	return r
}

// The cause path end to end, on what a real ci.yaml run uploaded. Each scenario's control is the
// same run as a ci.yaml without the writer would have left it, with no failed-target file: its
// cause is unknown, and the group splits. The planted fault, a reader that returns no file and no
// setup evidence, turns each into an unknown cause too.
func TestMergeBotCausePathOnARecordedDrill(t *testing.T) {
	t.Parallel()
	ownChange := map[int][]string{2: {drillScript}}
	for _, tc := range []struct {
		name    string
		shape   drillShape
		changes map[int][]string
		blind   bool
		check   func(*testing.T, *stagingRig, mergebot.Staging)
	}{
		{name: "the member whose own test failed leaves", changes: ownChange, check: func(t *testing.T, r *stagingRig, st mergebot.Staging) {
			left := recoveryLeft(t, r)
			if st.Verdict != mergebot.StagingLeaves || len(left) != 1 || left[0].Number != 2 || left[0].Reason != mergebot.LeftOwnFailure || left[0].Test != "//tools/bazelci/cmd/failed-targets/testdata/drill:drill_test" {
				t.Fatalf("%s, left %+v; want #2 to leave for the drill's test; %s", drillOutcome(st), left, r.logs.String())
			}
		}},
		{name: "a failure no member reaches lands", check: func(t *testing.T, r *stagingRig, st mergebot.Staging) {
			if st.Verdict != mergebot.StagingLands {
				t.Fatalf("%s; want it to land; %s", drillOutcome(st), r.logs.String())
			}
		}},
		// A macro file of a package no failed test's closure loads, and no file MODULE.bazel loads,
		// is no input of any failed target: an edit to it lands with the group. Before the writer
		// read each target's package loads, every .bzl file was global, and such an edit left.
		{name: "an edit to Starlark no failed test's package loads lands", changes: map[int][]string{2: {drillUnloadedStarlark}}, check: func(t *testing.T, r *stagingRig, st mergebot.Staging) {
			if st.Verdict != mergebot.StagingLands {
				t.Fatalf("%s, left %+v; want it to land; %s", drillOutcome(st), recoveryLeft(t, r), r.logs.String())
			}
		}},
		{name: "control: an edit to Starlark the drill test's package loads leaves", changes: map[int][]string{2: {drillLoadedStarlark}}, check: func(t *testing.T, r *stagingRig, st mergebot.Staging) {
			left := recoveryLeft(t, r)
			if st.Verdict != mergebot.StagingLeaves || len(left) != 1 || left[0].Number != 2 || left[0].Reason != mergebot.LeftOwnFailure {
				t.Fatalf("%s, left %+v; want #2 to leave; %s", drillOutcome(st), left, r.logs.String())
			}
		}},
		{name: "a setup-only failure runs again", shape: drillSetupFailure, check: func(t *testing.T, r *stagingRig, st mergebot.Staging) {
			if st.Verdict != "" || len(st.Pushes) != 2 || st.Pushes[1].Reason != mergebot.PushOutsideCancel {
				t.Fatalf("%s; want the same commit pushed again, with no verdict; %s", drillOutcome(st), r.logs.String())
			}
		}},
		{name: "control: the own test with no file splits", shape: drillWithoutWriter, changes: ownChange, check: wantDrillSplit},
		{name: "control: the unreached failure with no file splits", shape: drillWithoutWriter, check: wantDrillSplit},
		{name: "fault: a blind reader splits the own test", changes: ownChange, blind: true, check: wantDrillSplit},
		{name: "fault: a blind reader splits the unreached failure", blind: true, check: wantDrillSplit},
		{name: "fault: a blind reader splits the setup failure", shape: drillSetupFailure, blind: true, check: wantDrillSplit},
		{name: "control: the whole recorded run, whose failed native legs keep no file, splits", shape: drillWholeRun, changes: ownChange, check: wantDrillSplit},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := drillRig(t, tc.shape, tc.changes, tc.blind)
			r.step(t)
			tc.check(t, r, r.first(t))
		})
	}
}

func wantDrillSplit(t *testing.T, r *stagingRig, st mergebot.Staging) {
	t.Helper()
	if st.Verdict != mergebot.StagingSplits || len(recoveryLeft(t, r)) != 0 {
		t.Fatalf("%s; want an unknown cause that splits the group; %s", drillOutcome(st), r.logs.String())
	}
}

// drillOutcome is what a scenario's staging came to: its verdict and the reason of each push.
func drillOutcome(st mergebot.Staging) string {
	reasons := make([]string, len(st.Pushes))
	for i, push := range st.Pushes {
		reasons[i] = push.Reason
	}
	return fmt.Sprintf("verdict %q, pushes %v, cancels %v", st.Verdict, reasons, st.Cancels)
}
