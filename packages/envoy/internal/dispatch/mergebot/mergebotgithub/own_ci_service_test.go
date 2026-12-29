package mergebotgithub

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/files"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

func TestServiceCIClassifiesReporterFailureAsUnreadWithoutPrivateEvidence(t *testing.T) {
	t.Parallel()
	failure, attempt := "failure", 1
	const head = "f7e1aed73c780090bf4e81fe31813cc9c290d93d"
	run := delivery.FetchedRun{RunID: 52453722170, RunAttempt: &attempt, HeadSHA: head, Conclusion: &failure, Status: "completed"}
	job := delivery.FetchedJob{Name: "ci", RunAttempt: attempt, HeadSHA: head, Status: "completed", Conclusion: &failure,
		Steps: []delivery.FetchedStep{{Name: "Await the build service verdict", Status: "completed", Conclusion: &failure}}}
	fact, err := (Reads{}).readOwnCI(t.Context(), "cybermonklabs", "legion", run, []delivery.FetchedJob{job}, 15188, head, "main")
	if err != nil || fact.State != mergebot.OwnCIUnread || fact.Why != "service_evidence" {
		t.Fatalf("reporter failure without private evidence = %#v, %v", fact, err)
	}
}

func TestServiceCITimeoutRequiresTheBoundSelectionAndFailureFreeBazelStreams(t *testing.T) {
	t.Parallel()
	binding := serviceCIResultBinding{RepositoryID: 1146927990, RunID: 52453722170, RunAttempt: 1, JobID: 162265753518,
		PullRequest: 15188, BaseRef: "main", SourceSHA: strings.Repeat("a", 40), TestedSHA: strings.Repeat("b", 40), BaseSHA: strings.Repeat("c", 40)}
	const selection = "//somewhere:small_test\n"
	const guardSelection = selection + "//bazel/go:check_go_work_sum\n"
	const selectionFile = "/work/affected-targets.txt"
	const success = `{"finished":{"exitCode":{"name":"SUCCESS","code":0}}}` + "\n"
	const noTests = `{"finished":{"exitCode":{"name":"NO_TESTS_FOUND","code":4}}}` + "\n"
	const failed = `{"testSummary":{"overallStatus":"FAILED"}}` + "\n"
	stream := func(kind, sha, patterns, last string) string {
		return fmt.Sprintf(`{"started":{"command":%q}}`+"\n"+
			`{"optionsParsed":{"cmdLine":["--repo_env=LEGION_BASE_KIND=pull-request","--repo_env=LEGION_BASE_SHA=%s","--build_metadata=COMMIT_SHA=%s",%q,"--test_size_filters=small","--build_tag_filters=-manual"]}}`+"\n",
			kind, binding.BaseSHA, sha, patterns) + last
	}
	const selector = "--target_pattern_file=" + selectionFile
	guard := func(label, last string) string {
		return stream("test", binding.TestedSHA, "--build_tests_only", fmt.Sprintf(`{"id":{"pattern":{"pattern":[%q]}}}`+"\n", label)+last)
	}
	build := stream("build", binding.TestedSHA, selector, "")
	const timeout = "build-test-deadline"
	const noSmallTests = 0
	for _, test := range []struct {
		name   string
		mutate func(*serviceCITimeoutProof, map[string]string)
		state  mergebot.OwnCIState
	}{
		{"selected failure", func(_ *serviceCITimeoutProof, entries map[string]string) {
			entries["bep.json"] += failed
		}, mergebot.OwnCINotPassed},
		{"different test merge", func(_ *serviceCITimeoutProof, entries map[string]string) {
			entries["bep.json"] = stream("test", binding.SourceSHA, selector, "")
		}, mergebot.OwnCIUnread},
		{"different pattern input", func(_ *serviceCITimeoutProof, entries map[string]string) {
			entries["bep.json"] = stream("test", binding.TestedSHA, "--target_pattern_file=/work/substituted.txt", "")
		}, mergebot.OwnCIUnread},
		{"different selected labels", func(_ *serviceCITimeoutProof, entries map[string]string) {
			entries["affected-targets.txt"] = "//other:test\n"
		}, mergebot.OwnCIUnread},
		{"wrong Bazel command", func(_ *serviceCITimeoutProof, entries map[string]string) {
			entries["bep.json"] = build
		}, mergebot.OwnCIUnread},
		{"contradictory completion", func(_ *serviceCITimeoutProof, entries map[string]string) {
			entries["bep.json"] += success
		}, mergebot.OwnCIUnread},
		{"different attempt", func(proof *serviceCITimeoutProof, _ map[string]string) {
			proof.RunAttempt++
		}, mergebot.OwnCIUnread},
		{"infrastructure deadline", func(proof *serviceCITimeoutProof, _ map[string]string) {
			proof.StopReason = "worker-died"
		}, mergebot.OwnCIUnread},
		{"earlier inventory failure", func(proof *serviceCITimeoutProof, _ map[string]string) {
			proof.InventoryPassed = false
		}, mergebot.OwnCINotPassed},
		{"skipped workspace guard", func(proof *serviceCITimeoutProof, entries map[string]string) {
			entries["affected-targets.txt"] = guardSelection
			proof.SelectionSHA256 = files.SHA256([]byte(guardSelection))
			proof.Phases = append(proof.Phases, "build.json")
			entries["bep.json"] += success
			entries["build.json"] = build
		}, mergebot.OwnCIUnread},
		{"wrong workspace guard", func(proof *serviceCITimeoutProof, entries map[string]string) {
			entries["affected-targets.txt"] = guardSelection
			proof.SelectionSHA256 = files.SHA256([]byte(guardSelection))
			proof.Phases = append(proof.Phases, "go-work-sum-bep.json")
			entries["bep.json"] += success
			entries["go-work-sum-bep.json"] = guard("//bazel/go:other", "")
		}, mergebot.OwnCIUnread},
		{"approved test timeout", func(_ *serviceCITimeoutProof, _ map[string]string) {}, mergebot.OwnCIStoppedAtLimit},
		{"approved final build timeout after the workspace guard", func(proof *serviceCITimeoutProof, entries map[string]string) {
			entries["affected-targets.txt"] = guardSelection
			proof.SelectionSHA256 = files.SHA256([]byte(guardSelection))
			proof.Phases = append(proof.Phases, "go-work-sum-bep.json", "build.json")
			entries["bep.json"] += success
			entries["go-work-sum-bep.json"] = guard("//bazel/go:check_go_work_sum", success)
			entries["build.json"] = build
		}, mergebot.OwnCIStoppedAtLimit},
		{"approved final build timeout after no eligible small tests", func(proof *serviceCITimeoutProof, entries map[string]string) {
			proof.Phases = append(proof.Phases, "build.json")
			*proof.SmallTests = noSmallTests
			entries["bep.json"] += noTests
			entries["build.json"] = build
		}, mergebot.OwnCIStoppedAtLimit},
	} {
		t.Run(test.name, func(t *testing.T) {
			smallTests := 1
			proof := serviceCITimeoutProof{serviceCIResultBinding: binding, ManagerJobUID: "manager", WorkerJobUID: "worker", PodUID: "pod",
				TimeoutSeconds: 1200, StopReason: timeout, InventoryPassed: true, SlowCasesPassed: true, SmallTests: &smallTests,
				SelectionSHA256: files.SHA256([]byte(selection)), SelectionFile: selectionFile,
				Phases: []string{"test-build.json", "bep.json"}}
			entries := map[string]string{"affected-targets.txt": selection,
				"test-build.json": build + success, "bep.json": stream("test", binding.TestedSHA, selector, "")}
			test.mutate(&proof, entries)
			record, err := json.Marshal(proof)
			if err != nil {
				t.Fatal(err)
			}
			entries["run-record.json"] = string(record)
			var buf bytes.Buffer
			archive := zip.NewWriter(&buf)
			for name, data := range entries {
				entry, err := archive.Create(name)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := fmt.Fprint(entry, data); err != nil {
					t.Fatal(err)
				}
			}
			if err := archive.Close(); err != nil {
				t.Fatal(err)
			}
			state, why, err := readServiceCITimeout(buf.Bytes(), binding)
			if state != test.state {
				t.Fatalf("state = %s (%s, %v), want %s", state, why, err, test.state)
			}
		})
	}
}

func TestServiceCIStagingFailureUsesTheFirstFailedPhase(t *testing.T) {
	t.Parallel()
	const targets = "//app:affected_test\n"
	const selectionFile = "/work/affected-targets.txt"
	const base = "c85d1dda907ff0c5008aeabdf67e18192cb9d849"
	const tested = "fb8b747cd2c1cea47bca1d159dc65e2995d92828"
	binding := serviceCIResultBinding{RepositoryID: 1146927990, Mode: "staging", RunID: 153, RunAttempt: 1, JobID: 27,
		BaseSHA: base, TestedSHA: tested, SourceSHA: tested}
	receipt := serviceCIReceipt{serviceCIResultBinding: binding}
	receipt.Selection.SHA256 = files.SHA256([]byte(targets))
	bep := func(command, events, codeName string, exit int, closed bool) string {
		return fmt.Sprintf(`{"started":{"command":%q}}`+"\n"+
			`{"optionsParsed":{"cmdLine":["--repo_env=LEGION_BASE_KIND=merged-range","--repo_env=LEGION_BASE_SHA=%s","--build_metadata=COMMIT_SHA=%s","--target_pattern_file=%s","--test_size_filters=small","--build_tag_filters=-manual"]}}`+"\n"+
			`%s{"finished":{"exitCode":{"name":%q,"code":%d}},"lastMessage":%t}`+"\n",
			command, base, tested, selectionFile, events, codeName, exit, closed)
	}
	const testFailure = `{"id":{"testSummary":{"label":"//app:affected_test"}},"testSummary":{"overallStatus":"FAILED"}}` + "\n"
	const compileFailure = `{"id":{"targetCompleted":{"label":"//app:broken_library"}},"completed":{"success":false}}` + "\n"
	for _, row := range []struct {
		name, first, build, test, label string
		exit                            int
	}{
		{"contradictory earlier failure", "test", bep("build", compileFailure, "BUILD_FAILURE", 1, true), bep("test", testFailure, "TESTS_FAILED", 3, true), "", 3},
		{"truncated first phase", "build", bep("build", compileFailure, "BUILD_FAILURE", 1, false), "", "", 1},
		{"worker exit differs from BEP", "test", bep("build", "", "SUCCESS", 0, true), bep("test", testFailure, "TESTS_FAILED", 3, true), "", 1},
		{"build failed first", "build", bep("build", compileFailure, "BUILD_FAILURE", 1, true), "", "//app:broken_library", 1},
		{"test failed after successful build", "test", bep("build", "", "SUCCESS", 0, true), bep("test", testFailure, "TESTS_FAILED", 3, true), "//app:affected_test", 3},
	} {
		t.Run(row.name, func(t *testing.T) {
			proof := serviceCITimeoutProof{serviceCIResultBinding: binding, InventoryPassed: true,
				ManagerJobUID: "manager", WorkerJobUID: "worker", PodUID: "pod", SelectionFile: selectionFile, SelectionSHA256: receipt.Selection.SHA256,
				FirstFailedPhase: row.first, ObservedExitCode: &row.exit, Phases: []string{"build.json"}}
			entries := map[string]string{"affected-targets.txt": targets, "build.json": row.build}
			if row.test != "" {
				proof.Phases = append(proof.Phases, "bep.json")
				entries["bep.json"] = row.test
			}
			record, err := json.Marshal(proof)
			if err != nil {
				t.Fatal(err)
			}
			entries["run-record.json"] = string(record)
			var buf bytes.Buffer
			archive := zip.NewWriter(&buf)
			for name, data := range entries {
				entry, err := archive.Create(name)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := io.WriteString(entry, data); err != nil {
					t.Fatal(err)
				}
			}
			if err := archive.Close(); err != nil {
				t.Fatal(err)
			}
			result, err := readStagingServiceFailure(buf.Bytes(), receipt)
			if row.label == "" {
				if err == nil || result != nil {
					t.Fatalf("inconsistent private evidence produced %v with error %v", result, err)
				}
				return
			}
			if err != nil || result == nil || len(result.Targets) != 1 || result.Targets[0].Label != row.label {
				t.Fatalf("staged failure = %#v, %v, want %s", result, err, row.label)
			}
		})
	}
}

func TestServiceCIRejectsAnArchiveWhoseWorkerRecordDiffersFromTheSupervisor(t *testing.T) {
	t.Parallel()
	const original = `{"outcome":"completed"}`
	const replacement = `{"outcome":"timed_out"}`
	makeArchive := func(record string) []byte {
		var buf bytes.Buffer
		z := zip.NewWriter(&buf)
		w, err := z.Create("worker-record.json")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(w, record); err != nil {
			t.Fatal(err)
		}
		if err := z.Close(); err != nil {
			t.Fatal(err)
		}
		return buf.Bytes()
	}
	for _, row := range []struct {
		content string
		passes  bool
	}{{replacement, false}, {original, true}} {
		data := makeArchive(row.content)
		receipt := serviceCIReceipt{EvidenceSHA256: files.SHA256(data), WorkerRecordSHA256: files.SHA256([]byte(original))}
		reader := (Reads{}).WithServiceCIEvidence(func(_ context.Context, digest string) ([]byte, error) {
			if digest != receipt.EvidenceSHA256 {
				t.Fatalf("unexpected private archive digest %q", digest)
			}
			return data, nil
		})
		_, err := reader.verifiedServiceCIArchive(t.Context(), receipt)
		if (err == nil) != row.passes {
			t.Fatalf("worker record %q, got %v, want success %t", row.content, err, row.passes)
		}
	}
}
