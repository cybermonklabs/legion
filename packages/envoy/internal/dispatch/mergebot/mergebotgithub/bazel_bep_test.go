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
			_, _ = fmt.Fprintf(w, `{"id":100,"run_attempt":1,"head_sha":%q,"event":"push"}`, head)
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
	return oneJobBEPFailuresForEvent(t, zipped, "push", steps...)
}

func oneJobBEPFailuresForEvent(t *testing.T, zipped []byte, event string, steps ...string) mergebot.RunFailures {
	t.Helper()
	const buildStep = `{"name":"Build and test","status":"completed","conclusion":"failure"}`
	if len(steps) == 0 {
		steps = []string{buildStep}
	}
	reads := oneJobBEPReader(t, zipped, steps, func(w http.ResponseWriter, r *http.Request) bool {
		if event == "pull_request" && r.URL.Path == "/repos/"+repo+"/git/commits/"+other {
			_, _ = fmt.Fprintf(w, `{"sha":%q,"tree":{"sha":%q},"parents":[{"sha":%q},{"sha":%q}]}`, other, group, mergeBase, head)
			return true
		}
		if event == "pull_request" && r.URL.Path == "/repos/"+repo+"/pulls/22" {
			_, _ = fmt.Fprintf(w, `{"number":22,"head":{"sha":%q},"base":{"ref":"main"}}`, head)
			return true
		}
		if r.URL.Path != "/repos/"+repo+"/actions/runs/100" {
			return false
		}
		_, _ = fmt.Fprintf(w, `{"id":100,"run_attempt":1,"event":%q,"head_sha":%q,"pull_requests":[{"number":22}]}`, event, head)
		return true
	})
	if len(steps) > 1 {
		jobs, err := reads.RunJobs(t.Context(), repo, 100)
		if err != nil || len(jobs) != 1 || jobs[0].FailedInGroupsStep || jobs[0].FailedInSetupStep {
			t.Fatalf("multiple step failures changed the recovery verdict: %+v, %v", jobs, err)
		}
	}
	run := mergebot.GroupRun{ID: 100, Attempt: 1, Completed: true, Conclusion: "failure"}
	if event == "push" {
		run.HeadSHA, run.BaseSHA = head, mergeBase
	}
	failures, err := reads.FailedTargets(t.Context(), repo, run)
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
		for _, step := range []string{failedCollect, strings.Replace(failedCollect, "Collect test reports", "Stop isolated test Docker", 1)} {
			archive := stagingZip(t, "bep.json", []byte(build))
			failures := oneJobBEPFailures(t, archive, buildStep, step)
			if file := failures.Jobs[0].Evidence.File; file == nil || len(file.Targets) != 1 || file.Infrastructure == "" {
				t.Fatalf("lost optional diagnostic after %s: %+v", step, file)
			}
		}
		for _, steps := range [][]string{
			{oom, buildStep},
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
	}{
		{"independent test passed", passed, 1},
		{"no eligible tests", noTests, 1},
		{"test failed without a diagnostic", strings.Replace(noTests, `"name":"NO_TESTS_FOUND","code":4`, `"name":"TESTS_FAILED","code":3`, 1), 1},
		{"independent test failed", oneJobTestBEP, 2},
		{"test wrote no stream", "", 1},
		{"test was interrupted", strings.Split(passed, "\n")[0], 1},
		{"wrong final command", build, 1},
		{"same failed dependency in both commands", strings.Replace(build, `"command":"build"`, `"command":"test"`, 1), 1},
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
			if file.Infrastructure == "" {
				t.Fatalf("staging stops after a failed build: %+v", file)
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
	for _, path := range []string{run + "/artifacts", zipPath, run} {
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
		{"mandatory refusal", run, false, false, true},
		{"optional listing", run + "/artifacts", true, false, false},
		{"mandatory listing", run + "/artifacts", false, false, true},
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
				} else if tc.name == "mandatory refusal" {
					http.Error(w, "denied", http.StatusForbidden)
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
		{"successful build without summaries", oneJobTestBEP, []stagingZipMember{{"build.json", []byte(stagedBEP(success))}}, "//pkg:x_test", true},
		{"historical build", failedBuildBEP, nil, "//:required", false},
		{"test with own log", oneJobTestBEP, []stagingZipMember{testLog}, "//pkg:x_test", false},
		{"incomplete summary", oneJobTestBEP, []stagingZipMember{testLog, {"ci-failed-targets.json", []byte(`{"version":1,"command":"test","exit_code":3}`)}}, "//pkg:x_test", true},
		{"build with own log", failedBuildBEP, []stagingZipMember{buildLog}, "//:required", false},
		{"promoted build after missing test", failedBuildBEP, []stagingZipMember{buildSummary}, "//:required", true},
		{"test missing after execution", failedBuildBEP, []stagingZipMember{testLog}, "//:required", true},
		{"build missing after test", oneJobTestBEP, []stagingZipMember{buildSummary}, "//pkg:x_test", true},
		{"build log survives", oneJobTestBEP, []stagingZipMember{buildLog}, "//pkg:x_test", true},
		{"partial build summary", oneJobTestBEP, []stagingZipMember{{"ci-failed-targets-build.part", nil}}, "//pkg:x_test", true},
		{"finished interrupted build", oneJobTestBEP, []stagingZipMember{{"build.json", []byte(stagedBEP(interrupted))}}, "//pkg:x_test", true},
		{"finished interrupted test", strings.Replace(interrupted, `"build"`, `"test"`, 1), []stagingZipMember{{"build.json", []byte(stagedBEP(failedBuildBEP))}}, "//:required", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			members := append(tc.extra, stagingZipMember{"oom-kills.json", []byte(`{"vmstat":{"before":4,"after":4}}`)})
			failures := oneJobBEPFailures(t, stagingZip(t, "bep.json", []byte(stagedBEP(tc.stream)), members...))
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

func stampedBEP(stream, sha string) string {
	return strings.Replace(stream, "\n", "\n"+`{"id":{"buildMetadata":{}},"buildMetadata":{"metadata":{"COMMIT_SHA":"`+sha+`"}}}`+"\n", 1)
}

func stagedBEP(stream string) string {
	return `{"optionsParsed":{"cmdLine":["--repo_env=LEGION_BASE_SHA=` + mergeBase + `"]}}` + "\n" + stampedBEP(stream, head)
}

func startedBEP(stream, millis string) string {
	if millis == "" {
		return stream
	}
	return strings.Replace(stream, `"started":{"command"`, `"started":{"startTimeMillis":"`+millis+`","command"`, 1)
}

const mergeBase = "cccccccccccccccccccccccccccccccccccccccc"
const mergeEvent = `{"pull_request":22,"base_ref":"main","base_sha":"bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb","base":"` + mergeBase + `","head_sha":"` + other + `","kind":"pull-request"}`

func TestBazelFailureRevision(t *testing.T) {
	build, test := stampedBEP(failedBuildBEP, head), stampedBEP(oneJobTestBEP, head)
	otherBuild, otherTest := stampedBEP(failedBuildBEP, other), stampedBEP(oneJobTestBEP, other)
	for _, tc := range []struct {
		name, event, build, bep, labels string
		unknown                         bool
	}{
		{"foreign build", "push", otherBuild, test, "//pkg:x_test", true},
		{"foreign test", "push", build, otherTest, "//:required", true},
		{"both foreign", "push", otherBuild, otherTest, "", true},
		{"foreign build alone", "push", "", otherBuild, "", true},
		{"foreign test alone", "push", "", otherTest, "", true},
		{"contradictory stamps", "push", stampedBEP(build, other), test, "//pkg:x_test", true},
		{"failed build cannot precede a staging test", "push", build, test, "//:required,//pkg:x_test", true},
		{"unstamped failed pair", "push", failedBuildBEP, oneJobTestBEP, "//:required,//pkg:x_test", true},
		{"merge pair", "pull_request", otherBuild, otherTest, "//:required,//pkg:x_test", true},
		{"merge test only", "pull_request", "", otherTest, "//pkg:x_test", true},
		{"branch build beside merge test", "pull_request", build, otherTest, "//pkg:x_test", true},
		{"branch test beside merge build", "pull_request", otherBuild, test, "//:required", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// The same event file cannot turn a push into a pull request.
			files := []stagingZipMember{
				{"event.json", []byte(mergeEvent)},
				{"oom-kills.json", []byte(`{"vmstat":{"before":4,"after":4}}`)},
			}
			if tc.build != "" {
				files = append(files, stagingZipMember{"build.json", []byte(tc.build)})
			}
			archive := stagingZip(t, "bep.json", []byte(tc.bep), files...)
			cause := oneJobBEPFailuresForEvent(t, archive, tc.event).StagingCause(nil, nil)
			var labels []string
			for _, target := range cause.Targets {
				labels = append(labels, target.Label)
			}
			if strings.Join(labels, ",") != tc.labels || (cause.Unknown != "") != tc.unknown {
				t.Fatalf("want labels %q, unknown=%v, got %+v", tc.labels, tc.unknown, cause)
			}
		})
	}
}

func TestPullRequestBazelCheckout(t *testing.T) {
	t.Run("legacy archive without a checkout record or stamp", func(t *testing.T) {
		archive := stagingZip(t, "bep.json", []byte(oneJobTestBEP),
			stagingZipMember{"oom-kills.json", []byte(`{"vmstat":{"before":4,"after":4}}`)})
		cause := oneJobBEPFailuresForEvent(t, archive, "pull_request").StagingCause(nil, nil)
		if cause.Unknown != "" || len(cause.Targets) != 1 || cause.Targets[0].Label != "//pkg:x_test" {
			t.Fatalf("lost the legacy diagnostic: %+v", cause)
		}
	})
	for _, tc := range []struct{ name, event, sha string }{
		{"record and stream name the branch", strings.Replace(mergeEvent, other, head, 1), head},
		{"record names another first parent", strings.Replace(mergeEvent, mergeBase, group, 1), other},
	} {
		t.Run(tc.name, func(t *testing.T) {
			archive := stagingZip(t, "bep.json", []byte(stampedBEP(oneJobTestBEP, tc.sha)),
				stagingZipMember{"event.json", []byte(tc.event)},
				stagingZipMember{"oom-kills.json", []byte(`{"vmstat":{"before":4,"after":4}}`)})
			cause := oneJobBEPFailuresForEvent(t, archive, "pull_request").StagingCause(nil, nil)
			if cause.Unknown == "" || len(cause.Targets) != 0 {
				t.Fatalf("used a failure from an unverified checkout: %+v", cause)
			}
		})
	}
}

func TestPullRequestPreparationFailure(t *testing.T) {
	const passedBuild = `{"started":{"command":"build"}}
{"finished":{"exitCode":{"name":"SUCCESS"}},"lastMessage":true}`
	const passedTest = `{"started":{"command":"test"}}
{"finished":{"exitCode":{"name":"SUCCESS"}},"lastMessage":true}`
	const common = `{"version":1,"producer":"github-actions","run_id":"acme/widgets/100/1/ci","head_sha":"` + other + `","termination":"exited","event_file":"complete","first_error":{"phase":"test-build","text":"compile failed"},`
	const earlier = `"failed_targets":[{"label":"//:required","kind":"build_failure","status":"FAILED_TO_BUILD","phase":"test-build"}]`
	const preparation = common + `"command":"build","exit_code":1,` + earlier + `}`
	const tests = common + `"command":"test","exit_code":0,` + earlier + `}`
	for _, tc := range []struct {
		name, record, reason string
	}{
		{"both later commands passed", preparation, "does not identify the tested merge"},
		{"wrong attempt", strings.Replace(preparation, "/100/1/", "/100/2/", 1), "does not belong to this job and attempt"},
		{"wrong phase", strings.Replace(preparation, "test-build", "test", 1), "unverified command phase"},
		{"missing referenced summary", "", "unverified command phase"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			files := []stagingZipMember{
				{"event.json", []byte(mergeEvent)},
				{"test-build.json", []byte(stampedBEP(failedBuildBEP, other))},
				{"build.json", []byte(stampedBEP(passedBuild, other))},
				{"ci-failed-targets.json", []byte(tests)},
				{"oom-kills.json", []byte(`{"vmstat":{"before":4,"after":4}}`)},
			}
			if tc.record != "" {
				files = append(files, stagingZipMember{"ci-failed-targets-test-build.json", []byte(tc.record)})
			}
			archive := stagingZip(t, "bep.json", []byte(stampedBEP(passedTest, other)), files...)
			failures := oneJobBEPFailuresForEvent(t, archive, "pull_request")
			file := failures.Jobs[0].Evidence.File
			if file == nil || len(file.Targets) != 1 || !strings.Contains(failures.StagingCause(nil, nil).Unknown, tc.reason) {
				t.Fatalf("lost or misattributed preparation failure: %+v", file)
			}
			if target := file.Targets[0]; target.Label != "//:required" || target.Exit != 7 || target.Log != "compile failed" {
				t.Fatalf("lost the first failed action: %+v", target)
			}
		})
	}
	for _, tc := range []struct{ phase, reason string }{
		{"test", "does not identify the tested merge"},
		{"test-build", "unverified command phase"},
	} {
		t.Run("test failure marked "+tc.phase, func(t *testing.T) {
			withFailure := strings.TrimSuffix(earlier, "]") + `,{"label":"//pkg:x_test","kind":"test_failure","status":"FAILED","phase":"` + tc.phase + `"}]`
			record := common + `"command":"test","exit_code":3,"test_summaries":[{"label":"//pkg:x_test","status":"FAILED"}],` + withFailure + `}`
			archive := stagingZip(t, "bep.json", []byte(stampedBEP(oneJobTestBEP, other)),
				stagingZipMember{"event.json", []byte(mergeEvent)},
				stagingZipMember{"test-build.json", []byte(stampedBEP(failedBuildBEP, other))},
				stagingZipMember{"build.json", []byte(stampedBEP(passedBuild, other))},
				stagingZipMember{"ci-failed-targets-test-build.json", []byte(preparation)},
				stagingZipMember{"ci-failed-targets.json", []byte(record)},
				stagingZipMember{"oom-kills.json", []byte(`{"vmstat":{"before":4,"after":4}}`)})
			cause := oneJobBEPFailuresForEvent(t, archive, "pull_request").StagingCause(nil, nil)
			if !strings.Contains(cause.Unknown, tc.reason) || len(cause.Targets) != 2 ||
				cause.Targets[0].Label != "//:required" || cause.Targets[0].Log != "compile failed" ||
				cause.Targets[1].Label != "//pkg:x_test" || cause.Targets[1].Status != "FAILED" {
				t.Fatalf("want both failures and %q: %+v", tc.reason, cause)
			}
		})
	}
}

func TestBazelCommandEvidence(t *testing.T) {
	const commandLine = `{"structuredCommandLine":{"commandLineLabel":"canonical","sections":[{"sectionLabel":"command options","optionList":{"option":[{"optionName":"build_tests_only","optionValue":"1"},{"optionName":"repo_env","optionValue":"LEGION_BASE_SHA=` + mergeBase + `"}]}}]}}`
	for _, tc := range []struct {
		name, event, stamp, options string
		unknown                     bool
	}{
		{"missing staging build", "push", head, commandLine, true},
		{"only parsed options survive", "push", head, `{"optionsParsed":{"cmdLine":["--build_tests_only"]}}`, true},
		{"only arguments survive", "push", head, `{"unstructuredCommandLine":{"args":["--build_tests_only"]}}`, true},
		{"combined test", "push", head, strings.Replace(commandLine, `"1"`, `"0"`, 1), false},
		{"missing pull request build", "pull_request", other, commandLine, true},
		{"historical merge without recorder", "pull_request", other, strings.Replace(commandLine, `"1"`, `"0"`, 1), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stream := stampedBEP(oneJobTestBEP, tc.stamp)
			if tc.event == "push" {
				stream = stagedBEP(oneJobTestBEP)
			}
			archive := stagingZip(t, "bep.json", []byte(tc.options+"\n"+stream),
				stagingZipMember{"oom-kills.json", []byte(`{"vmstat":{"before":4,"after":4}}`)})
			cause := oneJobBEPFailuresForEvent(t, archive, tc.event).StagingCause(nil, nil)
			if len(cause.Targets) != 1 || cause.Targets[0].Label != "//pkg:x_test" || (cause.Unknown != "") != tc.unknown {
				t.Fatalf("want test diagnostic, unknown=%v, got %+v", tc.unknown, cause)
			}
		})
	}
}

func TestBazelHistoricalCheckout(t *testing.T) {
	const summary = `{"version":1,"producer":"github-actions","run_id":"acme/widgets/100/1/ci","command":"test","termination":"exited","event_file":"complete","exit_code":3,"head_sha":"` + other + `","base_sha":"` + mergeBase + `"}`
	for _, tc := range []struct {
		name, stamp, record string
		keep                bool
	}{
		{"branch checkout", head, "", true},
		{"merge checked against both parents", other, summary, true},
		{"unverified merge", other, "", false},
		{"other attempt", other, strings.Replace(summary, "/100/1/", "/100/2/", 1), false},
		{"wrong first parent", other, strings.Replace(summary, mergeBase, group, 1), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			files := []stagingZipMember{{"oom-kills.json", []byte(`{"vmstat":{"before":4,"after":4}}`)}}
			if tc.record != "" {
				files = append(files, stagingZipMember{"ci-failed-targets.json", []byte(tc.record)})
			}
			archive := stagingZip(t, "bep.json", []byte(stampedBEP(oneJobTestBEP, tc.stamp)), files...)
			cause := oneJobBEPFailuresForEvent(t, archive, "pull_request").StagingCause(nil, nil)
			if tc.keep {
				if len(cause.Targets) != 1 || cause.Targets[0].Label != "//pkg:x_test" || (cause.Unknown != "") != (tc.stamp == other) {
					t.Fatalf("lost verified diagnostic: %+v", cause)
				}
			} else if len(cause.Targets) != 0 || cause.Unknown == "" {
				t.Fatalf("accepted an unverified merge: %+v", cause)
			}
		})
	}
}

func TestBazelSplitSummaries(t *testing.T) {
	const common = `{"version":1,"producer":"github-actions","run_id":"acme/widgets/100/1/ci","head_sha":"` + head + `","base_sha":"` + mergeBase + `","termination":"exited","event_file":"complete",`
	const build = common + `"command":"build","exit_code":0}`
	const success = `{"id":{"started":{}},"started":{"command":"build"}}
{"id":{"buildFinished":{}},"finished":{"exitCode":{"name":"SUCCESS"}},"lastMessage":true}`
	const failedTest = `{"label":"//pkg:x_test","configuration":"k8","status":"FAILED"}`
	const test = common + `"command":"test","exit_code":3,"test_summaries":[` + failedTest + `],"failed_targets":[{"label":"//pkg:x_test","configuration":"k8","kind":"test_failure","status":"FAILED","phase":"test"}]}`
	tests := strings.Replace(oneJobTestBEP, `"label":"//pkg:x_test"`, `"label":"//pkg:x_test","configuration":{"id":"k8"}`, 1)
	stream := stagedBEP(startedBEP(tests, "2000"))
	for _, tc := range []struct {
		name, buildRecord, testRecord string
		unknown                       bool
	}{
		{"matching", build, test, false},
		{"missing build summary", "", test, true},
		{"missing test summary", build, "", true},
		{"missing both summaries", "", "", true},
		{"test outcome contradicts its event stream", build, strings.Replace(test, failedTest, `{"label":"//pkg:x_test","configuration":"k8","status":"PASSED"},{"label":"//pkg:other_test","configuration":"k8","status":"FAILED"}`, 1), true},
		{"failed-target record names a different test", build, strings.Replace(test, `"failed_targets":[{"label":"//pkg:x_test"`, `"failed_targets":[{"label":"//pkg:other_test"`, 1), true},
		{"different test configuration", build, strings.Replace(test, `"configuration":"k8"`, `"configuration":"arm64"`, 1), true},
		{"older summary without outcomes", build, common + `"command":"test","exit_code":3}`, false},
		{"foreign build", strings.Replace(build, head, other, 1), test, true},
		{"foreign test", build, strings.Replace(test, head, other, 1), true},
		{"other attempt", strings.Replace(build, "/100/1/", "/100/2/", 1), test, true},
		{"other job", strings.Replace(build, "/1/ci", "/1/other", 1), test, true},
		{"truncated build", strings.TrimSuffix(build, "}"), test, true},
		{"invalid test", build, `{}`, true},
		{"missing exit", strings.Replace(build, `"exit_code":0`, `"exit_code":null`, 1), test, true},
		{"different bases", strings.Replace(build, mergeBase, group, 1), test, true},
		{"two test records", test, test, true},
		{"two build records", build, build, true},
		{"build reported as not started", `{"version":1,"producer":"github-actions","run_id":"acme/widgets/100/1/ci","head_sha":"` + head + `","command":null,"exit_code":null,"termination":"not_started","event_file":"missing"}`, test, true},
		{"interrupted build", strings.Replace(build, "exited", "interrupted", 1), test, true},
		{"test exit disagrees", build, strings.Replace(test, `"exit_code":3`, `"exit_code":0`, 1), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var files []stagingZipMember
			if tc.testRecord != "" {
				files = append(files, stagingZipMember{"ci-failed-targets.json", []byte(tc.testRecord)})
			}
			if tc.buildRecord != "" {
				files = append(files, stagingZipMember{"ci-failed-targets-build.json", []byte(tc.buildRecord)})
			}
			files = append(files,
				stagingZipMember{"build.json", []byte(stagedBEP(startedBEP(success, "1000")))},
				stagingZipMember{"oom-kills.json", []byte(`{"vmstat":{"before":4,"after":4}}`)})
			for range 2 {
				archive := stagingZip(t, "bep.json", []byte(stream), files...)
				cause := oneJobBEPFailures(t, archive).StagingCause(nil, nil)
				if (cause.Unknown != "") != tc.unknown || len(cause.Targets) != 1 ||
					cause.Targets[0].Label != "//pkg:x_test" || cause.Targets[0].Status != "FAILED" {
					t.Fatalf("want the failed test, unknown=%v, got %+v", tc.unknown, cause)
				}
				files[0], files[1] = files[1], files[0]
			}
			if !tc.unknown {
				for _, duplicate := range files[:2] {
					archive := stagingZip(t, "bep.json", []byte(stream), append(files, duplicate)...)
					cause := oneJobBEPFailures(t, archive).StagingCause(nil, nil)
					if cause.Unknown == "" || len(cause.Targets) != 1 || cause.Targets[0].Label != "//pkg:x_test" {
						t.Fatalf("duplicate summary permitted attribution or lost the test: %+v", cause)
					}
				}
			}
		})
	}
	for _, tc := range []struct {
		name, buildStart, testStart string
	}{
		{"missing build start", "", "1000"},
		{"missing test start", "2000", ""},
		{"equal starts", "1000", "1000"},
		{"test started before the build", "2000", "1000"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			archive := stagingZip(t, "bep.json", []byte(stagedBEP(startedBEP(tests, tc.testStart))),
				stagingZipMember{"build.json", []byte(stagedBEP(startedBEP(success, tc.buildStart)))},
				stagingZipMember{"ci-failed-targets-build.json", []byte(build)},
				stagingZipMember{"ci-failed-targets.json", []byte(test)},
				stagingZipMember{"oom-kills.json", []byte(`{"vmstat":{"before":4,"after":4}}`)})
			cause := oneJobBEPFailures(t, archive).StagingCause(nil, nil)
			if cause.Unknown == "" || len(cause.Targets) != 1 ||
				cause.Targets[0].Label != "//pkg:x_test" || cause.Targets[0].Status != "FAILED" {
				t.Fatalf("want unknown attribution and the failed test: %+v", cause)
			}
		})
	}
}

func TestBazelSummaryCoversBothFailedTests(t *testing.T) {
	const common = `{"version":1,"producer":"github-actions","run_id":"acme/widgets/100/1/ci","head_sha":"` + head + `","base_sha":"` + mergeBase + `","termination":"exited","event_file":"complete","command":"test","exit_code":3`
	const second = `{"id":{"testSummary":{"label":"//pkg:y_test","configuration":{"id":"arm64"}}},"testSummary":{"overallStatus":"TIMEOUT"}}`
	const firstSummary = `{"label":"//pkg:x_test","status":"FAILED"}`
	const secondSummary = `{"label":"//pkg:y_test","configuration":"arm64","status":"TIMEOUT"}`
	const firstFailure = `{"label":"//pkg:x_test","kind":"test_failure","status":"FAILED","phase":"test"}`
	const secondFailure = `{"label":"//pkg:y_test","configuration":"arm64","kind":"test_failure","status":"TIMEOUT","phase":"test"}`
	const summaries = `,"test_summaries":[` + firstSummary + `,` + secondSummary + `]`
	const failures = `,"failed_targets":[` + firstFailure + `,` + secondFailure + `]`
	stream := stagedBEP(strings.Replace(oneJobTestBEP, "\n", "\n"+second+"\n", 1))
	for _, tc := range []struct {
		name, outcomes string
		unknown        bool
	}{
		{"matching", summaries + failures, false},
		{"older record without test summaries", failures, false},
		{"older record without failed targets", summaries, false},
		{"empty test summaries", `,"test_summaries":[]` + failures, true},
		{"partial test summaries", `,"test_summaries":[` + firstSummary + `]` + failures, true},
		{"duplicate test summary hides a failure", `,"test_summaries":[` + firstSummary + `,` + firstSummary + `]` + failures, true},
		{"null test summaries", `,"test_summaries":null` + failures, true},
		{"empty failed targets", summaries + `,"failed_targets":[]`, true},
		{"partial failed targets", summaries + `,"failed_targets":[` + firstFailure + `]`, true},
		{"duplicate failed target hides a failure", summaries + `,"failed_targets":[` + firstFailure + `,` + firstFailure + `]`, true},
		{"null failed targets", summaries + `,"failed_targets":null`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			zipped := stagingZip(t, "bep.json", []byte(stream),
				stagingZipMember{"ci-failed-targets.json", []byte(common + tc.outcomes + "}")},
				stagingZipMember{"oom-kills.json", []byte(`{"vmstat":{"before":4,"after":4}}`)})
			cause := oneJobBEPFailures(t, zipped).StagingCause([]mergebot.MemberChange{{Number: 22}}, nil)
			if (cause.Unknown != "") != tc.unknown || cause.Complete || len(cause.Targets) != 2 ||
				cause.Targets[0].Label != "//pkg:x_test" || cause.Targets[0].Status != "FAILED" ||
				cause.Targets[1].Label != "//pkg:y_test" || cause.Targets[1].Status != "TIMEOUT" {
				t.Fatalf("want both event diagnostics and unknown=%v: %+v", tc.unknown, cause)
			}
		})
	}
	t.Run("flaky test appears only in test summaries", func(t *testing.T) {
		bep := strings.Replace(stream, `"overallStatus":"TIMEOUT"`, `"overallStatus":"FLAKY"`, 1)
		record := common + strings.Replace(summaries, `"status":"TIMEOUT"`, `"status":"FLAKY"`, 1) +
			`,"failed_targets":[` + firstFailure + `]}`
		zipped := stagingZip(t, "bep.json", []byte(bep),
			stagingZipMember{"ci-failed-targets.json", []byte(record)},
			stagingZipMember{"oom-kills.json", []byte(`{"vmstat":{"before":4,"after":4}}`)})
		cause := oneJobBEPFailures(t, zipped).StagingCause(nil, nil)
		if cause.Unknown != "" || cause.Complete || len(cause.Targets) != 2 ||
			cause.Targets[0].Label != "//pkg:x_test" || cause.Targets[0].Status != "FAILED" ||
			cause.Targets[1].Label != "//pkg:y_test" || cause.Targets[1].Status != "FLAKY" {
			t.Fatalf("want the failed and flaky test diagnostics without a contradiction: %+v", cause)
		}
	})
}

func TestBazelDuplicateConfiguredTestSummaries(t *testing.T) {
	const configured = `{"id":{"testSummary":{"label":"//pkg:x_test","configuration":{"id":"k8"}}},"testSummary":{"overallStatus":"`
	const record = `{"version":1,"producer":"github-actions","run_id":"acme/widgets/100/1/ci","head_sha":"` + head + `","base_sha":"` + mergeBase + `","termination":"exited","event_file":"complete","command":"test","exit_code":3,"test_summaries":[{"label":"//pkg:x_test","configuration":"k8","status":"FAILED"}],"failed_targets":[{"label":"//pkg:x_test","configuration":"k8","kind":"test_failure","status":"FAILED"}]}`
	first := strings.Replace(oneJobTestBEP, `"label":"//pkg:x_test"`, `"label":"//pkg:x_test","configuration":{"id":"k8"}`, 1)
	for _, tc := range []struct {
		name, extra, statuses string
		unknown               bool
	}{
		{"same configured test timed out too", configured + `TIMEOUT"}}`, "FAILED,TIMEOUT", true},
		{"same configured test also says passed", configured + `PASSED"}}`, "FAILED", true},
		{"identical status", configured + `FAILED"}}`, "FAILED", false},
		{"separate configuration passed", strings.Replace(configured+`PASSED"}}`, `"k8"`, `"arm64"`, 1), "FAILED", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			beforeFinish, finish, found := strings.Cut(first, `{"id":{"buildFinished"`)
			if !found {
				t.Fatal("fixture has no command finish")
			}
			stream := stagedBEP(beforeFinish + tc.extra + "\n" + `{"id":{"buildFinished"` + finish)
			zipped := stagingZip(t, "bep.json", []byte(stream),
				stagingZipMember{"ci-failed-targets.json", []byte(record)},
				stagingZipMember{"oom-kills.json", []byte(`{"vmstat":{"before":4,"after":4}}`)})
			cause := oneJobBEPFailures(t, zipped).StagingCause([]mergebot.MemberChange{{Number: 22}}, nil)
			var statuses []string
			for _, target := range cause.Targets {
				if target.Label != "//pkg:x_test" {
					t.Fatalf("unexpected test diagnostic: %+v", target)
				}
				statuses = append(statuses, target.Status)
			}
			if (cause.Unknown != "") != tc.unknown || cause.Complete || strings.Join(statuses, ",") != tc.statuses {
				t.Fatalf("want statuses %s and unknown=%t: %+v", tc.statuses, tc.unknown, cause)
			}
		})
	}
}

func TestBazelBuildSummaryMatchesConfiguredFailure(t *testing.T) {
	const failure = `{"label":"//:required","configuration":"k8","kind":"build_failure","status":"FAILED_TO_BUILD","phase":"build"}`
	const summary = `{"version":1,"producer":"github-actions","run_id":"acme/widgets/100/1/ci","head_sha":"` + head + `","base_sha":"` + mergeBase + `","termination":"exited","event_file":"complete","command":"build","exit_code":1,"failed_targets":[` + failure + `]}`
	stream := stagedBEP(strings.Replace(failedBuildBEP, `"label":"//:required"`, `"label":"@@//:required","configuration":{"id":"k8"}`, 1))
	for _, tc := range []struct {
		name, record string
		unknown      bool
	}{
		{"matching", summary, false},
		{"different target", strings.Replace(summary, "//:required", "//:other", 1), true},
		{"untyped different target", strings.ReplaceAll(strings.Replace(summary, "//:required", "//:other", 1), `"kind":"build_failure",`, ""), true},
		{"unknown outcome kind", strings.Replace(summary, `"kind":"build_failure"`, `"kind":"other"`, 1), true},
		{"matching plus spurious build failure", strings.Replace(summary, failure, failure+`,`+strings.Replace(failure, "//:required", "//:other", 1), 1), true},
		{"matching plus unknown outcome kind", strings.Replace(summary, failure, failure+`,`+strings.Replace(failure, `"kind":"build_failure"`, `"kind":"other"`, 1), 1), true},
		{"different configuration", strings.Replace(summary, "k8", "arm64", 1), true},
		{"different status", strings.Replace(summary, "FAILED_TO_BUILD", "PASSED", 1), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			zipped := stagingZip(t, "bep.json", []byte(stream),
				stagingZipMember{"ci-failed-targets.json", []byte(tc.record)},
				stagingZipMember{"oom-kills.json", []byte(`{"vmstat":{"before":4,"after":4}}`)})
			cause := oneJobBEPFailures(t, zipped).StagingCause([]mergebot.MemberChange{{Number: 22}}, nil)
			if (cause.Unknown != "") != tc.unknown || len(cause.Targets) != 1 ||
				cause.Targets[0].Label != "//:required" || cause.Targets[0].Log != "compile failed" {
				t.Fatalf("want the original build diagnostic and unknown=%v: %+v", tc.unknown, cause)
			}
		})
	}
}

func TestBazelOrderWithTwoBoundSummaries(t *testing.T) {
	const common = `{"version":1,"producer":"github-actions","run_id":"acme/widgets/100/1/ci","head_sha":"` + other + `","base_sha":"` + mergeBase + `","termination":"exited","event_file":"complete","events_read":true,`
	const buildSummary = common + `"command":"build","exit_code":1,"failed_targets":[{"label":"//:required","kind":"build_failure","status":"FAILED_TO_BUILD","phase":"build"}]}`
	const failedTest = `{"label":"//pkg:x_test","status":"FAILED"}`
	const testOutcome = `"test_summaries":[` + failedTest + `],"failed_targets":[{"label":"//pkg:x_test","kind":"test_failure","status":"FAILED","phase":"test"}`
	const testSummary = common + `"command":"test","exit_code":3,` + testOutcome + `]}`
	const blocked = `{"id":{"testSummary":{"label":"//:unbuilt","configuration":{"id":"arm64"}}},"testSummary":{"overallStatus":"FAILED_TO_BUILD"}}`
	const blockedRecord = `{"label":"//:unbuilt","configuration":"arm64","kind":"build_failure","status":"FAILED_TO_BUILD","phase":"test"}`
	const blockedSummary = common + `"command":"test","exit_code":1,` + testOutcome + `,` + blockedRecord + `]}`
	unclosedTest := strings.Replace(oneJobTestBEP, `,"lastMessage":true`, "", 1)
	incompleteSummary := strings.Replace(testSummary, `"event_file":"complete"`, `"event_file":"incomplete"`, 1)
	blockedTest := strings.Replace(oneJobTestBEP, "\n", "\n"+blocked+"\n", 1)
	blockedTest = strings.Replace(blockedTest, `"TESTS_FAILED","code":3`, `"BUILD_FAILURE","code":1`, 1)
	stream := func(bep, started string) []byte {
		bep = startedBEP(bep, started)
		return []byte(`{"optionsParsed":{"cmdLine":["--repo_env=LEGION_BASE_SHA=` + mergeBase + `"]}}` + "\n" + stampedBEP(bep, other))
	}
	for _, tc := range []struct {
		name, buildStart, testStart, testBEP, record, order, reason string
		wrongBase                                                   bool
	}{
		{"build first", "1000", "2000", oneJobTestBEP, testSummary, "//:required,//pkg:x_test", "does not identify the tested merge", false},
		{"test first", "2000", "1000", oneJobTestBEP, testSummary, "//pkg:x_test,//:required", "does not identify the tested merge", false},
		{"test reports a build failure", "1000", "2000", blockedTest, blockedSummary, "//:required,//pkg:x_test", "does not identify the tested merge", false},
		{"test first without closure", "2000", "1000", unclosedTest, incompleteSummary, "//pkg:x_test,//:required", "event stream is missing or unusable", false},
		{"unclosed test has a malformed tail", "2000", "1000", unclosedTest + "\n{", incompleteSummary, "//:required", "event stream is missing or unusable", false},
		{"unclosed test has a null tail", "2000", "1000", unclosedTest + "\nnull", incompleteSummary, "//:required", "event stream is missing or unusable", false},
		{"unclosed test has the wrong base", "2000", "1000", unclosedTest, incompleteSummary, "//:required", "event stream is missing or unusable", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tests := stream(tc.testBEP, tc.testStart)
			if tc.wrongBase {
				tests = []byte(strings.Replace(string(tests), mergeBase, group, 1))
			}
			zipped := stagingZip(t, "bep.json", tests,
				stagingZipMember{"build.json", stream(failedBuildBEP, tc.buildStart)},
				stagingZipMember{"ci-failed-targets.json", []byte(tc.record)},
				stagingZipMember{"ci-failed-targets-build.json", []byte(buildSummary)},
				stagingZipMember{"event.json", []byte(mergeEvent)},
				stagingZipMember{"oom-kills.json", []byte(`{"vmstat":{"before":4,"after":4}}`)})
			cause := oneJobBEPFailuresForEvent(t, zipped, "pull_request").StagingCause(nil, nil)
			var labels []string
			for _, target := range cause.Targets {
				labels = append(labels, target.Label)
				if target.Label == "//:required" && target.Log != "compile failed" {
					t.Fatalf("lost the build diagnostic: %+v", target)
				}
			}
			if !strings.Contains(cause.Unknown, tc.reason) || cause.Complete || strings.Join(labels, ",") != tc.order {
				t.Fatalf("want diagnostics %s and %q: %+v", tc.order, tc.reason, cause)
			}
		})
	}
	t.Run("both command diagnostics survive", func(t *testing.T) {
		const timedOut = `{"id":{"testSummary":{"label":"//pkg:x_test","configuration":{"id":"k8"}}},"testSummary":{"overallStatus":"TIMEOUT"}}`
		const build = `{"id":{"started":{}},"started":{"command":"build"}}
{"id":{"targetCompleted":{"label":"//:required"}},"completed":{"success":false}}
{"id":{"buildFinished":{}},"finished":{"exitCode":{"name":"BUILD_FAILURE","code":1}}}`
		const message = "ERROR: saved compile failure"
		tests := strings.Replace(oneJobTestBEP, `"label":"//pkg:x_test"`, `"label":"//pkg:x_test","configuration":{"id":"k8"}`, 1)
		tests = strings.Replace(tests, "\n", "\n"+timedOut+"\n", 1)
		testRecord := strings.ReplaceAll(testSummary, `"label":"//pkg:x_test"`, `"label":"//pkg:x_test","configuration":"k8"`)
		buildRecord := strings.Replace(buildSummary, `"event_file":"complete"`, `"event_file":"incomplete"`, 1)
		buildRecord = strings.TrimSuffix(buildRecord, "}") + `,"first_error":{"phase":"build","text":"` + message + `"}}`
		zipped := stagingZip(t, "bep.json", stream(tests, "1000"),
			stagingZipMember{"build.json", stream(build, "2000")},
			stagingZipMember{"ci-failed-targets.json", []byte(testRecord)},
			stagingZipMember{"ci-failed-targets-build.json", []byte(buildRecord)},
			stagingZipMember{"event.json", []byte(mergeEvent)},
			stagingZipMember{"oom-kills.json", []byte(`{"vmstat":{"before":4,"after":4}}`)})
		cause := oneJobBEPFailuresForEvent(t, zipped, "pull_request").StagingCause(nil, nil)
		var diagnostics []string
		for _, target := range cause.Targets {
			diagnostics = append(diagnostics, target.Label+" "+target.Status)
		}
		conflict := strings.Index(cause.Unknown, "conflicting summaries for a configured test")
		if conflict < 0 || strings.Index(cause.Unknown, message) <= conflict || cause.Complete ||
			strings.Join(diagnostics, ", ") != "//pkg:x_test FAILED, //pkg:x_test TIMEOUT, //:required FAILED_TO_BUILD" {
			t.Fatalf("want both messages and all three diagnostics in command order: %+v", cause)
		}
	})
}

func TestStagingCanonicalBazelSummary(t *testing.T) {
	mergeBuild := stampedBEP(failedBuildBEP, other)
	stageBuild, stageTest := stagedBEP(failedBuildBEP), stagedBEP(oneJobTestBEP)
	const missingTest = `{"version":1,"producer":"github-actions","run_id":"acme/widgets/100/1/ci","head_sha":"1111111111111111111111111111111111111111","command":"test","termination":"exited","exit_code":3,"event_file":"missing","tests_judged":null}`
	const legacyBuild = `{"version":1,"producer":"github-actions","run_id":"acme/widgets/100/1/ci","head_sha":"1111111111111111111111111111111111111111","command":"build","termination":"exited","exit_code":1,"event_file":"complete","tests_judged":0}`
	const testOnly = `{"version":1,"producer":"github-actions","run_id":"acme/widgets/100/1/ci","head_sha":"1111111111111111111111111111111111111111","command":"test","termination":"exited","exit_code":3,"event_file":"complete","tests_judged":1}`
	for _, tc := range []struct {
		name, stream, summary, label string
		unknown                      bool
	}{
		{"promoted build beside test record", stageBuild, missingTest, "//:required", true},
		{"tested merge commit", mergeBuild, strings.Replace(missingTest, head, other, 1), "//:required", true},
		{"wrong tested commit", mergeBuild, missingTest, "//:required", true},
		{"test beside build record", stageTest, legacyBuild, "//pkg:x_test", true},
		{"legacy build record without stream identity", failedBuildBEP, legacyBuild, "//:required", true},
		{"legacy build record with stream identity", stageBuild, legacyBuild, "//:required", false},
		{"test only without stream identity", oneJobTestBEP, testOnly, "//pkg:x_test", true},
		{"test only with stream identity", stageTest, testOnly, "//pkg:x_test", false},
		{"other version", stageBuild, strings.Replace(legacyBuild, `"version":1`, `"version":2`, 1), "//:required", true},
		{"other run", stageBuild, strings.Replace(legacyBuild, "/100/1/ci", "/101/1/ci", 1), "//:required", true},
		{"other attempt", stageBuild, strings.Replace(legacyBuild, "/100/1/ci", "/100/2/ci", 1), "//:required", true},
		{"other head", stageBuild, strings.Replace(missingTest, head, other, 1), "//:required", true},
		{"other head for same command", stageBuild, strings.Replace(legacyBuild, head, other, 1), "//:required", true},
		{"other producer", stageBuild, strings.Replace(legacyBuild, "github-actions", "local", 1), "//:required", true},
		{"not started", stageBuild, strings.Replace(legacyBuild, `"exited"`, `"not_started"`, 1), "//:required", true},
		{"truncated", stageBuild, strings.TrimSuffix(legacyBuild, "}"), "//:required", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			event := "push"
			files := []stagingZipMember{
				{"ci-failed-targets.json", []byte(tc.summary)},
				{"oom-kills.json", []byte(`{"vmstat":{"before":4,"after":4}}`)},
			}
			if tc.stream == mergeBuild {
				event = "pull_request"
				files = append(files, stagingZipMember{"event.json", []byte(mergeEvent)})
			}
			archive := stagingZip(t, "bep.json", []byte(tc.stream), files...)
			failures := oneJobBEPFailuresForEvent(t, archive, event)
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

func TestBazelArchiveBinding(t *testing.T) {
	const route = `{"optionsParsed":{"cmdLine":["--repo_env=LEGION_BASE_KIND=pull-request","--repo_env=REGISTRY_MODE=head"]}}`
	const wrongBase = `{"optionsParsed":{"cmdLine":["--repo_env=LEGION_BASE_SHA=` + group + `"]}}`
	for _, tc := range []struct {
		name, event, record, flags, stamp string
		want                              int
	}{
		{"push with pull request options", "push", "", route, head, 1},
		{"push with pull request event", "push", strings.Replace(mergeEvent, other, head, 1), "", head, 1},
		{"wrong comparison base", "pull_request", mergeEvent, wrongBase, other, 1},
		{"wrong number", "pull_request", strings.Replace(mergeEvent, `:22,`, `:23,`, 1), "", other, 0},
		{"wrong base ref", "pull_request", strings.Replace(mergeEvent, "main", "other", 1), "", other, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stream := stampedBEP(failedBuildBEP, tc.stamp)
			if tc.flags != "" {
				stream = tc.flags + "\n" + stream
			}
			files := []stagingZipMember{{"oom-kills.json", []byte(`{"vmstat":{"before":4,"after":4}}`)}}
			if tc.record != "" {
				files = append(files, stagingZipMember{"event.json", []byte(tc.record)})
			}
			archive := stagingZip(t, "bep.json", []byte(stream), files...)
			cause := oneJobBEPFailuresForEvent(t, archive, tc.event).StagingCause(nil, nil)
			if cause.Unknown == "" || len(cause.Targets) != tc.want {
				t.Fatalf("unverified archive yielded %+v", cause)
			}
		})
	}
	t.Run("the archive cannot supply the trusted staging base", func(t *testing.T) {
		const record = `{"version":1,"producer":"github-actions","run_id":"acme/widgets/100/1/ci","command":"build","termination":"exited","event_file":"complete","exit_code":1,"head_sha":"` + head + `","base_sha":"` + group + `"}`
		stream := wrongBase + "\n" + stampedBEP(failedBuildBEP, head)
		archive := stagingZip(t, "bep.json", []byte(stream),
			stagingZipMember{"ci-failed-targets.json", []byte(record)},
			stagingZipMember{"oom-kills.json", []byte(`{"vmstat":{"before":4,"after":4}}`)})
		reads := oneJobBEPReader(t, archive, []string{`{"name":"Build and test","status":"completed","conclusion":"failure"}`}, nil)
		for _, tc := range []struct {
			name, base, reason string
		}{
			{"matching staging base", group, ""},
			{"different staging base", mergeBase, "comparison bases"},
			{"missing staging base", "", "staging base"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				failures, err := reads.FailedTargets(t.Context(), repo, mergebot.GroupRun{ID: 100, Attempt: 1, HeadSHA: head, BaseSHA: tc.base})
				if err != nil || len(failures.Jobs) != 1 {
					t.Fatalf("staging read: %+v, %v", failures, err)
				}
				cause := failures.StagingCause([]mergebot.MemberChange{{Number: 22}}, nil)
				if cause.Complete || len(cause.Targets) != 1 || cause.Targets[0].Label != "//:required" || cause.Targets[0].Log != "compile failed" {
					t.Fatalf("staging cause lost the build diagnostic: %+v", cause)
				}
				if _, named := cause.Verdict(); len(named) != 0 || (cause.Unknown != "") != (tc.reason != "") || !strings.Contains(cause.Unknown, tc.reason) {
					t.Fatalf("staging cause should report %q: %+v", tc.reason, cause)
				}
			})
		}
	})
	t.Run("staging head must match GitHub's checkout", func(t *testing.T) {
		const step = `{"name":"Build and test","status":"completed","conclusion":"failure"}`
		zipped := stagingZip(t, "bep.json", []byte(stagedBEP(failedBuildBEP)),
			stagingZipMember{"oom-kills.json", []byte(`{"vmstat":{"before":4,"after":4}}`)})
		reads := oneJobBEPReader(t, zipped, []string{step}, nil)
		for _, tc := range []struct {
			name, stagingHead string
			diagnosed         bool
		}{
			{"matching head", head, true},
			{"different head", other, false},
		} {
			t.Run(tc.name, func(t *testing.T) {
				failures, err := reads.FailedTargets(t.Context(), repo, mergebot.GroupRun{
					ID: 100, Attempt: 1, HeadSHA: tc.stagingHead, BaseSHA: mergeBase,
				})
				if err != nil || len(failures.Jobs) != 1 {
					t.Fatalf("staging read: %+v, %v", failures, err)
				}
				cause := failures.StagingCause([]mergebot.MemberChange{{Number: 22}}, nil)
				if tc.diagnosed {
					if cause.Unknown != "" || len(cause.Targets) != 1 || cause.Targets[0].Log != "compile failed" {
						t.Fatalf("matching staging head lost diagnostics: %+v", cause)
					}
				} else if cause.Unknown == "" || len(cause.Targets) != 0 {
					t.Fatalf("different staging head accepted diagnostics: %+v", cause)
				}
			})
		}
	})
	t.Run("unstamped test cannot borrow the build checkout identity", func(t *testing.T) {
		const passedBuild = `{"started":{"command":"build"}}
{"finished":{"exitCode":{"name":"SUCCESS"}},"lastMessage":true}`
		const record = `{"version":1,"producer":"github-actions","run_id":"acme/widgets/100/1/ci","head_sha":"` + head + `","base_sha":"` + group + `","termination":"exited","event_file":"complete",`
		for _, withStamp := range []bool{false, true} {
			test := wrongBase + "\n" + startedBEP(oneJobTestBEP, "2000")
			if withStamp {
				test = stampedBEP(test, head)
			}
			archive := stagingZip(t, "bep.json", []byte(test),
				stagingZipMember{"build.json", []byte(wrongBase + "\n" + stampedBEP(startedBEP(passedBuild, "1000"), head))},
				stagingZipMember{"ci-failed-targets.json", []byte(record + `"command":"test","exit_code":3}`)},
				stagingZipMember{"ci-failed-targets-build.json", []byte(record + `"command":"build","exit_code":0}`)},
				stagingZipMember{"oom-kills.json", []byte(`{"vmstat":{"before":4,"after":4}}`)})
			reads := oneJobBEPReader(t, archive, []string{`{"name":"Build and test","status":"completed","conclusion":"failure"}`}, nil)
			failures, err := reads.FailedTargets(t.Context(), repo, mergebot.GroupRun{ID: 100, Attempt: 1, HeadSHA: head, BaseSHA: group})
			if err != nil || len(failures.Jobs) != 1 {
				t.Fatalf("stamp=%v: %+v, %v", withStamp, failures, err)
			}
			cause := failures.StagingCause([]mergebot.MemberChange{{Number: 22}}, nil)
			if len(cause.Targets) != 1 || cause.Targets[0].Label != "//pkg:x_test" || (cause.Unknown != "") == withStamp {
				t.Fatalf("stamp=%v: %+v", withStamp, cause)
			}
		}
	})
	t.Run("a legacy artifact must be dated to its rerun", func(t *testing.T) {
		const runPath = "/repos/" + repo + "/actions/runs/100"
		const started = "2026-12-28T08:41:30Z"
		zipped := stagingZip(t, "bep.json", []byte(stampedBEP(failedBuildBEP, head)))
		for _, tc := range []struct {
			created string
			keep    bool
		}{{"null", false}, {`"2026-12-28T08:41:29Z"`, false}, {`"` + started + `"`, true}} {
			reads := oneJobBEPReader(t, zipped, nil, func(w http.ResponseWriter, r *http.Request) bool {
				switch r.URL.Path {
				case runPath:
					_, _ = fmt.Fprintf(w, `{"id":100,"run_attempt":2,"head_sha":%q,"event":"push","run_started_at":%q}`, head, started)
				case runPath + "/attempts/2/jobs":
					_, _ = fmt.Fprintf(w, `{"total_count":1,"jobs":[{"name":"ci","head_sha":%q,"status":"completed","conclusion":"failure","check_run_url":"https://api.github.com/repos/acme/widgets/check-runs/502","steps":[{"name":"Build and test","status":"completed","conclusion":"failure"}]}]}`, head)
				case runPath + "/artifacts":
					_, _ = fmt.Fprintf(w, `{"total_count":1,"artifacts":[{"id":1,"name":"bazel-bep","size_in_bytes":%d,"digest":"sha256:%x","created_at":%s}]}`, len(zipped), sha256.Sum256(zipped), tc.created)
				default:
					return false
				}
				return true
			})
			failures, err := reads.FailedTargets(t.Context(), repo, mergebot.GroupRun{ID: 100, Attempt: 2})
			if err != nil || len(failures.Jobs) != 1 || failures.Jobs[0].Evidence.Present() != tc.keep {
				t.Fatalf("artifact created at %q: %+v, %v", tc.created, failures, err)
			}
		}
	})
}

func TestStoppedBazelPrefix(t *testing.T) {
	const summary = `{"producer":"github-actions","version":1,"run_id":"acme/widgets/100/1/ci","head_sha":"` + head + `","base_sha":"` + mergeBase + `","command":"build","termination":"interrupted","exit_code":137,"event_file":"incomplete","events_read":true,"first_error":{"phase":"build","text":"ERROR: fetch failed"},"failed_targets":[{"label":"//:required","phase":"build","kind":"build_failure","status":"FAILED_TO_BUILD"}]}`
	stream := stagedBEP(strings.Replace(failedBuildBEP, `"BUILD_FAILURE","code":1`, `"INTERRUPTED","code":8`, 1))
	for _, tc := range []struct {
		name, record string
		want         bool
	}{
		{"confirmed", summary, true},
		{"different attempt", strings.Replace(summary, "/1/ci", "/2/ci", 1), false},
		{"no cutoff", strings.Replace(summary, `"events_read":true`, `"events_read":false`, 1), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			archive := stagingZip(t, "bep.json", []byte(stream), stagingZipMember{"ci-failed-targets.json", []byte(tc.record)},
				stagingZipMember{"oom-kills.json", []byte(`{"vmstat":{"before":4,"after":4}}`)})
			failures := oneJobBEPFailures(t, archive)
			file := failures.Jobs[0].Evidence.File
			cause := failures.StagingCause(nil, nil)
			if cause.Unknown == "" || (file != nil) != tc.want {
				t.Fatalf("stopped command evidence = %+v", file)
			}
			if tc.want && (len(file.Targets) != 1 || file.Targets[0].Label != "//:required" || !strings.Contains(cause.Unknown, "fetch failed")) {
				t.Fatalf("missing confirmed prefix: %+v", file)
			}
		})
	}
	const completed = `{"version":1,"producer":"github-actions","run_id":"acme/widgets/100/1/ci","head_sha":"` + head + `","base_sha":"` + mergeBase + `","command":"build","termination":"exited","event_file":"complete","exit_code":1}`
	for _, tc := range []struct{ name, canonical, build string }{
		{"canonical interruption", summary, completed},
		{"build interruption", completed, summary},
	} {
		t.Run(tc.name+" cannot shadow a split build failure", func(t *testing.T) {
			archive := stagingZip(t, "bep.json", []byte(stagedBEP(oneJobTestBEP)),
				stagingZipMember{"build.json", []byte(stagedBEP(failedBuildBEP))},
				stagingZipMember{"ci-failed-targets.json", []byte(tc.canonical)},
				stagingZipMember{"ci-failed-targets-build.json", []byte(tc.build)},
				stagingZipMember{"oom-kills.json", []byte(`{"vmstat":{"before":4,"after":4}}`)})
			failures := oneJobBEPFailures(t, archive)
			file := failures.Jobs[0].Evidence.File
			if file == nil || file.Infrastructure == "" || strings.Contains(file.Infrastructure, "fetch failed") || len(file.Targets) != 2 {
				t.Fatalf("competition erased or replaced diagnostics: %+v", file)
			}
			if first := file.Targets[0]; first.Label != "//:required" || first.Log != "compile failed" || first.Exit != 7 {
				t.Fatalf("first build failure = %+v", first)
			}
			if second := file.Targets[1]; second.Label != "//pkg:x_test" || second.Status != "FAILED" {
				t.Fatalf("second failure = %+v", second)
			}
		})
	}
}

func TestCompletedBazelSummaryPreservesFetchFailure(t *testing.T) {
	const output = "ERROR: offline SDK cache fetch failed"
	const finished = `{"id":{"started":{}},"started":{"command":"build"}}
{"id":{"buildFinished":{}},"finished":{"exitCode":{"name":"BUILD_FAILURE","code":1}},"lastMessage":true}`
	const summary = `{"producer":"github-actions","version":1,"run_id":"acme/widgets/100/1/ci","head_sha":"` + head + `","base_sha":"` + mergeBase + `","command":"build","termination":"exited","exit_code":1,"event_file":"complete","events_read":true,"first_error":{"phase":"build","text":"` + output + `"},"failed_targets":[]}`
	const step = `{"name":"Build and test","status":"completed","conclusion":"failure"}`
	bound := stagedBEP(finished)
	unclosed := strings.TrimSuffix(bound, `,"lastMessage":true}`) + "}"
	incomplete := strings.Replace(summary, `"event_file":"complete"`, `"event_file":"incomplete"`, 1)
	for _, tc := range []struct {
		name, record, stream, base string
		want                       bool
	}{
		{"bound summary", summary, bound, mergeBase, true},
		{"confirmed exit without stream closure", incomplete, unclosed, mergeBase, true},
		{"complete claim for an unclosed stream", summary, unclosed, mergeBase, false},
		{"incomplete claim for a closed stream", incomplete, bound, mergeBase, false},
		{"no observed exit", incomplete, stagedBEP(strings.SplitN(finished, "\n", 2)[0] + "\n"), mergeBase, false},
		{"malformed event after observed exit", incomplete, unclosed + "\n{", mergeBase, false},
		{"wrong exit without closure", strings.Replace(incomplete, `"exit_code":1`, `"exit_code":3`, 1), unclosed, mergeBase, false},
		{"unread events without closure", strings.Replace(incomplete, `"events_read":true`, `"events_read":false`, 1), unclosed, mergeBase, false},
		{"foreign attempt", strings.Replace(summary, "/100/1/", "/100/2/", 1), bound, mergeBase, false},
		{"foreign checkout", strings.Replace(summary, head, other, 1), bound, mergeBase, false},
		{"wrong base", strings.Replace(summary, mergeBase, group, 1), bound, mergeBase, false},
		{"missing base from the event stream", summary, stampedBEP(finished, head), mergeBase, false},
		{"missing base from the staging record", summary, bound, "", false},
		{"wrong exit", strings.Replace(summary, `"exit_code":1`, `"exit_code":3`, 1), bound, mergeBase, false},
		{"unverified phase", strings.Replace(summary, `"phase":"build"`, `"phase":"test"`, 1), bound, mergeBase, false},
		{"unread events", strings.Replace(summary, `"events_read":true`, `"events_read":false`, 1), bound, mergeBase, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			archive := stagingZip(t, "bep.json", []byte(tc.stream),
				stagingZipMember{"ci-failed-targets.json", []byte(tc.record)},
				stagingZipMember{"oom-kills.json", []byte(`{"vmstat":{"before":4,"after":4}}`)})
			reads := oneJobBEPReader(t, archive, []string{step}, nil)
			failures, err := reads.FailedTargets(t.Context(), repo, mergebot.GroupRun{
				ID: 100, Attempt: 1, HeadSHA: head, BaseSHA: tc.base,
			})
			if err != nil || len(failures.Jobs) != 1 {
				t.Fatalf("staging read: %+v, %v", failures, err)
			}
			if file := failures.Jobs[0].Evidence.File; tc.want && (file == nil || file.Complete || !file.TargetsOnly) {
				t.Fatalf("saved fetch error supplied coverage: %+v", file)
			}
			cause := failures.StagingCause([]mergebot.MemberChange{{Number: 22}}, nil)
			if _, named := cause.Verdict(); len(named) != 0 || tc.want && cause.Complete || cause.Unknown == "" || len(cause.Targets) != 0 ||
				strings.Contains(cause.Unknown, output) != tc.want {
				t.Fatalf("unexpected fetch failure evidence: %+v", cause)
			}
		})
	}
	t.Run("keep the event diagnostic for a failed target", func(t *testing.T) {
		archive := stagingZip(t, "bep.json", []byte(stagedBEP(failedBuildBEP)),
			stagingZipMember{"ci-failed-targets.json", []byte(summary)},
			stagingZipMember{"oom-kills.json", []byte(`{"vmstat":{"before":4,"after":4}}`)})
		cause := oneJobBEPFailures(t, archive).StagingCause(nil, nil)
		if !strings.Contains(cause.Unknown, "summary contradicts the target outcomes") || strings.Contains(cause.Unknown, output) ||
			len(cause.Targets) != 1 || cause.Targets[0].Label != "//:required" || cause.Targets[0].Log != "compile failed" {
			t.Fatalf("want a contradiction and the original event diagnostic: %+v", cause)
		}
	})
	t.Run("unclosed failed target keeps the saved diagnostic", func(t *testing.T) {
		const target = `{"id":{"targetCompleted":{"label":"//:required"}},"completed":{"success":false}}`
		stream := stagedBEP(strings.Replace(finished, "\n", "\n"+target+"\n", 1))
		stream = strings.Replace(stream, `,"lastMessage":true`, "", 1)
		archive := stagingZip(t, "bep.json", []byte(stream),
			stagingZipMember{"ci-failed-targets.json", []byte(incomplete)},
			stagingZipMember{"oom-kills.json", []byte(`{"vmstat":{"before":4,"after":4}}`)})
		cause := oneJobBEPFailures(t, archive).StagingCause(nil, nil)
		if !strings.Contains(cause.Unknown, output) || cause.Complete || len(cause.Targets) != 1 ||
			cause.Targets[0].Label != "//:required" || cause.Targets[0].Status != "FAILED_TO_BUILD" {
			t.Fatalf("want the event target and saved error without coverage: %+v", cause)
		}
	})
}
