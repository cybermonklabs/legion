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
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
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

type stagingZipMember struct {
	name string
	data []byte
}

func stagingZip(t *testing.T, name string, data []byte, extra ...stagingZipMember) []byte {
	t.Helper()
	var out bytes.Buffer
	z := zip.NewWriter(&out)
	for _, member := range append([]stagingZipMember{{name, data}}, extra...) {
		f, err := z.Create(member.name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.Write(member.data); err != nil {
			t.Fatal(err)
		}
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

func TestOneJobBEPRetainsFailedTargetWithoutNamingAMember(t *testing.T) {
	const counts = `{"vmstat":{"before":4,"after":4},"cgroup":{"before":null,"after":null},"control":"ran"}`
	for _, row := range []struct {
		name, events, path, wantTarget, unknown string
		extra                                   []stagingZipMember
	}{
		{"same package is not input evidence", oneJobTestBEP, "pkg/source.go", "//pkg:x_test", "", []stagingZipMember{{"oom-kills.json", []byte(counts)}}},
		{"missing counts", oneJobTestBEP, "pkg/other/source.go", "//pkg:x_test", "no readable out-of-memory", nil},
		{"invalid counts", oneJobTestBEP, "pkg/source.go", "//pkg:x_test", "no readable out-of-memory", []stagingZipMember{{"oom-kills.json", []byte(`{"cgroup":`)}}},
		{"two count files", oneJobTestBEP, "pkg/source.go", "//pkg:x_test", "no readable out-of-memory", []stagingZipMember{{"oom-kills.json", []byte(counts)}, {"oom-kills.json", []byte(counts)}}},
		{"falling and unreadable counts", oneJobTestBEP, "pkg/source.go", "//pkg:x_test", "no out-of-memory kill count read", []stagingZipMember{{"oom-kills.json", []byte(`{"vmstat":{"before":4,"after":3},"cgroup":{"before":0,"after":null}}`)}}},
		{"aborted build", `{"id":{"started":{}},"started":{"command":"build"}}
{"id":{"buildFinished":{}},"aborted":{"reason":"OUT_OF_MEMORY"},"lastMessage":true}`, "pkg/source.go", "", "no failed-target file", nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			zipped := stagingZip(t, "bep.json", []byte(stagedBEP(row.events)), row.extra...)
			reads, _ := stagingAPI(t, func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/repos/" + repo + "/actions/runs/100":
					_, _ = fmt.Fprintf(w, `{"id":100,"run_attempt":1,"head_sha":%q,"event":"push"}`, head)
				case "/repos/" + repo + "/actions/runs/100/attempts/1/jobs":
					_, _ = fmt.Fprintf(w, `{"total_count":1,"jobs":[{"name":"ci","head_sha":%q,"status":"completed","conclusion":"failure","check_run_url":"https://api.github.com/repos/acme/widgets/check-runs/502","steps":[{"name":"Build and test","status":"completed","conclusion":"failure"}]}]}`, head)
				case "/repos/" + repo + "/actions/runs/100/artifacts":
					_, _ = fmt.Fprintf(w, `{"total_count":1,"artifacts":[{"id":1,"name":"bazel-bep","size_in_bytes":%d,"digest":"sha256:%x"}]}`, len(zipped), sha256.Sum256(zipped))
				case "/repos/" + repo + "/actions/artifacts/1/zip":
					w.Header().Set("Location", githubtest.URL(r, "/storage/1"))
					w.WriteHeader(http.StatusFound)
				case "/storage/1":
					_, _ = w.Write(zipped)
				default:
					t.Errorf("unexpected %s", r.URL)
					http.NotFound(w, r)
				}
			})
			failures, err := reads.ForStaging(nil).FailedTargets(t.Context(), repo, mergebot.GroupRun{
				ID: 100, Attempt: 1, HeadSHA: head, BaseSHA: mergeBase, Completed: true, Conclusion: "failure",
			})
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
				(target != "" && cause.Complete) || (row.unknown == "" && cause.Unknown != "") || !strings.Contains(cause.Unknown, row.unknown) {
				t.Fatalf("verdict %s named %v, want split and no member; target %q, want %q; unknown should contain %q: %+v", verdict, named, target, row.wantTarget, row.unknown, cause)
			}
		})
	}
}

const oneJobTestBEP = `{"id":{"started":{}},"started":{"command":"test"}}
{"id":{"testSummary":{"label":"//pkg:x_test"}},"testSummary":{"overallStatus":"FAILED"}}
{"id":{"buildFinished":{}},"finished":{"exitCode":{"name":"TESTS_FAILED","code":3}},"lastMessage":true}`

// TestOneJobLandReadCauseOfEachArtifact reads, without a server, each build event artifact that
// the merge bot's land read can find for a staging whose one CI job failed, and checks the cause
// that the staging records for it: no member named, the failed targets as its tests, unknown where
// the artifact cannot show a failure of the change's own, and not complete where it is not unknown.
// A group of several members splits on any of these causes; one member leaves on a cause that is
// not unknown and not complete, and its staging is unknown otherwise (staging.go).
// cmd/dispatch's TestMergeBotOneJobLandReadOfAFailedTestOrNoArtifact runs one whole Dispatch
// process for each of those decisions.
func TestOneJobLandReadCauseOfEachArtifact(t *testing.T) {
	t.Parallel()
	const (
		failed    = "//tools/tagged-tests:ci_acceptance_failure"
		mixed     = "//tools/tagged-tests:interrupted_test"
		unchanged = `{"vmstat":{"before":4,"after":4},"cgroup":{"before":1,"after":1},"control":"ran"}`
		rise      = `{"vmstat":{"before":4,"after":4},"cgroup":{"before":1,"after":2},"control":"ran"}`
	)
	for _, row := range []struct {
		name, failure, counts string
		tests                 []string
		unknown               bool
	}{
		{"failed_test", "one", unchanged, []string{failed}, false},
		{"unrelated_package", "unrelated", unchanged, []string{"//outsider:failed_test"}, false},
		{"failed_test_without_oom_counts", "one", "", []string{failed}, true},
		{"failed_test_oom_count_rose", "one", rise, []string{failed}, true},
		{"killed_test", "test-killed", unchanged, []string{failed}, true},
		{"missing_artifact", "missing", "", nil, true},
		{"failed_build", "failed-build", unchanged, []string{failed}, false},
		{"failed_build_oom_count_rose", "failed-build", rise, []string{failed}, true},
		{"failed_build_without_oom_counts", "failed-build", "", []string{failed}, true},
		{"killed_build", "build-killed", unchanged, []string{failed}, true},
		{"build_without_failure_detail", "build-no-detail", unchanged, []string{failed}, true},
		{"failed_build_and_killed_test", "failed-build-test-killed", unchanged, []string{failed, mixed}, true},
		{"failed_build_and_killed_test_without_summary", "failed-build-test-killed-no-summary", unchanged, []string{failed, mixed}, true},
		{"without_command_identity", "unstamped", unchanged, []string{failed}, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			listing := `{"total_count":0,"artifacts":[]}`
			var zipped []byte
			if row.failure != "missing" {
				var counts []stagingZipMember
				if row.counts != "" {
					counts = append(counts, stagingZipMember{"oom-kills.json", []byte(row.counts)})
				}
				zipped = stagingZip(t, "bep.json", []byte(oneJobLandBEP(row.failure, failed, mixed)), counts...)
				listing = fmt.Sprintf(`{"total_count":1,"artifacts":[{"id":1,"name":"bazel-bep","size_in_bytes":%d,"digest":"sha256:%x"}]}`, len(zipped), sha256.Sum256(zipped))
			}
			reads, _ := stagingAPI(t, func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/repos/" + repo + "/actions/runs/100":
					_, _ = fmt.Fprintf(w, `{"id":100,"run_attempt":1,"head_sha":%q,"event":"push"}`, head)
				case "/repos/" + repo + "/actions/runs/100/attempts/1/jobs":
					_, _ = fmt.Fprintf(w, `{"total_count":1,"jobs":[{"name":"ci","head_sha":%q,"status":"completed","conclusion":"failure","check_run_url":"https://api.github.com/repos/acme/widgets/check-runs/502","steps":[{"name":"Build and test","status":"completed","conclusion":"failure"}]}]}`, head)
				case "/repos/" + repo + "/actions/runs/100/artifacts":
					_, _ = fmt.Fprint(w, listing)
				case "/repos/" + repo + "/actions/artifacts/1/zip":
					w.Header().Set("Location", githubtest.URL(r, "/storage/1"))
					w.WriteHeader(http.StatusFound)
				case "/storage/1":
					_, _ = w.Write(zipped)
				default:
					githubtest.Unexpected(t, w, r)
				}
			})
			failures, err := reads.ForStaging(nil).FailedTargets(t.Context(), repo, mergebot.GroupRun{
				ID: 100, Attempt: 1, HeadSHA: head, BaseSHA: mergeBase, Completed: true, Conclusion: "failure",
			})
			if err != nil {
				t.Fatal(err)
			}
			// The staging reads the members' changes only for a file with the build graph; without it
			// the staging's cause is StagingCause with no changes.
			for _, job := range failures.Jobs {
				if job.Evidence.File != nil && job.Evidence.File.HasGraph() {
					t.Fatalf("job %s: a labels-only artifact gave a file with the build graph: %+v", job.Name, job.Evidence.File)
				}
			}
			cause := failures.StagingCause(nil, nil)
			verdict, named := cause.Verdict()
			var tests []string
			var members []int
			for _, target := range cause.Targets {
				tests = append(tests, target.Label)
				members = append(members, target.Members...)
			}
			slices.Sort(tests)
			tests = slices.Compact(tests)
			if verdict != mergebot.CauseSplits || len(named) != 0 || len(members) != 0 || (!row.unknown && cause.Complete) ||
				(cause.Unknown != "") != row.unknown || !slices.Equal(tests, row.tests) {
				t.Fatalf("cause %+v: verdict %s named %v; want split with no member, tests %v, unknown %t, and not complete unless unknown", cause, verdict, named, row.tests, row.unknown)
			}
		})
	}
}

// oneJobLandBEP is the build event file of a staging's one CI job for a failure: a failed test, a
// failed or killed build, or both, stamped with the staging's commit and base unless the failure is
// "unstamped".
func oneJobLandBEP(failure, failed, mixed string) string {
	var completion, testEvents string
	switch failure {
	case "failed-build", "failed-build-test-killed", "failed-build-test-killed-no-summary":
		completion = `{"failureDetail":{"message":"compiler: missing semicolon","spawn":{"code":"NON_ZERO_EXIT","spawnExitCode":1}}}`
	case "build-killed":
		completion = `{"failureDetail":{"message":"compiler was killed","spawn":{"code":"NON_ZERO_EXIT","spawnExitCode":137}}}`
	case "build-no-detail":
		completion = `{"success":false}`
	}
	if failure == "failed-build-test-killed" || failure == "failed-build-test-killed-no-summary" {
		testEvents = fmt.Sprintf(`{"id":{"testResult":{"label":%q}},"testResult":{"status":"FAILED","executionInfo":{"exitCode":137}}}`+"\n", mixed)
		if failure == "failed-build-test-killed" {
			testEvents += fmt.Sprintf(`{"id":{"testSummary":{"label":%q}},"testSummary":{"overallStatus":"FAILED"}}`+"\n", mixed)
		}
	}
	var evidence string
	if completion != "" {
		evidence = fmt.Sprintf(`{"id":{"started":{}},"started":{"command":"test"}}
{"id":{"targetConfigured":{"label":%[1]q}},"children":[{"targetCompleted":{"label":%[1]q,"configuration":{"id":"compile"}}}],"configured":{"testSize":"SMALL"}}
{"id":{"targetCompleted":{"label":%[1]q,"configuration":{"id":"compile"}}},"completed":%[2]s}
%[3]s{"id":{"buildFinished":{}},"finished":{"exitCode":{"name":"BUILD_FAILURE","code":1}},"lastMessage":true}
`, failed, completion, testEvents)
	} else {
		label := failed
		if failure == "unrelated" {
			label = "//outsider:failed_test"
		}
		var execution string
		if failure == "test-killed" {
			execution = fmt.Sprintf(`{"id":{"testResult":{"label":%q}},"testResult":{"status":"FAILED","executionInfo":{"exitCode":137}}}`+"\n", label)
		}
		evidence = fmt.Sprintf(`{"id":{"started":{}},"started":{"command":"test"}}
%s{"id":{"testSummary":{"label":%q}},"testSummary":{"overallStatus":"FAILED"}}
{"id":{"buildFinished":{}},"finished":{"exitCode":{"name":"TESTS_FAILED","code":3}},"lastMessage":true}
`, execution, label)
	}
	if failure == "unstamped" {
		return evidence
	}
	options := `{"id":{"optionsParsed":{}},"optionsParsed":{"cmdLine":["--repo_env=LEGION_BASE_SHA=` + mergeBase + `","--repo_env=LEGION_BASE_KIND=merged-range","--repo_env=REGISTRY_MODE=merged-range","--repo_env=REGISTRY_BASE_SHA=` + mergeBase + `","--repo_env=REGISTRY_HEAD_SHA=` + head + `"]}}`
	metadata := `{"id":{"buildMetadata":{}},"buildMetadata":{"metadata":{"COMMIT_SHA":"` + head + `"}}}`
	started, rest, _ := strings.Cut(evidence, "\n")
	return started + "\n" + options + "\n" + metadata + "\n" + rest
}

func TestStagingPackageJobsSelectNativeSetupAndBEP(t *testing.T) {
	t.Parallel()
	zipped := stagingZip(t, "bep.json", []byte(stagedBEP(oneJobTestBEP)))
	for _, test := range []struct {
		name, partHead  string
		staging, native bool
	}{
		{"staging", head, true, true},
		{"different package head", "other", true, false},
		{"ordinary queue", head, false, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			reads, _ := stagingAPI(t, func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/repos/" + repo + "/actions/runs/100/attempts/1/jobs", "/repos/" + repo + "/actions/runs/101/attempts/1/jobs", "/repos/" + repo + "/actions/runs/102/attempts/1/jobs":
					step := "Build and test"
					if strings.Contains(r.URL.Path, "/100/") {
						step = "Run ./.github/actions/setup-bazel"
					}
					var later string
					if strings.Contains(r.URL.Path, "/102/") {
						later = `,{"name":"Check for runner out-of-memory kills","status":"completed","conclusion":"failure"}`
					}
					_, _ = fmt.Fprintf(w, `{"total_count":3,"jobs":[
						{"name":"prepare-packages","head_sha":%q,"status":"completed","conclusion":"skipped"},
						{"name":"ci","head_sha":%q,"status":"completed","conclusion":"failure","check_run_url":"https://api.github.com/repos/acme/widgets/check-runs/502","steps":[{"name":%q,"status":"completed","conclusion":"failure"}%s]},
						{"name":"package-part","head_sha":%q,"status":"completed","conclusion":"skipped","steps":[]}
					]}`, head, head, step, later, test.partHead)
				case "/repos/" + repo + "/actions/runs/100/artifacts":
					_, _ = fmt.Fprint(w, `{"total_count":0,"artifacts":[]}`)
				case "/repos/" + repo + "/actions/runs/101/artifacts", "/repos/" + repo + "/actions/runs/102/artifacts":
					_, _ = fmt.Fprintf(w, `{"total_count":1,"artifacts":[{"id":1,"name":"bazel-bep","size_in_bytes":%d,"digest":"sha256:%x"}]}`, len(zipped), sha256.Sum256(zipped))
				case "/repos/" + repo + "/actions/artifacts/1/zip":
					if !test.native {
						t.Error("downloaded bazel-bep outside the native staging layout")
					}
					w.Header().Set("Location", githubtest.URL(r, "/storage/1"))
					w.WriteHeader(http.StatusFound)
				case "/storage/1":
					_, _ = w.Write(zipped)
				case "/repos/" + repo + "/actions/runs/101", "/repos/" + repo + "/actions/runs/102":
					runID := strings.TrimPrefix(r.URL.Path, "/repos/"+repo+"/actions/runs/")
					_, _ = fmt.Fprintf(w, `{"id":%s,"run_attempt":1,"event":"push","head_sha":%q}`, runID, head)
				default:
					githubtest.Unexpected(t, w, r)
				}
			})
			if test.staging {
				reads = reads.ForStaging(nil)
			}
			jobs, err := reads.RunJobs(t.Context(), repo, 100)
			if err != nil || len(jobs) != 3 || jobs[1].Name != "ci" || jobs[1].FailedInSetupStep != test.native {
				t.Fatalf("setup jobs = %+v, %v, want native setup = %t", jobs, err, test.native)
			}
			setup, err := reads.FailedTargets(t.Context(), repo, mergebot.GroupRun{ID: 100, Attempt: 1})
			if err != nil || len(setup.Jobs) != 1 || setup.Jobs[0].SetupOnly != test.native {
				t.Fatalf("setup evidence = %+v, %v, want setup only = %t", setup, err, test.native)
			}
			build, err := reads.FailedTargets(t.Context(), repo, mergebot.GroupRun{ID: 101, Attempt: 1, HeadSHA: head, BaseSHA: mergeBase})
			if err != nil || len(build.Jobs) != 1 || build.Jobs[0].Name != "ci" || build.Jobs[0].Evidence.Present() != test.native {
				t.Fatalf("build evidence = %+v, %v, want bazel-bep = %t", build, err, test.native)
			}
			extra, err := reads.FailedTargets(t.Context(), repo, mergebot.GroupRun{ID: 102, Attempt: 1, HeadSHA: head, BaseSHA: mergeBase})
			if err != nil || len(extra.Jobs) != 1 || extra.Jobs[0].Evidence.Present() != test.native {
				t.Fatalf("want selected CI diagnostic after a second failed step = %t, got %+v, %v", test.native, extra, err)
			}
			if test.native {
				file := extra.Jobs[0].Evidence.File
				if file == nil || len(file.Targets) != 1 || file.Targets[0].Label != "//pkg:x_test" ||
					!strings.Contains(file.Infrastructure, "The runner memory check failed.") {
					t.Fatalf("want the original Bazel failure and the later step error: %+v", file)
				}
			}
		})
	}
}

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

func TestRunJobsReadsASetupFailureByItsFirstFailedStep(t *testing.T) {
	t.Parallel()
	step := func(name, conclusion string) map[string]any {
		return map[string]any{"name": name, "status": "completed", "conclusion": conclusion}
	}
	checkout := step("Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1", "success")
	const setupGo, setupNode, buildx = "Run actions/setup-go@b7ad1dad31e06c5925ef5d2fc7ad053ef454303e",
		"Run actions/setup-node@820762786026740c76f36085b0efc47a31fe5020", "Run docker/setup-buildx-action@f87e5991a6d7451dcb8d9637bfbc97413f497069"
	closing := []any{step("Post Set up Bazel", "success"), step("Post "+buildx, "success"), step("Post "+setupNode, "skipped"),
		step("Post Run ./.github/actions/setup-bun", "success"), step("Post "+setupGo, "skipped"),
		step("Post Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1", "success"),
		step("Stop containers", "success"), step("Complete job", "success")}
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
		{"a service image whose registry login failed", listing([]any{step("Set up job", "success"), step("Initialize containers", "failure"),
			step("Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1", "skipped"), step("Download this run's selection", "skipped"),
			step("Set up Bazel", "skipped"), step("Run this leg's ordinary bazel test", "skipped"), step("Keep the ordinary run's evidence", "failure"),
			step("Run the daily fresh pair and compare it with the ordinary run", "skipped"), step("Keep this leg's evidence", "success"),
			step("Judge this leg", "failure"), step("Stop containers", "success"), step("Complete job", "success")}), true},
		{"a leg whose evidence upload the artifact service failed", listing(ranLeg,
			[]any{step("Keep this leg's evidence", "failure"), step("Judge this leg", "success")}, closing), true},
		{"a leg whose checkout cleanup failed", listing(ranLeg, []any{step("Keep this leg's evidence", "success"), step("Judge this leg", "success"),
			step("Post Set up Bazel", "success"), step("Post Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1", "failure"),
			step("Stop containers", "success"), step("Complete job", "success")}), true},
		{"a leg whose runner did not complete the job", listing(ranLeg, []any{step("Keep this leg's evidence", "success"), step("Judge this leg", "success")},
			closing[:len(closing)-1], []any{step("Complete job", "failure")}), true},
		{"a red leg whose evidence upload failed", listing(ranLeg, []any{step("Keep this leg's evidence", "failure"),
			step("Judge this leg", "failure")}, closing), false},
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
	failed := read("failed.zip")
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
		if !strings.HasPrefix(a.Name, mergebot.FailedTargetsArtifactPrefix) {
			continue
		}
		var data []byte
		switch a.Digest {
		case fmt.Sprintf("sha256:%x", sha256.Sum256(failed)):
			data = failed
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
			w.Header().Set("Location", githubtest.URL(r, "/storage"+r.URL.Path))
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
			if !strings.HasSuffix(target.Label, ":merge_bot_drill_test") {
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

// ChecksAt keeps, of every attempt GitHub lists at the commit, the newest run of each asked name
// from each App, whatever order the listing gives them in, and the asked contexts' statuses. It
// lists each asked name alone, so a name it did not ask is never read.
func TestChecksAtReadsTheNewestRunOfEachNameFromEachApp(t *testing.T) {
	listings := map[string]string{
		"ci-ok": `{"total_count":3,"check_runs":[` +
			`{"id":10,"name":"ci-ok","head_sha":"` + head + `","status":"completed","conclusion":"failure","app":{"id":15368}},` +
			`{"id":12,"name":"ci-ok","head_sha":"` + head + `","status":"completed","conclusion":"success","app":{"id":15368}},` +
			`{"id":11,"name":"ci-ok","head_sha":"` + head + `","status":"completed","conclusion":"success","app":{"id":99}}]}`,
		"pr-title": `{"total_count":2,"check_runs":[` +
			`{"id":13,"name":"pr-title","head_sha":"` + head + `","status":"in_progress","app":{"id":15368}},` +
			`{"id":9,"name":"pr-title","head_sha":"` + head + `","status":"completed","conclusion":"success","app":{"id":15368}}]}`,
		"legion-verdict": `{"total_count":0,"check_runs":[]}`,
	}
	var listed []string
	client := landClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/acme/widgets/commits/" + head + "/check-runs":
			name := r.URL.Query().Get("check_name")
			body, asked := listings[name]
			if r.URL.Query().Get("filter") != "all" || !asked {
				t.Errorf("check runs read without filter=all, or of a name not asked: %s", r.URL)
			}
			listed = append(listed, name)
			_, _ = fmt.Fprint(w, body)
		case "/repos/acme/widgets/commits/" + head + "/status":
			_, _ = fmt.Fprint(w, `{"state":"failure","statuses":[`+
				`{"id":21,"context":"legion-verdict","state":"success"},`+
				`{"id":22,"context":"coverage","state":"failure"}]}`)
		default:
			t.Errorf("unexpected %s", r.URL)
			w.WriteHeader(http.StatusNotFound)
		}
	})
	runs, statuses, err := mergebotgithub.New(client).ChecksAt(t.Context(), repo, head, []string{"ci-ok", "pr-title", "legion-verdict"})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"ci-ok", "pr-title", "legion-verdict"}; !slices.Equal(listed, want) {
		t.Fatalf("listed the check runs of %v, want one listing of each asked name %v", listed, want)
	}
	wantRuns := []mergewindow.CheckRun{
		{Name: "ci-ok", Conclusion: "success", App: 99},
		{Name: "ci-ok", Conclusion: "success", App: 15368},
		{Name: "pr-title", App: 15368, Running: true},
	}
	if !slices.Equal(runs, wantRuns) {
		t.Fatalf("runs = %+v, want %+v: the newest run of each asked name from each App", runs, wantRuns)
	}
	if want := []mergewindow.CommitStatus{{Context: "legion-verdict", State: "success"}}; !slices.Equal(statuses, want) {
		t.Fatalf("statuses = %+v, want %+v", statuses, want)
	}
}
