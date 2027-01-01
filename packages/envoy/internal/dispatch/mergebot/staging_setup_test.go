package mergebot_test

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotgithub"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/githubtest"
)

type setupEvidenceReads struct {
	mergebot.StagingReads
	evidence mergebotgithub.Reads
	active   int64
	jobReads *atomic.Int64
	// shown is the run whose checks ChecksAt last answered, and shownAt when they first showed: the
	// checks at the commit are the active run's, in its check suite, completed once the test makes
	// that run active, so a later push sent before then does not take them (pushChecks).
	shown   int64
	shownAt time.Time
}

func (g *setupEvidenceReads) ChecksAt(ctx context.Context, repo, sha string, names []string) ([]mergebot.StagingCheck, []mergewindow.CommitStatus, error) {
	checks, statuses, err := g.StagingReads.ChecksAt(ctx, repo, sha, names)
	if g.shown != g.active {
		g.shown, g.shownAt = g.active, time.Now()
	}
	for i := range checks {
		if checks[i].Status == "completed" {
			checks[i].CompletedAt = g.shownAt
		}
		if checks[i].App == actionsApp {
			checks[i].Suite = g.active
		}
	}
	return checks, statuses, err
}

func (g *setupEvidenceReads) RunJobs(ctx context.Context, repo string, run int64) ([]mergebot.RunJob, error) {
	if run != g.active {
		return g.StagingReads.RunJobs(ctx, repo, run)
	}
	return g.evidence.RunJobs(ctx, repo, run)
}
func (g *setupEvidenceReads) FailedTargets(ctx context.Context, repo string, run mergebot.GroupRun) (mergebot.RunFailures, error) {
	return g.evidence.FailedTargets(ctx, repo, run)
}

func setupEvidence(t *testing.T, r *stagingRig, setupStep, testFailure string, setupFile bool) *setupEvidenceReads {
	t.Helper()
	file := stagingFile(t, "staging-failed-targets.json")
	if testFailure == "unrelated" || testFailure == "timeout_annotation_lost" {
		file = bytes.ReplaceAll(file, []byte("pkg/x.go"), []byte("unrelated/x.go"))
	}
	var zipped bytes.Buffer
	archive := zip.NewWriter(&zipped)
	entry, err := archive.Create(mergebot.FailedTargetsName)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = entry.Write(file); err != nil {
		t.Fatal(err)
	}
	if err = archive.Close(); err != nil {
		t.Fatal(err)
	}
	job := func(id int, name, failedStep string) map[string]any {
		steps := make([]any, 0, 2)
		if failedStep != "Set up job" {
			steps = append(steps, map[string]any{"name": "Set up job", "status": "completed", "conclusion": "success"})
		}
		steps = append(steps, map[string]any{"name": failedStep, "status": "completed", "conclusion": "failure"})
		return map[string]any{"id": id, "check_run_url": fmt.Sprintf("https://api.github.com/repos/%s/check-runs/%d", stagingRepo, id), "name": name, "status": "completed", "conclusion": "failure", "steps": steps}
	}
	jobs := []any{job(501, "setup shard", setupStep), job(503, mergebot.CIOKCheck, "Judge every job of this run")}
	if strings.HasPrefix(testFailure, "timeout_") {
		timeout := job(501, "slow test", mergebot.FailedTargetsStep)
		timeout["conclusion"] = "cancelled"
		started := time.Unix(1, 0).UTC()
		timeout["started_at"], timeout["completed_at"] = started, started.Add(45*time.Minute)
		timeout["steps"] = []any{map[string]any{"name": mergebot.FailedTargetsStep, "status": "completed", "conclusion": "cancelled"}}
		jobs = []any{job(503, mergebot.CIOKCheck, "Judge every job of this run"), timeout}
		if testFailure == "timeout_sibling" {
			jobs = append(jobs, map[string]any{"name": "cancelled sibling", "check_run_url": "https://api.github.com/repos/" + stagingRepo + "/check-runs/505", "status": "completed", "conclusion": "cancelled"})
		}
		if testFailure == "timeout_annotation_lost" {
			jobs = append(jobs, job(502, "test shard", mergebot.FailedTargetsStep))
		}
	} else if testFailure == "ci_only" {
		jobs = []any{job(501, mergebot.CIOKCheck, setupStep), map[string]any{"name": "test-arm64 (1)", "status": "completed", "conclusion": "success"}}
	} else if testFailure != "" && testFailure != "outside_cancel" {
		testJob := job(502, "test shard", mergebot.FailedTargetsStep)
		if testFailure == "duplicate_name" {
			testJob = job(502, "setup shard", "Run tests")
		}
		if conclusion, changed := strings.CutPrefix(testFailure, "conclusion:"); changed {
			testJob["conclusion"] = conclusion
			testJob["steps"] = []any{map[string]any{"name": mergebot.FailedTargetsStep, "status": "completed", "conclusion": conclusion}}
		}
		jobs = append(jobs, testJob)
	}
	if testFailure == "unexplained" {
		jobs = append(jobs, job(504, "unexplained test shard", mergebot.FailedTargetsStep))
	}
	if testFailure == "outside_cancel" {
		jobs = append(jobs, map[string]any{"id": 504, "name": "cancelled sibling", "status": "completed", "conclusion": "cancelled"})
	}
	var jobReads, annotationReads atomic.Int64
	var base string
	base = githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, req *http.Request) {
		permissions := map[string]string{"actions": "read", "checks": "read", "contents": "read", "metadata": "read", "pull_requests": "read"}
		switch {
		case req.URL.Path == "/repos/"+stagingRepo+"/installation", req.URL.Path == "/app/installations/1":
			_ = json.NewEncoder(w).Encode(map[string]any{"id": 1, "permissions": permissions})
		case req.URL.Path == "/app/installations/1/access_tokens":
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"token": "ghs_read", "expires_at": time.Now().Add(time.Hour).Format(time.RFC3339), "permissions": permissions})
		case strings.HasSuffix(req.URL.Path, "/attempts/1/jobs"):
			jobReads.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"total_count": len(jobs), "jobs": jobs})
		case strings.HasSuffix(req.URL.Path, "/artifacts"):
			var artifacts []any
			for _, id := range []int{501, 502} {
				if id == 501 && !setupFile || id == 502 && (testFailure == "" || testFailure == "outside_cancel" || testFailure == "ci_only" || strings.HasPrefix(testFailure, "conclusion:") || strings.HasPrefix(testFailure, "timeout_") && testFailure != "timeout_annotation_lost") {
					continue
				}
				artifacts = append(artifacts, map[string]any{"id": id, "name": fmt.Sprintf("bazel-failed-%d", id), "size_in_bytes": zipped.Len(), "digest": fmt.Sprintf("sha256:%x", sha256.Sum256(zipped.Bytes()))})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"total_count": len(artifacts), "artifacts": artifacts})
		case req.URL.Path == "/repos/"+stagingRepo+"/check-runs/501/annotations":
			if testFailure == "timeout_unread" || testFailure == "timeout_annotation_lost" && annotationReads.Add(1) > 1 {
				w.WriteHeader(http.StatusForbidden)
			} else {
				_ = json.NewEncoder(w).Encode([]any{map[string]any{"message": "The job running on runner 'Hosted Agent' has exceeded the maximum execution time of 45 minutes."}})
			}
		case req.URL.Path == "/repos/"+stagingRepo+"/check-runs/505/annotations":
			_, _ = w.Write([]byte("[]"))
		case strings.HasSuffix(req.URL.Path, "/zip"):
			http.Redirect(w, req, base+"/storage/failed", http.StatusFound)
		case req.URL.Path == "/storage/failed":
			_, _ = w.Write(zipped.Bytes())
		default:
			t.Errorf("unexpected setup evidence read: %s", req.URL.Path)
			http.Error(w, "unexpected request", http.StatusBadRequest)
		}
	}})
	_, pem := githubtest.Key(t)
	client, err := githubapp.New(&auth.AppConfig{ClientID: "Iv1.setup", PEM: pem}, base, ownTransport(t))
	if err != nil {
		t.Fatal(err)
	}
	g := &setupEvidenceReads{StagingReads: r.g, evidence: mergebotgithub.New(client).ForStaging(r.b.Log), active: 100, jobReads: &jobReads}
	r.b.StagingGitHub = g
	// GitHub holds a check run at the staging commit for each of these jobs, by its name from
	// GitHub Actions, beside the rig's other required checks, passed; each check is the active run's.
	checks := []mergebot.StagingCheck{{ID: 7, Name: "pr-title", App: actionsApp, Status: "completed", Conclusion: "success"}}
	for i, raw := range jobs {
		job := raw.(map[string]any)
		id, ok := job["id"].(int)
		if !ok {
			id = 9000 + i
		}
		name, _ := job["name"].(string)
		status, _ := job["status"].(string)
		conclusion, _ := job["conclusion"].(string)
		checks = append(checks, mergebot.StagingCheck{ID: int64(id), Name: name, App: actionsApp, Status: status, Conclusion: conclusion})
	}
	r.g.mu.Lock()
	r.g.checks = map[string][]mergebot.StagingCheck{"sha": checks}
	r.g.statuses = map[string][]mergewindow.CommitStatus{"sha": {{Context: "legion-verdict", State: "success"}}}
	r.g.actionsRuns = func(ids []int64) []mergebot.GroupRun {
		if len(ids) == 0 {
			return nil
		}
		return []mergebot.GroupRun{{ID: g.active, Attempt: 1}}
	}
	r.g.mu.Unlock()
	if r.d.ended == nil {
		r.d.ended = map[int64]string{}
	}
	r.d.ended[100] = "failure"
	return g
}

func TestStagingSetupOnlyFailureRecoversTheSameCommitWithTheCancelBound(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	holdRecoveryPushes(r)
	g := setupEvidence(t, r, "Set up Bazel", "", false)
	for _, run := range []int64{100, 200, 300} {
		g.active = run
		r.step(t)
	}
	st := r.first(t)
	if st.Verdict != mergebot.StagingCancelledThrice || len(st.Pushes) != 3 || st.Cancels["setup shard"] != 3 {
		t.Fatalf("setup failure did not take the bounded infrastructure recovery: %+v; %s", st, r.logs.String())
	}
	for i, sent := range r.builder.sent {
		if sent.ExpectSHA != "sha" || sent.Ref != fmt.Sprintf("automation/merge-bot/%s/%d", st.ID, i+1) {
			t.Fatalf("setup recovery changed the commit or ref sequence: %+v", sent)
		}
	}
	hold, err := r.s.StagingHold(t.Context(), stagingRepo, st.Members)
	if err != nil || hold.Count != 0 {
		t.Fatalf("infrastructure failure acquired an unknown hold: %+v %v", hold, err)
	}
	cooldowns, err := r.s.StagingMemberCooldowns(t.Context(), stagingRepo, st.Members)
	if err != nil || len(cooldowns) != len(st.Members) || slices.ContainsFunc(st.Members, func(m mergebot.Member) bool { return !cooldowns[m.Number].Active }) {
		t.Fatalf("third setup cancellation has no cooldown for every member: %+v %v", cooldowns, err)
	}
	r.step(t)
	if len(r.builder.sent) != 3 || len(r.all(t)) != 1 {
		t.Fatal("setup failure restaged during its cooldown")
	}
}

func TestStagingSetupDoesNotEraseTestFailureAuthority(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"named", "flaky", "unexplained", "unrelated", "setup_file"} {
		t.Run(kind, func(t *testing.T) {
			r := newStagingRig(t)
			holdRecoveryPushes(r)
			testFailure := kind
			if kind == "setup_file" {
				testFailure = ""
			}
			setupEvidence(t, r, "Set up Bazel", testFailure, kind == "setup_file")
			r.step(t)
			st := r.first(t)
			if kind == "named" {
				left := recoveryLeft(t, r)
				if st.Verdict != mergebot.StagingLeaves || len(left) != 1 || left[0].Number != 2 || left[0].Reason != mergebot.LeftOwnFailure {
					t.Fatalf("setup failure erased the independently implicated member: %+v %+v; %s", st, left, r.logs.String())
				}
			} else if st.Verdict == mergebot.StagingPassed || st.Verdict == mergebot.StagingLands {
				t.Fatalf("incomplete setup work authorized landing: %+v", st)
			}
			if kind == "unexplained" {
				left := recoveryLeft(t, r)
				if st.Verdict != mergebot.StagingLeaves || len(st.Pushes) != 1 || len(left) != 1 || left[0].Number != 2 || left[0].Reason != mergebot.LeftOwnFailure {
					t.Fatalf("a setup recovery or retry erased the test failure, or the unexplained job hid #2, whom //pkg:x_test proves: %+v %+v; %s", st, left, r.logs.String())
				}
			}
			if kind == "flaky" && (len(st.Pushes) != 1 || st.Verdict != mergebot.StagingLeaves) {
				t.Fatalf("a failed input key alone started a retry or erased blame: %+v", st)
			}
			if kind == "unrelated" && (len(st.Pushes) != 2 || st.Pushes[1].Reason != mergebot.PushRunsAgain || st.Cancels["setup shard"] != 1) {
				t.Fatalf("unfinished setup work was not counted beside the unrelated test: %+v", st)
			}
			if kind == "setup_file" && (st.Verdict != mergebot.StagingSplits || len(st.Pushes) != 1) {
				t.Fatalf("a setup step with a target file bypassed normal cause rules: %+v", st)
			}
		})
	}
}

func TestStagingSetupUsesWorkflowStepIdentityNotMessageWords(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		step    string
		recover bool
	}{
		{"Set up job", true},
		{"Initialize containers", true},
		{"Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1", true},
		{"Read the Go version go.work names", true},
		{"Run actions/cache/restore@55cc8345863c7cc4c66a329aec7e433d2d1c52a9", true},
		{"Read what this leg's part needs", true},
		{"Read whether this leg runs a test that reads the build graph", true},
		{"Write the build graph for this leg's tests that read it", true},
		{"Read the service's settings back", true},
		{"Check the service allows the tests' Dispatch processes", true},
		{"Stop when the queue no longer holds this run's group", true},
		{"Run ./.github/actions/install-elan", true},
		{"Stop containers", true},
		{"Complete job", true},
		{"Post Set up Bazel", true},
		{"Post Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1", true},
		{"Post Run ./.github/actions/setup-bun", true},
		{"Keep this leg's evidence", true},
		{"Warn that this leg's evidence was not kept", true},
		{"Post Judge this leg", false},
		{"Keep the ordinary run's evidence", false},
		{"Install pinned Quint for model replay", false},
		{"Upload the go test events", false},
		{"Restore the previous build", false},
		{"Run docker/login-action@dbcb813823bdd20940b903addbd779551569679f", false},
		{"Check the cache setup contract", false},
		{"Set up job diagnostics", false},
		{mergebot.FailedTargetsStep, false},
	} {
		t.Run(tc.step, func(t *testing.T) {
			r := newStagingRig(t)
			holdRecoveryPushes(r)
			setupEvidence(t, r, tc.step, "", false)
			r.step(t)
			st := r.first(t)
			if tc.recover {
				if len(st.Pushes) != 2 || st.Pushes[1].Reason != mergebot.PushOutsideCancel || st.Cancels["setup shard"] != 1 || st.Verdict != "" {
					t.Fatalf("known setup failure was not recovered: %+v", st)
				}
			} else if len(st.Pushes) != 1 || st.Verdict != mergebot.StagingSplits {
				t.Fatalf("unrecognized or test work bypassed normal cause rules: %+v", st)
			}
		})
	}
}

func TestStagingUnrelatedFailFastRestartsOnItsSingleJobsRead(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	holdRecoveryPushes(r)
	g := setupEvidence(t, r, "Check the cache setup contract", "outside_cancel", false)
	r.step(t)
	st := r.first(t)
	if len(st.Pushes) != 2 || st.Pushes[1].Reason != mergebot.PushOutsideCancel || st.Cancels["cancelled sibling"] != 1 {
		t.Fatalf("ordinary fail-fast work no longer recovered in its observing step: %+v", st)
	}
	if reads := g.jobReads.Load(); reads != 1 {
		t.Fatalf("ordinary fail-fast recovery made %d jobs reads, want the single observing read", reads)
	}
}

func TestStagingSetupEvidenceUsesCheckRunIdentity(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	holdRecoveryPushes(r)
	setupEvidence(t, r, "Run actions/checkout", "duplicate_name", false)
	r.step(t)
	st := r.first(t)
	if st.Verdict != mergebot.StagingSplits || len(st.Pushes) != 1 || len(st.Cancels) != 0 || len(recoveryLeft(t, r)) != 0 {
		t.Fatalf("a setup job's display name hid different failed work: %+v; %s", st, r.logs.String())
	}
}
