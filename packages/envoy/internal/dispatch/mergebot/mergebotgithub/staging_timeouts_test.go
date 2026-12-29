package mergebotgithub_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergebot"
	"github.com/cybermonklabs/legion/packages/envoy/internal/githubtest"
)

func TestStagingCancelledJobsReadTimeoutAnnotations(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"timeout", "long_timeout", "short_timeout", "warning", "decorated_message", "missing_start", "missing_completion", "zero_minutes", "overflow_minutes", "outside", "unreadable", "malformed", "page_two", "other_limit", "no_id", "success_control"} {
		t.Run(kind, func(t *testing.T) {
			var annotationReads atomic.Int64
			reads, _ := stagingAPI(t, func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/repos/" + repo + "/actions/runs/100/attempts/1/jobs":
					started := time.Unix(1, 0).UTC()
					job := map[string]any{"name": "lint", "check_run_url": "https://api.github.com/repos/" + repo + "/check-runs/501", "status": "completed", "conclusion": "cancelled", "started_at": started, "completed_at": started.Add(45 * time.Minute)}
					switch kind {
					case "long_timeout":
						job["completed_at"] = started.Add(45*time.Minute + time.Second)
					case "short_timeout":
						job["completed_at"] = started.Add(45*time.Minute - time.Second)
					case "missing_start":
						delete(job, "started_at")
					case "missing_completion":
						delete(job, "completed_at")
					}
					if kind == "no_id" {
						delete(job, "check_run_url")
					}
					if kind == "success_control" {
						job["conclusion"] = "success"
					}
					_ = json.NewEncoder(w).Encode(map[string]any{"total_count": 1, "jobs": []any{job}})
				case "/repos/" + repo + "/check-runs/501/annotations":
					annotationReads.Add(1)
					switch kind {
					case "unreadable":
						w.WriteHeader(http.StatusForbidden)
					case "malformed":
						_, _ = w.Write([]byte("{"))
					case "outside":
						_, _ = w.Write([]byte("[]"))
					case "other_limit":
						_ = json.NewEncoder(w).Encode([]any{map[string]any{"message": "The command exceeded its memory limit."}})
					case "warning":
						_ = json.NewEncoder(w).Encode([]any{map[string]any{"message": "Warning: this test exceeded the maximum execution time budget."}})
					case "decorated_message":
						_ = json.NewEncoder(w).Encode([]any{map[string]any{"message": "Warning: The job running on runner 'Hosted Agent' has exceeded the maximum execution time of 45 minutes."}})
					case "zero_minutes":
						_ = json.NewEncoder(w).Encode([]any{map[string]any{"message": "The job running on runner 'Hosted Agent' has exceeded the maximum execution time of 0 minutes."}})
					case "overflow_minutes":
						_ = json.NewEncoder(w).Encode([]any{map[string]any{"message": "The job running on runner 'Hosted Agent' has exceeded the maximum execution time of 18446744073709551616 minutes."}})
					case "page_two":
						if r.URL.Query().Get("page") != "2" {
							w.Header().Set("Link", fmt.Sprintf(`<%s?per_page=100&page=2>; rel="next"`, githubtest.URL(r, r.URL.Path)))
							_ = json.NewEncoder(w).Encode([]any{map[string]any{"message": "An unrelated runner diagnostic."}})
							return
						}
						fallthrough
					default:
						_ = json.NewEncoder(w).Encode([]any{map[string]any{"message": "The job running on runner 'Hosted Agent' has exceeded the maximum execution time of 45 minutes."}})
					}
				default:
					t.Errorf("unexpected timeout evidence read %s", r.URL)
					http.NotFound(w, r)
				}
			})
			var logged bytes.Buffer
			reads = reads.ForStaging(slog.New(slog.NewTextHandler(&logged, nil)))
			jobs, err := reads.RunJobs(t.Context(), repo, 100)
			want := "cancelled"
			if kind == "timeout" || kind == "long_timeout" || kind == "page_two" {
				want = "timed_out"
			}
			if kind == "success_control" {
				want = "success"
			}
			if err != nil || len(jobs) != 1 || jobs[0].Conclusion != want {
				t.Fatalf("cancelled job classification %s = %+v %v, want %s", kind, jobs, err, want)
			}
			wantReads := int64(1)
			if kind == "page_two" {
				wantReads = 2
			}
			if kind == "no_id" || kind == "success_control" {
				wantReads = 0
			}
			if annotationReads.Load() != wantReads {
				t.Fatalf("classification %s read %d annotation pages, want %d", kind, annotationReads.Load(), wantReads)
			}
			if (kind == "unreadable" || kind == "malformed" || kind == "no_id") && !strings.Contains(logged.String(), "outside cancellation") {
				t.Fatalf("unreadable timeout evidence was not logged with its safe fallback: %s", logged.String())
			}
		})
	}
}

func TestStagingTimeoutRemainsUnexplainedBesideKnownFailures(t *testing.T) {
	t.Parallel()
	reads := summarySetupEvidence(t).ForStaging(nil)
	failures, err := reads.FailedTargets(t.Context(), repo, mergebot.GroupRun{ID: 101, Attempt: 1, Completed: true, Conclusion: "failure"})
	if err != nil {
		t.Fatal(err)
	}
	timeouts := 0
	for _, job := range failures.Jobs {
		if job.Name == "job timeout" && !job.Evidence.Present() && !job.SetupOnly {
			timeouts++
		}
	}
	if timeouts != 1 || failures.Cancelled {
		t.Fatalf("own timeout was erased as outside cancellation: %+v", failures)
	}
}
