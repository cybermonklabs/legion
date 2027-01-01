package mergebotgithub_test

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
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

// ChecksAt keeps every run GitHub lists at the commit of each asked name from each App, of every
// attempt, in order of name, App and id, with when it started and its check suite, and the asked
// contexts' statuses, with when GitHub set each: the bot keeps a push's own runs before it takes
// the newest of each name (pushChecks). It lists each asked name alone, so a name it did not ask is
// never read.
func TestChecksAtReadsEveryRunOfEachNameFromEachApp(t *testing.T) {
	listings := map[string]string{
		"ci-ok": `{"total_count":3,"check_runs":[` +
			`{"id":10,"name":"ci-ok","head_sha":"` + head + `","status":"completed","conclusion":"failure","app":{"id":15368}},` +
			`{"id":12,"name":"ci-ok","head_sha":"` + head + `","status":"completed","conclusion":"success","app":{"id":15368},` +
			`"started_at":"2027-01-01T10:00:00Z","completed_at":"2027-01-01T10:05:00Z","check_suite":{"id":77}},` +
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
				`{"id":21,"context":"legion-verdict","state":"success","created_at":"2027-01-01T09:00:00Z","updated_at":"2027-01-01T09:30:00Z"},`+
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
	wantRuns := []mergebot.StagingCheck{
		{ID: 11, Name: "ci-ok", App: 99, Status: "completed", Conclusion: "success"},
		{ID: 10, Name: "ci-ok", App: 15368, Status: "completed", Conclusion: "failure"},
		{ID: 12, Name: "ci-ok", App: 15368, Status: "completed", Conclusion: "success",
			StartedAt: time.Date(2027, 1, 1, 10, 0, 0, 0, time.UTC), CompletedAt: time.Date(2027, 1, 1, 10, 5, 0, 0, time.UTC), Suite: 77},
		{ID: 9, Name: "pr-title", App: 15368, Status: "completed", Conclusion: "success"},
		{ID: 13, Name: "pr-title", App: 15368, Status: "in_progress"},
	}
	if !slices.Equal(runs, wantRuns) {
		t.Fatalf("runs = %+v, want %+v: every run of each asked name from each App", runs, wantRuns)
	}
	if want := []mergewindow.CommitStatus{{Context: "legion-verdict", State: "success", At: time.Date(2027, 1, 1, 9, 30, 0, 0, time.UTC)}}; len(statuses) != 1 ||
		statuses[0].Context != want[0].Context || statuses[0].State != want[0].State || !statuses[0].At.Equal(want[0].At) {
		t.Fatalf("statuses = %+v, want %+v", statuses, want)
	}
}

// ActionsRunsOfChecks lists every Actions run at the commit and the jobs of each of their attempts,
// and keeps the run and attempt of each job whose check_run_url names an asked check run: a run
// with two asked attempts keeps both, a run no asked check names is kept by none, a run listed at
// another commit is not read, and a job whose own id is an asked check run's but whose
// check_run_url is another's matches nothing.
func TestActionsRunsOfChecksKeepsTheRunAndAttemptOfEachCheck(t *testing.T) {
	job := func(id, checkRun int64, conclusion string) string {
		return fmt.Sprintf(`{"id":%d,"name":"leg","head_sha":%q,"status":"completed","conclusion":%q,"check_run_url":"https://api.github.com/repos/acme/widgets/check-runs/%d"}`, id, head, conclusion, checkRun)
	}
	jobs := map[string][]string{
		"100/attempts/1": {job(1001, 5001, "failure")},
		"100/attempts/2": {job(1002, 5002, "failure")},
		"200/attempts/1": {job(2001, 6001, "failure"), job(5003, 7003, "failure")},
		"400/attempts/1": {job(4001, 8001, "success")},
	}
	var read []string
	reads, _ := stagingAPI(t, func(w http.ResponseWriter, r *http.Request) {
		path := strings.TrimPrefix(r.URL.Path, "/repos/"+repo+"/actions/runs")
		switch {
		case path == "" && r.URL.Query().Get("head_sha") == head:
			_, _ = fmt.Fprintf(w, `{"total_count":4,"workflow_runs":[`+
				`{"id":100,"run_attempt":2,"head_sha":%q,"event":"push","status":"completed","conclusion":"failure"},`+
				`{"id":200,"run_attempt":1,"head_sha":%q,"event":"pull_request","status":"completed","conclusion":"failure"},`+
				`{"id":300,"run_attempt":1,"head_sha":%q,"event":"push","status":"completed","conclusion":"failure"},`+
				`{"id":400,"run_attempt":1,"head_sha":%q,"event":"schedule","status":"completed","conclusion":"success"}]}`, head, head, group, head)
		case strings.HasSuffix(path, "/jobs"):
			key := strings.TrimSuffix(strings.TrimPrefix(path, "/"), "/jobs")
			listed, ok := jobs[key]
			if !ok {
				t.Errorf("listed the jobs of %s, a run not at the commit", key)
			}
			read = append(read, key)
			_, _ = fmt.Fprintf(w, `{"total_count":%d,"jobs":[%s]}`, len(listed), strings.Join(listed, ","))
		default:
			t.Errorf("unexpected %s", r.URL)
			http.NotFound(w, r)
		}
	})
	runs, err := reads.ActionsRunsOfChecks(t.Context(), repo, head, askedChecks(5002, 6001, 5003))
	if err != nil {
		t.Fatal(err)
	}
	want := []mergebot.GroupRun{{ID: 100, Attempt: 2, HeadSHA: head, Completed: true, Conclusion: "failure"}, {ID: 200, Attempt: 1, HeadSHA: head, Completed: true, Conclusion: "failure"}}
	if !slices.Equal(runs, want) {
		t.Fatalf("runs = %+v, want %+v: the run and attempt of each asked check run, by its check_run_url", runs, want)
	}
	slices.Sort(read)
	if wantRead := []string{"100/attempts/1", "100/attempts/2", "200/attempts/1", "400/attempts/1"}; !slices.Equal(read, wantRead) {
		t.Fatalf("listed the jobs of %v, want each attempt of each run at the commit %v", read, wantRead)
	}
	if runs, err := reads.ActionsRunsOfChecks(t.Context(), repo, head, nil); err != nil || len(runs) != 0 {
		t.Fatalf("runs of no check = %+v, %v; want none and no read", runs, err)
	}
}

// An asked check run of an earlier attempt of a run carries that attempt's own end, which GitHub
// gives at the attempt, not the newest attempt's: an earlier attempt that ended cancelled is kept as
// cancelled, though the run's newest attempt ended failure.
func TestActionsRunsOfChecksReadsTheEndOfAnEarlierAttempt(t *testing.T) {
	job := func(id, checkRun int64) string {
		return fmt.Sprintf(`{"id":%d,"name":"leg","head_sha":%q,"status":"completed","conclusion":"failure","check_run_url":"https://api.github.com/repos/acme/widgets/check-runs/%d"}`, id, head, checkRun)
	}
	reads, _ := stagingAPI(t, func(w http.ResponseWriter, r *http.Request) {
		switch path := strings.TrimPrefix(r.URL.Path, "/repos/"+repo+"/actions/runs"); {
		case path == "" && r.URL.Query().Get("head_sha") == head:
			_, _ = fmt.Fprintf(w, `{"total_count":1,"workflow_runs":[{"id":100,"run_attempt":2,"head_sha":%q,"event":"push","status":"completed","conclusion":"failure"}]}`, head)
		case path == "/100/attempts/1/jobs":
			_, _ = fmt.Fprintf(w, `{"total_count":1,"jobs":[%s]}`, job(1001, 5001))
		case path == "/100/attempts/2/jobs":
			_, _ = fmt.Fprintf(w, `{"total_count":1,"jobs":[%s]}`, job(1002, 5002))
		case path == "/100/attempts/1":
			_, _ = fmt.Fprintf(w, `{"id":100,"run_attempt":1,"head_sha":%q,"event":"push","status":"completed","conclusion":"cancelled"}`, head)
		default:
			t.Errorf("unexpected %s", r.URL)
			http.NotFound(w, r)
		}
	})
	runs, err := reads.ActionsRunsOfChecks(t.Context(), repo, head, askedChecks(5001))
	if err != nil {
		t.Fatal(err)
	}
	if want := []mergebot.GroupRun{{ID: 100, Attempt: 1, HeadSHA: head, Completed: true, Conclusion: "cancelled"}}; !slices.Equal(runs, want) {
		t.Fatalf("runs = %+v, want %+v: the earlier attempt with its own end", runs, want)
	}
}

// askedChecks is the failed check runs ids of GitHub Actions, each with no check suite.
func askedChecks(ids ...int64) []mergebot.StagingCheck {
	checks := make([]mergebot.StagingCheck, len(ids))
	for i, id := range ids {
		checks[i] = mergebot.StagingCheck{ID: id, Name: "leg", App: 15368, Status: "completed", Conclusion: "failure"}
	}
	return checks
}

// ActionsRunsOfChecks reads the jobs only of the runs whose check suite holds an asked check run:
// the run of an earlier push of the same commit, in another suite, is not read, so GitHub's refusal
// of its jobs does not stop the read of the failure's run. A check run that GitHub gives no suite
// keeps the read of every run at the commit (TestActionsRunsOfChecksKeepsTheRunAndAttemptOfEachCheck).
func TestActionsRunsOfChecksReadsOnlyTheSuitesOfTheAskedChecks(t *testing.T) {
	var read []string
	reads, _ := stagingAPI(t, func(w http.ResponseWriter, r *http.Request) {
		switch path := strings.TrimPrefix(r.URL.Path, "/repos/"+repo+"/actions/runs"); {
		case path == "" && r.URL.Query().Get("head_sha") == head:
			_, _ = fmt.Fprintf(w, `{"total_count":2,"workflow_runs":[`+
				`{"id":100,"check_suite_id":1100,"run_attempt":1,"head_sha":%q,"event":"push","status":"completed","conclusion":"failure"},`+
				`{"id":200,"check_suite_id":1200,"run_attempt":1,"head_sha":%q,"event":"push","status":"completed","conclusion":"failure"}]}`, head, head)
		case path == "/100/attempts/1/jobs":
			read = append(read, "100")
			w.WriteHeader(http.StatusForbidden)
			_, _ = fmt.Fprint(w, `{"message":"Resource not accessible by integration"}`)
		case path == "/200/attempts/1/jobs":
			read = append(read, "200")
			_, _ = fmt.Fprintf(w, `{"total_count":1,"jobs":[{"id":2001,"name":"ci","head_sha":%q,"status":"completed","conclusion":"failure","check_run_url":"https://api.github.com/repos/acme/widgets/check-runs/6001"}]}`, head)
		default:
			t.Errorf("unexpected %s", r.URL)
			http.NotFound(w, r)
		}
	})
	asked := []mergebot.StagingCheck{{ID: 6001, Name: "ci", App: 15368, Status: "completed", Conclusion: "failure", Suite: 1200}}
	runs, err := reads.ActionsRunsOfChecks(t.Context(), repo, head, asked)
	if err != nil {
		t.Fatalf("read the runs of the failed check: %v; want run 200 read past the earlier push's refused jobs", err)
	}
	if want := []mergebot.GroupRun{{ID: 200, Attempt: 1, HeadSHA: head, Completed: true, Conclusion: "failure"}}; !slices.Equal(runs, want) || !slices.Equal(read, []string{"200"}) {
		t.Fatalf("runs = %+v, jobs read of %v; want %+v, read from run 200's suite alone", runs, read, want)
	}
}

// ActionsSuiteBranches lists every Actions run at the commit and keeps the head branch of each by
// its check suite: a run at another commit, or one GitHub gives no suite, is left out.
func TestActionsSuiteBranchesKeepsTheBranchOfEachRunsSuite(t *testing.T) {
	reads, _ := stagingAPI(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repos/"+repo+"/actions/runs" || r.URL.Query().Get("head_sha") != head {
			t.Errorf("unexpected %s", r.URL)
			http.NotFound(w, r)
			return
		}
		_, _ = fmt.Fprintf(w, `{"total_count":4,"workflow_runs":[`+
			`{"id":100,"check_suite_id":1100,"head_branch":"automation/merge-bot/x/1","head_sha":%q,"event":"push","status":"completed","conclusion":"failure"},`+
			`{"id":200,"check_suite_id":1200,"head_branch":"automation/merge-bot/x/2","head_sha":%q,"event":"push","status":"in_progress"},`+
			`{"id":300,"check_suite_id":1300,"head_branch":"automation/merge-bot/y/1","head_sha":%q,"event":"push","status":"completed","conclusion":"success"},`+
			`{"id":400,"head_branch":"automation/merge-bot/x/3","head_sha":%q,"event":"push","status":"queued"}]}`, head, head, group, head)
	})
	branches, err := reads.ActionsSuiteBranches(t.Context(), repo, head)
	if err != nil {
		t.Fatal(err)
	}
	if want := map[int64]string{1100: "automation/merge-bot/x/1", 1200: "automation/merge-bot/x/2"}; !maps.Equal(branches, want) {
		t.Fatalf("branches = %v, want %v", branches, want)
	}
}
