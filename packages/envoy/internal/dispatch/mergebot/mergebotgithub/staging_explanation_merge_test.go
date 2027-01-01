package mergebotgithub_test

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotgithub"
	"github.com/sjawhar/envoy/internal/githubtest"
)

func ciOKOwnTimeoutEvidence(t *testing.T, verdictName string) mergebotgithub.Reads {
	t.Helper()
	started := time.Unix(1, 0).UTC()
	file := []byte(`{"version":2,"complete":true,"global_names":["MODULE.bazel"],"global_suffixes":[".bzl"],"global_dirs":[".github/workflows"],"packages":["","a"],"targets":[{"label":"//a:a_test","status":"FAILED","inputs":["a/BUILD.bazel","a/a.go"]}]}`)
	zipped := stagingZip(t, mergebot.FailedTargetsName, file)
	reads, _ := stagingAPI(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/" + repo + "/actions/runs/102/attempts/1/jobs":
			_ = json.NewEncoder(w).Encode(map[string]any{"total_count": 2, "jobs": []any{
				map[string]any{"name": verdictName, "check_run_url": "https://api.github.com/repos/" + repo + "/check-runs/501", "status": "completed", "conclusion": "cancelled", "started_at": started, "completed_at": started.Add(45 * time.Minute), "steps": []any{map[string]any{"name": "Check every job", "status": "completed", "conclusion": "failure"}}},
				map[string]any{"name": "go", "check_run_url": "https://api.github.com/repos/" + repo + "/check-runs/502", "status": "completed", "conclusion": "failure", "steps": []any{map[string]any{"name": mergebot.FailedTargetsStep, "status": "completed", "conclusion": "failure"}}},
			}})
		case "/repos/" + repo + "/actions/runs/102/artifacts":
			_ = json.NewEncoder(w).Encode(map[string]any{"total_count": 1, "artifacts": []any{map[string]any{"id": 1, "name": "bazel-failed-502", "size_in_bytes": len(zipped), "digest": fmt.Sprintf("sha256:%x", sha256.Sum256(zipped))}}})
		case "/repos/" + repo + "/actions/artifacts/1/zip":
			w.Header().Set("Location", githubtest.URL(r, "/storage/1"))
			w.WriteHeader(http.StatusFound)
		case "/storage/1":
			_, _ = w.Write(zipped)
		case "/repos/" + repo + "/check-runs/501/annotations":
			_ = json.NewEncoder(w).Encode([]any{map[string]any{"message": "The job running on runner 'Hosted Agent' has exceeded the maximum execution time of 45 minutes."}})
		default:
			t.Errorf("unexpected ci-ok timeout evidence read %s", r.URL.Path)
			http.NotFound(w, r)
		}
	})
	return reads
}

func TestStagingCIOKOwnTimeoutKeepsAttributionUnknown(t *testing.T) {
	t.Parallel()
	reads := ciOKOwnTimeoutEvidence(t, mergebot.CIOKCheck).ForStaging(nil)
	failures, err := reads.FailedTargets(t.Context(), repo, mergebot.GroupRun{ID: 102, Attempt: 1, Completed: true, Conclusion: "failure"})
	if err != nil || len(failures.Jobs) != 2 || failures.Jobs[0].Name != mergebot.CIOKCheck || failures.Jobs[0].Evidence.Present() || failures.Jobs[0].SetupOnly || failures.Jobs[1].Evidence.File == nil || failures.Cancelled {
		t.Fatalf("own-timeout ci-ok disappeared or became explained: %+v, %v", failures, err)
	}
	cause := mergebot.FindCause(failures.Jobs, []mergebot.MemberChange{{Number: 2, Files: []string{"a/a.go"}}})
	verdict, named := cause.Verdict()
	if cause.Unknown == "" || verdict != mergebot.CauseLeaves || !slices.Equal(named, []int{2}) {
		t.Fatalf("timed-out aggregator became known or hid #2, whom //a:a_test proves: %+v, %s, %v", cause, verdict, named)
	}
	cause = mergebot.FindCause(failures.Jobs, []mergebot.MemberChange{{Number: 2, Files: []string{"b/b.go"}}})
	if verdict, named := cause.Verdict(); cause.Unknown == "" || verdict != mergebot.CauseSplits || len(named) != 0 {
		t.Fatalf("timed-out aggregator became known blame: %+v, %s, %v", cause, verdict, named)
	}
}

func TestQueueCIOKOwnTimeoutKeepsItsOrdinaryReaderResult(t *testing.T) {
	t.Parallel()
	reads := ciOKOwnTimeoutEvidence(t, mergebot.CIOKCheck)
	failures, err := reads.FailedTargets(t.Context(), repo, mergebot.GroupRun{ID: 102, Attempt: 1, Completed: true, Conclusion: "failure"})
	if err != nil || len(failures.Jobs) != 1 || failures.Jobs[0].Evidence.File == nil || !failures.Cancelled {
		t.Fatalf("ordinary queue reader changed: %+v, %v", failures, err)
	}
	cause := mergebot.FindCause(failures.Jobs, []mergebot.MemberChange{{Number: 2, Files: []string{"a/a.go"}}})
	cause.Cancelled = failures.Cancelled
	verdict, named := cause.Verdict()
	if cause.Unknown != "" || !cause.Complete || verdict != mergebot.CauseLeaves || !slices.Equal(named, []int{2}) {
		t.Fatalf("ordinary queue cause differs from d527's rule: %+v, %s, %v", cause, verdict, named)
	}
}

func TestStagingFailedTargetFilesRequireExactFailureInBothPlaces(t *testing.T) {
	t.Parallel()
	for _, run := range []int64{42, 50, 51} {
		t.Run(fmt.Sprint(run), func(t *testing.T) {
			t.Parallel()
			reads, _ := newReads(t)
			reads = reads.ForStaging(nil)
			failures, err := reads.FailedTargets(t.Context(), repo, mergebot.GroupRun{ID: run, Attempt: 1, Completed: true, Conclusion: "failure"})
			wantJobs := 2
			if run == 42 {
				wantJobs = 1
			}
			if err != nil || len(failures.Jobs) != wantJobs || failures.Jobs[0].Evidence.File == nil || (run != 42 && failures.Jobs[1].Evidence.Present()) {
				t.Fatalf("staging file explanation diverged: %+v, %v", failures, err)
			}
			if run != 42 {
				cause := mergebot.FindCause(failures.Jobs, []mergebot.MemberChange{{Number: 7, Files: []string{"a/a.go"}}})
				verdict, named := cause.Verdict()
				if cause.Unknown == "" || verdict != mergebot.CauseLeaves || !slices.Equal(named, []int{7}) {
					t.Fatalf("staging explained ambiguous work or hid #7, whom job 7001 proves: %+v, %s, %v", cause, verdict, named)
				}
			}
		})
	}
}
