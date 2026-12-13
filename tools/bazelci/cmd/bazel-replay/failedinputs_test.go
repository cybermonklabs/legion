package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/bazelci/bep"
	"github.com/sjawhar/legion/tools/bazelci/execlog"
	"github.com/sjawhar/legion/tools/bazelci/repositoryinputs"
)

type writerTarget struct {
	Label           string   `json:"label"`
	Status          string   `json:"status"`
	Inputs          []string `json:"inputs"`
	FailedInputKeys []string `json:"failed_input_keys"`
}

type writerFile struct {
	Version        int            `json:"version"`
	Complete       bool           `json:"complete"`
	Reason         string         `json:"reason"`
	GlobalNames    []string       `json:"global_names"`
	GlobalSuffixes []string       `json:"global_suffixes"`
	GlobalDirs     []string       `json:"global_dirs"`
	Packages       []string       `json:"packages"`
	Targets        []writerTarget `json:"targets"`
}

type writerFixture struct {
	root, leg, part, out, bazel, calls, pwd string
}

func fixtureWrite(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0644); err != nil {
		t.Fatal(err)
	}
}

func fixtureCopy(t *testing.T, from, to string) {
	t.Helper()
	data, err := os.ReadFile(from)
	if err != nil {
		t.Fatal(err)
	}
	fixtureWrite(t, to, data)
}

func newWriterFixture(t *testing.T, shape, part string) writerFixture {
	t.Helper()
	dir := t.TempDir()
	f := writerFixture{root: filepath.Join(dir, "workspace"), leg: filepath.Join(dir, "leg"), part: filepath.Join(dir, "part.txt"), out: filepath.Join(dir, "out", "failed-targets.json"), bazel: filepath.Join(dir, "bazel"), calls: filepath.Join(dir, "calls"), pwd: filepath.Join(dir, "pwd")}
	for _, file := range []string{"BUILD.bazel", "fail_test.sh", "flaky_test.sh", "pass_test.sh", "timeout_test.sh"} {
		fixtureWrite(t, filepath.Join(f.root, file), nil)
	}
	fixtureWrite(t, filepath.Join(f.root, "MODULE.bazel"), []byte("module(name = \"fixture\")\n"))
	fixtureWrite(t, filepath.Join(f.root, ".github/workflows/ci.yaml"), []byte("name: CI\n"))
	fixtureWrite(t, f.part, []byte(part))
	if shape != "" {
		fixtureCopy(t, capturedFile(shape, "bep.json"), filepath.Join(f.leg, "ordinary", "bep.json"))
		s, err := bep.ReadFile(capturedFile(shape, "bep.json"))
		if err != nil || s.Finished == nil {
			t.Fatalf("capture %s: %v", shape, err)
		}
		fixtureWrite(t, filepath.Join(f.leg, "ordinary", "status"), []byte(strconv.Itoa(int(s.Finished.ExitCode))+"\n"))
	}
	dump, err := filepath.Abs(queryDump)
	if err != nil {
		t.Fatal(err)
	}
	fixtureWrite(t, f.bazel, []byte("#!/bin/sh\npwd > '"+f.pwd+"'\nprintf '%s\\n' \"$@\" >> '"+f.calls+"'\ncat '"+dump+"'\n"))
	if err := os.Chmod(f.bazel, 0755); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f writerFixture) run(t *testing.T, extra ...string) (int, string) {
	t.Helper()
	args := []string{"bazel-replay", "failed-inputs", "--leg", f.leg, "--part", f.part, "--out", f.out, "--workspace", f.root, "--bazel", f.bazel}
	args = append(args, extra...)
	var stdout, stderr bytes.Buffer
	status := execute(t.Context(), args, &stdout, &stderr)
	return status, stdout.String() + stderr.String()
}

func (f writerFixture) read(t *testing.T) writerFile {
	t.Helper()
	data, err := os.ReadFile(f.out)
	if err != nil {
		t.Fatal(err)
	}
	var got writerFile
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatalf("%s: %v", data, err)
	}
	return got
}

func (f writerFixture) requireRun(t *testing.T, extra ...string) writerFile {
	t.Helper()
	if status, output := f.run(t, extra...); status != 0 {
		t.Fatalf("exit %d: %s", status, output)
	}
	return f.read(t)
}

func requireFailure(t *testing.T, got writerFile, label, status string) writerTarget {
	t.Helper()
	if len(got.Targets) != 1 || got.Targets[0].Label != label || got.Targets[0].Status != status {
		t.Fatalf("targets %+v, want %s %s", got.Targets, label, status)
	}
	return got.Targets[0]
}

func requireQuery(t *testing.T, f writerFixture, labels string) {
	t.Helper()
	calls, err := os.ReadFile(f.calls)
	want := "query\n--output=streamed_jsonproto\ndeps(set(" + labels + "))\n"
	if err != nil || string(calls) != want {
		t.Fatalf("query %q (%v), want %q", calls, err, want)
	}
}

func TestFailedInputsWritesTheCapturedFailedTest(t *testing.T) {
	f := newWriterFixture(t, "failure", "//:fail_test\n")
	got := f.requireRun(t)
	target := requireFailure(t, got, "//:fail_test", "FAILED")
	if got.Version != 1 || !got.Complete || !slices.Equal(target.Inputs, []string{".github/workflows/ci.yaml", "BUILD.bazel", "fail_test.sh"}) ||
		len(got.GlobalDirs) != 0 || !slices.Equal(got.Packages, []string{""}) ||
		!slices.Equal(got.GlobalNames, []string{"MODULE.bazel", "MODULE.bazel.lock", "REPO.bazel", "WORKSPACE", "WORKSPACE.bazel", "WORKSPACE.bzlmod", ".bazelversion", ".bazelrc", ".bazelignore", "go.work", "go.work.sum", "go.mod", "go.sum"}) ||
		!slices.Equal(got.GlobalSuffixes, []string{".bzl"}) {
		t.Fatalf("written %+v", got)
	}
	requireQuery(t, f, `"//:fail_test"`)
}

func TestFailedInputsUsesTheSharedGlobalRules(t *testing.T) {
	names, suffixes := repositoryinputs.GlobalNames, repositoryinputs.GlobalSuffixes
	t.Cleanup(func() {
		repositoryinputs.GlobalNames, repositoryinputs.GlobalSuffixes = names, suffixes
	})
	repositoryinputs.GlobalNames = append(slices.Clone(names), "future-global-input")
	repositoryinputs.GlobalSuffixes = append(slices.Clone(suffixes), ".future-global")
	f := newWriterFixture(t, "failure", "//:fail_test\n")
	got := f.requireRun(t)
	if !slices.Contains(got.GlobalNames, "future-global-input") || !slices.Contains(got.GlobalSuffixes, ".future-global") {
		t.Fatalf("writer omitted shared global rules: %+v", got)
	}
}

func TestFailedInputsWritesNothingForALegWithNoFailure(t *testing.T) {
	f := newWriterFixture(t, "cold", "//:pass_test\n")
	if status, output := f.run(t); status != 0 {
		t.Fatalf("exit %d: %s", status, output)
	}
	if _, err := os.Stat(f.out); !os.IsNotExist(err) {
		t.Fatalf("passing leg wrote evidence: %v", err)
	}
	if _, err := os.Stat(f.calls); !os.IsNotExist(err) {
		t.Fatalf("passing leg queried graph: %v", err)
	}
}

func TestFailedInputsCountsAFlakyTargetAsFailed(t *testing.T) {
	f := newWriterFixture(t, "flaky", "//:flaky_test\n")
	fixtureCopy(t, capturedFile("flaky", "execution-log.binpb.zst"), filepath.Join(f.leg, "ordinary", "execution-log.binpb.zst"))
	got := f.requireRun(t)
	target := requireFailure(t, got, "//:flaky_test", "FLAKY")
	if !got.Complete || !slices.Equal(target.FailedInputKeys, []string{"6b1078504f71446c82182b64936a87aa4194d1c685dcd528c4d0858c97d35d19"}) {
		t.Fatalf("flaky evidence %+v", got)
	}
}

func TestFailedInputsKeepsUnreadableCIClosureIncomplete(t *testing.T) {
	f := newWriterFixture(t, "failure", "//:fail_test\n")
	if err := os.Remove(filepath.Join(f.root, ".github/workflows/ci.yaml")); err != nil {
		t.Fatal(err)
	}
	got := f.requireRun(t)
	requireFailure(t, got, "//:fail_test", "FAILED")
	if got.Complete || !strings.Contains(got.Reason, "CI execution inputs do not read") {
		t.Fatalf("unreadable CI closure: %+v", got)
	}
}

func TestFailedInputsAddsWhatCIExecutesToEveryTarget(t *testing.T) {
	f := newWriterFixture(t, "", "//:a_test\n//:b_test\n")
	fixtureWrite(t, filepath.Join(f.leg, "ordinary", "bep.json"), []byte(strings.Join([]string{
		`{"id":{"started":{}},"started":{"command":"test"}}`,
		`{"id":{"structuredCommandLine":{"commandLineLabel":"canonical"}},"structuredCommandLine":{"commandLineLabel":"canonical"}}`,
		`{"id":{"testSummary":{"label":"//:a_test","configuration":{"id":"c"}}},"testSummary":{"overallStatus":"FAILED"}}`,
		`{"id":{"testSummary":{"label":"//:b_test","configuration":{"id":"c"}}},"testSummary":{"overallStatus":"FAILED"}}`,
		`{"id":{"buildFinished":{}},"lastMessage":true,"finished":{"exitCode":{"name":"TESTS_FAILED","code":3}}}`,
	}, "\n")+"\n"))
	fixtureWrite(t, filepath.Join(f.leg, "ordinary", "status"), []byte("3\n"))
	for path, content := range map[string]string{
		".github/workflows/ci.yaml":    "jobs:\n  test:\n    steps:\n      - uses: ./.github/actions/a\n",
		".github/actions/a/action.yml": "runs:\n  using: composite\n  steps:\n    - run: .github/scripts/s.sh\n      shell: bash\n",
		".github/scripts/s.sh":         "#!/bin/sh\nhere=$(dirname \"$0\")\n. \"$here/t.sh\"\nbazel run //tools/x:y\ncat .github/ci-tools.yaml\n",
		".github/scripts/t.sh":         "#!/bin/sh\n",
		".github/ci-tools.yaml":        "tools: {}\n",
		"a_test.sh":                    "",
		"b_test.sh":                    "",
		"tools/x/BUILD.bazel":          "",
		"tools/x/y.go":                 "",
		"tools/lib/BUILD.bazel":        "",
		"tools/lib/z.go":               "",
	} {
		fixtureWrite(t, filepath.Join(f.root, path), []byte(content))
	}
	writerGraph(t, f,
		`{"type":"RULE","rule":{"name":"//:a_test","ruleClass":"sh_test","location":"/ws/BUILD.bazel:1:1","ruleInput":["//:a_test.sh"]}}`,
		`{"type":"SOURCE_FILE","sourceFile":{"name":"//:a_test.sh"}}`,
		`{"type":"RULE","rule":{"name":"//:b_test","ruleClass":"sh_test","location":"/ws/BUILD.bazel:2:1","ruleInput":["//:b_test.sh"]}}`,
		`{"type":"SOURCE_FILE","sourceFile":{"name":"//:b_test.sh"}}`,
		`{"type":"RULE","rule":{"name":"//:repository_inputs","ruleClass":"filegroup","location":"/ws/BUILD.bazel:3:1","ruleInput":["//:fixture_inputs"],"attribute":[{"name":"tags","stringListValue":["repository-inputs"]}]}}`,
		`{"type":"RULE","rule":{"name":"//:fixture_inputs","ruleClass":"filegroup","location":"/ws/BUILD.bazel:4:1","attribute":[{"name":"tags","stringListValue":["repository-inputs=fixture_repo"]}]}}`,
		`{"type":"RULE","rule":{"name":"//tools/x:y","ruleClass":"go_binary","location":"/ws/tools/x/BUILD.bazel:1:1","ruleInput":["//tools/x:y.go","//tools/lib:lib"]}}`,
		`{"type":"SOURCE_FILE","sourceFile":{"name":"//tools/x:y.go"}}`,
		`{"type":"RULE","rule":{"name":"//tools/lib:lib","ruleClass":"go_library","location":"/ws/tools/lib/BUILD.bazel:1:1","ruleInput":["//tools/lib:z.go"]}}`,
		`{"type":"SOURCE_FILE","sourceFile":{"name":"//tools/lib:z.go"}}`)
	got := f.requireRun(t, "--also=//:repository_inputs")
	if !got.Complete || len(got.Targets) != 2 || len(got.GlobalDirs) != 0 ||
		!slices.Equal(got.GlobalNames, repositoryinputs.GlobalNames) ||
		!slices.Equal(got.GlobalSuffixes, repositoryinputs.GlobalSuffixes) {
		t.Fatalf("CI execution evidence: %+v", got)
	}
	want := map[string][]string{
		"//:a_test": {".github/actions/a/action.yml", ".github/ci-tools.yaml", ".github/scripts/s.sh", ".github/scripts/t.sh", ".github/workflows/ci.yaml", "BUILD.bazel", "a_test.sh", "tools/lib/BUILD.bazel", "tools/lib/z.go", "tools/x/BUILD.bazel", "tools/x/y.go"},
		"//:b_test": {".github/actions/a/action.yml", ".github/ci-tools.yaml", ".github/scripts/s.sh", ".github/scripts/t.sh", ".github/workflows/ci.yaml", "BUILD.bazel", "b_test.sh", "tools/lib/BUILD.bazel", "tools/lib/z.go", "tools/x/BUILD.bazel", "tools/x/y.go"},
	}
	for _, target := range got.Targets {
		expected, ok := want[target.Label]
		if !ok || target.Status != "FAILED" || !slices.Equal(target.Inputs, expected) {
			t.Errorf("%s inputs %q, want %q", target.Label, target.Inputs, expected)
		}
		delete(want, target.Label)
	}
	if len(want) != 0 {
		t.Fatalf("missing targets: %v", want)
	}
	calls, err := os.ReadFile(f.calls)
	wantCalls := "query\n--output=streamed_jsonproto\ndeps(set(\"//:a_test\" \"//:b_test\" \"//:repository_inputs\" \"//tools/x:y\"))\n"
	for _, label := range []string{"//:a_test", "//:b_test", "//tools/x:y"} {
		wantCalls += "query\n--output=streamed_jsonproto\nbuildfiles(deps(set(\"" + label + "\")))\n"
	}
	if err != nil || string(calls) != wantCalls {
		t.Fatalf("carrier and tool queries %q (%v), want %q", calls, err, wantCalls)
	}
}

func TestFailedInputsCommandWritesTheFile(t *testing.T) {
	f := newWriterFixture(t, "failure", "//:fail_test\n")
	status, output := f.run(t, "--startup-flag=--bazelrc=runtime.bazelrc", "--query-flag=--lockfile_mode=error", "--also=//:pass_test")
	if status != 0 || !strings.Contains(output, "1 failed target") {
		t.Fatalf("exit %d, output %s", status, output)
	}
	got := f.read(t)
	target := requireFailure(t, got, "//:fail_test", "FAILED")
	if !got.Complete || !slices.Equal(target.Inputs, []string{".github/workflows/ci.yaml", "BUILD.bazel", "fail_test.sh", "pass_test.sh"}) {
		t.Fatalf("wrong combined inputs: %+v", got)
	}
	calls, err := os.ReadFile(f.calls)
	if err != nil {
		t.Fatal(err)
	}
	wantCalls := "--bazelrc=runtime.bazelrc\nquery\n--lockfile_mode=error\n--output=streamed_jsonproto\ndeps(set(\"//:fail_test\" \"//:pass_test\"))\n"
	if string(calls) != wantCalls {
		t.Fatalf("query arguments %q, want %q", calls, wantCalls)
	}
	pwd, err := os.ReadFile(f.pwd)
	if err != nil || strings.TrimSpace(string(pwd)) != f.root {
		t.Fatalf("query working directory %q (%v), want %q", pwd, err, f.root)
	}
	raw, err := os.ReadFile(f.out)
	if err != nil || !bytes.HasSuffix(raw, []byte("\n")) {
		t.Fatalf("evidence has no final newline: %q (%v)", raw, err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatal(err)
	}
	if _, ok := fields["reason"]; ok {
		t.Fatalf("complete evidence contains reason: %s", raw)
	}
	if len(fields) != 7 {
		t.Fatalf("unexpected evidence fields: %s", raw)
	}
	for _, name := range []string{"version", "complete", "global_names", "global_suffixes", "global_dirs", "packages", "targets"} {
		if _, ok := fields[name]; !ok {
			t.Fatalf("missing %s: %s", name, raw)
		}
	}
	var encodedTargets []map[string]json.RawMessage
	if err := json.Unmarshal(fields["targets"], &encodedTargets); err != nil || len(encodedTargets) != 1 {
		t.Fatalf("invalid targets: %s (%v)", fields["targets"], err)
	}
	if len(encodedTargets[0]) != 3 || encodedTargets[0]["label"] == nil || encodedTargets[0]["status"] == nil || encodedTargets[0]["inputs"] == nil {
		t.Fatalf("unexpected target fields: %s", fields["targets"])
	}
	unknown := f.requireRun(t, "--also=//:absent_steps")
	target = requireFailure(t, unknown, "//:fail_test", "FAILED")
	if unknown.Complete || !strings.Contains(unknown.Reason, "//:absent_steps") || !slices.Contains(target.Inputs, "fail_test.sh") {
		t.Fatalf("missing also label: %+v", unknown)
	}
	calls, err = os.ReadFile(f.calls)
	wantUnknown := "query\n--output=streamed_jsonproto\ndeps(set(\"//:fail_test\" \"//:absent_steps\"))\n"
	if err != nil || !strings.HasSuffix(string(calls), wantUnknown) {
		t.Fatalf("missing-label query %q (%v), want suffix %q", calls, err, wantUnknown)
	}
}

func TestFailedInputsReadsTheOneOrdinaryRunOfTheLeg(t *testing.T) {
	f := newWriterFixture(t, "failure", "//:fail_test\n")
	fixtureCopy(t, capturedFile("cold", "bep.json"), filepath.Join(f.leg, "fresh", "bep.json"))
	got := f.requireRun(t)
	requireFailure(t, got, "//:fail_test", "FAILED")
	if !got.Complete {
		t.Fatalf("ordinary run incomplete: %+v", got)
	}
}

func TestFailedInputsWritesAnIncompleteFileForAMissingPart(t *testing.T) {
	f := newWriterFixture(t, "failure", "//:fail_test\n")
	if err := os.Remove(f.part); err != nil {
		t.Fatal(err)
	}
	got := f.requireRun(t)
	if got.Complete || !strings.Contains(strings.ToLower(got.Reason), "part") {
		t.Fatalf("missing part: %+v", got)
	}
}

func TestFailedInputsReadsEachTestStatus(t *testing.T) {
	f := newWriterFixture(t, "timeout", "//:timeout_test\n")
	got := f.requireRun(t)
	if !got.Complete {
		t.Fatalf("timeout incomplete: %+v", got)
	}
	requireFailure(t, got, "//:timeout_test", "TIMEOUT")
	requireQuery(t, f, `"//:timeout_test"`)
}

func TestFailedInputsWritesUnreadableInputs(t *testing.T) {
	for _, tc := range []struct{ name, text, reason string }{
		{"missing", "", "build events"},
		{"malformed", "{", "build events"},
		{"malformed canonical options", `{"id":{"structuredCommandLine":{}},"structuredCommandLine":{"commandLineLabel":"canonical","sections":[{"sectionLabel":"command options","optionList":{"option":[{"optionName":"deleted_packages","optionValue":12}]}}]}}`, "deleted packages"},
		{"no canonical options", `{"id":{"buildFinished":{}},"lastMessage":true,"finished":{"exitCode":{"name":"SUCCESS"}}}`, "canonical"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newWriterFixture(t, "failure", "//:fail_test\n")
			p := filepath.Join(f.leg, "ordinary", "bep.json")
			if tc.text == "" {
				if err := os.Remove(p); err != nil {
					t.Fatal(err)
				}
			} else {
				fixtureWrite(t, p, []byte(tc.text+"\n"))
			}
			got := f.requireRun(t)
			if got.Complete || !strings.Contains(strings.ToLower(got.Reason), tc.reason) || len(got.Targets) != 0 || len(got.Packages) != 0 {
				t.Fatalf("unreadable BEP: %+v", got)
			}
		})
	}
	t.Run("unreadable workspace", func(t *testing.T) {
		f := newWriterFixture(t, "failure", "//:fail_test\n")
		f.root = filepath.Join(f.root, "missing")
		got := f.requireRun(t)
		if got.Complete || !strings.Contains(strings.ToLower(got.Reason), "workspace") || len(got.Packages) != 0 {
			t.Fatalf("unreadable workspace: %+v", got)
		}
	})
	t.Run("passing run with unreadable workspace", func(t *testing.T) {
		f := newWriterFixture(t, "cold", "//:pass_test\n")
		f.root = filepath.Join(f.root, "missing")
		got := f.requireRun(t)
		if got.Complete || !strings.Contains(strings.ToLower(got.Reason), "workspace") || len(got.Targets) != 0 || len(got.Packages) != 0 {
			t.Fatalf("passing run with unreadable workspace: %+v", got)
		}
	})
}

func TestFailedInputsNamesTheKeyOfEachFailedSpawn(t *testing.T) {
	s, err := bep.ReadFile(capturedFile("flaky", "bep.json"))
	if err != nil {
		t.Fatal(err)
	}
	log, err := execlog.ReadFile(capturedFile("flaky", "execution-log.binpb.zst"))
	if err != nil {
		t.Fatal(err)
	}
	if got := failedInputKeys(s, log, "//:flaky_test"); !slices.Equal(got, []string{"6b1078504f71446c82182b64936a87aa4194d1c685dcd528c4d0858c97d35d19"}) {
		t.Fatalf("failed spawn keys %q", got)
	}
}

func TestFailedInputsLeavesTheKeysEmptyWithoutALog(t *testing.T) {
	s, err := bep.ReadFile(capturedFile("failure", "bep.json"))
	if err != nil {
		t.Fatal(err)
	}
	if got := failedInputKeys(s, nil, "//:fail_test"); len(got) != 0 {
		t.Fatalf("missing log supplied keys %q", got)
	}
}

func capturedStream(t *testing.T, shape string) *bep.Stream {
	t.Helper()
	s, err := bep.ReadFile(capturedFile(shape, "bep.json"))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func capturedQuery(t *testing.T, want ...string) func([]string) (*Graph, error) {
	t.Helper()
	return func(labels []string) (*Graph, error) {
		t.Helper()
		if !slices.Equal(labels, want) {
			t.Errorf("query labels %q, want %q", labels, want)
		}
		return capturedGraph(t), nil
	}
}

func streamOf(t *testing.T, events ...string) *bep.Stream {
	t.Helper()
	s, err := bep.Read(strings.NewReader(strings.Join(events, "\n") + "\n"))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestFailedInputsReadsAShortLabel(t *testing.T) {
	g, err := ReadGraph(strings.NewReader(strings.Join([]string{
		`{"type":"RULE","rule":{"name":"//:fail_test","ruleClass":"sh_test","location":"/ws/BUILD.bazel:1:8","ruleInput":["//:fail_test.sh"]}}`,
		`{"type":"SOURCE_FILE","sourceFile":{"name":"//:fail_test.sh"}}`,
		`{"type":"RULE","rule":{"name":"//a/b:b","ruleClass":"filegroup","location":"/ws/a/b/BUILD.bazel:1:10","ruleInput":["//a/b:main.go"]}}`,
		`{"type":"SOURCE_FILE","sourceFile":{"name":"//a/b:main.go"}}`,
	}, "\n")))
	if err != nil {
		t.Fatal(err)
	}
	got, reason := failedTargets(capturedStream(t, "failure"), []string{"//a/b"}, func([]string) (*Graph, error) { return g, nil })
	if reason != "" || len(got) != 1 || !slices.Equal(got[0].Inputs, []string{"BUILD.bazel", "a/b/BUILD.bazel", "a/b/main.go", "fail_test.sh"}) {
		t.Fatalf("short label: %+v (%s)", got, reason)
	}
}

func TestFailedInputsTellsALegThatDidNotRunEveryTarget(t *testing.T) {
	events := []string{
		`{"id":{"started":{}},"started":{"uuid":"u","command":"test"}}`,
		`{"id":{"targetCompleted":{"label":"//:fail_test","configuration":{"id":"c"}}},"completed":{}}`,
		`{"id":{"buildFinished":{}},"finished":{"exitCode":{"name":"BUILD_FAILURE","code":1}}}`,
	}
	got, reason := failedTargets(streamOf(t, events...), nil, capturedQuery(t, "//:fail_test"))
	if !strings.Contains(reason, "BUILD_FAILURE") || len(got) != 1 || got[0].Status != "FAILED_TO_BUILD" {
		t.Fatalf("build failure: %+v (%s)", got, reason)
	}
	for _, lines := range [][]string{
		events[:2],
		{`{"id":{"testSummary":{"label":"//:pass_test","configuration":{"id":"c"}}},"testSummary":{"overallStatus":"NO_STATUS"}}`, `{"id":{"buildFinished":{}},"finished":{"exitCode":{"name":"TESTS_FAILED","code":3}}}`},
		{`{"id":{"targetCompleted":{"label":"//:pass_test","configuration":{"id":"c"}}},"aborted":{"reason":"NO_BUILD"}}`, `{"id":{"buildFinished":{}},"finished":{"exitCode":{"name":"TESTS_FAILED","code":3}}}`},
		{`{"id":{"buildFinished":{}},"finished":{"exitCode":{"name":"INTERRUPTED","code":8}}}`},
		{`{"id":{"buildFinished":{}},"finished":{"exitCode":{"name":"TESTS_FAILED","code":3}}}`},
	} {
		got, reason := failedTargets(streamOf(t, lines...), nil, capturedQuery(t, "//:fail_test"))
		if reason == "" {
			t.Errorf("unfinished stream: %+v", got)
		}
	}
	skipped, reason := failedTargets(streamOf(t,
		`{"id":{"started":{}},"started":{"command":"test"}}`,
		`{"id":{"targetConfigured":{"label":"//:pass_test"}},"configured":{"targetKind":"sh_test rule","testSize":"MEDIUM"}}`,
		`{"id":{"targetCompleted":{"label":"//:pass_test","configuration":{"id":"c"}}},"aborted":{"reason":"SKIPPED"}}`,
		`{"id":{"buildFinished":{}},"lastMessage":true,"finished":{"overallSuccess":true,"exitCode":{"name":"SUCCESS"}}}`,
	), nil, func(labels []string) (*Graph, error) {
		t.Errorf("skipped test queried %v", labels)
		return nil, errors.New("unexpected query")
	})
	if reason != "" {
		t.Errorf("skipped target incomplete: %+v (%s)", skipped, reason)
	}
}

func TestFailedInputsTellsInputsItCouldNotRead(t *testing.T) {
	got, reason := failedTargets(capturedStream(t, "failure"), nil, func([]string) (*Graph, error) { return nil, errors.New("exit status 7") })
	if !strings.Contains(reason, "exit status 7") || len(got) != 1 || len(got[0].Inputs) != 0 {
		t.Fatalf("failed query: %+v (%s)", got, reason)
	}
	empty, err := ReadGraph(strings.NewReader(""))
	if err != nil {
		t.Fatal(err)
	}
	got, reason = failedTargets(capturedStream(t, "failure"), nil, func([]string) (*Graph, error) { return empty, nil })
	if !strings.Contains(reason, "//:fail_test") {
		t.Fatalf("missing graph target: %+v (%s)", got, reason)
	}
}

func TestFailedInputsRequiresEveryTargetsResult(t *testing.T) {
	for _, tc := range []struct {
		name, reason string
		change       func(*bep.Stream)
	}{
		{"no last event", "last", func(s *bep.Stream) { s.LastMessage = false }},
		{"no start", "BuildStarted", func(s *bep.Stream) { s.Started = nil }},
		{"another command", "query", func(s *bep.Stream) { s.Started.Command = "query" }},
		{"missing completion", "did not complete", func(s *bep.Stream) {
			s.Configured = append(s.Configured, bep.Configured{Label: "//:other_test", TargetKind: "sh_test rule", TestSize: "MEDIUM"})
		}},
		{"missing summary", "no test summary", func(s *bep.Stream) {
			s.Configured = append(s.Configured, bep.Configured{Label: "//:other_test", TargetKind: "sh_test rule", TestSize: "MEDIUM"})
			s.Completed = append(s.Completed, bep.Completed{Label: "//:other_test", Configuration: "other", Success: true})
		}},
		{"attempt without summary", "no test summary", func(s *bep.Stream) {
			s.TestResults = append(s.TestResults, bep.TestResult{ID: bep.ResultID{Label: "//:other_test", Configuration: "other"}, Status: "PASSED"})
		}},
		{"build failure", "failed to build", func(s *bep.Stream) {
			s.Completed = append(s.Completed, bep.Completed{Label: "//:pass_test", Configuration: "other"})
		}},
		{"mismatched exit", "exit code", func(s *bep.Stream) { s.Finished.ExitCode = 1 }},
		{"success with failure", "SUCCESS", func(s *bep.Stream) { s.Finished.ExitName, s.Finished.ExitCode = "SUCCESS", 0 }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := capturedStream(t, "failure")
			tc.change(s)
			got, reason := failedTargets(s, nil, func([]string) (*Graph, error) { return capturedGraph(t), nil })
			if !strings.Contains(reason, tc.reason) {
				t.Fatalf("%+v (%s), want %q", got, reason, tc.reason)
			}
		})
	}
}

func TestFailedInputsKeepsUnrunTestsIncomplete(t *testing.T) {
	for _, status := range []string{"NO_STATUS", "INCOMPLETE", "TOOL_HALTED_BEFORE_TESTING", "unknown"} {
		t.Run(status, func(t *testing.T) {
			s := capturedStream(t, "failure")
			s.TestSummaries = append(s.TestSummaries, bep.TestSummary{Label: "//:pass_test", Configuration: "other", OverallStatus: status})
			got, reason := failedTargets(s, nil, func([]string) (*Graph, error) { return capturedGraph(t), nil })
			if !strings.Contains(reason, status) {
				t.Fatalf("%+v (%s), want %s", got, reason, status)
			}
		})
	}
}

func TestFailedInputsNamesRemoteAndBuildFailures(t *testing.T) {
	for _, status := range []string{"REMOTE_FAILURE", "FAILED_TO_BUILD"} {
		t.Run(status, func(t *testing.T) {
			s := capturedStream(t, "failure")
			s.TestSummaries[0].OverallStatus = status
			if status == "FAILED_TO_BUILD" {
				s.Completed[0].Success = false
			}
			got, reason := failedTargets(s, nil, capturedQuery(t, "//:fail_test"))
			if reason != "" || len(got) != 1 || got[0].Status != status {
				t.Fatalf("%+v (%s)", got, reason)
			}
		})
	}
}

func TestFailedInputsDiscardsFailedQueryOutput(t *testing.T) {
	dump, err := filepath.Abs(queryDump)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, program string }{
		{"fails after valid output", "#!/bin/sh\ncat '" + dump + "'\nexit 7\n"},
		{"partial JSON", "#!/bin/sh\nprintf '{\"rule\":'\n"},
		{"cannot start", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newWriterFixture(t, "failure", "//:fail_test\n")
			if tc.program == "" {
				if err := os.Remove(f.bazel); err != nil {
					t.Fatal(err)
				}
			} else {
				fixtureWrite(t, f.bazel, []byte(tc.program))
				if err := os.Chmod(f.bazel, 0755); err != nil {
					t.Fatal(err)
				}
			}
			got := f.requireRun(t)
			if got.Complete || !strings.Contains(strings.ToLower(got.Reason), "query") || len(got.Targets) != 1 || len(got.Targets[0].Inputs) != 0 {
				t.Fatalf("failed query trusted: %+v", got)
			}
		})
	}
}

func TestFailedInputsRefusesUnmatchedAndIncompleteSpawnKeys(t *testing.T) {
	for _, fault := range []string{"unknown fields", "cut log", "other invocation", "unmatched output", "incomplete input", "missing failed attempt"} {
		t.Run(fault, func(t *testing.T) {
			s := capturedStream(t, "flaky")
			log, err := execlog.ReadFile(capturedFile("flaky", "execution-log.binpb.zst"))
			if err != nil {
				t.Fatal(err)
			}
			spawn := log.TestSpawns("//:flaky_test")[0]
			switch fault {
			case "unknown fields":
				log.Unknown = []string{"Spawn field 999"}
			case "cut log":
				log.Cut = &execlog.Cut{Err: errors.New("cut")}
			case "other invocation":
				log.Invocation.ID = "another"
			case "unmatched output":
				s.TestResults[0].Outputs[0].URI = "file:///different/test.log"
			case "incomplete input":
				log.Invocation.HashFunctionName = "unknown"
			case "missing failed attempt":
				spawn.TargetLabel = "//:unrelated_test"
			}
			if got := failedInputKeys(s, log, "//:flaky_test"); len(got) != 0 {
				t.Fatalf("%s supplied keys %q", fault, got)
			}
		})
	}
}

func TestFailedInputsAddsKeysWithoutChangingTheFailedTargets(t *testing.T) {
	f := newWriterFixture(t, "failure", "//:fail_test\n")
	before := f.requireRun(t)
	fixtureCopy(t, capturedFile("failure", "execution-log.binpb.zst"), filepath.Join(f.leg, "ordinary", "execution-log.binpb.zst"))
	after := f.requireRun(t)
	target := requireFailure(t, after, "//:fail_test", "FAILED")
	if !slices.Equal(target.FailedInputKeys, []string{"869d302189cca94bcc86fdff996cda67892c41be43472481f93599d1946f008c"}) {
		t.Fatalf("keys %+v", target)
	}
	after.Targets[0].FailedInputKeys = nil
	a, _ := json.Marshal(after)
	b, _ := json.Marshal(before)
	if !bytes.Equal(a, b) {
		t.Fatalf("key enrichment changed fields: %s != %s", a, b)
	}
}

func workspaceOf(t *testing.T, files ...string) string {
	t.Helper()
	root := filepath.Join(t.TempDir(), "workspace")
	for _, file := range files {
		fixtureWrite(t, filepath.Join(root, filepath.FromSlash(file)), nil)
	}
	return root
}

func TestFailedInputsListsTheWorkspacesPackages(t *testing.T) {
	root := workspaceOf(t, "BUILD.bazel", "a/BUILD", "a/b/c/BUILD.bazel", "a/del/BUILD.bazel", "d/notes.md", ".git/BUILD", "web/node_modules/p/BUILD")
	events := filepath.Join(root, "events.json")
	fixtureWrite(t, events, []byte(`{"id":{"structuredCommandLine":{"commandLineLabel":"canonical"}},"structuredCommandLine":{"commandLineLabel":"canonical","sections":[{"sectionLabel":"command options","optionList":{"option":[{"combinedForm":"--deleted_packages=a/del,elsewhere","optionName":"deleted_packages","optionValue":"a/del,elsewhere"}]}}]}}`+"\n"))
	metadata, err := readEventMetadata(events)
	if err != nil || metadata.optionsErr != nil || !slices.Equal(metadata.deleted, []string{"a/del", "elsewhere"}) {
		t.Fatalf("metadata %+v: %v", metadata, err)
	}
	got, err := workspacePackages(root, metadata.deleted)
	if err != nil || !slices.Equal(got, []string{"", "a", "a/b/c"}) {
		t.Fatalf("packages %q: %v", got, err)
	}
	metadata, err = readEventMetadata(capturedFile("failure", "bep.json"))
	if err != nil || metadata.optionsErr != nil || len(metadata.deleted) != 0 {
		t.Fatalf("capture deleted packages %+v: %v", metadata, err)
	}
}

func TestFailedInputsPackageBoundaries(t *testing.T) {
	root := workspaceOf(t, "BUILD", "BUILD.bazel", "deleted/BUILD", "deleted/child/BUILD", "linked/source", "ignored/BUILD")
	if err := os.Symlink("source", filepath.Join(root, "linked", "BUILD.bazel")); err != nil {
		t.Fatal(err)
	}
	got, err := workspacePackages(root, []string{"deleted"})
	want := []string{"", "deleted/child", "ignored", "linked"}
	if err != nil || !slices.Equal(got, want) {
		t.Fatalf("packages %q (%v), want %q", got, err, want)
	}
	if err := os.Symlink(root, filepath.Join(root, "cycle")); err != nil {
		t.Fatal(err)
	}
	got, err = workspacePackages(root, []string{"deleted"})
	if err != nil || !slices.Equal(got, want) {
		t.Fatalf("cycle packages %q: %v", got, err)
	}
}

func TestFailedInputsReadsMainRepositoryDeletedPackages(t *testing.T) {
	path := filepath.Join(t.TempDir(), "bep.json")
	fixtureWrite(t, path, []byte(`{"id":{"structuredCommandLine":{}},"structuredCommandLine":{"commandLineLabel":"canonical","sections":[{"sectionLabel":"command options","optionList":{"option":[{"optionName":"deleted_packages","optionValue":"//,@//a,@@//b,@other//c"},{"optionName":"deleted_packages","optionValue":"d"}]}}]}}`+"\n"))
	m, err := readEventMetadata(path)
	if err != nil || m.optionsErr != nil || !slices.Equal(m.deleted, []string{"", "a", "b", "d"}) {
		t.Fatalf("deleted %q (%v; %v)", m.deleted, err, m.optionsErr)
	}
}

func TestFailedInputsReadsSymlinkedWorkspace(t *testing.T) {
	root := workspaceOf(t, "BUILD.bazel")
	link := filepath.Join(filepath.Dir(root), "workspace-link")
	if err := os.Symlink(root, link); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Dir(root), filepath.Join(root, "node_modules")); err != nil {
		t.Fatal(err)
	}
	if got, err := workspacePackages(link, nil); err != nil || !slices.Equal(got, []string{""}) {
		t.Fatalf("packages %q: %v", got, err)
	}
	if err := os.Symlink("missing", filepath.Join(root, "BUILD")); err != nil {
		t.Fatal(err)
	}
	if got, err := workspacePackages(root, nil); err != nil || !slices.Equal(got, []string{""}) {
		t.Fatalf("broken BUILD packages %q: %v", got, err)
	}
}

func TestFailedInputsResolvesEachLinkAndDirectory(t *testing.T) {
	root := workspaceOf(t, "backing/value.txt", "backing/deeper/more.txt")
	for link, dest := range map[string]string{"linked": "backing", "chain.txt": "mid.txt", "mid.txt": "backing/value.txt", "backing/deeper/loop": ".."} {
		if err := os.Symlink(dest, filepath.Join(root, link)); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		input string
		want  []string
	}{
		{"linked/value.txt", []string{"backing/value.txt", "linked", "linked/value.txt"}},
		{"chain.txt", []string{"backing/value.txt", "chain.txt", "mid.txt"}},
		{"backing/deeper", []string{"backing/deeper", "backing/deeper/loop", "backing/deeper/more.txt", "backing/value.txt"}},
	} {
		got, err := resolveInputs(root, []string{tc.input})
		if err != nil || !slices.Equal(got, tc.want) {
			t.Errorf("%s resolved %q (%v), want %q", tc.input, got, err, tc.want)
		}
	}
}

func TestFailedInputsRejectsAbortedPatterns(t *testing.T) {
	raw, err := os.ReadFile(capturedFile("failure", "bep.json"))
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "bep.json")
	fixtureWrite(t, path, append(raw, []byte("\n"+`{"id":{"pattern":{"pattern":["//missing/..."]}},"aborted":{"reason":"LOADING_FAILURE"}}`+"\n")...))
	m, err := readEventMetadata(path)
	if err != nil || m.optionsErr == nil || !strings.Contains(m.optionsErr.Error(), "LOADING_FAILURE") {
		t.Fatalf("aborted pattern: %v; %v", err, m.optionsErr)
	}
}

func TestFailedInputsReconcilesAnnouncedEvents(t *testing.T) {
	f := newWriterFixture(t, "failure", "//:fail_test\n")
	path := filepath.Join(f.leg, "ordinary", "bep.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	changed := false
	for i, line := range lines {
		if strings.Contains(line, `"id":{"pattern"`) {
			lines[i] = strings.Replace(line, `"children":[`, `"children":[{"targetConfigured":{"label":"//:unreported_test"}},`, 1)
			changed = lines[i] != line
		}
	}
	if !changed {
		t.Fatal("capture has no pattern children")
	}
	replacement := strings.Join(lines, "\n") + "\n"
	fixtureWrite(t, path, []byte(replacement))
	got := f.requireRun(t)
	if got.Complete || !strings.Contains(got.Reason, "//:unreported_test") || len(got.Targets) != 1 {
		t.Fatalf("unposted event: %+v", got)
	}
	shapes, err := filepath.Glob(filepath.Join(capturedFile(), "*", "bep.json"))
	nested, nerr := filepath.Glob(filepath.Join(capturedFile(), "*", "*", "bep.json"))
	shapes = append(shapes, nested...)
	if err != nil || nerr != nil || len(shapes) < 13 {
		t.Fatalf("recorded streams %v (%v, %v), want every shape", shapes, err, nerr)
	}
	for _, shape := range shapes {
		if metadata, err := readEventMetadata(shape); err != nil || len(metadata.unposted) != 0 {
			t.Errorf("%s: unposted events %v (%v)", shape, metadata.unposted, err)
		}
	}
}

func TestFailedInputsRetainsFailuresWithUnreadableCanonicalOptions(t *testing.T) {
	t.Run("missing canonical", func(t *testing.T) {
		f := newWriterFixture(t, "failure", "//:fail_test\n")
		path := filepath.Join(f.leg, "ordinary", "bep.json")
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var kept []string
		removed := 0
		for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
			var event struct {
				Line *struct {
					Label string `json:"commandLineLabel"`
				} `json:"structuredCommandLine"`
			}
			if err := json.Unmarshal([]byte(line), &event); err != nil {
				t.Fatal(err)
			}
			if event.Line != nil && event.Line.Label == "canonical" {
				removed++
				continue
			}
			kept = append(kept, line)
		}
		if removed != 1 {
			t.Fatalf("capture has %d canonical events", removed)
		}
		fixtureWrite(t, path, []byte(strings.Join(kept, "\n")+"\n"))
		got := f.requireRun(t)
		if got.Complete || !strings.Contains(got.Reason, "no canonical command line") || len(got.Targets) != 1 || got.Targets[0].Label != "//:fail_test" || !slices.Equal(got.Targets[0].Inputs, []string{".github/workflows/ci.yaml", "BUILD.bazel", "fail_test.sh"}) {
			t.Fatalf("missing canonical: %+v", got)
		}
	})
	for _, tc := range []struct{ name, added, reason string }{
		{"duplicate canonical", `{"id":{},"structuredCommandLine":{"commandLineLabel":"canonical","sections":[]}}`, "second canonical command line"},
		{"malformed options", `{"id":{},"structuredCommandLine":{"commandLineLabel":"canonical","sections":[{"sectionLabel":"command options","optionList":{"option":[{"optionName":"deleted_packages","optionValue":12}]}}]}}`, "cannot unmarshal"},
		{"aborted pattern", `{"id":{"pattern":{}},"aborted":{"reason":"LOADING_FAILURE"}}`, "LOADING_FAILURE"},
		{"unreadable stream", `{`, "event"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newWriterFixture(t, "failure", "//:fail_test\n")
			path := filepath.Join(f.leg, "ordinary", "bep.json")
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
			inserted := false
			for i, line := range lines {
				var event struct {
					LastMessage bool `json:"lastMessage"`
				}
				if err := json.Unmarshal([]byte(line), &event); err != nil {
					t.Fatal(err)
				}
				if event.LastMessage {
					lines = slices.Insert(lines, i, tc.added)
					inserted = true
					break
				}
			}
			if !inserted {
				t.Fatal("capture has no last event")
			}
			fixtureWrite(t, path, []byte(strings.Join(lines, "\n")+"\n"))
			got := f.requireRun(t)
			if got.Complete || !strings.Contains(got.Reason, tc.reason) {
				t.Fatalf("bad options: %+v", got)
			}
			if tc.name != "unreadable stream" && (len(got.Targets) != 1 || got.Targets[0].Label != "//:fail_test" || !slices.Equal(got.Targets[0].Inputs, []string{".github/workflows/ci.yaml", "BUILD.bazel", "fail_test.sh"})) {
				t.Fatalf("lost known failure or its inputs: %+v", got)
			}
			if tc.name == "unreadable stream" && len(got.Targets) != 0 {
				t.Fatalf("unreadable stream supplied targets: %+v", got)
			}
		})
	}
}

func TestFailedInputsQuotesQueryLabels(t *testing.T) {
	for _, tc := range []struct{ label, expression string }{
		{`//pkg:quote"test`, `deps(set('//pkg:quote"test'))`},
		{`//pkg:quote'test`, `deps(set("//pkg:quote'test"))`},
		{`//pkg:quote'"test`, ""},
	} {
		t.Run(tc.label, func(t *testing.T) {
			f := newWriterFixture(t, "failure", "//:fail_test\n")
			fixtureWrite(t, f.bazel, []byte("#!/bin/sh\nprintf '%s\\n' \"$@\" > '"+f.calls+"'\n"))
			if err := os.Chmod(f.bazel, 0755); err != nil {
				t.Fatal(err)
			}
			var stderr bytes.Buffer
			_, err := queryGraph(t.Context(), f.bazel, nil, nil, f.root, []string{tc.label}, &stderr)
			if tc.expression == "" {
				if err == nil {
					t.Fatal("label holding both quotes accepted")
				}
				if _, err := os.Stat(f.calls); !os.IsNotExist(err) {
					t.Fatalf("refused query ran: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			raw, err := os.ReadFile(f.calls)
			if err != nil {
				t.Fatal(err)
			}
			if string(raw) != "query\n--output=streamed_jsonproto\n"+tc.expression+"\n" {
				t.Fatalf("arguments %q", raw)
			}
		})
	}
}

func TestFailedInputsResolvesSymlinkedInputs(t *testing.T) {
	for _, tc := range []struct {
		name, dest string
		complete   bool
	}{
		{"inside", "backing/value.txt", true},
		{"outside", "../outside.txt", false},
		{"absolute", "/etc/hostname", false},
		{"dangling", "backing/missing.txt", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newWriterFixture(t, "symlink", "//:symlink_test\n")
			fixtureWrite(t, filepath.Join(f.root, "backing/value.txt"), nil)
			fixtureWrite(t, filepath.Join(filepath.Dir(f.root), "outside.txt"), nil)
			if err := os.Symlink(tc.dest, filepath.Join(f.root, "alias.txt")); err != nil {
				t.Fatal(err)
			}
			dump, err := filepath.Abs(capturedFile("symlink", "deps.streamed_jsonproto"))
			if err != nil {
				t.Fatal(err)
			}
			fixtureWrite(t, f.bazel, []byte("#!/bin/sh\nprintf '%s\\n' \"$@\" >> '"+f.calls+"'\ncat '"+dump+"'\n"))
			if err := os.Chmod(f.bazel, 0755); err != nil {
				t.Fatal(err)
			}
			got := f.requireRun(t)
			requireQuery(t, f, `"//:symlink_test"`)
			target := requireFailure(t, got, "//:symlink_test", "FAILED")
			if got.Complete != tc.complete {
				t.Fatalf("symlink: %+v", got)
			}
			if tc.complete && !slices.Equal(target.Inputs, []string{".github/workflows/ci.yaml", "BUILD.bazel", "alias.txt", "backing/value.txt"}) {
				t.Fatalf("symlink inputs: %+v", got)
			}
			if !tc.complete && !strings.Contains(got.Reason, "alias.txt") {
				t.Fatalf("symlink reason: %+v", got)
			}
		})
	}
}

func TestFailedInputsResolvesADirectoryForEachTarget(t *testing.T) {
	f := newWriterFixture(t, "", "//:a_test\n//:b_test\n")
	fixtureWrite(t, filepath.Join(f.root, "backing/value.txt"), nil)
	for _, name := range []string{"dir-a", "dir-b"} {
		if err := os.Symlink("backing", filepath.Join(f.root, name)); err != nil {
			t.Fatal(err)
		}
	}
	first, err := os.ReadFile(capturedFile("symlink-dirs", "a", "bep.json"))
	if err != nil {
		t.Fatal(err)
	}
	second, err := os.ReadFile(capturedFile("symlink-dirs", "b", "bep.json"))
	if err != nil {
		t.Fatal(err)
	}
	var targetEvents []string
	for _, line := range strings.Split(strings.TrimSpace(string(second)), "\n") {
		var event struct {
			ID map[string]json.RawMessage `json:"id"`
		}
		if err := json.Unmarshal([]byte(line), &event); err != nil {
			t.Fatal(err)
		}
		for _, kind := range []string{"targetConfigured", "targetCompleted", "testResult", "testSummary"} {
			if _, ok := event.ID[kind]; ok {
				targetEvents = append(targetEvents, line)
				break
			}
		}
	}
	if len(targetEvents) != 4 {
		t.Fatalf("second capture has %d target events", len(targetEvents))
	}
	lines := strings.Split(strings.TrimSpace(string(first)), "\n")
	foundPattern := false
	for i, line := range lines {
		if strings.Contains(line, `"id":{"pattern"`) {
			lines[i] = strings.Replace(line, `"children":[`, `"children":[{"targetConfigured":{"label":"//:b_test"}},`, 1)
			foundPattern = lines[i] != line
		}
	}
	if !foundPattern {
		t.Fatal("first capture has no pattern children")
	}
	last := lines[len(lines)-1]
	lines = append(append(lines[:len(lines)-1], targetEvents...), last)
	fixtureWrite(t, filepath.Join(f.leg, "ordinary", "bep.json"), []byte(strings.Join(lines, "\n")+"\n"))
	fixtureWrite(t, filepath.Join(f.leg, "ordinary", "status"), []byte("3\n"))
	dump, err := filepath.Abs(capturedFile("symlink-dirs", "deps.streamed_jsonproto"))
	if err != nil {
		t.Fatal(err)
	}
	fixtureWrite(t, f.bazel, []byte("#!/bin/sh\ncat '"+dump+"'\n"))
	if err := os.Chmod(f.bazel, 0755); err != nil {
		t.Fatal(err)
	}
	got := f.requireRun(t)
	want := map[string][]string{"//:a_test": {".github/workflows/ci.yaml", "BUILD.bazel", "backing/value.txt", "dir-a"}, "//:b_test": {".github/workflows/ci.yaml", "BUILD.bazel", "backing/value.txt", "dir-b"}}
	if !got.Complete || len(got.Targets) != 2 {
		t.Fatalf("directory targets: %+v", got)
	}
	for _, target := range got.Targets {
		if target.Status != "FAILED" || !slices.Equal(target.Inputs, want[target.Label]) {
			t.Errorf("%s inputs %q, want %q", target.Label, target.Inputs, want[target.Label])
		}
		delete(want, target.Label)
	}
	if len(want) != 0 {
		t.Fatalf("missing directory targets: %v", want)
	}
}
