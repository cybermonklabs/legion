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
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotgithub"
	"github.com/sjawhar/envoy/internal/githubtest"
)

var stagingNames = mergebot.StagingConfig{
	Workflow: "ci.yaml", VerdictJob: "ci-ok", SingleJob: "ci", ExemptJob: "private-names",
	ReportJob: "report", PackageJobs: []string{"prepare-packages", "package-part"},
	FailedTargetsStep: "Judge this leg", BuildStep: "Build and test",
	SetupSteps:       []string{"Set up job", "Initialize containers", "Stop containers", "Complete job", "Run actions/checkout", "Run actions/setup-node", "Run ./.github/actions/setup-bun", "Set up Bazel", "Set up Bazel for the graph checks", "Download this run's selection", "Pull the test container images", "Check the service allows the tests' Dispatch processes", "Keep this leg's evidence"},
	SingleSetupSteps: []string{"Set up job", "Complete job", "Run actions/checkout", "Run ./.github/actions/setup-bazel", "Run actions/upload-artifact"},
}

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
	return mergebotgithub.New(client).WithStagingConfig(stagingNames), client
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
			zipped := stagingZip(t, "bep.json", []byte(row.events), row.extra...)
			reads, _ := stagingAPI(t, func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/repos/" + repo + "/actions/runs/100":
					_, _ = fmt.Fprint(w, `{"id":100,"run_attempt":1}`)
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
				(target != "" && cause.Complete) || (row.unknown == "" && cause.Unknown != "") || !strings.Contains(cause.Unknown, row.unknown) {
				t.Fatalf("verdict %s named %v, want split and no member; target %q, want %q; unknown should contain %q: %+v", verdict, named, target, row.wantTarget, row.unknown, cause)
			}
		})
	}
}

const oneJobTestBEP = `{"id":{"started":{}},"started":{"command":"test"}}
{"id":{"testSummary":{"label":"//pkg:x_test"}},"testSummary":{"overallStatus":"FAILED"}}
{"id":{"buildFinished":{}},"finished":{"exitCode":{"name":"TESTS_FAILED","code":3}},"lastMessage":true}`

func TestStagingPackageJobsSelectNativeSetupAndBEP(t *testing.T) {
	t.Parallel()
	zipped := stagingZip(t, "bep.json", []byte(oneJobTestBEP))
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
				case "/repos/" + repo + "/actions/runs/100/attempts/1/jobs", "/repos/" + repo + "/actions/runs/101/attempts/1/jobs":
					step := "Build and test"
					if strings.Contains(r.URL.Path, "/100/") {
						step = "Run ./.github/actions/setup-bazel"
					}
					_, _ = fmt.Fprintf(w, `{"total_count":3,"jobs":[
						{"name":"prepare-packages","head_sha":%q,"status":"completed","conclusion":"skipped"},
						{"name":"ci","head_sha":%q,"status":"completed","conclusion":"failure","check_run_url":"https://api.github.com/repos/acme/widgets/check-runs/502","steps":[{"name":%q,"status":"completed","conclusion":"failure"}]},
						{"name":"package-part","head_sha":%q,"status":"completed","conclusion":"skipped","steps":[]}
					]}`, head, head, step, test.partHead)
				case "/repos/" + repo + "/actions/runs/100/artifacts":
					_, _ = fmt.Fprint(w, `{"total_count":0,"artifacts":[]}`)
				case "/repos/" + repo + "/actions/runs/101/artifacts":
					_, _ = fmt.Fprintf(w, `{"total_count":1,"artifacts":[{"id":1,"name":"bazel-bep","size_in_bytes":%d,"digest":"sha256:%x"}]}`, len(zipped), sha256.Sum256(zipped))
				case "/repos/" + repo + "/actions/artifacts/1/zip":
					if !test.native {
						t.Error("downloaded bazel-bep outside the native staging layout")
					}
					w.Header().Set("Location", githubtest.URL(r, "/storage/1"))
					w.WriteHeader(http.StatusFound)
				case "/storage/1":
					_, _ = w.Write(zipped)
				case "/repos/" + repo + "/actions/runs/101":
					_, _ = fmt.Fprint(w, `{"id":101,"run_attempt":1}`)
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
			build, err := reads.FailedTargets(t.Context(), repo, mergebot.GroupRun{ID: 101, Attempt: 1})
			if err != nil || len(build.Jobs) != 1 || build.Jobs[0].Name != "ci" || build.Jobs[0].Evidence.Present() != test.native {
				t.Fatalf("build evidence = %+v, %v, want bazel-bep = %t", build, err, test.native)
			}
		})
	}
}

func TestFailedTargetsUsesTheSetupInventoryForTheWholeJobLayout(t *testing.T) {
	t.Parallel()
	for _, layout := range []struct {
		name, job, sibling string
		sole               bool
		config             mergebot.StagingConfig
	}{
		{name: "sole ci", job: contracts.CIJob, sole: true},
		{name: "legacy shard", job: "test-arm64 (1)"},
		{name: "mixed layout", job: contracts.CIJob, sibling: `,{"name":"ci-ok","status":"completed","conclusion":"success"}`},
		{name: "same configured job in either layout", job: "Studio verdict", sole: true, config: mergebot.StagingConfig{
			VerdictJob: "Studio verdict", SingleJob: "Studio verdict",
			BuildStep: "Build and test", SingleSetupSteps: []string{"Run ./.github/actions/setup-bazel", "Run actions/upload-artifact"},
		}},
		{name: "exact action ref", job: "Verify samples", sole: true, config: mergebot.StagingConfig{
			VerdictJob: "Sample summary", SingleJob: "Verify samples",
			BuildStep: "Build and test", SingleSetupSteps: []string{"Run ./.github/actions/setup-bazel", "Run actions/upload-artifact@043fb46d1a93c77aae656e7c1c64a875d1fc6a0a"},
		}},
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
				if layout.config.SingleJob != "" {
					reads = reads.WithStagingConfig(layout.config)
				}
				failures, err := reads.ForStaging(nil).FailedTargets(t.Context(), repo, mergebot.GroupRun{ID: 100, Attempt: 1})
				wantSetup := layout.sole && step != "Build and test"
				if err != nil || len(failures.Jobs) != 1 || failures.Jobs[0].SetupOnly != wantSetup {
					t.Fatalf("failures = %+v, %v; want one job with SetupOnly = %t", failures, err, wantSetup)
				}
			})
		}
	}
}

// TestTheStagingReadTakesTheSingleJobBesideOtherJobs: a run of the one-job workflow can list other
// jobs beside its configured single job, such as a job that builds nothing and only reports. The
// read takes the single job by its configured name, so the single job's failure reads as in a run of
// that job alone: a failed test from the build-event artifact, beside a passed job (1) or a skipped
// one (2), or a setup failure with no artifact (3). A failed job beside a passed single job has no
// evidence the bot reads, even when it failed in a step that the setup inventory names: the evidence
// is missing, and the group splits (4).
func TestTheStagingReadTakesTheSingleJobBesideOtherJobs(t *testing.T) {
	t.Parallel()
	const beside = "report"
	const counts = `{"vmstat":{"before":4,"after":4},"cgroup":{"before":null,"after":null},"control":"ran"}`
	zipped := stagingZip(t, "bep.json", []byte(oneJobTestBEP), stagingZipMember{"oom-kills.json", []byte(counts)})
	step := func(name, conclusion string) map[string]any {
		return map[string]any{"name": name, "status": "completed", "conclusion": conclusion}
	}
	job := func(name string, checkRun int, conclusion string, steps ...map[string]any) map[string]any {
		return map[string]any{"name": name, "head_sha": head, "status": "completed", "conclusion": conclusion,
			"check_run_url": fmt.Sprintf("https://api.github.com/repos/%s/check-runs/%d", repo, checkRun), "steps": steps}
	}
	single := stagingNames.SingleJob
	testFailed := job(single, 502, "failure", step("Set up job", "success"), step(stagingNames.BuildStep, "failure"),
		step("Run actions/upload-artifact@043fb46d1a93c77aae656e7c1c64a875d1fc6a0a", "success"))
	setupFailed := job(single, 502, "failure", step("Set up job", "success"), step("Run ./.github/actions/setup-bazel", "failure"),
		step(stagingNames.BuildStep, "skipped"))
	passed := job(single, 502, "success", step("Set up job", "success"), step(stagingNames.BuildStep, "success"))
	besideRan := func(conclusion string) map[string]any {
		return job(beside, 503, conclusion, step("Set up job", "success"), step("Send the test report", conclusion))
	}
	besideSetupFailed := job(beside, 503, "failure", step("Set up job", "failure"), step("Send the test report", "skipped"))
	read := func(t *testing.T, jobs []map[string]any, bep bool) ([]mergebot.RunJob, mergebot.RunFailures) {
		t.Helper()
		reads, _ := stagingAPI(t, func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/repos/" + repo + "/actions/runs/100":
				_, _ = fmt.Fprint(w, `{"id":100,"run_attempt":1}`)
			case "/repos/" + repo + "/actions/runs/100/attempts/1/jobs":
				_ = json.NewEncoder(w).Encode(map[string]any{"total_count": len(jobs), "jobs": jobs})
			case "/repos/" + repo + "/actions/runs/100/artifacts":
				if !bep {
					_, _ = fmt.Fprint(w, `{"total_count":0,"artifacts":[]}`)
					return
				}
				_, _ = fmt.Fprintf(w, `{"total_count":1,"artifacts":[{"id":1,"name":"bazel-bep","size_in_bytes":%d,"digest":"sha256:%x"}]}`, len(zipped), sha256.Sum256(zipped))
			case "/repos/" + repo + "/actions/artifacts/1/zip":
				w.Header().Set("Location", githubtest.URL(r, "/storage/1"))
				w.WriteHeader(http.StatusFound)
			case "/storage/1":
				_, _ = w.Write(zipped)
			default:
				githubtest.Unexpected(t, w, r)
			}
		})
		staging := reads.ForStaging(nil)
		listed, err := staging.RunJobs(t.Context(), repo, 100)
		if err != nil {
			t.Fatal(err)
		}
		failures, err := staging.FailedTargets(t.Context(), repo, mergebot.GroupRun{ID: 100, Attempt: 1, Completed: true, Conclusion: "failure"})
		if err != nil {
			t.Fatal(err)
		}
		return listed, failures
	}
	changes := []mergebot.MemberChange{{Number: 2, Files: []string{"pkg/source.go"}}}
	for _, tc := range []struct {
		name           string
		single, beside map[string]any
		bep, setup     bool
	}{
		{name: "1 a test failure beside a passed job", single: testFailed, beside: besideRan("success"), bep: true},
		{name: "2 a test failure beside a skipped job", single: testFailed, beside: besideRan("skipped"), bep: true},
		{name: "3 a setup failure beside a passed job", single: setupFailed, beside: besideRan("success"), setup: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			aloneJobs, aloneFailures := read(t, []map[string]any{tc.single}, tc.bep)
			jobs, failures := read(t, []map[string]any{tc.single, tc.beside}, tc.bep)
			if len(jobs) != 2 || !reflect.DeepEqual(jobs[0], aloneJobs[0]) || jobs[1].FailedInGroupsStep || jobs[1].FailedInSetupStep {
				t.Fatalf("the run's jobs read %+v; want the single job read as alone (%+v) and the job beside it in no groups or setup step", jobs, aloneJobs)
			}
			if !reflect.DeepEqual(failures, aloneFailures) {
				t.Fatalf("the run's failures are %+v; the single job's run alone gives %+v", failures, aloneFailures)
			}
			cause := failures.StagingCause(changes, nil)
			if tc.setup {
				if len(failures.Jobs) != 1 || !failures.Jobs[0].SetupOnly || !jobs[0].FailedInSetupStep || !cause.Cancelled {
					t.Fatalf("failures %+v, jobs %+v, cause %+v; want the single job's setup-only failure", failures, jobs, cause)
				}
				return
			}
			if len(failures.Jobs) != 1 || failures.Jobs[0].Name != single || failures.Jobs[0].Evidence.File == nil ||
				len(cause.Targets) != 1 || cause.Targets[0].Label != "//pkg:x_test" {
				t.Fatalf("failures %+v, cause %+v; want the single job's build-event evidence naming //pkg:x_test", failures, cause)
			}
		})
	}
	for _, tc := range []struct {
		name   string
		beside map[string]any
		bep    bool
	}{
		{name: "4 a passed single job beside a job that failed in its work", beside: besideRan("failure"), bep: true},
		{name: "4 a passed single job beside a job that failed in setup", beside: besideSetupFailed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			jobs, failures := read(t, []map[string]any{passed, tc.beside}, tc.bep)
			if len(jobs) != 2 || jobs[1].FailedInGroupsStep || jobs[1].FailedInSetupStep {
				t.Fatalf("the run's jobs read %+v; want the job beside the single job in no groups or setup step", jobs)
			}
			if len(failures.Jobs) != 1 || failures.Jobs[0].Name != beside || failures.Jobs[0].SetupOnly || failures.Jobs[0].Evidence.Present() {
				t.Fatalf("failures %+v; want the job beside the single job as one failure with no evidence", failures)
			}
			cause := failures.StagingCause(changes, nil)
			if verdict, named := cause.Verdict(); verdict != mergebot.CauseSplits || len(named) != 0 || cause.Cancelled ||
				!strings.Contains(cause.Unknown, "wrote no failed-target file") {
				t.Fatalf("cause %+v gives %s naming %v; want a split for missing evidence", cause, verdict, named)
			}
		})
	}
}

func TestRunJobsCountsFailedSteps(t *testing.T) {
	t.Parallel()
	reads, _ := stagingAPI(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repos/"+repo+"/actions/runs/100/attempts/1/jobs" {
			t.Errorf("read another attempt %s", r.URL.Path)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"total_count": 1, "jobs": []any{map[string]any{"name": "shard", "head_sha": head, "status": "completed", "conclusion": "failure", "steps": []any{map[string]any{"name": "setup", "status": "completed", "conclusion": "success"}, map[string]any{"name": "Judge this leg", "status": "completed", "conclusion": "failure"}}}}})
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
			step("Run this leg's ordinary bazel test", "skipped"), step("Keep this leg's evidence", "success"), step("Judge this leg", "failure")}, true},
		{"a test leg whose service check failed", []any{step("Set up job", "success"), checkout,
			step("Check the service allows the tests' Dispatch processes", "failure"), step("Run this leg's ordinary bazel test", "skipped"),
			step("Keep this leg's evidence", "success"), step("Judge this leg", "failure")}, true},
		{"a test that failed before a later setup step", []any{step("Set up job", "success"), checkout,
			step("Run this leg's ordinary bazel test", "failure"), step("Judge this leg", "failure"), step("Set up Bazel for the graph checks", "failure")}, false},
		{"a setup failure beside a cancelled step", []any{step("Set up job", "success"), step("Pull the test container images", "failure"), step("Judge this leg", "cancelled")}, false},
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
