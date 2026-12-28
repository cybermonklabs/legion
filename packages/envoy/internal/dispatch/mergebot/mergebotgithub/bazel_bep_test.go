package mergebotgithub_test

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotgithub"
	"github.com/sjawhar/envoy/internal/githubtest"
)

func oneJobBEPReader(t *testing.T, zipped []byte, steps []string, override func(http.ResponseWriter, *http.Request) bool) mergebotgithub.Reads {
	t.Helper()
	reads, _ := stagingAPI(t, func(w http.ResponseWriter, r *http.Request) {
		if override != nil && override(w, r) {
			return
		}
		switch r.URL.Path {
		case "/repos/" + repo + "/actions/runs/100":
			_, _ = fmt.Fprint(w, `{"id":100,"run_attempt":1}`)
		case "/repos/" + repo + "/actions/runs/100/attempts/1/jobs":
			_, _ = fmt.Fprintf(w, `{"total_count":1,"jobs":[{"name":"ci","head_sha":%q,"status":"completed","conclusion":"failure","check_run_url":"https://api.github.com/repos/acme/widgets/check-runs/502","steps":[%s]}]}`, head, strings.Join(steps, ","))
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
	return reads.ForStaging(nil)
}

func oneJobBEPFailures(t *testing.T, zipped []byte, steps ...string) mergebot.RunFailures {
	t.Helper()
	const buildStep = `{"name":"Build and test","status":"completed","conclusion":"failure"}`
	if len(steps) == 0 {
		steps = []string{buildStep}
	}
	reads := oneJobBEPReader(t, zipped, steps, nil)
	if len(steps) > 1 {
		jobs, err := reads.RunJobs(t.Context(), repo, 100)
		if err != nil || len(jobs) != 1 || jobs[0].FailedInGroupsStep || jobs[0].FailedInSetupStep {
			t.Fatalf("multiple step failures changed the recovery verdict: %+v, %v", jobs, err)
		}
	}
	failures, err := reads.FailedTargets(t.Context(), repo, mergebot.GroupRun{ID: 100, Attempt: 1, Completed: true, Conclusion: "failure"})
	if err != nil {
		t.Fatal(err)
	}
	if len(failures.Jobs) != 1 {
		t.Fatalf("want one failed job, got %+v", failures)
	}
	return failures
}

const failedBuildBEP = `{"id":{"started":{}},"started":{"command":"build"}}
{"id":{"targetCompleted":{"label":"//:required"}},"completed":{"failureDetail":{"message":"compile failed","spawn":{"code":"NON_ZERO_EXIT","spawnExitCode":7}}}}
{"id":{"buildFinished":{}},"finished":{"exitCode":{"name":"BUILD_FAILURE","code":1}},"lastMessage":true}`

func TestStagingKeepsTheFirstBuildFailure(t *testing.T) {
	const build = failedBuildBEP
	const passed = `{"id":{"started":{}},"started":{"command":"test"}}
{"id":{"testSummary":{"label":"//:independent"}},"testSummary":{"overallStatus":"PASSED"}}
{"id":{"buildFinished":{}},"finished":{"exitCode":{"name":"SUCCESS"}},"lastMessage":true}`
	const noTests = `{"id":{"started":{}},"started":{"command":"test"}}
{"id":{"buildFinished":{}},"finished":{"exitCode":{"name":"NO_TESTS_FOUND","code":4}},"lastMessage":true}`
	t.Run("runner memory check fails after the build step", func(t *testing.T) {
		const buildStep = `{"name":"Build and test","status":"completed","conclusion":"failure"}`
		const oom = `{"name":"Check for runner out-of-memory kills","status":"completed","conclusion":"failure"}`
		const collect = `{"name":"Collect test reports","status":"completed","conclusion":"success"}`
		const interrupted = `{"id":{"started":{}},"started":{"command":"test"}}`
		for _, counts := range []string{`{"vmstat":{"before":4,"after":5}}`, `{"vmstat":{"before":4,"after":4}}`} {
			zipped := stagingZip(t, "build.json", []byte(build), stagingZipMember{"bep.json", []byte(interrupted)}, stagingZipMember{"oom-kills.json", []byte(counts)})
			failures := oneJobBEPFailures(t, zipped, buildStep, collect, oom)
			file := failures.Jobs[0].Evidence.File
			if file == nil || !file.TargetsOnly || file.Complete || len(file.Targets) != 1 || !strings.Contains(file.Infrastructure, "memory check") {
				t.Fatalf("lost the build diagnostic after the memory check: %+v", file)
			}
			first := file.Targets[0]
			if first.Label != "//:required" || first.Status != "FAILED_TO_BUILD" || first.Log != "compile failed" || first.Exit != 7 || first.Class != "spawn.NON_ZERO_EXIT" {
				t.Fatalf("first failure = %+v", first)
			}
			members := []mergebot.MemberChange{{Number: 2, Files: []string{"BUILD.bazel"}}}
			for _, cause := range []mergebot.Cause{mergebot.FindCause(failures.Jobs, members), mergebot.FindStagingCause(failures.Jobs, members, nil)} {
				if verdict, named := cause.Verdict(); verdict != mergebot.CauseSplits || len(named) != 0 || cause.Complete || cause.Unknown == "" || len(cause.Targets) != 1 || cause.Targets[0].Label != first.Label {
					t.Fatalf("diagnostic evidence named or cleared a member: %+v", cause)
				}
			}
		}
		failedCollect := strings.Replace(collect, "success", "failure", 1)
		for _, steps := range [][]string{
			{oom, buildStep}, {buildStep, failedCollect}, {buildStep, failedCollect, oom},
			{buildStep, strings.Replace(collect, "success", "cancelled", 1), oom},
			{buildStep, strings.Replace(oom, "failure", "timed_out", 1)},
			{buildStep, strings.Replace(oom, "completed", "in_progress", 1)},
		} {
			zipped := stagingZip(t, "build.json", []byte(build), stagingZipMember{"bep.json", []byte(passed)})
			if failures := oneJobBEPFailures(t, zipped, steps...); failures.Jobs[0].Evidence.Present() {
				t.Fatalf("read unrelated or unfinished steps: %v", steps)
			}
		}
	})
	t.Run("unreadable build cannot hide a failed test", func(t *testing.T) {
		failures := oneJobBEPFailures(t, stagingZip(t, "build.json", []byte("not a build"), stagingZipMember{"bep.json", []byte(oneJobTestBEP)}))
		file := failures.Jobs[0].Evidence.File
		if file == nil || !file.TargetsOnly || file.Complete || file.Infrastructure == "" || len(file.Targets) != 1 || file.Targets[0].Label != "//pkg:x_test" {
			t.Fatalf("test evidence after an unreadable build = %+v", file)
		}
	})
	for _, tc := range []struct {
		name, last string
		want       int
		unread     bool
	}{
		{"independent test passed", passed, 1, false},
		{"no eligible tests", noTests, 1, false},
		{"test failed without a diagnostic", strings.Replace(noTests, `"name":"NO_TESTS_FOUND","code":4`, `"name":"TESTS_FAILED","code":3`, 1), 1, true},
		{"independent test failed", oneJobTestBEP, 2, false},
		{"test wrote no stream", "", 1, true},
		{"test was interrupted", strings.Split(passed, "\n")[0], 1, true},
		{"wrong final command", build, 1, true},
		{"same failed dependency in both commands", strings.Replace(build, `"command":"build"`, `"command":"test"`, 1), 1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			files := []stagingZipMember{{"oom-kills.json", []byte(`{"vmstat":{"before":4,"after":4}}`)}}
			if tc.last != "" {
				files = append(files, stagingZipMember{"bep.json", []byte(tc.last)})
			}
			failures := oneJobBEPFailures(t, stagingZip(t, "build.json", []byte(build), files...))
			file := failures.Jobs[0].Evidence.File
			if file == nil || !file.TargetsOnly || file.Complete || len(file.Targets) != tc.want {
				t.Fatalf("job evidence = %+v, want %d diagnostic targets", file, tc.want)
			}
			if (file.Infrastructure != "") != tc.unread {
				t.Fatalf("test evidence not distinguished: %+v", file)
			}
			first := file.Targets[0]
			if first.Label != "//:required" || first.Status != "FAILED_TO_BUILD" || first.Log != "compile failed" || first.Exit != 7 || first.Class != "spawn.NON_ZERO_EXIT" {
				t.Fatalf("first build failure = %+v", first)
			}
			if tc.want == 2 && (file.Targets[1].Label != "//pkg:x_test" || file.Targets[1].Status != "FAILED") {
				t.Fatalf("independent test failure = %+v", file.Targets[1])
			}
			cause := mergebot.FindCause(failures.Jobs, nil)
			if verdict, members := cause.Verdict(); cause.Complete || verdict != mergebot.CauseSplits || len(members) != 0 {
				t.Fatalf("labels alone named or cleared a member: %+v", cause)
			}
		})
	}
}

func TestOptionalBuildDiagnosticReadFailure(t *testing.T) {
	const build = `{"name":"Build and test","status":"completed","conclusion":"failure"}`
	const memory = `{"name":"Check for runner out-of-memory kills","status":"completed","conclusion":"failure"}`
	const run = "/repos/" + repo + "/actions/runs/100"
	const zipPath = "/repos/" + repo + "/actions/artifacts/1/zip"
	for _, path := range []string{zipPath, run} {
		t.Run("cancel "+path, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			zipped := stagingZip(t, "bep.json", []byte(oneJobTestBEP))
			reads := oneJobBEPReader(t, zipped, []string{build, memory}, func(w http.ResponseWriter, r *http.Request) bool {
				if r.URL.Path != path {
					return false
				}
				cancel()
				http.Error(w, "cancelled", http.StatusInternalServerError)
				return true
			})
			failures, err := reads.FailedTargets(ctx, repo, mergebot.GroupRun{ID: 100, Attempt: 1, Completed: true, Conclusion: "failure"})
			if !errors.Is(err, context.Canceled) || len(failures.Jobs) != 1 || failures.Jobs[0].Evidence.Present() {
				t.Fatalf("cancellation lost or unverified evidence retained: %+v, %v", failures, err)
			}
		})
	}
	for _, tc := range []struct {
		name, path                    string
		optional, replaced, wantError bool
	}{
		{"optional download", zipPath, true, false, false},
		{"optional recheck", run, true, false, false},
		{"newer attempt", run, true, true, false},
		{"mandatory download", zipPath, false, false, true},
		{"mandatory recheck", run, false, false, true},
		{"mandatory listing", run + "/artifacts", true, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			steps := []string{build}
			if tc.optional {
				steps = append(steps, memory)
			}
			var hit atomic.Bool
			zipped := stagingZip(t, "bep.json", []byte(oneJobTestBEP))
			reads := oneJobBEPReader(t, zipped, steps, func(w http.ResponseWriter, r *http.Request) bool {
				if r.URL.Path != tc.path {
					return false
				}
				hit.Store(true)
				if tc.replaced {
					_, _ = fmt.Fprint(w, `{"id":100,"run_attempt":2}`)
				} else {
					http.Error(w, "evidence unavailable", http.StatusInternalServerError)
				}
				return true
			})
			failures, err := reads.FailedTargets(t.Context(), repo, mergebot.GroupRun{ID: 100, Attempt: 1, Completed: true, Conclusion: "failure"})
			if !hit.Load() || (err != nil) != tc.wantError {
				t.Fatalf("injection reached = %v, error = %v, want error = %v", hit.Load(), err, tc.wantError)
			}
			if tc.wantError {
				return
			}
			if len(failures.Jobs) != 1 || failures.Jobs[0].Evidence.Present() {
				t.Fatalf("used missing or stale diagnostic: %+v", failures)
			}
			cause := failures.StagingCause(nil, nil)
			if verdict, named := cause.Verdict(); cause.Unknown == "" || verdict != mergebot.CauseSplits || len(named) != 0 || len(cause.Targets) != 0 {
				t.Fatalf("unknown failure could name or clear a member: %+v", cause)
			}
		})
	}
}

func TestStagingPreservesBothBazelFailuresInCommandOrder(t *testing.T) {
	const build = failedBuildBEP
	t.Run("later build interrupted", func(t *testing.T) {
		archive := stagingZip(t, "bep.json", []byte(oneJobTestBEP),
			stagingZipMember{"build.json", []byte(strings.Split(build, "\n")[0])},
			stagingZipMember{"ci-failed-targets-build.json", []byte(`{"termination":"interrupted"}`)})
		file := oneJobBEPFailures(t, archive).Jobs[0].Evidence.File
		if file == nil || file.Infrastructure == "" || len(file.Targets) != 1 || file.Targets[0].Status != "FAILED" || file.Targets[0].Label != "//pkg:x_test" {
			t.Fatalf("lost the test failure after an interrupted build: %+v", file)
		}
	})
	withStart := func(stream, value string) string {
		return strings.Replace(stream, `"started":{"command"`, `"started":{`+value+`,"command"`, 1)
	}
	for _, tc := range []struct {
		name, tests, build string
		buildRecord        bool
		first              string
	}{
		{"no timestamps", oneJobTestBEP, build, true, "//:required"},
		{"same start", withStart(oneJobTestBEP, `"startTimeMillis":"100"`), withStart(build, `"startTimeMillis":"100"`), true, "//:required"},
		{"test first with both summaries", withStart(oneJobTestBEP, `"startTimeMillis":"100"`), withStart(build, `"startTimeMillis":"200"`), true, "//pkg:x_test"},
		{"build first with both summaries", withStart(oneJobTestBEP, `"startTimeMillis":"200"`), withStart(build, `"startTimeMillis":"100"`), true, "//:required"},
		{"lost records after test", withStart(oneJobTestBEP, `"startTimeMillis":"100"`), withStart(build, `"startTimeMillis":"200"`), false, "//pkg:x_test"},
		{"build ran before test", withStart(oneJobTestBEP, `"startTimeMillis":"200"`), withStart(build, `"startTimeMillis":"100"`), false, "//:required"},
		{"test timestamps", withStart(oneJobTestBEP, `"startTime":"2026-12-28T03:55:10.349Z"`), withStart(build, `"startTime":"2026-12-28T03:55:16.377Z"`), false, "//pkg:x_test"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			files := []stagingZipMember{{"bep.json", []byte(tc.tests)}, {"oom-kills.json", []byte(`{"vmstat":{"before":4,"after":4}}`)}}
			if tc.buildRecord {
				files = append(files, stagingZipMember{"ci-failed-targets.json", []byte(`{"command":"test","exit_code":3}`)}, stagingZipMember{"ci-failed-targets-build.json", []byte(`{"command":"build","exit_code":1}`)})
			}
			failures := oneJobBEPFailures(t, stagingZip(t, "build.json", []byte(tc.build), files...))
			file := failures.Jobs[0].Evidence.File
			if file == nil || !file.TargetsOnly || file.Complete || len(file.Targets) != 2 || file.Targets[0].Label != tc.first {
				t.Fatalf("unexpected command order or missing failures: %+v", file)
			}
			first, second := file.Targets[0], file.Targets[1]
			if first.Label == "//:required" {
				first, second = second, first
			}
			if first.Label != "//pkg:x_test" || first.Status != "FAILED" || second.Label != "//:required" || second.Exit != 7 || second.Log != "compile failed" {
				t.Fatalf("lost the test verdict or build diagnostic: %+v", file.Targets)
			}
			if verdict, named := failures.StagingCause(nil, nil).Verdict(); verdict != mergebot.CauseSplits || len(named) != 0 {
				t.Fatalf("diagnostics gave verdict %s, named %v", verdict, named)
			}
		})
	}
}

func TestStagingBazelPeerEvidence(t *testing.T) {
	const interrupted = `{"id":{"started":{}},"started":{"command":"build"}}
{"id":{"buildFinished":{}},"finished":{"exitCode":{"name":"INTERRUPTED","code":8}}}
{"id":{"buildMetrics":{}},"buildMetrics":{},"lastMessage":true}`
	const success = `{"id":{"started":{}},"started":{"command":"build"}}
{"id":{"buildFinished":{}},"finished":{"exitCode":{"name":"SUCCESS"}},"lastMessage":true}`
	buildSummary := stagingZipMember{"ci-failed-targets-build.json", []byte(`{"command":"build","exit_code":1}`)}
	buildLog := stagingZipMember{"build-exec.binpb.zst", []byte("execution log")}
	testLog := stagingZipMember{"test-exec.binpb.zst", []byte("execution log")}
	for _, tc := range []struct {
		name, stream string
		extra        []stagingZipMember
		label        string
		unknown      bool
	}{
		{"historical test", oneJobTestBEP, nil, "//pkg:x_test", false},
		{"successful build", oneJobTestBEP, []stagingZipMember{{"build.json", []byte(success)}}, "//pkg:x_test", false},
		{"historical build", failedBuildBEP, nil, "//:required", false},
		{"test with own log", oneJobTestBEP, []stagingZipMember{testLog, {"ci-failed-targets.json", []byte(`{"version":1,"command":"test","exit_code":3}`)}}, "//pkg:x_test", false},
		{"build with own log", failedBuildBEP, []stagingZipMember{buildLog}, "//:required", false},
		{"promoted build after missing test", failedBuildBEP, []stagingZipMember{buildSummary}, "//:required", true},
		{"test missing after execution", failedBuildBEP, []stagingZipMember{testLog}, "//:required", true},
		{"build missing after test", oneJobTestBEP, []stagingZipMember{buildSummary}, "//pkg:x_test", true},
		{"build log survives", oneJobTestBEP, []stagingZipMember{buildLog}, "//pkg:x_test", true},
		{"partial build summary", oneJobTestBEP, []stagingZipMember{{"ci-failed-targets-build.part", nil}}, "//pkg:x_test", true},
		{"finished interrupted build", oneJobTestBEP, []stagingZipMember{{"build.json", []byte(interrupted)}}, "//pkg:x_test", true},
		{"finished interrupted test", strings.Replace(interrupted, `"build"`, `"test"`, 1), []stagingZipMember{{"build.json", []byte(failedBuildBEP)}}, "//:required", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			members := append(tc.extra, stagingZipMember{"oom-kills.json", []byte(`{"vmstat":{"before":4,"after":4}}`)})
			failures := oneJobBEPFailures(t, stagingZip(t, "bep.json", []byte(tc.stream), members...))
			file := failures.Jobs[0].Evidence.File
			if file == nil || len(file.Targets) != 1 || file.Targets[0].Label != tc.label || (file.Infrastructure != "") != tc.unknown {
				t.Fatalf("want %s, unknown=%v, got %+v", tc.label, tc.unknown, file)
			}
			cause := failures.StagingCause(nil, nil)
			if verdict, named := cause.Verdict(); verdict != mergebot.CauseSplits || len(named) != 0 || (cause.Unknown != "") != tc.unknown || cause.Complete {
				t.Fatalf("staging cause = %+v, want unknown=%v and no member", cause, tc.unknown)
			}
		})
	}
}

func TestStagingCanonicalBazelSummary(t *testing.T) {
	const merge = "2222222222222222222222222222222222222222"
	mergeBuild := strings.Replace(failedBuildBEP, "\n", "\n"+`{"id":{"buildMetadata":{}},"buildMetadata":{"metadata":{"COMMIT_SHA":"`+merge+`"}}}`+"\n", 1)
	const missingTest = `{"version":1,"producer":"github-actions","run_id":"acme/widgets/100/1/ci","head_sha":"1111111111111111111111111111111111111111","command":"test","termination":"exited","exit_code":3,"event_file":"missing","tests_judged":null}`
	const legacyBuild = `{"version":1,"producer":"github-actions","run_id":"acme/widgets/100/1/ci","head_sha":"1111111111111111111111111111111111111111","command":"build","termination":"exited","exit_code":1,"event_file":"complete","tests_judged":0}`
	const testOnly = `{"version":1,"producer":"github-actions","run_id":"acme/widgets/100/1/ci","head_sha":"1111111111111111111111111111111111111111","command":"test","termination":"exited","exit_code":3,"event_file":"complete","tests_judged":1}`
	for _, tc := range []struct {
		name, stream, summary, label string
		unknown                      bool
	}{
		{"promoted build beside test record", failedBuildBEP, missingTest, "//:required", true},
		{"tested merge commit", mergeBuild, strings.Replace(missingTest, head, merge, 1), "//:required", true},
		{"wrong tested commit", mergeBuild, missingTest, "//:required", false},
		{"test beside build record", oneJobTestBEP, legacyBuild, "//pkg:x_test", true},
		{"legacy build record", failedBuildBEP, legacyBuild, "//:required", false},
		{"test only", oneJobTestBEP, testOnly, "//pkg:x_test", false},
		{"other version", failedBuildBEP, strings.Replace(missingTest, `"version":1`, `"version":2`, 1), "//:required", false},
		{"other attempt", failedBuildBEP, strings.Replace(missingTest, "/100/1/ci", "/100/2/ci", 1), "//:required", false},
		{"other head", failedBuildBEP, strings.Replace(missingTest, head, strings.Repeat("2", 40), 1), "//:required", false},
		{"other producer", failedBuildBEP, strings.Replace(missingTest, "github-actions", "local", 1), "//:required", false},
		{"not started", failedBuildBEP, strings.Replace(missingTest, `"exited"`, `"not_started"`, 1), "//:required", false},
		{"truncated", failedBuildBEP, strings.TrimSuffix(missingTest, "}"), "//:required", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			archive := stagingZip(t, "bep.json", []byte(tc.stream),
				stagingZipMember{"ci-failed-targets.json", []byte(tc.summary)},
				stagingZipMember{"oom-kills.json", []byte(`{"vmstat":{"before":4,"after":4}}`)})
			failures := oneJobBEPFailures(t, archive)
			file := failures.Jobs[0].Evidence.File
			if file == nil || len(file.Targets) != 1 || file.Targets[0].Label != tc.label || (file.Infrastructure != "") != tc.unknown {
				t.Fatalf("want %s, unknown=%v, got %+v", tc.label, tc.unknown, file)
			}
			cause := failures.StagingCause(nil, nil)
			if (cause.Unknown != "") != tc.unknown || len(cause.Targets) != 1 || cause.Targets[0].Label != tc.label {
				t.Fatalf("want %s, unknown=%v, got %+v", tc.label, tc.unknown, cause)
			}
		})
	}
}
