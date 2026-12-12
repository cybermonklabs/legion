package main

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/bazelci/bep"
)

const (
	apiLabel   = "//packages/envoy/internal/dispatch/api:api_group1_test"
	apiPackage = "github.com/sjawhar/envoy/internal/dispatch/api"
	headSHA    = "0123456789abcdef0123456789abcdef01234567"
	// The test.log of a Go test as Bazel writes it: Bazel's header, then the test binary's -test.v
	// output. A wrapper's test.log is the same, its inner's output under the public label.
	goLog = "exec ${PAGER:-/usr/bin/less} \"$0\" || exit 1\n" +
		"Executing tests from " + apiLabel + "\n" +
		"-----------------------------------------------------------------------------\n" +
		"=== RUN   TestOne\n" +
		"--- PASS: TestOne (0.01s)\n" +
		"PASS\n"
)

// raceAPIRun is one executed result of apiLabel, a target of kind, in a BEP stream beside its
// test.log, laid out as a test-arm64 leg uploads them (ordinary/bep.json,
// ordinary/testlogs/<package>/<target>/: ci-leg.sh, leg-evidence.sh) in its artifact
// bazel-bep-test-arm64-<leg>; and the race-api-976 report that binds it, of format.
type raceAPIRun struct {
	manifest *proofManifest
	files    *sourceFiles
	record   *invocation
	scratch  string
}

func newRaceAPIRun(t *testing.T, kind, log, format string) raceAPIRun {
	t.Helper()
	dir := t.TempDir()
	stream := inputRef{Source: "head-bep", Member: "ordinary/bep.json"}
	logRef := inputRef{Source: "head-bep", Member: "ordinary/testlogs/packages/envoy/internal/dispatch/api/api_group1_test/test.log"}
	logPath := filepath.Join(dir, filepath.FromSlash(logRef.Member))
	if err := os.MkdirAll(filepath.Dir(logPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(logPath, []byte(log), 0o600); err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256([]byte(log))
	const configuration = "c0ffee"
	target := map[string]any{"label": apiLabel, "configuration": map[string]any{"id": configuration}}
	result := map[string]any{"label": apiLabel, "run": 1, "shard": 1, "attempt": 1, "configuration": map[string]any{"id": configuration}}
	events := []map[string]any{
		{"id": map[string]any{"started": map[string]any{}}, "started": map[string]any{"uuid": "u", "command": "test", "buildToolVersion": "8.9.0"}},
		{"id": map[string]any{"targetConfigured": map[string]any{"label": apiLabel}},
			"children":   []any{map[string]any{"targetCompleted": target}},
			"configured": map[string]any{"targetKind": kind, "testSize": "ENORMOUS"}},
		{"id": map[string]any{"targetCompleted": target},
			"children":  []any{map[string]any{"testResult": result}},
			"completed": map[string]any{"success": true}},
		{"id": map[string]any{"testResult": result}, "testResult": map[string]any{
			"status":              "PASSED",
			"testAttemptStart":    "2026-12-12T00:00:00Z",
			"testAttemptDuration": "12.500s",
			"executionInfo":       map[string]any{"strategy": "linux-sandbox"},
			"testActionOutput": []any{map[string]any{
				"name":   "test.log",
				"uri":    "file:///home/runner/.cache/bazel/execroot/_main/bazel-out/k8-fastbuild/testlogs/packages/envoy/internal/dispatch/api/api_group1_test/test.log",
				"digest": hex.EncodeToString(digest[:]),
				"length": strconv.Itoa(len(log)),
			}},
		}},
		{"id": map[string]any{"buildFinished": map[string]any{}},
			"finished":    map[string]any{"overallSuccess": true, "exitCode": map[string]any{"name": "SUCCESS", "code": 0}},
			"lastMessage": true},
	}
	var lines []byte
	for _, event := range events {
		line, err := json.Marshal(event)
		if err != nil {
			t.Fatal(err)
		}
		lines = append(append(lines, line...), '\n')
	}
	streamPath := filepath.Join(dir, stream.Member)
	if err := os.WriteFile(streamPath, lines, 0o600); err != nil {
		t.Fatal(err)
	}
	files := &sourceFiles{
		paths: map[inputRef]string{stream: streamPath, logRef: logPath},
		specs: map[string]sourceInput{"head-bep": {
			Key: "head-bep", RunID: 101, Attempt: 1, HeadSHA: headSHA, JobID: 202, JobName: "test-arm64 (2)",
			Artifact: &artifactInput{ID: 303, Name: "bazel-bep-test-arm64-2"},
		}},
	}
	report := reportInput{
		Name: "api-group1", Side: "head", Package: apiPackage, Format: format, Data: logRef,
		BEP: &bepBinding{Stream: stream, Log: logRef, Result: bep.ResultID{Label: apiLabel, Configuration: configuration, Run: 1, Shard: 1, Attempt: 1}},
	}
	if format != "test-log" {
		// Events a producer wrote of the result, bound to it through its executed.jsonl.
		report.Data = inputRef{Source: "head-bep", Member: "events.jsonl"}
		executed := inputRef{Source: "head-bep", Member: "bazel/leg/executed.jsonl"}
		report.BEP.Executed = &executed
		for _, ref := range []inputRef{report.Data, executed} {
			files.paths[ref] = filepath.Join(dir, filepath.FromSlash(ref.Member))
			if err := os.MkdirAll(filepath.Dir(files.paths[ref]), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(files.paths[ref], nil, 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	return raceAPIRun{
		manifest: &proofManifest{Profile: "race-api-976", HeadSHA: headSHA, Reports: []reportInput{report}},
		files:    files,
		record:   &invocation{output: t.TempDir()},
		scratch:  t.TempDir(),
	}
}

func (r raceAPIRun) prepare() ([]string, error) {
	_, head, err := prepareReports(context.Background(), r.manifest, r.files, r.scratch, r.record)
	return head, err
}

// producedBy names the job and the artifact the run's source declares.
func (r raceAPIRun) producedBy(job, artifact string) {
	spec := r.files.specs["head-bep"]
	spec.JobName, spec.Artifact.Name = job, artifact
	r.files.specs["head-bep"] = spec
}

// The conversion runs go tool test2json, which the test finds on PATH as the reader does.
func needGo(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("go"); err != nil {
		t.Fatalf("the reader converts a test.log with go tool test2json, and no go is on PATH: %v", err)
	}
}

func TestARaceAPIResultOfAWrappedGoTestBindsAndReadsItsOwnLog(t *testing.T) {
	needGo(t)
	for _, kind := range []string{"sh_test rule", "go_test rule"} {
		t.Run(kind, func(t *testing.T) {
			run := newRaceAPIRun(t, kind, goLog, "test-log")
			head, err := run.prepare()
			if err != nil {
				t.Fatalf("a %s result whose test.log is Go test output of %s is refused: %v", kind, apiPackage, err)
			}
			if len(head) != 1 || len(run.record.Reports) != 1 {
				t.Fatalf("reports %v and observations %+v, want the one report read once", head, run.record.Reports)
			}
			got := run.record.Reports[0]
			if got.BEP == nil || got.BEP.Label != apiLabel || got.Terminal != "pass" || got.FailedTests != 0 || len(got.Conversion) == 0 {
				t.Errorf("observation %+v, want the result of %s bound, converted, and passing", got, apiLabel)
			}
			events, err := os.Open(head[0])
			if err != nil {
				t.Fatal(err)
			}
			defer events.Close()
			passed := false
			for scanner := bufio.NewScanner(events); scanner.Scan(); {
				var e struct{ Package, Test, Action string }
				if err := json.Unmarshal(scanner.Bytes(), &e); err != nil {
					t.Fatal(err)
				}
				passed = passed || (e.Package == apiPackage && e.Test == "TestOne" && e.Action == "pass")
			}
			if !passed {
				t.Errorf("the converted events %s hold no pass of TestOne in %s", head[0], apiPackage)
			}
		})
	}
}

func TestARaceAPIResultThatIsNoGoTestIsRefusedByName(t *testing.T) {
	needGo(t)
	for _, c := range []struct {
		name, kind, log, format string
		want                    []string
	}{
		{
			name: "a wrapper whose log is a harness's text",
			kind: "sh_test rule", log: "checking the things\nall good\n", format: "test-log",
			want: []string{"report api-group1: " + apiLabel + " is an sh_test whose test.log is no Go test output of " + apiPackage, "incomplete go test report"},
		},
		{
			name: "a wrapper whose harness prints PASS and runs no test",
			kind: "sh_test rule", log: "checking the things\nPASS\n", format: "test-log",
			want: []string{"report api-group1: " + apiLabel + " is an sh_test whose test.log is no Go test output of " + apiPackage, "no test's result"},
		},
		{
			name: "a wrapper read from a producer's events rather than its own log",
			kind: "sh_test rule", log: goLog, format: "go-json",
			want: []string{"report api-group1: " + apiLabel + " is an sh_test", "give the report format test-log"},
		},
		{
			name: "a target of another rule kind",
			kind: "py_test rule", log: goLog, format: "test-log",
			want: []string{"report api-group1: BEP result has no configured Go test"},
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			run := newRaceAPIRun(t, c.kind, c.log, c.format)
			head, err := run.prepare()
			if err == nil {
				t.Fatalf("the result is read as reports %v, want it refused", head)
			}
			for _, want := range c.want {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("the refusal %q does not say %q", err, want)
				}
			}
			if len(run.record.Reports) != 0 {
				t.Errorf("the refused result is observed as %+v", run.record.Reports)
			}
		})
	}
}

func TestARaceAPIResultIsReadOnlyFromATestArm64LegsOwnArtifact(t *testing.T) {
	needGo(t)
	for _, c := range []struct {
		name, job, artifact string
		read                bool
	}{
		{name: "a test-arm64 leg's own artifact", job: "test-arm64 (3)", artifact: "bazel-bep-test-arm64-3", read: true},
		{name: "the job the cut deleted", job: "envoy-go-race-api (leg 1)", artifact: "bazel-bep-test-arm64-1"},
		{name: "a leg of another test job", job: "test-x86_64 (1)", artifact: "bazel-bep-test-x86_64-1"},
		{name: "another leg's artifact", job: "test-arm64 (2)", artifact: "bazel-bep-test-arm64-1"},
		{name: "a job name with no leg number", job: "test-arm64", artifact: "bazel-bep-test-arm64-"},
		{name: "a test-arm64 leg inside a called workflow", job: "ci / test-arm64 (1)", artifact: "bazel-bep-test-arm64-1"},
	} {
		t.Run(c.name, func(t *testing.T) {
			run := newRaceAPIRun(t, "sh_test rule", goLog, "test-log")
			run.producedBy(c.job, c.artifact)
			head, err := run.prepare()
			if c.read {
				if err != nil || len(head) != 1 {
					t.Fatalf("job %q with artifact %q: reports %v, error %v, want the result read", c.job, c.artifact, head, err)
				}
				return
			}
			want := "race report api-group1 needs exact-head executed API results from the BEP artifact of a test-arm64 leg"
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("job %q with artifact %q: reports %v, error %v, want it refused saying %q", c.job, c.artifact, head, err, want)
			}
		})
	}
}
