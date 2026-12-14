package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func TestRunRefusesWrongHeadRunAndAttempt(t *testing.T) {
	p := &shardPlan{Head: testHead, Event: "pull_request", RunID: "42", Attempt: "1"}
	if err := p.checkIdentity(testHead, "42", "1"); err != nil {
		t.Fatalf("same-attempt plan refused: %v", err)
	}
	if err := p.checkIdentity(testHead, "42", "2"); err != nil {
		t.Fatalf("failed-only rerun attempt 2 consuming attempt 1 plan refused: %v", err)
	}
	for _, identity := range [][3]string{
		{testBase, "42", "1"},
		{testHead, "41", "1"},
		{testHead, "", ""},
		{testHead, "42", ""},
		{testHead, "42", "0"},
		{testHead, "42", "01"},
		{testHead, "42", "abc"},
	} {
		if err := p.checkIdentity(identity[0], identity[1], identity[2]); err == nil {
			t.Fatalf("wrong plan identity passed: %v", identity)
		}
	}
	future := &shardPlan{Head: testHead, Event: "pull_request", RunID: "42", Attempt: "2"}
	if err := future.checkIdentity(testHead, "42", "1"); err == nil {
		t.Fatal("attempt 1 consumed plan produced at attempt 2")
	}
	for _, badAttempt := range []string{"", "0", "01", "-1", "x"} {
		bad := &shardPlan{Head: testHead, Event: "pull_request", RunID: "42", Attempt: badAttempt}
		if err := bad.checkIdentity(testHead, "42", "2"); err == nil {
			t.Fatalf("invalid plan producer attempt %q passed", badAttempt)
		}
	}
	localWithCI := &shardPlan{Head: testHead, Event: "", RunID: "42", Attempt: "1"}
	if err := localWithCI.checkIdentity(testHead, "", ""); err == nil {
		t.Fatal("local plan carrying CI run identity passed")
	}
}

func TestRunFailedOnlyRerunRecordsActualAttemptAndProvenance(t *testing.T) {
	t.Setenv("GITHUB_RUN_ID", "42")
	t.Setenv("GITHUB_RUN_ATTEMPT", "1")
	p, _ := planFixture(t, "pull_request")
	root := t.TempDir()
	planPath := filepath.Join(root, "plan", "configured-plan.json")
	if err := writePlan(planPath, p); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(root, "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	gitStub := "#!/bin/sh\n[ \"$1\" = -C ] && [ \"$3\" = rev-parse ] || exit 2\nprintf '%s\\n' \"" + testHead + "\"\n"
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(gitStub), 0o755); err != nil {
		t.Fatal(err)
	}
	bazelStub := `#!/bin/sh
bep=""
for arg in "$@"; do
  case "$arg" in
    --build_event_json_file=*) bep=${arg#--build_event_json_file=} ;;
  esac
done
[ -n "$bep" ] || exit 2
printf '{"id":{"started":{}},"started":{"command":"test"}}\n{"id":{"buildFinished":{}},"finished":{"exitCode":{"code":0}}}\n{"id":{"last":{}},"lastMessage":true}\n' > "$bep"
`
	bazelPath := filepath.Join(bin, "bazel")
	if err := os.WriteFile(bazelPath, []byte(bazelStub), 0o755); err != nil {
		t.Fatal(err)
	}
	reader := nativeReaderFixture(t, "PASS", true)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	// Failed-only rerun: changes passed at attempt 1, failed caller retries at attempt 2.
	t.Setenv("GITHUB_RUN_ATTEMPT", "2")
	var listOut, listErr bytes.Buffer
	if code := runList([]string{"--plan", planPath, "--workflow", ".github/workflows/work.yaml", "--source", "caller/unit", "--leg", "1", "--root", root}, &listOut, &listErr); code != 0 {
		t.Fatalf("attempt 2 list exited %d: %s", code, listErr.String())
	}
	var listed struct {
		Entry          string   `json:"entry"`
		Selected       bool     `json:"selected"`
		Labels         []string `json:"labels"`
		Selection      string   `json:"selection"`
		Workflow       string   `json:"workflow"`
		PlanRunAttempt string   `json:"plan_run_attempt"`
	}
	if err := json.Unmarshal(listOut.Bytes(), &listed); err != nil {
		t.Fatalf("decode list output: %v", err)
	}
	if !listed.Selected || listed.Selection == "" || listed.PlanRunAttempt != "1" || listed.Workflow != ".github/workflows/work.yaml" {
		t.Fatalf("unexpected retry list output: %+v", listed)
	}

	keepDir := filepath.Join(root, "evidence")
	var runOut, runErr bytes.Buffer
	if code := runRun([]string{
		"--plan", planPath, "--workflow", ".github/workflows/work.yaml", "--source", "caller/unit", "--leg", "1",
		"--root", root, "--selection", listed.Selection, "--keep", keepDir, "--bazel", bazelPath, "--verdict-reader", reader,
	}, &runOut, &runErr); code != 0 {
		t.Fatalf("attempt 2 run exited %d: %s", code, runErr.String())
	}
	rawIdentity, err := os.ReadFile(filepath.Join(keepDir, "invocation.json"))
	if err != nil {
		t.Fatal(err)
	}
	var got invocationIdentity
	if err := json.Unmarshal(rawIdentity, &got); err != nil {
		t.Fatal(err)
	}
	want := invocationIdentity{
		Head:           testHead,
		RunID:          "42",
		PlanRunAttempt: "1",
		Attempt:        "2",
		PlanSHA256:     listed.Selection,
		Workflow:       ".github/workflows/work.yaml",
		Entry:          "example-1",
		Configuration:  "example",
	}
	if got != want {
		t.Fatalf("invocation.json = %+v, want %+v", got, want)
	}

	// Negative controls: missing workflow, wrong workflow, tampered selection, wrong run, future plan.
	for _, tc := range []struct {
		name  string
		runID string
		att   string
		args  []string
	}{
		{"missing workflow", "42", "2", []string{"--plan", planPath, "--source", "caller/unit", "--leg", "1", "--root", root}},
		{"wrong workflow", "42", "2", []string{"--plan", planPath, "--workflow", ".github/workflows/other.yaml", "--source", "caller/unit", "--leg", "1", "--root", root}},
		{"tampered selection", "42", "2", []string{"--plan", planPath, "--workflow", ".github/workflows/work.yaml", "--source", "caller/unit", "--leg", "1", "--root", root, "--selection", strings.Repeat("0", 64)}},
		{"wrong run", "99", "2", []string{"--plan", planPath, "--workflow", ".github/workflows/work.yaml", "--source", "caller/unit", "--leg", "1", "--root", root}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("GITHUB_RUN_ID", tc.runID)
			t.Setenv("GITHUB_RUN_ATTEMPT", tc.att)
			var out, errBuf bytes.Buffer
			if code := runList(tc.args, &out, &errBuf); code == 0 {
				t.Fatalf("%s: list unexpectedly passed: %s", tc.name, out.String())
			}
			runArgs := append(slices.Clone(tc.args), "--keep", filepath.Join(root, "bad-"+strings.ReplaceAll(tc.name, " ", "-")), "--bazel", bazelPath, "--verdict-reader", reader)
			if code := runRun(runArgs, &out, &errBuf); code != statusIncomplete {
				t.Fatalf("%s: run exited %d, want %d", tc.name, code, statusIncomplete)
			}
		})
	}
}

func TestRunLocalTakesALocalPlanAndNoDiskCache(t *testing.T) {
	t.Setenv("ACTIONS_ID_TOKEN_REQUEST_TOKEN", "not-for-bazel")
	t.Setenv("ACTIONS_ID_TOKEN_REQUEST_URL", "https://oidc.invalid/token")
	p := &shardPlan{Head: testHead, Comparison: &comparison{Kind: "none"}, RegistryMode: "head"}
	env := commandEnvironment(p)
	if !slices.Contains(env, "CI_COMPARISON_KIND=none") {
		t.Fatal("local no-base fact is missing")
	}
	for _, value := range env {
		if strings.HasPrefix(value, "CI_BASE_SHA=") || strings.HasPrefix(value, "ACTIONS_ID_TOKEN_REQUEST_") {
			t.Fatal("native Bazel client inherited a base or OIDC request credential")
		}
	}
	args := groupCommand(group{Command: "build", Flags: []string{"--config=race"}}, "/workspace", "/plan/labels.txt", "/evidence")
	if !slices.Contains(args, "--nobuild_event_json_file_path_conversion") {
		t.Fatal("remote-cache test logs lost their local file paths")
	}
	for _, arg := range args {
		if strings.Contains(arg, "--cache=") || strings.Contains(arg, "bundle") || strings.Contains(arg, "uploader") {
			t.Fatalf("legacy cache payload in native command: %s", arg)
		}
	}
	if !reflect.DeepEqual(args[:3], []string{"build", "--config=ci", "--config=race"}) {
		t.Fatalf("native command changed: %v", args)
	}
}

func nativeReaderFixture(t *testing.T, outcome string, complete bool) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "native-reader")
	report, _ := json.Marshal(map[string]any{"outcome": outcome, "complete": complete})
	if err := os.WriteFile(path, []byte("#!/bin/sh\nprintf '%s\\n' '"+string(report)+"'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestRunSelectedWithoutTerminalResultIsIncomplete(t *testing.T) {
	dir := t.TempDir()
	reader := nativeReaderFixture(t, "INCOMPLETE", false)
	code, err := nativeResult(reader, group{Command: "test", Labels: []string{"//p:test"}}, filepath.Join(dir, "absent-bep.json"), filepath.Join(dir, "labels.txt"), dir)
	if err != nil {
		t.Fatal(err)
	}
	if code != statusIncomplete {
		t.Fatalf("missing selected terminal result gave %d", code)
	}
}

func TestRunRanksAFailureAboveAnIncompleteTargetAboveAPass(t *testing.T) {
	dir := t.TempDir()
	reader := nativeReaderFixture(t, "FAIL", false)
	code, err := nativeResult(reader, group{Command: "test"}, filepath.Join(dir, "truncated.json"), filepath.Join(dir, "labels.txt"), dir)
	if err != nil {
		t.Fatal(err)
	}
	if code != 1 {
		t.Fatalf("confirmed native failure was hidden by missing evidence: %d", code)
	}
}

func TestRunLocalReadsIncompleteMarkers(t *testing.T) {
	dir := t.TempDir()
	reader := nativeReaderFixture(t, "PASS", true)
	path := filepath.Join(dir, "bep.json")
	event := map[string]any{"id": map[string]any{"testResult": map[string]any{"label": "//p:test", "configuration": map[string]any{"id": "native"}, "run": 1, "shard": 1, "attempt": 1}},
		"testResult": map[string]any{"status": "PASSED", "testActionOutput": []any{map[string]any{"name": annotationsOutput, "contents": []byte("INCOMPLETE: no declared base\n")}}}}
	raw, err := json.Marshal(event)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append(raw, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
	code, err := nativeResult(reader, group{Command: "test"}, path, filepath.Join(dir, "labels.txt"), dir)
	if err != nil {
		t.Fatal(err)
	}
	if code != statusIncomplete {
		t.Fatalf("incomplete annotation passed: %d", code)
	}
}

func TestSharePreservesOriginalContiguousLegs(t *testing.T) {
	labels := []string{"a", "b", "c", "d", "e"}
	want := [][]string{{"a", "b"}, {"c", "d"}, {"e"}}
	for leg := 1; leg <= 3; leg++ {
		if !reflect.DeepEqual(share(labels, 3, leg), want[leg-1]) {
			t.Fatalf("leg %d lost its source share", leg)
		}
	}
	if len(share(labels[:1], 3, 2)) != 0 {
		t.Fatal("unused literal leg acquired another leg's work")
	}
}

func TestRunBuildOnlyFilegroupKeepsTheSelectedTests(t *testing.T) {
	t.Setenv("GITHUB_RUN_ID", "42")
	t.Setenv("GITHUB_RUN_ATTEMPT", "1")
	p, _ := planFixture(t, "pull_request")
	for i := range p.Entries {
		p.Entries[i].Groups[0].StartupFlags = []string{"--host_jvm_args=-Xmx1g"}
	}
	root := t.TempDir()
	planPath := filepath.Join(root, "plan", "configured-plan.json")
	if err := writePlan(planPath, p); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(root, "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte("#!/bin/sh\nprintf '%s\\n' '"+testHead+"'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	bazel := filepath.Join(bin, "bazel")
	if err := os.WriteFile(bazel, []byte(`#!/bin/sh
if [ "$1" != --host_jvm_args=-Xmx1g ]; then
  echo "the unit's startup options are not first: $*" >&2
  exit 2
fi
if [ "$2" = query ]; then
  printf '{"type":"RULE","rule":{"name":"//p:compile"}}\n'
  exit 0
fi
for arg in "$@"; do
  case "$arg" in
    --target_pattern_file=*) cp "${arg#*=}" "$CAPTURE/actual-targets.txt" ;;
    --build_event_json_file=*) bep=${arg#*=} ;;
  esac
done
printf '{"id":{"started":{}},"started":{"command":"test"}}\n{"id":{"buildFinished":{}},"finished":{"exitCode":{"code":0}}}\n{"id":{"last":{}},"lastMessage":true}\n' > "$bep"
exit "${BAZEL_EXIT:-0}"
`), 0o755); err != nil {
		t.Fatal(err)
	}
	reader := filepath.Join(bin, "reader")
	if err := os.WriteFile(reader, []byte(`#!/bin/sh
[ "$1" = verdict ] && [ "$2" = --command ] && [ "$3" = test ] && [ "$4" = --requested ] || exit 2
cp "$5" "$CAPTURE/judged-targets.txt"
printf '{"outcome":"%s","complete":true}\n' "${NATIVE_OUTCOME:-PASS}"
`), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("CAPTURE", root)
	args := []string{"--plan", planPath, "--workflow", ".github/workflows/work.yaml", "--source", "caller/unit",
		"--root", root, "--keep", filepath.Join(root, "evidence"), "--bazel", bazel,
		"--verdict-reader", reader, "--build-only-target", "//p:compile"}
	var out, diagnostics bytes.Buffer
	if code := runRun(args, &out, &diagnostics); code != 0 {
		t.Fatalf("build companion exited %d: %s", code, diagnostics.String())
	}
	for _, name := range []string{"actual-targets.txt", "judged-targets.txt"} {
		raw, err := os.ReadFile(filepath.Join(root, name))
		if err != nil {
			t.Fatal(err)
		}
		if string(raw) != "//p:a_test\n//p:compile\n" {
			t.Fatalf("%s = %q: selected test or compile-only target was lost", name, raw)
		}
	}
	for name, want := range map[string]string{"targets.txt": "//p:a_test\n", "build-only-targets.txt": "//p:compile\n"} {
		raw, err := os.ReadFile(filepath.Join(root, "evidence", name))
		if err != nil || string(raw) != want {
			t.Fatalf("%s = %q, %v; want %q", name, raw, err, want)
		}
	}
	for _, tc := range []struct {
		name, bazelExit, nativeOutcome string
		want                           int
	}{
		{"compile command failed", "1", "PASS", statusIncomplete},
		{"selected test failed", "0", "FAIL", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("BAZEL_EXIT", tc.bazelExit)
			t.Setenv("NATIVE_OUTCOME", tc.nativeOutcome)
			out.Reset()
			diagnostics.Reset()
			if code := runRun(args, &out, &diagnostics); code != tc.want {
				t.Fatalf("got exit %d, want %d: %s", code, tc.want, diagnostics.String())
			}
		})
	}
	args[len(args)-1] = "//p:a_test"
	out.Reset()
	diagnostics.Reset()
	if code := runRun(args, &out, &diagnostics); code != statusIncomplete || !strings.Contains(diagnostics.String(), "filegroup") {
		t.Fatalf("a test passed as a build-only companion: exit %d, %s", code, diagnostics.String())
	}
}
