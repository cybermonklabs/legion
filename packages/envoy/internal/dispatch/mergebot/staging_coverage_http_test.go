package mergebot_test

import (
	"encoding/json"
	"fmt"
	"net/http"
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

func TestAStagingRunThatFinishesDuringACoverageLossKeepsItsGitHubEvidence(t *testing.T) {
	t.Parallel()
	testStagingResultAcrossCoverageLoss(t, false)
}

func TestAStagingTimeoutThatFinishesDuringACoverageLossKeepsItsGitHubEvidence(t *testing.T) {
	t.Parallel()
	testStagingResultAcrossCoverageLoss(t, true)
}

const coverageTimeoutJob = "page-two staging timeout"

func testStagingResultAcrossCoverageLoss(t *testing.T, failed bool) {
	t.Helper()
	verdict, conclusionReads := mergebot.StagingPassed, 4
	if failed {
		verdict, conclusionReads = mergebot.StagingUnknown, 7
	}
	var baseline []int
	var draftCleanup int
	names := []string{"covered", "coverage_lost"}
	if failed {
		names = append(names, "other_unjudged_input", "draft_covered", "draft_at_repair")
	}
	for _, name := range names {
		t.Run(name, func(t *testing.T) {
			otherUnjudged := name == "other_unjudged_input"
			coveredDraft := name == "draft_covered"
			draft := coveredDraft || name == "draft_at_repair"
			missing := name != "covered" && !coveredDraft
			wantVerdict := verdict
			if draft {
				wantVerdict = mergebot.StagingNotReady
			}
			r := newStagingRig(t)
			r.group.Members = r.group.Members[:1]
			r.readiness.Snapshot.PullRequests = r.readiness.Snapshot.PullRequests[:1]
			r.readiness.Evaluation.Admissions = r.readiness.Evaluation.Admissions[:1]
			r.recordGroup(t)
			r.g.jobs[100] = []mergebot.RunJob{{Name: mergebot.CIOKCheck, Status: "in_progress"}}
			r.step(t)
			first := r.first(t)
			if first.Verdict != "" || len(first.Pushes) != 1 || first.Pushes[0].Run != 100 || !first.Pushes[0].CompletedAt.IsZero() {
				t.Fatalf("staging did not start with run 100 active: %+v", first)
			}

			counter, finish := stagingCoverageGitHub(t, first, failed, draft)
			step := func(phase string) int {
				t.Helper()
				before := len(counter.Requests())
				mergebot.StagingStepForTest(t.Context(), r.b, stagingRepo)
				requests := counter.Requests()[before:]
				var gets int
				for _, req := range requests {
					if req.Method == http.MethodGet {
						gets++
					} else if phase != "warm" || !strings.HasSuffix(req.Path, "/access_tokens") {
						t.Errorf("%s: unexpected %s %s", phase, req.Method, req.Path)
					}
				}
				t.Logf("%s: %d GitHub GETs", phase, gets)
				return gets
			}
			r.b.StagingGitHub = finish.reads
			step("warm")
			if gets := step("quiet"); gets != 3 {
				t.Fatalf("quiet: got %d GETs, want one run list and two jobs pages; bot log:\n%s", gets, r.logs.String())
			}
			snapshot, evaluation := r.readiness.Snapshot, r.readiness.Evaluation
			if missing {
				pull := snapshot.PullRequests[0]
				pull.ChecksHead, pull.Unread = "", []string{mergewindow.UnreadChecks}
				snapshot.PullRequests = []mergewindow.PullRequest{pull}
				evaluation.InputFingerprint += "-coverage-lost"
				evaluation.Admissions = nil
				evaluation.WaitingForStatusCoverage = failed && !otherUnjudged
				mergebot.StagingEvaluationForTest(r.b, stagingRepo, snapshot, evaluation)
			}
			phases := []string{"loss", "conclusion", "held", "repair", "cleanup"}
			counts := []int{step(phases[0])}
			if coveredDraft {
				snapshot.PullRequests[0].Draft = true
				mergebot.StagingEvaluationForTest(r.b, stagingRepo, snapshot, evaluation)
			}
			finish.completed.Store(true)
			counts = append(counts, step(phases[1]))
			if got := r.first(t); got.Pushes[0].CompletedAt.IsZero() || missing && got.Verdict != "" {
				t.Fatalf("bad conclusion of run 100 with missing coverage %t: %+v", missing, got)
			}
			if failed && missing {
				bot := r.b
				r.b = &mergebot.Bot{Modes: bot.Modes, Store: r.s, Stagings: r.s, StagingGitHub: finish.reads,
					Builder: r.builder, Tokens: r.tokens, Teller: bot.Teller, Log: bot.Log}
				mergebot.StagingEvaluationForTest(r.b, stagingRepo, snapshot, evaluation)
			}
			counts = append(counts, step(phases[2]))
			repaired := r.readiness.Snapshot
			if name == "draft_at_repair" {
				repaired.PullRequests[0].Draft = true
			}
			mergebot.StagingEvaluationForTest(r.b, stagingRepo, repaired, r.readiness.Evaluation)
			counts = append(counts, step(phases[3]))
			if all := r.all(t); len(all) != 1 || all[0].ID != first.ID || all[0].Verdict != wantVerdict || all[0].EndedAt.IsZero() {
				t.Fatalf("the original staging did not reach %s exactly once: %+v", wantVerdict, all)
			}
			if wantVerdict == mergebot.StagingUnknown {
				var reason string
				err := r.p.QueryRow(t.Context(), `select unknown_reason from merge_bot_stagings where id=$1`, first.ID).Scan(&reason)
				if err != nil || !strings.Contains(reason, coverageTimeoutJob) {
					t.Fatalf("staging lost the timeout on the second job page: reason=%q err=%v", reason, err)
				}
			}
			if _, err := r.p.Exec(t.Context(), `update merge_bot_stagings set ended_at=now()-interval '7 hours' where id=$1`, first.ID); err != nil {
				t.Fatal(err)
			}
			counts = append(counts, step(phases[4]))
			if len(r.builder.deleted) != 1 || r.builder.deleted[0] != first.Pushes[0].Ref {
				t.Fatalf("cleanup deleted refs %v, want %s", r.builder.deleted, first.Pushes[0].Ref)
			}
			if coveredDraft {
				draftCleanup = counts[4]
				if draftCleanup != 1 {
					t.Fatalf("the covered draft cleanup sent %d GETs, want one pull request read", draftCleanup)
				}
				return
			}
			if !missing {
				baseline = counts
				if baseline[1] != conclusionReads {
					t.Fatalf("the covered conclusion counted %d GETs, want %d", baseline[1], conclusionReads)
				}
				return
			}
			if otherUnjudged {
				if counts[1] != 4 || counts[2] != 3 {
					t.Fatalf("ordinary unjudged input read failure diagnostics early: conclusion=%d held=%d", counts[1], counts[2])
				}
				return
			}
			if len(baseline) != len(phases) {
				t.Fatal("the covered control did not measure every phase")
			}
			for i, phase := range phases {
				want := baseline[i]
				if draft && phase == "cleanup" {
					want = draftCleanup
				}
				if counts[i] > want {
					t.Errorf("%s: coverage loss sent %d GETs, covered staging sent %d", phase, counts[i], want)
				}
			}
		})
	}
}

type stagingCoverageRun struct {
	reads     mergebotgithub.Reads
	completed atomic.Bool
}

func stagingCoverageGitHub(t *testing.T, stage mergebot.Staging, failed, draft bool) (*githubtest.Counter, *stagingCoverageRun) {
	t.Helper()
	run := &stagingCoverageRun{}
	push := stage.Pushes[0]
	stamp := time.Now().UTC().Format(time.RFC3339)
	counter := githubtest.NewCounter(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		status, code, conclusion := "in_progress", http.StatusOK, any(nil)
		if run.completed.Load() {
			status, conclusion = "completed", "success"
			if failed {
				conclusion = "timed_out"
			}
		}
		var body any
		repo := "/repos/" + stage.Repo
		switch r.Method + " " + r.URL.Path {
		case "GET " + repo + "/installation":
			body = map[string]any{"id": 1, "permissions": granted}
		case "POST /app/installations/1/access_tokens":
			code = http.StatusCreated
			var asked struct {
				Permissions map[string]string `json:"permissions"`
			}
			if err := json.NewDecoder(r.Body).Decode(&asked); err != nil {
				t.Errorf("decode staging token request: %v", err)
			}
			body = map[string]any{"token": "ghs_staging_coverage", "expires_at": time.Now().Add(time.Hour).UTC().Format(time.RFC3339), "permissions": asked.Permissions}
		case "GET " + repo + "/actions/workflows/ci.yaml/runs":
			if q := r.URL.Query(); q.Get("head_sha") != stage.SHA || q.Get("event") != "push" {
				githubtest.Unexpected(t, w, r)
				return
			}
			body = map[string]any{"total_count": 1, "workflow_runs": []any{map[string]any{
				"id": push.Run, "head_sha": stage.SHA, "head_branch": push.Ref, "event": "push", "run_attempt": 1,
				"status": status, "conclusion": conclusion, "created_at": stamp, "updated_at": stamp,
				"actor": map[string]any{"login": "staging-coverage[bot]"}, "repository": map[string]any{"full_name": stage.Repo},
			}}}
		case fmt.Sprintf("GET %s/actions/runs/%d/attempts/1/jobs", repo, push.Run):
			var jobs []map[string]any
			for i := range 41 {
				name := fmt.Sprintf("test-arm64 (%d)", i+1)
				var jobConclusion any
				if run.completed.Load() {
					jobConclusion = "success"
					if failed && i == 40 {
						name, jobConclusion = coverageTimeoutJob, "timed_out"
					}
				}
				if i == 0 {
					name = mergebot.CIOKCheck
				} else if i == 1 {
					name = mergebot.PrivateNamesCheck
				}
				jobs = append(jobs, map[string]any{"id": i + 1, "name": name, "status": status, "conclusion": jobConclusion, "head_sha": stage.SHA,
					"check_run_url": fmt.Sprintf("https://api.github.com%s/check-runs/%d", repo, i+1), "steps": []any{}})
			}
			switch r.URL.Query().Get("page") {
			case "1":
				githubtest.LinkNextPage(w, r, 2)
				jobs = jobs[:40]
			case "2":
				jobs = jobs[40:]
			default:
				githubtest.Unexpected(t, w, r)
				return
			}
			body = map[string]any{"total_count": 41, "jobs": jobs}
		case fmt.Sprintf("GET %s/actions/runs/%d/artifacts", repo, push.Run):
			if !failed {
				githubtest.Unexpected(t, w, r)
				return
			}
			body = map[string]any{"total_count": 0, "artifacts": []any{}}
		case fmt.Sprintf("GET %s/pulls/%d", repo, stage.Members[0].Number):
			if !draft {
				githubtest.Unexpected(t, w, r)
				return
			}
			body = map[string]any{"state": "open", "draft": true,
				"head": map[string]string{"sha": stage.Members[0].Head}, "base": map[string]string{"ref": "main"}}
		default:
			githubtest.Unexpected(t, w, r)
			return
		}
		w.WriteHeader(code)
		if err := json.NewEncoder(w).Encode(body); err != nil {
			t.Errorf("encode staging GitHub response: %v", err)
		}
	}})
	_, pem := githubtest.Key(t)
	client, err := githubapp.New(&auth.AppConfig{ID: 1, ClientID: "Iv1.staging-coverage", PEM: pem}, counter.URL(), ownTransport(t))
	if err != nil {
		t.Fatal(err)
	}
	run.reads = mergebotgithub.New(client).WithWriterApp(31, "staging-coverage").ForStaging(nil)
	return counter, run
}
