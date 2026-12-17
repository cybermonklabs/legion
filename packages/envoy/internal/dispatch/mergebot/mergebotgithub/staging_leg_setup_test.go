package mergebotgithub_test

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

func legSteps(judge string) []any {
	step := func(name, conclusion string) any {
		return map[string]any{"name": name, "status": "completed", "conclusion": conclusion}
	}
	return []any{
		step("Set up job", "success"),
		step("Validate this leg's selection", "success"),
		step("Lay out Oh My Pi from Bazel's repository", "failure"),
		step("Prepare this leg's tests", "skipped"),
		step("Write and freeze this leg's runtime.bazelrc", "skipped"),
		step("Run this leg's ordinary bazel test", "skipped"),
		step("Keep the ordinary run's evidence", "success"),
		step("Keep this leg's evidence", "success"),
		step(mergebot.FailedTargetsStep, judge),
	}
}

// A leg whose setup failed before its tests ran is setup-only once its verdict is skipped, and
// not while the verdict fails on the evidence the skipped tests never wrote.
func TestStagingLegSetupFailureIsSetupOnlyWhenItsVerdictIsSkipped(t *testing.T) {
	t.Parallel()
	reads, _ := stagingAPI(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/" + repo + "/actions/runs/110/attempts/1/jobs":
			_ = json.NewEncoder(w).Encode(map[string]any{"total_count": 2, "jobs": []any{
				map[string]any{"name": "test-x86_64 (3)", "check_run_url": "https://api.github.com/repos/" + repo + "/check-runs/601", "status": "completed", "conclusion": "failure", "steps": legSteps("skipped")},
				map[string]any{"name": "test-x86_64 (4)", "check_run_url": "https://api.github.com/repos/" + repo + "/check-runs/602", "status": "completed", "conclusion": "failure", "steps": legSteps("failure")},
			}})
		case "/repos/" + repo + "/actions/runs/110/artifacts":
			_ = json.NewEncoder(w).Encode(map[string]any{"total_count": 0, "artifacts": []any{}})
		default:
			t.Errorf("unexpected evidence read %s", r.URL.Path)
			http.NotFound(w, r)
		}
	})
	failures, err := reads.ForStaging(nil).FailedTargets(t.Context(), repo, mergebot.GroupRun{ID: 110, Attempt: 1, Completed: true, Conclusion: "failure"})
	if err != nil {
		t.Fatal(err)
	}
	setupOnly := map[string]bool{}
	for _, job := range failures.Jobs {
		setupOnly[job.Name] = job.SetupOnly
	}
	if want := map[string]bool{"test-x86_64 (3)": true, "test-x86_64 (4)": false}; len(setupOnly) != 2 || setupOnly["test-x86_64 (3)"] != want["test-x86_64 (3)"] || setupOnly["test-x86_64 (4)"] != want["test-x86_64 (4)"] {
		t.Fatalf("setup-only by job %v, want %v", setupOnly, want)
	}
}
