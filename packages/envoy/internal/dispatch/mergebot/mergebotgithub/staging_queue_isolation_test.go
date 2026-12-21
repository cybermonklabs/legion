package mergebotgithub_test

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotgithub"
)

func summarySetupEvidence(t *testing.T) mergebotgithub.Reads {
	t.Helper()
	started := time.Unix(1, 0).UTC()
	file := []byte(`{"version":2,"complete":true,"global_names":["MODULE.bazel"],"global_suffixes":[".bzl"],"global_dirs":[".github/workflows"],"packages":["","a"],"targets":[{"label":"//a:a_test","status":"FAILED","inputs":["a/BUILD.bazel","a/a.go"]}]}`)
	zipped := stagingZip(t, mergebot.FailedTargetsName, file)
	reads, _ := stagingAPI(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/" + repo + "/actions/runs/100/attempts/1/jobs":
			_ = json.NewEncoder(w).Encode(map[string]any{"total_count": 2, "jobs": []any{
				map[string]any{"name": mergebot.CIOKCheck, "check_run_url": "https://api.github.com/repos/" + repo + "/check-runs/501", "status": "completed", "conclusion": "failure", "steps": []any{map[string]any{"name": "Set up job", "status": "completed", "conclusion": "failure"}}},
				map[string]any{"name": mergebot.PrivateNamesCheck, "status": "completed", "conclusion": "success"},
			}})
		case "/repos/" + repo + "/actions/runs/101/attempts/1/jobs":
			_ = json.NewEncoder(w).Encode(map[string]any{"total_count": 3, "jobs": []any{
				map[string]any{"name": mergebot.CIOKCheck, "check_run_url": "https://api.github.com/repos/" + repo + "/check-runs/501", "status": "completed", "conclusion": "failure", "steps": []any{map[string]any{"name": "Set up job", "status": "completed", "conclusion": "failure"}}},
				map[string]any{"name": "go", "check_run_url": "https://api.github.com/repos/" + repo + "/check-runs/502", "status": "completed", "conclusion": "failure", "steps": []any{map[string]any{"name": mergebot.FailedTargetsStep, "status": "completed", "conclusion": "failure"}}},
				map[string]any{"name": "job timeout", "check_run_url": "https://api.github.com/repos/" + repo + "/check-runs/503", "status": "completed", "conclusion": "cancelled", "started_at": started, "completed_at": started.Add(45 * time.Minute)},
			}})
		case "/repos/" + repo + "/actions/runs/100/artifacts", "/repos/" + repo + "/actions/runs/101/artifacts":
			_ = json.NewEncoder(w).Encode(map[string]any{"total_count": 1, "artifacts": []any{map[string]any{"id": 1, "name": "bazel-failed-502", "size_in_bytes": len(zipped), "digest": fmt.Sprintf("sha256:%x", sha256.Sum256(zipped))}}})
		case "/repos/" + repo + "/actions/artifacts/1/zip":
			w.Header().Set("Location", "http://"+r.Host+"/storage/1")
			w.WriteHeader(http.StatusFound)
		case "/storage/1":
			_, _ = w.Write(zipped)
		case "/repos/" + repo + "/check-runs/503/annotations":
			_ = json.NewEncoder(w).Encode([]any{map[string]any{"message": "The job running on runner 'Hosted Agent' has exceeded the maximum execution time of 45 minutes."}})
		default:
			t.Errorf("unexpected evidence read %s", r.URL.Path)
			http.NotFound(w, r)
		}
	})
	return reads
}

func TestStagingFailedTargetsKeepsCIOKSetupClassification(t *testing.T) {
	t.Parallel()
	reads := summarySetupEvidence(t).ForStaging(nil)
	failures, err := reads.FailedTargets(t.Context(), repo, mergebot.GroupRun{ID: 100, Attempt: 1, Completed: true, Conclusion: "failure"})
	if err != nil || len(failures.Jobs) != 1 || failures.Jobs[0].Name != mergebot.CIOKCheck || !failures.Jobs[0].SetupOnly || failures.Jobs[0].TargetsFile != nil {
		t.Fatalf("ci-ok setup evidence was dropped or treated as test work: %+v %v", failures, err)
	}
}

func TestOrdinaryQueueCauseForCIOKSetupAndJobTimeoutIsUnchanged(t *testing.T) {
	t.Parallel()
	reads := summarySetupEvidence(t)
	failures, err := reads.FailedTargets(t.Context(), repo, mergebot.GroupRun{ID: 101, Attempt: 1, Completed: true, Conclusion: "failure"})
	if err != nil {
		t.Fatal(err)
	}
	cause := mergebot.FindCause(failures.Jobs, []mergebot.MemberChange{{Number: 2, Files: []string{"a/a.go"}}})
	cause.Cancelled = failures.Cancelled
	want := mergebot.Cause{Complete: true, Cancelled: true, Targets: []mergebot.CauseTarget{{Label: "//a:a_test", Status: "FAILED", Members: []int{2}}}}
	if !reflect.DeepEqual(cause, want) {
		t.Fatalf("ordinary queue attribution changed from the baseline: %+v, want %+v", cause, want)
	}
	jobs, err := reads.RunJobs(t.Context(), repo, 101)
	if err != nil || len(jobs) != 3 || jobs[2].Conclusion != "cancelled" {
		t.Fatalf("ordinary queue reader reclassified timeout evidence: %+v %v", jobs, err)
	}
}

func TestSelectionRelayDoesNotExplainStagingFailures(t *testing.T) {
	t.Parallel()
	for _, conclusion := range []string{"failure", "cancelled", "timed_out"} {
		t.Run(conclusion, func(t *testing.T) {
			failures, err := mergebotgithub.RunFailuresOf([]delivery.FetchedJob{
				{Name: "selection-report", Conclusion: &conclusion, CheckRunID: 555},
			}, true, func() (map[string]bool, error) {
				t.Error("the staging relay triggered a failed-target artifact read")
				return nil, nil
			}, nil)
			if err != nil || failures.Cancelled || len(failures.Jobs) != 0 {
				t.Fatalf("the staging relay changed failure attribution: %+v, error %v", failures, err)
			}
		})
	}
}
