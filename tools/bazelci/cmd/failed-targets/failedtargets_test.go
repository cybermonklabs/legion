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

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/legion/tools/bazelci/bep"
	"github.com/sjawhar/legion/tools/bazelci/repositoryinputs"
)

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
	for _, file := range []string{"BUILD.bazel", "defs.bzl", "fail_test.sh", "flaky_test.sh", "pass_test.sh", "timeout_test.sh", "variant.bzl"} {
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
	loads, err := filepath.Abs(buildFilesDump)
	if err != nil {
		t.Fatal(err)
	}
	f.standIn(t, dump, loads)
	return f
}

// standIn makes f.bazel a stand-in Bazel that logs its directory to f.pwd and its arguments, one a
// line, to f.calls, and answers `buildfiles(...)` with the file loads and every other query with
// the file deps.
func (f writerFixture) standIn(t *testing.T, deps, loads string) {
	t.Helper()
	fixtureWrite(t, f.bazel, []byte("#!/bin/sh\npwd > '"+f.pwd+"'\nprintf '%s\\n' \"$@\" >> '"+f.calls+"'\ncase \"$*\" in\n*buildfiles\\(*) cat '"+loads+"';;\n*) cat '"+deps+"';;\nesac\n"))
	if err := os.Chmod(f.bazel, 0755); err != nil {
		t.Fatal(err)
	}
}

// rootBuildFile is the answer of `buildfiles(...)` in a workspace of one package that loads no
// Starlark file of its own: its BUILD file. The symlink captures were made in such workspaces,
// which the repository does not keep, so their stand-ins answer with it.
func (f writerFixture) rootBuildFile(t *testing.T) string {
	t.Helper()
	p := filepath.Join(filepath.Dir(f.bazel), "root-build-file.json")
	fixtureWrite(t, p, []byte(`{"type":"SOURCE_FILE","sourceFile":{"name":"//:BUILD.bazel"}}`+"\n"))
	return p
}

func (f writerFixture) run(t *testing.T, extra ...string) (int, string) {
	t.Helper()
	args := []string{"failed-targets", "--leg", f.leg, "--part", f.part, "--out", f.out, "--workspace", f.root, "--bazel", f.bazel}
	args = append(args, extra...)
	var stdout, stderr bytes.Buffer
	status := execute(t.Context(), args, &stdout, &stderr)
	return status, stdout.String() + stderr.String()
}

func (f writerFixture) read(t *testing.T) cievidence.FailedTargetsFile {
	t.Helper()
	data, err := os.ReadFile(f.out)
	if err != nil {
		t.Fatal(err)
	}
	var got cievidence.FailedTargetsFile
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&got); err != nil {
		t.Fatalf("%s: %v", data, err)
	}
	return got
}

func (f writerFixture) requireRun(t *testing.T, extra ...string) cievidence.FailedTargetsFile {
	t.Helper()
	if status, output := f.run(t, extra...); status != 0 {
		t.Fatalf("exit %d: %s", status, output)
	}
	return f.read(t)
}

func requireFailure(t *testing.T, got cievidence.FailedTargetsFile, label, status string) cievidence.FailedTarget {
	t.Helper()
	if len(got.Targets) != 1 || got.Targets[0].Label != label || got.Targets[0].Status != status {
		t.Fatalf("targets %+v, want %s %s", got.Targets, label, status)
	}
	return got.Targets[0]
}

// requireQuery holds that the writer asked for the graph of the one failed target and then for
// the files its packages load.
func requireQuery(t *testing.T, f writerFixture, label string) {
	t.Helper()
	calls, err := os.ReadFile(f.calls)
	want := "query\n--output=streamed_jsonproto\ndeps(set(\"" + label + "\"))\n" +
		"query\n--output=streamed_jsonproto\nbuildfiles(deps(set(\"" + label + "\")))\n"
	if err != nil || string(calls) != want {
		t.Fatalf("query %q (%v), want %q", calls, err, want)
	}
}

func TestFailedInputsWritesTheCapturedFailedTest(t *testing.T) {
	f := newWriterFixture(t, "failure", "//:fail_test\n")
	got := f.requireRun(t)
	target := requireFailure(t, got, "//:fail_test", "FAILED")
	if got.Version != 1 || !got.Complete || !slices.Equal(target.Inputs, []string{".github/workflows/ci.yaml", "BUILD.bazel", "defs.bzl", "fail_test.sh", "variant.bzl"}) ||
		len(got.GlobalDirs) != 0 || !slices.Equal(got.Packages, []string{""}) ||
		!slices.Equal(got.GlobalNames, []string{"MODULE.bazel", "MODULE.bazel.lock", "REPO.bazel", "WORKSPACE", "WORKSPACE.bazel", "WORKSPACE.bzlmod", ".bazelversion", ".bazelrc", ".bazelignore", "go.work", "go.work.sum", "go.mod", "go.sum"}) ||
		got.GlobalSuffixes == nil || len(got.GlobalSuffixes) != 0 {
		t.Fatalf("written %+v", got)
	}
	requireQuery(t, f, "//:fail_test")
}

// The Starlark files MODULE.bazel loads make the external repositories, and no package's
// `buildfiles(...)` names them, so each is an input of every failed target.
func TestFailedInputsReadsMODULEBazelsStarlarkForEveryTarget(t *testing.T) {
	f := newWriterFixture(t, "failure", "//:fail_test\n")
	fixtureWrite(t, filepath.Join(f.root, "MODULE.bazel"), []byte("module(name = \"fixture\")\nr = use_repo_rule(\"//bazel:rule.bzl\", \"r\")\n"))
	fixtureWrite(t, filepath.Join(f.root, "bazel/rule.bzl"), []byte("load(\":shared.bzl\", \"x\")\n"))
	fixtureWrite(t, filepath.Join(f.root, "bazel/shared.bzl"), nil)
	got := f.requireRun(t)
	target := requireFailure(t, got, "//:fail_test", "FAILED")
	if !got.Complete || !slices.Contains(target.Inputs, "bazel/rule.bzl") || !slices.Contains(target.Inputs, "bazel/shared.bzl") {
		t.Fatalf("MODULE.bazel's Starlark: %+v", got)
	}
}

func TestFailedInputsUsesTheSharedGlobalRules(t *testing.T) {
	names := repositoryinputs.GlobalNames
	t.Cleanup(func() {
		repositoryinputs.GlobalNames = names
	})
	repositoryinputs.GlobalNames = append(slices.Clone(names), "future-global-input")
	f := newWriterFixture(t, "failure", "//:fail_test\n")
	got := f.requireRun(t)
	if !slices.Contains(got.GlobalNames, "future-global-input") {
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
	got := f.requireRun(t)
	requireFailure(t, got, "//:flaky_test", "FLAKY")
	if !got.Complete {
		t.Fatalf("flaky evidence %+v", got)
	}
}

// An input that does not read could be the one a member's change reaches, so a target whose
// inputs are not whole would name a member alone where the reader should see several: the file
// holds no target its inputs do not cover whole. CI's own closure reaches every target, so none is
// left, and the reader names no cause.
func TestFailedInputsKeepsUnreadableCIClosureIncomplete(t *testing.T) {
	f := newWriterFixture(t, "failure", "//:fail_test\n")
	if err := os.Remove(filepath.Join(f.root, ".github/workflows/ci.yaml")); err != nil {
		t.Fatal(err)
	}
	got := f.requireRun(t)
	if got.Complete || !strings.Contains(got.Reason, "CI execution inputs do not read") || len(got.Targets) != 0 {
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
		!slices.Equal(got.GlobalNames, repositoryinputs.GlobalNames) || len(got.GlobalSuffixes) != 0 {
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
	if !got.Complete || !slices.Equal(target.Inputs, []string{".github/workflows/ci.yaml", "BUILD.bazel", "defs.bzl", "fail_test.sh", "pass_test.sh", "variant.bzl"}) {
		t.Fatalf("wrong combined inputs: %+v", got)
	}
	calls, err := os.ReadFile(f.calls)
	if err != nil {
		t.Fatal(err)
	}
	wantCalls := "--bazelrc=runtime.bazelrc\nquery\n--lockfile_mode=error\n--output=streamed_jsonproto\ndeps(set(\"//:fail_test\" \"//:pass_test\"))\n"
	for _, label := range []string{"//:fail_test", "//:pass_test"} {
		wantCalls += "--bazelrc=runtime.bazelrc\nquery\n--lockfile_mode=error\n--output=streamed_jsonproto\nbuildfiles(deps(set(\"" + label + "\")))\n"
	}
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
	if unknown.Complete || !strings.Contains(unknown.Reason, "//:absent_steps") || len(unknown.Targets) != 0 {
		t.Fatalf("missing also label: %+v", unknown)
	}
	calls, err = os.ReadFile(f.calls)
	wantUnknown := "query\n--output=streamed_jsonproto\ndeps(set(\"//:fail_test\" \"//:absent_steps\"))\n" +
		"query\n--output=streamed_jsonproto\nbuildfiles(deps(set(\"//:fail_test\")))\n"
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
	requireQuery(t, f, "//:timeout_test")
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
