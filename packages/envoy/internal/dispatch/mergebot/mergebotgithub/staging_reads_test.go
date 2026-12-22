package mergebotgithub_test

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotgithub"
	"github.com/sjawhar/envoy/internal/githubtest"
)

func stagingAPI(t *testing.T, handle http.HandlerFunc) (mergebotgithub.Reads, *githubapp.Client) {
	t.Helper()
	base := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		permissions := map[string]string{"actions": "read", "checks": "read", "contents": "read", "metadata": "read", "pull_requests": "read"}
		switch r.URL.Path {
		case "/repos/" + repo + "/installation", "/app/installations/1":
			_ = json.NewEncoder(w).Encode(map[string]any{"id": 1, "permissions": permissions})
		case "/app/installations/1/access_tokens":
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"token": "ghs_read", "expires_at": time.Now().Add(time.Hour).Format(time.RFC3339), "permissions": permissions})
		default:
			handle(w, r)
		}
	}})
	_, pem := githubtest.Key(t)
	client, err := githubapp.New(&auth.AppConfig{ClientID: "Iv1.staging", PEM: pem}, base)
	if err != nil {
		t.Fatal(err)
	}
	return mergebotgithub.New(client), client
}
func stagingZip(t *testing.T, name string, data []byte) []byte {
	t.Helper()
	var out bytes.Buffer
	z := zip.NewWriter(&out)
	f, err := z.Create(name)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.Write(data); err != nil {
		t.Fatal(err)
	}
	if err = z.Close(); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

func TestOneJobBEPRetainsFailedTargetWithoutNamingAMember(t *testing.T) {
	for _, row := range []struct {
		name, events, path, wantTarget string
	}{
		{"same package is not input evidence", oneJobTestBEP, "pkg/source.go", "//pkg:x_test"},
		{"unrelated package", oneJobTestBEP, "pkg/other/source.go", "//pkg:x_test"},
		{"aborted build", `{"id":{"started":{}},"started":{"command":"build"}}
{"id":{"buildFinished":{}},"aborted":{"reason":"OUT_OF_MEMORY"},"lastMessage":true}`, "pkg/source.go", ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			zipped := stagingZip(t, "bep.json", []byte(row.events))
			reads, _ := stagingAPI(t, func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/repos/" + repo + "/actions/runs/100":
					_, _ = fmt.Fprint(w, `{"id":100,"run_attempt":1}`)
				case "/repos/" + repo + "/actions/runs/100/attempts/1/jobs":
					_, _ = fmt.Fprintf(w, `{"total_count":1,"jobs":[{"name":"ci","head_sha":%q,"status":"completed","conclusion":"failure","check_run_url":"https://api.github.com/repos/acme/widgets/check-runs/502","steps":[{"name":"Build and test","status":"completed","conclusion":"failure"}]}]}`, head)
				case "/repos/" + repo + "/actions/runs/100/artifacts":
					_, _ = fmt.Fprintf(w, `{"total_count":1,"artifacts":[{"id":1,"name":"bazel-bep","size_in_bytes":%d,"digest":"sha256:%x"}]}`, len(zipped), sha256.Sum256(zipped))
				case "/repos/" + repo + "/actions/artifacts/1/zip":
					w.Header().Set("Location", "http://"+r.Host+"/storage/1")
					w.WriteHeader(http.StatusFound)
				case "/storage/1":
					_, _ = w.Write(zipped)
				default:
					t.Errorf("unexpected %s", r.URL)
					http.NotFound(w, r)
				}
			})
			failures, err := reads.ForStaging(nil).FailedTargets(t.Context(), repo, mergebot.GroupRun{ID: 100, Attempt: 1, Completed: true, Conclusion: "failure"})
			if err != nil {
				t.Fatal(err)
			}
			cause := mergebot.FindCause(failures.Jobs, []mergebot.MemberChange{{Number: 2, Files: []string{row.path}}})
			verdict, named := cause.Verdict()
			var target string
			if len(cause.Targets) == 1 {
				target = cause.Targets[0].Label
				if len(cause.Targets[0].Keys) != 0 || len(cause.Targets[0].Members) != 0 {
					t.Fatalf("labels-only evidence supplied inputs: %+v", cause.Targets[0])
				}
			}
			if len(named) != 0 || verdict != mergebot.CauseSplits || target != row.wantTarget ||
				(target != "" && (cause.Complete || cause.Unknown != "")) || (target == "" && cause.Unknown == "") {
				t.Fatalf("verdict %s named %v, want split and no member; target %q, want %q; only missing evidence should be unknown: %+v", verdict, named, target, row.wantTarget, cause)
			}
			executed, err := reads.ExecutedTargets(t.Context(), repo, 100)
			if err != nil {
				t.Fatal(err)
			}
			if row.wantTarget == "" {
				if len(executed) != 0 {
					t.Fatalf("aborted Bazel invocation supplied execution evidence: %+v", executed)
				}
			} else if len(executed) != 1 || executed[0].Label != row.wantTarget || executed[0].Status != "FAILED" || len(executed[0].Spawns) != 0 {
				t.Fatalf("want the failed target without inferred execution keys, got %+v", executed)
			}
		})
	}
}

const oneJobTestBEP = `{"id":{"started":{}},"started":{"command":"test"}}
{"id":{"testSummary":{"label":"//pkg:x_test"}},"testSummary":{"overallStatus":"FAILED"}}
{"id":{"buildFinished":{}},"finished":{"exitCode":{"name":"TESTS_FAILED","code":3}},"lastMessage":true}`

func TestFailedTargetsUsesTheSetupInventoryForTheWholeJobLayout(t *testing.T) {
	t.Parallel()
	for _, layout := range []struct {
		name, job, sibling string
	}{
		{name: "sole ci", job: mergebot.CICheck},
		{name: "legacy shard", job: "test-arm64 (1)"},
		{name: "mixed layout", job: mergebot.CICheck, sibling: `,{"name":"ci-ok","status":"completed","conclusion":"success"}`},
	} {
		for _, step := range []string{
			"Run ./.github/actions/setup-bazel",
			"Run actions/upload-artifact@043fb46d1a93c77aae656e7c1c64a875d1fc6a0a",
			"Build and test",
		} {
			t.Run(layout.name+"/"+step, func(t *testing.T) {
				reads, _ := stagingAPI(t, func(w http.ResponseWriter, r *http.Request) {
					switch r.URL.Path {
					case "/repos/" + repo + "/actions/runs/100/attempts/1/jobs":
						count := 1
						if layout.sibling != "" {
							count++
						}
						_, _ = fmt.Fprintf(w, `{"total_count":%d,"jobs":[{"name":%q,"head_sha":%q,"status":"completed","conclusion":"failure","check_run_url":"https://api.github.com/repos/acme/widgets/check-runs/502","steps":[{"name":%q,"status":"completed","conclusion":"failure"}]}%s]}`, count, layout.job, head, step, layout.sibling)
					case "/repos/" + repo + "/actions/runs/100/artifacts":
						_, _ = fmt.Fprint(w, `{"total_count":0,"artifacts":[]}`)
					default:
						githubtest.Unexpected(t, w, r)
					}
				})
				failures, err := reads.ForStaging(nil).FailedTargets(t.Context(), repo, mergebot.GroupRun{ID: 100, Attempt: 1})
				wantSetup := layout.name == "sole ci" && step != "Build and test"
				if err != nil || len(failures.Jobs) != 1 || failures.Jobs[0].SetupOnly != wantSetup {
					t.Fatalf("failures = %+v, %v; want one job with SetupOnly = %t", failures, err, wantSetup)
				}
			})
		}
	}
}

func TestRunJobsCountsFailedSteps(t *testing.T) {
	t.Parallel()
	reads, _ := stagingAPI(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repos/"+repo+"/actions/runs/100/attempts/1/jobs" {
			t.Errorf("read another attempt %s", r.URL.Path)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"total_count": 1, "jobs": []any{map[string]any{"name": "shard", "head_sha": head, "status": "completed", "conclusion": "failure", "steps": []any{map[string]any{"name": "setup", "status": "completed", "conclusion": "success"}, map[string]any{"name": mergebot.FailedTargetsStep, "status": "completed", "conclusion": "failure"}}}}})
	})
	jobs, err := reads.RunJobs(t.Context(), repo, 100)
	if err != nil || len(jobs) != 1 || jobs[0].HeadSHA != head || jobs[0].Steps != 2 || jobs[0].FailedSteps != 1 || !jobs[0].FailedInGroupsStep {
		t.Fatalf("jobs = %+v %v", jobs, err)
	}
}

// A job failed in setup when its first failed step, in step order, is a setup step of the steps
// the bot's push run of ci.yaml runs. On a real leg, the always-run verdict and events check fail
// after the setup failure too, since the leg ran no test; they do not make the setup failure the
// leg's own. The listings marked with a job id keep that job's steps as GitHub listed them, in
// order, with runs of skipped or passed steps cut; runner-added steps (Set up job, Initialize
// containers, Post steps, Stop containers, Complete job) are listed where GitHub lists them.
func TestRunJobsReadsASetupFailureByItsFirstFailedStep(t *testing.T) {
	t.Parallel()
	step := func(name, conclusion string) map[string]any {
		return map[string]any{"name": name, "status": "completed", "conclusion": conclusion}
	}
	checkout := step("Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1", "success")
	// ci.yaml's pins of the actions that have a Post step.
	const setupGo, setupNode, buildx = "Run actions/setup-go@b7ad1dad31e06c5925ef5d2fc7ad053ef454303e",
		"Run actions/setup-node@820762786026740c76f36085b0efc47a31fe5020", "Run docker/setup-buildx-action@f87e5991a6d7451dcb8d9637bfbc97413f497069"
	// The runner's closing steps of a leg whose steps all ran (job 153033541491).
	closing := []any{step("Post Set up Bazel", "success"), step("Post "+buildx, "success"), step("Post "+setupNode, "skipped"),
		step("Post Run ./.github/actions/setup-bun", "success"), step("Post "+setupGo, "skipped"),
		step("Post Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1", "success"),
		step("Stop containers", "success"), step("Complete job", "success")}
	// A test leg's steps up to its evidence, each passed (job 153033541491).
	ranLeg := []any{step("Set up job", "success"), step("Initialize containers", "success"), checkout, step("Download this run's selection", "success"),
		step(setupGo, "success"), step("Set up Bazel", "success"),
		step("Validate this leg's selection", "success"), step("Run this leg's ordinary bazel test", "success"),
		step("Keep the ordinary run's evidence", "success"), step("Run the daily fresh pair and compare it with the ordinary run", "skipped")}
	listing := func(parts ...[]any) []any { return slices.Concat(parts...) }
	for _, tc := range []struct {
		name  string
		steps []any
		setup bool
	}{
		{"a service that did not start", []any{step("Set up job", "success"), step("Initialize containers", "failure")}, true},
		{"a test leg whose image pull failed", []any{step("Set up job", "success"), step("Initialize containers", "success"), checkout,
			step("Pull the test container images", "failure"), step("Set up Bazel", "skipped"), step("Validate this leg's selection", "skipped"),
			step("Run this leg's ordinary bazel test", "skipped"), step("Keep this leg's evidence", "success"), step(mergebot.FailedTargetsStep, "failure")}, true},
		{"a test leg whose service check failed", []any{step("Set up job", "success"), checkout,
			step("Check the service allows the tests' Dispatch processes", "failure"), step("Run this leg's ordinary bazel test", "skipped"),
			step("Keep this leg's evidence", "success"), step(mergebot.FailedTargetsStep, "failure")}, true},
		{"a test that failed before a later setup step", []any{step("Set up job", "success"), checkout,
			step("Run this leg's ordinary bazel test", "failure"), step(mergebot.FailedTargetsStep, "failure"), step("Set up Bazel for the graph checks", "failure")}, false},
		{"a setup failure beside a cancelled step", []any{step("Set up job", "success"), step("Pull the test container images", "failure"), step(mergebot.FailedTargetsStep, "cancelled")}, false},
		{"a step the bot's push run does not run", []any{step("Set up job", "success"), step("Install Playwright Chromium", "failure")}, false},
		// GitHub's registry login for the job's service images failed (job 152984610788): the runner's
		// own step, which no workflow names, and the always-run steps after it failed too.
		{"a service image whose registry login failed", listing([]any{step("Set up job", "success"), step("Initialize containers", "failure"),
			step("Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1", "skipped"), step("Download this run's selection", "skipped"),
			step("Set up Bazel", "skipped"), step("Run this leg's ordinary bazel test", "skipped"), step("Keep the ordinary run's evidence", "failure"),
			step("Run the daily fresh pair and compare it with the ordinary run", "skipped"), step("Keep this leg's evidence", "success"),
			step("Judge this leg", "failure"), step("Stop containers", "success"), step("Complete job", "success")}), true},
		// GitHub's artifact service answered HTML at FinalizeArtifact (job 153033541491): the leg's
		// tests passed, and only the upload of the evidence they wrote failed.
		{"a leg whose evidence upload the artifact service failed", listing(ranLeg,
			[]any{step("Keep this leg's evidence", "failure"), step("Judge this leg", "success")}, closing), true},
		// The cleanup half of a setup step: every step passed and checkout's post step failed.
		{"a leg whose checkout cleanup failed", listing(ranLeg, []any{step("Keep this leg's evidence", "success"), step("Judge this leg", "success"),
			step("Post Set up Bazel", "success"), step("Post Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1", "failure"),
			step("Stop containers", "success"), step("Complete job", "success")}), true},
		// The runner's last step: every step passed and Complete job failed.
		{"a leg whose runner did not complete the job", listing(ranLeg, []any{step("Keep this leg's evidence", "success"), step("Judge this leg", "success")},
			closing[:len(closing)-1], []any{step("Complete job", "failure")}), true},
		// A red leg as GitHub lists one (job 153010303244): the ordinary bazel test records its status
		// and passes, and Judge this leg fails on it. When the evidence upload between them fails too,
		// the failure is still the leg's own, not setup.
		{"a red leg whose evidence upload failed", listing(ranLeg, []any{step("Keep this leg's evidence", "failure"),
			step("Judge this leg", "failure")}, closing), false},
		// Control: a test failure the leg's own test step shows is not setup either.
		{"a test failure before a failed evidence upload", listing(ranLeg[:7], []any{step("Run this leg's ordinary bazel test", "failure"),
			step("Keep the ordinary run's evidence", "success"), step("Keep this leg's evidence", "failure"), step("Judge this leg", "failure")}, closing), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reads, _ := stagingAPI(t, func(w http.ResponseWriter, r *http.Request) {
				_ = json.NewEncoder(w).Encode(map[string]any{"total_count": 1, "jobs": []any{map[string]any{"name": "test-arm64 (1)", "head_sha": head, "status": "completed", "conclusion": "failure", "steps": tc.steps}}})
			})
			jobs, err := reads.RunJobs(t.Context(), repo, 100)
			if err != nil || len(jobs) != 1 || jobs[0].FailedInSetupStep != tc.setup || jobs[0].FailedInGroupsStep {
				t.Fatalf("jobs = %+v %v; want failed in setup %v", jobs, err, tc.setup)
			}
		})
	}
}
func TestExecutedTargetsReadsEachJobsFile(t *testing.T) {
	t.Parallel()
	data := []byte(`{"version":1,"complete":true,"targets":[{"label":"//pkg:x_test","status":"PASSED","spawns":[{"key":"` + strings.Repeat("a", 64) + `","cache_hit":false}]}]}`)
	z := stagingZip(t, "executed-targets.json", data)
	secondData := []byte(`{"version":1,"complete":true,"targets":[{"label":"//other:y_test","status":"PASSED","spawns":[{"key":"` + strings.Repeat("b", 64) + `","cache_hit":false}]}]}`)
	secondZip := stagingZip(t, "executed-targets.json", secondData)
	reads, _ := stagingAPI(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/" + repo + "/actions/runs/100/attempts/1/jobs":
			_ = json.NewEncoder(w).Encode(map[string]any{"total_count": 2, "jobs": []any{
				map[string]any{"name": "shard one", "check_run_url": "https://api.github.com/repos/" + repo + "/check-runs/501", "status": "completed", "conclusion": "success"},
				map[string]any{"name": "shard two", "check_run_url": "https://api.github.com/repos/" + repo + "/check-runs/502", "status": "completed", "conclusion": "success"},
			}})
		case "/repos/" + repo + "/actions/runs/100/artifacts":
			_ = json.NewEncoder(w).Encode(map[string]any{"total_count": 3, "artifacts": []any{
				map[string]any{"id": 1, "name": "bazel-executed-501", "size_in_bytes": len(z), "digest": fmt.Sprintf("sha256:%x", sha256.Sum256(z))},
				map[string]any{"id": 2, "name": "bazel-executed-502", "size_in_bytes": len(secondZip), "digest": fmt.Sprintf("sha256:%x", sha256.Sum256(secondZip))},
				map[string]any{"id": 3, "name": "bazel-executed-999", "expired": true},
			}})
		case "/repos/" + repo + "/actions/artifacts/1/zip":
			w.Header().Set("Location", "http://"+r.Host+"/storage/1")
			w.WriteHeader(http.StatusFound)
		case "/storage/1":
			_, _ = w.Write(z)
		case "/repos/" + repo + "/actions/artifacts/2/zip":
			w.Header().Set("Location", "http://"+r.Host+"/storage/2")
			w.WriteHeader(http.StatusFound)
		case "/storage/2":
			_, _ = w.Write(secondZip)
		default:
			t.Errorf("unexpected artifact request %s", r.URL.Path)
			http.NotFound(w, r)
		}
	})
	targets, err := reads.ExecutedTargets(t.Context(), repo, 100)
	if err != nil || len(targets) != 2 {
		t.Fatalf("executed = %+v %v", targets, err)
	}
	for i, want := range []struct{ label, key string }{{"//pkg:x_test", strings.Repeat("a", 64)}, {"//other:y_test", strings.Repeat("b", 64)}} {
		if targets[i].Label != want.label || len(targets[i].Spawns) != 1 || targets[i].Spawns[0].Key != want.key || targets[i].Spawns[0].CacheHit {
			t.Fatalf("executed job %d = %+v, want %+v", i, targets[i], want)
		}
	}
}
func TestAttemptStartedReadsAttemptOneNotTheLatestRun(t *testing.T) {
	t.Parallel()
	reads, _ := stagingAPI(t, func(w http.ResponseWriter, r *http.Request) {
		at := "2026-12-09T02:00:00Z"
		attempt := 2
		if strings.HasSuffix(r.URL.Path, "/attempts/1") {
			at = "2026-12-09T00:00:00Z"
			attempt = 1
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"id": 100, "run_attempt": attempt, "run_started_at": at, "created_at": "2026-12-08T23:00:00Z"})
	})
	at, err := reads.AttemptStarted(t.Context(), repo, 100, 1)
	if err != nil || !at.Equal(recordTime("2026-12-09T00:00:00Z")) {
		t.Fatalf("attempt-one start = %v %v", at, err)
	}
}

func TestExecutedTargetsAdmitsNoIncompleteFile(t *testing.T) {
	t.Parallel()
	for _, header := range []string{`"version":1,`, `"version":1,"complete":false,`, `"version":2,"complete":true,`} {
		t.Run(header, func(t *testing.T) {
			z := stagingZip(t, "executed-targets.json", []byte(`{`+header+`"targets":[{"label":"//pkg:x_test","status":"PASSED","spawns":[{"key":"`+strings.Repeat("a", 64)+`","cache_hit":false}]}]}`))
			reads, _ := stagingAPI(t, func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/repos/" + repo + "/actions/runs/100/attempts/1/jobs":
					_ = json.NewEncoder(w).Encode(map[string]any{"total_count": 1, "jobs": []any{map[string]any{"name": "shard", "check_run_url": "https://api.github.com/repos/" + repo + "/check-runs/501", "status": "completed", "conclusion": "success"}}})
				case "/repos/" + repo + "/actions/runs/100/artifacts":
					_ = json.NewEncoder(w).Encode(map[string]any{"total_count": 1, "artifacts": []any{map[string]any{"id": 1, "name": "bazel-executed-501", "size_in_bytes": len(z), "digest": fmt.Sprintf("sha256:%x", sha256.Sum256(z))}}})
				case "/repos/" + repo + "/actions/artifacts/1/zip":
					w.Header().Set("Location", "http://"+r.Host+"/storage/1")
					w.WriteHeader(http.StatusFound)
				case "/storage/1":
					_, _ = w.Write(z)
				default:
					t.Errorf("unexpected request %s", r.URL)
					http.NotFound(w, r)
				}
			})
			targets, err := reads.ExecutedTargets(t.Context(), repo, 100)
			if err != nil || len(targets) != 0 {
				t.Fatalf("invalid execution evidence must return no admission and no retryable read error: %+v %v", targets, err)
			}
		})
	}
}

func TestExecutedTargetsPermanentRefusalsDenyEvidenceWithoutAStall(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"valid_control", "malformed_json", "expired", "oversized", "wrong_digest", "wrong_file", "github_403", "github_404", "github_410", "storage_403"} {
		t.Run(kind, func(t *testing.T) {
			data := []byte(`{"version":1,"complete":true,"targets":[{"label":"//pkg:x_test","status":"PASSED","spawns":[{"key":"` + strings.Repeat("a", 64) + `","cache_hit":false}]}]}`)
			if kind == "malformed_json" {
				data = []byte("{")
			}
			file := "executed-targets.json"
			if kind == "wrong_file" {
				file = "not-executed-targets.json"
			}
			zipped := stagingZip(t, file, data)
			digest := fmt.Sprintf("sha256:%x", sha256.Sum256(zipped))
			if kind == "wrong_digest" {
				digest = "sha256:" + strings.Repeat("0", 64)
			}
			size := len(zipped)
			if kind == "oversized" {
				size = int(mergebotgithub.FailedTargetsLimit) + 1
			}
			reads, _ := stagingAPI(t, func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/repos/" + repo + "/actions/runs/100/attempts/1/jobs":
					_ = json.NewEncoder(w).Encode(map[string]any{"total_count": 1, "jobs": []any{map[string]any{"name": "shard", "check_run_url": "https://api.github.com/repos/" + repo + "/check-runs/501", "status": "completed", "conclusion": "success"}}})
				case "/repos/" + repo + "/actions/runs/100/artifacts":
					_ = json.NewEncoder(w).Encode(map[string]any{"total_count": 1, "artifacts": []any{map[string]any{"id": 1, "name": "bazel-executed-501", "size_in_bytes": size, "digest": digest, "expired": kind == "expired"}}})
				case "/repos/" + repo + "/actions/artifacts/1/zip":
					switch kind {
					case "github_403":
						w.WriteHeader(http.StatusForbidden)
					case "github_404":
						w.WriteHeader(http.StatusNotFound)
					case "github_410":
						w.WriteHeader(http.StatusGone)
					default:
						w.Header().Set("Location", "http://"+r.Host+"/storage/1")
						w.WriteHeader(http.StatusFound)
					}
				case "/storage/1":
					if kind == "storage_403" {
						w.WriteHeader(http.StatusForbidden)
					} else {
						_, _ = w.Write(zipped)
					}
				default:
					t.Errorf("unexpected evidence request %s", r.URL.Path)
					http.NotFound(w, r)
				}
			})
			targets, err := reads.ExecutedTargets(t.Context(), repo, 100)
			switch kind {
			case "valid_control":
				if err != nil || len(targets) != 1 {
					t.Fatalf("complete execution evidence was not read: %+v %v", targets, err)
				}
			case "storage_403":
				if err == nil || len(targets) != 0 {
					t.Fatalf("refreshable storage refusal became final evidence: %+v %v", targets, err)
				}
			default:
				if err != nil || len(targets) != 0 {
					t.Fatalf("permanent %s must deny evidence, not stall: %+v %v", kind, targets, err)
				}
			}
		})
	}
}

func TestExecutedTargetsRequiresExplicitCacheHitEvidence(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, field string
		spawns      int
	}{
		{"omitted", "", 0},
		{"null", `,"cache_hit":null`, 0},
		{"explicit_false", `,"cache_hit":false`, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			key := strings.Repeat("a", 64)
			data := []byte(`{"version":1,"complete":true,"targets":[{"label":"//pkg:x_test","status":"PASSED","spawns":[{"key":"` + key + `"` + tc.field + `}]}]}`)
			zipped := stagingZip(t, "executed-targets.json", data)
			reads, _ := stagingAPI(t, func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/repos/" + repo + "/actions/runs/100/attempts/1/jobs":
					_ = json.NewEncoder(w).Encode(map[string]any{"total_count": 1, "jobs": []any{map[string]any{"name": "shard", "check_run_url": "https://api.github.com/repos/" + repo + "/check-runs/501", "status": "completed", "conclusion": "success"}}})
				case "/repos/" + repo + "/actions/runs/100/artifacts":
					_ = json.NewEncoder(w).Encode(map[string]any{"total_count": 1, "artifacts": []any{map[string]any{"id": 1, "name": "bazel-executed-501", "size_in_bytes": len(zipped), "digest": fmt.Sprintf("sha256:%x", sha256.Sum256(zipped))}}})
				case "/repos/" + repo + "/actions/artifacts/1/zip":
					w.Header().Set("Location", "http://"+r.Host+"/storage/1")
					w.WriteHeader(http.StatusFound)
				case "/storage/1":
					_, _ = w.Write(zipped)
				default:
					t.Errorf("unexpected execution evidence read %s", r.URL)
					http.NotFound(w, r)
				}
			})
			targets, err := reads.ExecutedTargets(t.Context(), repo, 100)
			spawns := 0
			for _, target := range targets {
				spawns += len(target.Spawns)
			}
			if err != nil || spawns != tc.spawns {
				t.Fatalf("cache_hit %s supplied %d spawns, want %d: %+v %v", tc.name, spawns, tc.spawns, targets, err)
			}
			if tc.spawns == 1 && (len(targets) != 1 || targets[0].Label != "//pkg:x_test" || targets[0].Status != "PASSED" || targets[0].Spawns[0].Key != key || targets[0].Spawns[0].CacheHit) {
				t.Fatalf("explicit non-cache execution was lost: %+v", targets)
			}
		})
	}
}

func recordedDrillReads(t *testing.T) mergebotgithub.Reads {
	t.Helper()
	dir := filepath.Join("testdata", "drill")
	if _, err := os.Stat(dir); os.IsNotExist(err) {
		t.Skip("waiting for task 7's recorded staging drill")
	} else if err != nil {
		t.Fatal(err)
	}
	return recordedDrillReadsAt(t, dir)
}

func recordedDrillReadsAt(t *testing.T, dir string) mergebotgithub.Reads {
	t.Helper()
	read := func(name string) []byte {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatalf("recorded drill %s: %v", name, err)
		}
		return data
	}
	jobs, artifacts := read("jobs.json"), read("artifacts.json")
	failed, executed := read("failed.zip"), read("executed.zip")
	var listing struct {
		Artifacts []struct {
			ID     int64  `json:"id"`
			Name   string `json:"name"`
			Digest string `json:"digest"`
		} `json:"artifacts"`
	}
	if err := json.Unmarshal(artifacts, &listing); err != nil {
		t.Fatal(err)
	}
	archives := make(map[string][]byte)
	for _, a := range listing.Artifacts {
		if !strings.HasPrefix(a.Name, mergebot.FailedTargetsArtifactPrefix) &&
			!strings.HasPrefix(a.Name, mergebot.ExecutedTargetsArtifactPrefix) {
			continue
		}
		var data []byte
		switch a.Digest {
		case fmt.Sprintf("sha256:%x", sha256.Sum256(failed)):
			data = failed
		case fmt.Sprintf("sha256:%x", sha256.Sum256(executed)):
			data = executed
		default:
			var err error
			data, err = os.ReadFile(filepath.Join(dir, fmt.Sprintf("artifact-%d.zip", a.ID)))
			if err != nil && !os.IsNotExist(err) {
				t.Fatal(err)
			}
		}
		if data != nil {
			archives[fmt.Sprintf("/repos/%s/actions/artifacts/%d/zip", repo, a.ID)] = data
		}
	}
	reads, _ := stagingAPI(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/repos/"+repo+"/actions/runs/100/attempts/1/jobs":
			_, _ = w.Write(jobs)
		case r.URL.Path == "/repos/"+repo+"/actions/runs/100/artifacts":
			_, _ = w.Write(artifacts)
		case archives[r.URL.Path] != nil:
			w.Header().Set("Location", "http://"+r.Host+"/storage"+r.URL.Path)
			w.WriteHeader(http.StatusFound)
		case strings.HasPrefix(r.URL.Path, "/storage/") && archives[strings.TrimPrefix(r.URL.Path, "/storage")] != nil:
			_, _ = w.Write(archives[strings.TrimPrefix(r.URL.Path, "/storage")])
		default:
			t.Errorf("unexpected drill read %s", r.URL.Path)
			http.NotFound(w, r)
		}
	})
	return reads
}

func TestFailedTargetsReadsTheRecordedStagingDrill(t *testing.T) {
	reads := recordedDrillReads(t)
	failures, err := reads.ForStaging(nil).FailedTargets(t.Context(), repo, mergebot.GroupRun{ID: 100, Attempt: 1})
	if err != nil {
		t.Fatal(err)
	}
	for _, job := range failures.Jobs {
		file := job.Evidence.File
		if file == nil || !file.Complete {
			continue
		}
		for _, target := range file.Targets {
			if target.Label != "//tools/bazelci/cmd/bazel-replay/testdata/drill:merge_bot_drill_test" {
				continue
			}
			hasScript := false
			for _, input := range target.Inputs {
				hasScript = hasScript || strings.HasSuffix(input, "/drill_test.sh")
			}
			if len(target.FailedInputKeys) != 1 || len(target.FailedInputKeys[0]) != 64 || !hasScript {
				t.Fatalf("drill target lacks script or single input key: %+v", target)
			}
			if _, err := hex.DecodeString(target.FailedInputKeys[0]); err != nil {
				t.Fatalf("drill input key is not hex: %v", err)
			}
			return
		}
	}
	t.Fatalf("complete failed drill target not found: %+v", failures.Jobs)
}

func TestExecutedTargetsReadsTheRecordedStagingDrill(t *testing.T) {
	reads := recordedDrillReads(t)
	raw, err := os.ReadFile(filepath.Join("testdata", "drill", "executed.zip"))
	if err != nil {
		t.Fatal(err)
	}
	rawSpawns, err := recordedExecutedSpawnCount(raw)
	if err != nil {
		t.Fatal(err)
	}
	targets, err := reads.ExecutedTargets(t.Context(), repo, 100)
	if err != nil || len(targets) == 0 {
		t.Fatalf("executed targets = %+v, %v", targets, err)
	}
	spawns := 0
	for _, target := range targets {
		for _, spawn := range target.Spawns {
			spawns++
			if len(spawn.Key) != 64 {
				t.Fatalf("invalid execution key: %+v", spawn)
			}
			if _, err := hex.DecodeString(spawn.Key); err != nil {
				t.Fatalf("non-hex execution key: %+v", spawn)
			}
		}
	}
	if spawns < rawSpawns {
		t.Fatalf("replay returned %d spawns, recorded archive held %d", spawns, rawSpawns)
	}
}

func TestRecordedDrillReplayUsesArtifactRedirects(t *testing.T) {
	dir := t.TempDir()
	failed := stagingZip(t, "failed-targets.json", []byte(`{"version":2,"complete":true,"targets":[{"label":"//pkg:x_test","status":"FAILED","inputs":["pkg/x.go"]}]}`))
	executed := stagingZip(t, "executed-targets.json", []byte(`{"version":1,"complete":true,"targets":[{"label":"//pkg:x_test","status":"PASSED","spawns":[{"key":"`+strings.Repeat("a", 64)+`","cache_hit":false}]}]}`))
	otherExecuted := stagingZip(t, "executed-targets.json", []byte(`{"version":1,"complete":true,"targets":[{"label":"//pkg:y_test","status":"PASSED","spawns":[{"key":"`+strings.Repeat("b", 64)+`","cache_hit":true}]}]}`))
	jobs := []byte(`{"total_count":2,"jobs":[{"name":"test-arm64 (1)","check_run_url":"https://api.github.com/repos/acme/widgets/check-runs/501","status":"completed","conclusion":"failure","steps":[{"name":"Judge this leg","status":"completed","conclusion":"failure"}]},{"name":"test-x86_64 (2)","check_run_url":"https://api.github.com/repos/acme/widgets/check-runs/502","status":"completed","conclusion":"success","steps":[{"name":"Judge this leg","status":"completed","conclusion":"success"}]}]}`)
	artifacts, err := json.Marshal(map[string]any{"total_count": 3, "artifacts": []any{
		map[string]any{"id": 1, "name": "bazel-failed-501", "size_in_bytes": len(failed), "digest": fmt.Sprintf("sha256:%x", sha256.Sum256(failed))},
		map[string]any{"id": 2, "name": "bazel-executed-501", "size_in_bytes": len(executed), "digest": fmt.Sprintf("sha256:%x", sha256.Sum256(executed))},
		map[string]any{"id": 3, "name": "bazel-executed-502", "size_in_bytes": len(otherExecuted), "digest": fmt.Sprintf("sha256:%x", sha256.Sum256(otherExecuted))},
	}})
	if err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string][]byte{"jobs.json": jobs, "artifacts.json": artifacts, "failed.zip": failed, "executed.zip": executed, "artifact-3.zip": otherExecuted} {
		if err := os.WriteFile(filepath.Join(dir, name), data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	reads := recordedDrillReadsAt(t, dir).ForStaging(nil)
	failures, err := reads.FailedTargets(t.Context(), repo, mergebot.GroupRun{ID: 100, Attempt: 1})
	if err != nil || len(failures.Jobs) != 1 || failures.Jobs[0].Evidence.File == nil {
		t.Fatalf("failed-target replay = %+v, %v", failures, err)
	}
	targets, err := reads.ExecutedTargets(t.Context(), repo, 100)
	if err != nil || len(targets) != 2 || len(targets[0].Spawns) != 1 || len(targets[1].Spawns) != 1 {
		t.Fatalf("executed-target replay = %+v, %v", targets, err)
	}
}

func recordedExecutedSpawnCount(data []byte) (int, error) {
	archive, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return 0, err
	}
	if len(archive.File) != 1 || archive.File[0].Name != mergebot.ExecutedTargetsName {
		return 0, fmt.Errorf("recorded executed archive must contain only %s", mergebot.ExecutedTargetsName)
	}
	reader, err := archive.File[0].Open()
	if err != nil {
		return 0, err
	}
	var payload struct {
		Version  int  `json:"version"`
		Complete bool `json:"complete"`
		Targets  []struct {
			Spawns []struct {
				Key      string `json:"key"`
				CacheHit *bool  `json:"cache_hit"`
			} `json:"spawns"`
		} `json:"targets"`
	}
	decodeErr := json.NewDecoder(reader).Decode(&payload)
	closeErr := reader.Close()
	if decodeErr != nil {
		return 0, decodeErr
	}
	if closeErr != nil {
		return 0, closeErr
	}
	if payload.Version != 1 || !payload.Complete {
		return 0, fmt.Errorf("recorded executed evidence is incomplete")
	}
	count := 0
	for _, target := range payload.Targets {
		for _, spawn := range target.Spawns {
			if len(spawn.Key) != 64 || spawn.Key != strings.ToLower(spawn.Key) || spawn.CacheHit == nil {
				return 0, fmt.Errorf("recorded spawn lacks a 64-hex key or cache_hit")
			}
			if _, err := hex.DecodeString(spawn.Key); err != nil {
				return 0, fmt.Errorf("recorded spawn key is not hex: %w", err)
			}
			count++
		}
	}
	if count == 0 {
		return 0, fmt.Errorf("recorded drill has no execution spawns")
	}
	return count, nil
}

func TestRecordedExecutedSpawnsRequireCacheHitAndKey(t *testing.T) {
	for _, tc := range []struct {
		name, spawn string
		ok          bool
	}{
		{"explicit miss", `{"key":"` + strings.Repeat("a", 64) + `","cache_hit":false}`, true},
		{"explicit hit", `{"key":"` + strings.Repeat("b", 64) + `","cache_hit":true}`, true},
		{"missing cache hit", `{"key":"` + strings.Repeat("a", 64) + `"}`, false},
		{"invalid key", `{"key":"bad","cache_hit":false}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data := stagingZip(t, "executed-targets.json", []byte(`{"version":1,"complete":true,"targets":[{"spawns":[`+tc.spawn+`]}]}`))
			count, err := recordedExecutedSpawnCount(data)
			if tc.ok && (err != nil || count != 1) || !tc.ok && err == nil {
				t.Fatalf("count=%d err=%v; want valid=%t", count, err, tc.ok)
			}
		})
	}
}
