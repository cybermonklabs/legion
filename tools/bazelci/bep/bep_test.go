package bep_test

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/tools/bazelci/bep"
	"github.com/sjawhar/legion/tools/bazelci/execlog"
)

// shapeDir is a captured shape, tools/bazelci/testdata/bazel/<shape>; README.md there has the
// commands.
func shapeDir(shape string) string {
	return filepath.Join("..", "testdata", "bazel", shape)
}

// shapeFile returns the bytes of one file of a captured shape.
func shapeFile(t *testing.T, shape, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(shapeDir(shape), name))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func readShape(t *testing.T, shape string) *bep.Stream {
	t.Helper()
	s, err := bep.ReadFile(filepath.Join(shapeDir(shape), "bep.json"))
	if err != nil {
		t.Fatalf("read %s: %v", shape, err)
	}
	return s
}

// result is what a fixture's TestResult must show.
type result struct {
	label               string
	run, shard, attempt int32
	status              string
	cachedLocally       bool
	strategy            string
	cachedRemotely      bool
	exitCode            int32
	outputs             string
}

func (r result) String() string {
	return fmt.Sprintf("%s run %d shard %d attempt %d: %s locally=%v strategy=%q remotely=%v exit=%d outputs=%s",
		r.label, r.run, r.shard, r.attempt, r.status, r.cachedLocally, r.strategy, r.cachedRemotely, r.exitCode, r.outputs)
}

const (
	ext           = "@@ext+//:ext_test"
	plainOutputs  = "test.log,test.xml"
	reportOutputs = "test.log,test.xml,test.outputs/playwright-report.json,test.outputs/screens/note.txt,test.outputs_manifest__MANIFEST"
	flakyOutputs  = "test.log,test.xml,test.outputs/try.txt,test.outputs_manifest__MANIFEST"
)

func TestTestResultsOfEachFixture(t *testing.T) {
	t.Parallel()
	passed := func(label, outputs, strategy string, remotely bool) result {
		return result{label: label, run: 1, shard: 1, attempt: 1, status: "PASSED", strategy: strategy, cachedRemotely: remotely, outputs: outputs}
	}
	three := func(strategy string, remotely bool) []result {
		return []result{
			passed("//:pass_test", plainOutputs, strategy, remotely),
			passed("//:reports_test", reportOutputs, strategy, remotely),
			passed(ext, plainOutputs, strategy, remotely),
		}
	}
	rows := []struct {
		shape    string
		results  []result
		summary  map[string]string // label: TestSummary.overallStatus
		exitName string            // BuildFinished's exit code name
	}{
		{shape: "cold", results: three("linux-sandbox", false), exitName: "SUCCESS"},
		{shape: "disk-hit", results: three("disk cache hit", true), exitName: "SUCCESS"},
		{shape: "remote-hit", results: three("remote cache hit", true), exitName: "SUCCESS"},
		{shape: "failure", results: []result{{label: "//:fail_test", run: 1, shard: 1, attempt: 1, status: "FAILED", strategy: "linux-sandbox", exitCode: 1, outputs: plainOutputs}}, summary: map[string]string{"//:fail_test": "FAILED"}, exitName: "TESTS_FAILED"},
		{shape: "timeout", results: []result{{label: "//:timeout_test", run: 1, shard: 1, attempt: 1, status: "TIMEOUT", strategy: "linux-sandbox", exitCode: 142, outputs: plainOutputs}}, summary: map[string]string{"//:timeout_test": "TIMEOUT"}, exitName: "TESTS_FAILED"},
		{shape: "sharded", results: []result{
			{label: "//:sharded_test", run: 1, shard: 1, attempt: 1, status: "PASSED", strategy: "linux-sandbox", outputs: plainOutputs},
			{label: "//:sharded_test", run: 1, shard: 2, attempt: 1, status: "PASSED", strategy: "linux-sandbox", outputs: plainOutputs},
		}, summary: map[string]string{"//:sharded_test": "PASSED"}, exitName: "SUCCESS"},
		{shape: "flaky", results: []result{
			{label: "//:flaky_test", run: 1, shard: 1, attempt: 1, status: "FAILED", strategy: "linux-sandbox", exitCode: 1, outputs: flakyOutputs},
			{label: "//:flaky_test", run: 1, shard: 1, attempt: 2, status: "PASSED", strategy: "linux-sandbox", outputs: flakyOutputs},
		}, summary: map[string]string{"//:flaky_test": "FLAKY"}, exitName: "SUCCESS"},
		{shape: "audit", results: three("linux-sandbox", false), exitName: "SUCCESS"},
		{shape: "action-cache-hit", results: []result{
			{label: "//:pass_test", run: 1, shard: 1, attempt: 1, status: "PASSED", cachedLocally: true, outputs: plainOutputs},
			{label: "//:reports_test", run: 1, shard: 1, attempt: 1, status: "PASSED", cachedLocally: true, outputs: reportOutputs},
			{label: ext, run: 1, shard: 1, attempt: 1, status: "PASSED", cachedLocally: true, outputs: plainOutputs},
		}, exitName: "SUCCESS"},
	}
	for _, row := range rows {
		t.Run(row.shape, func(t *testing.T) {
			t.Parallel()
			s := readShape(t, row.shape)
			if s.Started == nil || s.Started.UUID == "" || s.Started.Command != "test" {
				t.Fatalf("BuildStarted %+v, want a uuid and the command test", s.Started)
			}
			log, err := execlog.ReadFile(filepath.Join(shapeDir(row.shape), "execution-log.binpb.zst"))
			if err != nil {
				t.Fatal(err)
			}
			if log.Invocation == nil || log.Invocation.ID != s.Started.UUID {
				t.Errorf("BuildStarted.uuid %s, and the compact log's Invocation is %+v", s.Started.UUID, log.Invocation)
			}
			if !s.LastMessage || s.Finished == nil || s.Finished.ExitName != row.exitName {
				t.Errorf("last message %v, BuildFinished %+v, want exit %s", s.LastMessage, s.Finished, row.exitName)
			}
			var got []result
			lastEvent := -1
			for _, r := range s.TestResults {
				if r.Event <= lastEvent {
					t.Errorf("TestResult events out of order: %d after %d", r.Event, lastEvent)
				}
				lastEvent = r.Event
				var names []string
				for _, o := range r.Outputs {
					names = append(names, o.Name)
					if o.Kind != bep.FileURI || !strings.HasPrefix(o.URI, "file:///") {
						t.Errorf("%s %s: reference %+v, want a file:// URI (--nobuild_event_json_file_path_conversion)", r.ID.Label, o.Name, o)
					}
				}
				if r.ID.Configuration == "" {
					t.Errorf("%s: no configuration id", r.ID.Label)
				}
				got = append(got, result{
					label: r.ID.Label, run: r.ID.Run, shard: r.ID.Shard, attempt: r.ID.Attempt, status: r.Status,
					cachedLocally: r.CachedLocally, strategy: r.ExecutionInfo.Strategy, cachedRemotely: r.ExecutionInfo.CachedRemotely,
					exitCode: r.ExecutionInfo.ExitCode, outputs: strings.Join(names, ","),
				})
			}
			order := func(a, b result) int { return strings.Compare(a.String(), b.String()) }
			want := slices.Clone(row.results)
			slices.SortFunc(want, order)
			slices.SortFunc(got, order)
			if !slices.Equal(got, want) {
				t.Errorf("test results:\n got %v\nwant %v", got, want)
			}
			for _, r := range row.results {
				configured := slices.IndexFunc(s.Configured, func(c bep.Configured) bool { return c.Label == r.label && c.Aspect == "" })
				if configured < 0 || s.Configured[configured].TargetKind != "sh_test rule" {
					t.Errorf("%s: no TargetConfigured of kind sh_test rule", r.label)
				}
				completed := slices.IndexFunc(s.Completed, func(c bep.Completed) bool { return c.Label == r.label })
				if completed < 0 || !s.Completed[completed].Success || s.Completed[completed].Configuration == "" {
					t.Errorf("%s: no successful TargetCompleted with a configuration", r.label)
				}
			}
			for label, status := range row.summary {
				summary := slices.IndexFunc(s.TestSummaries, func(ts bep.TestSummary) bool { return ts.Label == label })
				if summary < 0 || s.TestSummaries[summary].OverallStatus != status {
					t.Errorf("%s: TestSummary %v, want overall status %s", label, s.TestSummaries, status)
				}
			}
		})
	}
}

func TestResultIdentityKeepsConfigurationRunShardAndAttempt(t *testing.T) {
	t.Parallel()
	for _, shape := range []string{"flaky", "sharded"} {
		s := readShape(t, shape)
		if len(s.TestResults) != 2 {
			t.Fatalf("%s: %d results, want 2", shape, len(s.TestResults))
		}
		a, b := s.TestResults[0].ID, s.TestResults[1].ID
		if a == b {
			t.Errorf("%s: two results with one identity %+v", shape, a)
		}
		if a.Label != b.Label || a.Configuration != b.Configuration || a.Run != b.Run {
			t.Errorf("%s: %+v and %+v differ in more than shard or attempt", shape, a, b)
		}
		// The configuration id is the one of the target's TargetCompleted, Bazel's own value.
		completed := slices.IndexFunc(s.Completed, func(c bep.Completed) bool { return c.Label == a.Label })
		if completed < 0 || s.Completed[completed].Configuration != a.Configuration || len(a.Configuration) != 64 {
			t.Errorf("%s: configuration %q, and TargetCompleted's is %v", shape, a.Configuration, s.Completed)
		}
	}
	flaky := readShape(t, "flaky")
	if a, b := flaky.TestResults[0].ID, flaky.TestResults[1].ID; a.Attempt != 1 || b.Attempt != 2 || a.Shard != b.Shard {
		t.Errorf("flaky: attempts %d and %d of shards %d and %d, want attempts 1 and 2 of one shard", a.Attempt, b.Attempt, a.Shard, b.Shard)
	}
	sharded := readShape(t, "sharded")
	shards := []int32{sharded.TestResults[0].ID.Shard, sharded.TestResults[1].ID.Shard}
	slices.Sort(shards)
	if !slices.Equal(shards, []int32{1, 2}) || sharded.TestResults[0].ID.Attempt != 1 || sharded.TestResults[1].ID.Attempt != 1 {
		t.Errorf("sharded: %+v, want shards 1 and 2 of attempt 1", sharded.TestResults)
	}
}

func TestResultKeepsAttemptStartAndDuration(t *testing.T) {
	t.Parallel()
	s := readShape(t, "cold")
	i := slices.IndexFunc(s.TestResults, func(r bep.TestResult) bool { return r.ID.Label == "//:pass_test" })
	if i < 0 {
		t.Fatalf("cold: no TestResult of //:pass_test in %+v", s.TestResults)
	}
	r := s.TestResults[i]
	if want := time.Date(2026, 12, 5, 22, 23, 53, 503_000_000, time.UTC); !r.Start.Equal(want) || r.Duration != 288*time.Millisecond {
		t.Errorf("cold //:pass_test: start %v and duration %v, want %v and 288ms (testAttemptStart, testAttemptDuration)", r.Start, r.Duration, want)
	}
}

// tools/bazelci/cmd/ci-test-results reads a result's race detector and Go build tags from the
// canonical command line, where Bazel has already expanded each --config.
func TestCanonicalOptionsAreTheOptionsTheCommandRan(t *testing.T) {
	t.Parallel()
	audit, cold := readShape(t, "audit"), readShape(t, "cold")
	for shape, s := range map[string]*bep.Stream{"audit": audit, "cold": cold} {
		if s.Canonical == nil || !slices.Contains(s.Canonical.Options, "--local_test_jobs=1") || s.Canonical.Event <= s.Started.Event {
			t.Fatalf("%s: canonical command line %+v, want --local_test_jobs=1 after BuildStarted", shape, s.Canonical)
		}
	}
	if !slices.Contains(audit.Canonical.Options, "--nocache_test_results") || slices.Contains(cold.Canonical.Options, "--nocache_test_results") {
		t.Errorf("--nocache_test_results: audit %v, cold %v; want it in audit's command options alone", audit.Canonical.Options, cold.Canonical.Options)
	}
}

func TestEachConfigurationKeepsItsOutputDirectoryAndCPU(t *testing.T) {
	t.Parallel()
	s := readShape(t, "flaky")
	want := []bep.Configuration{{ID: "15645e102c68920be8875ce56059a0a8c2431a56f69c7760459feb147ac748a7", Mnemonic: "k8-fastbuild", CPU: "k8"}}
	got := slices.Clone(s.Configurations)
	for i := range got {
		got[i].Event = 0
	}
	if !slices.Equal(got, want) {
		t.Fatalf("configurations %+v, want %+v", s.Configurations, want)
	}
	if r := s.TestResults[0]; r.ID.Configuration != want[0].ID {
		t.Errorf("the result's configuration %q is not the configuration event's %q", r.ID.Configuration, want[0].ID)
	}
}

func TestConfigurationRefusesOneIDWithTwoOutputDirectories(t *testing.T) {
	t.Parallel()
	event := func(mnemonic string) string {
		return `{"id":{"configuration":{"id":"c1"}},"configuration":{"mnemonic":"` + mnemonic + `","cpu":"k8"}}` + "\n"
	}
	if _, err := bep.Read(strings.NewReader(event("k8-fastbuild") + event("k8-fastbuild"))); err != nil {
		t.Errorf("the same configuration twice: %v, want it read", err)
	}
	if _, err := bep.Read(strings.NewReader(event("k8-fastbuild") + event("k8-opt"))); err == nil || !strings.Contains(err.Error(), "k8-opt") {
		t.Errorf("one id with two output directories: %v, want a refusal naming the second", err)
	}
}

func TestACompletedTestKeepsItsTimeLimit(t *testing.T) {
	t.Parallel()
	for shape, want := range map[string]int64{"flaky": 300, "timeout": 3} {
		s := readShape(t, shape)
		if len(s.Completed) != 1 || s.Completed[0].TestTimeoutSeconds != want {
			t.Errorf("%s: completed %+v, want one test with a time limit of %d s", shape, s.Completed, want)
		}
	}
	for _, c := range readShape(t, "cold").Completed {
		if c.Label == "//:gen" && c.TestTimeoutSeconds != 0 {
			t.Errorf("the build target //:gen has a time limit of %d s, want none", c.TestTimeoutSeconds)
		}
	}
}

func TestReportReferencesWithSameNameStayDistinct(t *testing.T) {
	t.Parallel()
	s := readShape(t, "flaky")
	first, second := s.TestResults[0], s.TestResults[1]
	if len(first.Outputs) != len(second.Outputs) || len(first.Outputs) == 0 {
		t.Fatalf("%d and %d references", len(first.Outputs), len(second.Outputs))
	}
	for i := range first.Outputs {
		a, b := first.Outputs[i], second.Outputs[i]
		if a.Name != b.Name {
			t.Errorf("reference %d is %s in one attempt and %s in the other", i, a.Name, b.Name)
		}
		if a.URI == b.URI || a.Equal(b) {
			t.Errorf("%s: both attempts reference %s", a.Name, a.URI)
		}
	}
	if !strings.Contains(first.Outputs[0].URI, "/test_attempts/attempt_1.log") {
		t.Errorf("attempt 1's test.log is %s, want test_attempts/attempt_1.log", first.Outputs[0].URI)
	}
	// The retry artifact keeps each reference with its own result and its own copy.
	a := readArtifact(t, "retry")
	paths := map[string]bep.ResultID{}
	for _, r := range a.Manifest.Results {
		for _, rep := range r.Reports {
			if rep.Reference.Name != "test.log" {
				continue
			}
			if other, ok := paths[rep.Path]; ok {
				t.Errorf("%s holds the test.log of %+v and of %+v", rep.Path, other, r.Result)
			}
			paths[rep.Path] = r.Result
		}
	}
	if len(paths) != 2 {
		t.Errorf("test.log copies: %v, want one per attempt", paths)
	}
}

func TestInvocationSetupRejectsNegativeAndOverflowingMilliseconds(t *testing.T) {
	t.Parallel()
	for _, value := range []string{"-1", "-9223372036854775808", "9223372036855", "9223372036854775807", "9223372036854775808"} {
		for _, encoded := range []string{value, `"` + value + `"`} {
			stream := `{"id":{"buildMetrics":{}},"buildMetrics":{"timingMetrics":{"actionsExecutionStartInMs":` + encoded + `}}}`
			if s, err := bep.Read(strings.NewReader(stream)); err == nil || s != nil {
				t.Fatalf("invalid setup %s produced usable measurements: stream %v, error %v", encoded, s, err)
			}
		}
	}
}

func TestInvocationSetupAcceptsZeroAndLargestRepresentableMilliseconds(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		value string
		want  time.Duration
	}{
		{"0", 0},
		{"9223372036854", 9223372036854 * time.Millisecond},
	} {
		for _, encoded := range []string{tc.value, `"` + tc.value + `"`} {
			stream := `{"id":{"buildMetrics":{}},"buildMetrics":{"timingMetrics":{"actionsExecutionStartInMs":` + encoded + `}}}`
			s, err := bep.Read(strings.NewReader(stream))
			if err != nil {
				t.Fatal(err)
			}
			if s.ActionsStart == nil || *s.ActionsStart != tc.want {
				t.Fatalf("valid setup %s: got %v, want %v", encoded, s.ActionsStart, tc.want)
			}
		}
	}
}

func TestCommandLineKeepsRecordedArguments(t *testing.T) {
	t.Parallel()
	c := readShape(t, "cold").CommandLine
	if c == nil || c.Event != 2 || len(c.Args) != 35 || c.Args[0] != "test" || c.Args[34] != "//:gen" {
		t.Fatalf("UnstructuredCommandLine %+v, want event 2 with the 35 arguments from test to //:gen", c)
	}
	// Four recorded arguments, in their order. Bazel's JSON writes = as \u003d, so the first,
	// which holds two, also shows the escape decoded.
	next := 1
	for _, arg := range []string{"--client_env=USE_BAZEL_VERSION=8.9.0", "--nozip_undeclared_test_outputs", "--nobuild_event_json_file_path_conversion", "//:pass_test"} {
		i := slices.Index(c.Args[next:], arg)
		if i < 0 {
			t.Fatalf("arguments %q hold no %s after argument %d", c.Args, arg, next-1)
		}
		next += i + 1
	}
}

// editColdCommandLine returns the cold capture's events with its UnstructuredCommandLine line,
// event 2, replaced by the lines edit returns for it.
func editColdCommandLine(t *testing.T, edit func(line string) []string) string {
	t.Helper()
	data := shapeFile(t, "cold", "bep.json")
	lines := strings.SplitAfter(string(data), "\n")
	if !strings.HasPrefix(lines[2], `{"id":{"unstructuredCommandLine":{}},`) {
		t.Fatalf("cold event 2 is %.80s, not UnstructuredCommandLine", lines[2])
	}
	return strings.Join(slices.Concat(lines[:2], edit(lines[2]), lines[3:]), "")
}

func TestCommandLineRefusesSecondEventAndMissingPayload(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		edit func(line string) []string
		want string
	}{
		{"second event", func(line string) []string { return []string{line, line} }, "event 3: a second UnstructuredCommandLine, after event 2"},
		{"id without payload", func(string) []string { return []string{`{"id":{"unstructuredCommandLine":{}}}` + "\n"} }, "event 2: an UnstructuredCommandLine id with no unstructuredCommandLine payload"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s, err := bep.Read(strings.NewReader(editColdCommandLine(t, row.edit)))
			if err == nil || s != nil {
				t.Fatalf("returned a stream (%v) and error %v, want a refusal", s != nil, err)
			}
			if !strings.Contains(err.Error(), row.want) {
				t.Fatalf("refused for another reason than %q: %v", row.want, err)
			}
		})
	}
}

func TestStreamWithoutCommandLineStillReads(t *testing.T) {
	t.Parallel()
	events := editColdCommandLine(t, func(string) []string { return nil })
	s, err := bep.Read(strings.NewReader(events))
	if err != nil {
		t.Fatal(err)
	}
	if s.CommandLine != nil {
		t.Errorf("UnstructuredCommandLine %+v from a stream without one", s.CommandLine)
	}
	if s.Events != strings.Count(events, "\n") || s.Started == nil || len(s.TestResults) != 3 ||
		!s.LastMessage || s.Finished == nil || s.Finished.ExitName != "SUCCESS" {
		t.Errorf("%d events, BuildStarted %+v, %d results, last message %v, BuildFinished %+v; want the rest of the cold capture",
			s.Events, s.Started, len(s.TestResults), s.LastMessage, s.Finished)
	}
}

// capturedFailedAction and capturedFailedTarget are two events Bazel 8.9.0 wrote, verbatim, for a
// genrule //:bad whose command printed two lines to stderr and exited 1, built through //:uses_bad,
// which depends on it (`bazel test --keep_going --nobuild_event_json_file_path_conversion
// --build_event_json_file=... //:uses_bad //:good` in a workspace of those genrules, on
// 2026-12-20): the failed action's ActionExecuted, then the dependent target's TargetCompleted,
// which announces that action as its root cause and carries its failure detail. The action's
// stderr file held "bad.c:3:5: error: expected semicolon\nsecond line\n".
const (
	capturedFailedAction = `{"id":{"actionCompleted":{"primaryOutput":"bazel-out/k8-fastbuild/bin/bad.out","label":"//:bad","configuration":{"id":"e8494724f8baac23aca058d3505bda14b53b5306128c401b729b89c7aeb7b13c"}}},"action":{"exitCode":1,"stderr":{"name":"stderr","uri":"file:///mnt/scratch/sami/session-tmp/2147575-Jn48Ezvu/tmp.lJspdEwdJw/root/22d6d4208429740bfddd2eaad5b87f66/execroot/_main/bazel-out/_tmp/actions/stderr-3"},"label":"//:bad","configuration":{"id":"e8494724f8baac23aca058d3505bda14b53b5306128c401b729b89c7aeb7b13c"},"type":"Genrule","commandLine":["/bin/bash","-c","source external/bazel_tools/tools/genrule/genrule-setup.sh; echo \u0027bad.c:3:5: error: expected semicolon\u0027 \u003e\u00262; echo \u0027second line\u0027 \u003e\u00262; exit 1"],"failureDetail":{"message":"bash failed: error executing Genrule command (from target //:bad) /bin/bash -c \u0027source external/bazel_tools/tools/genrule/genrule-setup.sh; echo \u0027\\\u0027\u0027bad.c:3:5: error: expected semicolon\u0027\\\u0027\u0027 \u003e\u00262; echo \u0027\\\u0027\u0027second line\u0027\\\u0027\u0027 \u003e\u00262; exit 1\u0027\n\nUse --sandbox_debug to see verbose messages from the sandbox and retain the sandbox build root for debugging","spawn":{"code":"NON_ZERO_EXIT","spawnExitCode":1}},"startTime":"2026-12-20T14:49:14.029049983Z","endTime":"2026-12-20T14:49:14.506049983Z"}}`
	capturedFailedTarget = `{"id":{"targetCompleted":{"label":"//:uses_bad","configuration":{"id":"e8494724f8baac23aca058d3505bda14b53b5306128c401b729b89c7aeb7b13c"}}},"children":[{"actionCompleted":{"primaryOutput":"bazel-out/k8-fastbuild/bin/bad.out","label":"//:bad","configuration":{"id":"e8494724f8baac23aca058d3505bda14b53b5306128c401b729b89c7aeb7b13c"}}}],"completed":{"failureDetail":{"message":"bash failed: error executing Genrule command (from target //:bad) /bin/bash -c \u0027source external/bazel_tools/tools/genrule/genrule-setup.sh; echo \u0027\\\u0027\u0027bad.c:3:5: error: expected semicolon\u0027\\\u0027\u0027 \u003e\u00262; echo \u0027\\\u0027\u0027second line\u0027\\\u0027\u0027 \u003e\u00262; exit 1\u0027\n\nUse --sandbox_debug to see verbose messages from the sandbox and retain the sandbox build root for debugging","spawn":{"code":"NON_ZERO_EXIT","spawnExitCode":1}}}}`
	// capturedKilledTarget is the TargetCompleted Bazel 8.9.0 wrote, verbatim, under linux-sandbox
	// on 2026-12-20, for a genrule //:killed whose command killed its own shell with SIGKILL
	// (`kill -9 $$`): the spawn's exit status is 128 + 9.
	capturedKilledTarget = `{"id":{"targetCompleted":{"label":"//:killed","configuration":{"id":"e8494724f8baac23aca058d3505bda14b53b5306128c401b729b89c7aeb7b13c"}}},"children":[{"actionCompleted":{"primaryOutput":"bazel-out/k8-fastbuild/bin/killed.out","label":"//:killed","configuration":{"id":"e8494724f8baac23aca058d3505bda14b53b5306128c401b729b89c7aeb7b13c"}}}],"completed":{"failureDetail":{"message":"bash failed: error executing Genrule command (from target //:killed) /bin/bash -c \u0027source external/bazel_tools/tools/genrule/genrule-setup.sh; echo \u0027\\\u0027\u0027about to be killed\u0027\\\u0027\u0027 \u003e\u00262; kill -9 $$\u0027\n\nUse --sandbox_debug to see verbose messages from the sandbox and retain the sandbox build root for debugging","spawn":{"code":"NON_ZERO_EXIT","spawnExitCode":137}}}}`
)

// A failed target's TargetCompleted carries Bazel's failure detail, its category and code, and the
// stderr reference of the failing action it announces as its root cause, which may be a
// dependency's action, in whichever order the two events arrive. A target whose root cause the
// stream does not hold carries no stderr, and a successful target no failure detail.
func TestCompletedCarriesTheFailureDetailAndStderr(t *testing.T) {
	t.Parallel()
	cause := bep.ActionID{PrimaryOutput: "bazel-out/k8-fastbuild/bin/bad.out", Label: "//:bad", Configuration: "e8494724f8baac23aca058d3505bda14b53b5306128c401b729b89c7aeb7b13c"}
	const stderr = "file:///mnt/scratch/sami/session-tmp/2147575-Jn48Ezvu/tmp.lJspdEwdJw/root/22d6d4208429740bfddd2eaad5b87f66/execroot/_main/bazel-out/_tmp/actions/stderr-3"
	for _, tc := range []struct {
		name  string
		lines []string
	}{
		{"as Bazel posts them", []string{capturedFailedAction, capturedFailedTarget}},
		{"the target before its root cause", []string{capturedFailedTarget, capturedFailedAction}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s, err := bep.Read(strings.NewReader(strings.Join(tc.lines, "\n") + "\n"))
			if err != nil {
				t.Fatal(err)
			}
			if len(s.Completed) != 1 || len(s.Actions) != 1 {
				t.Fatalf("%d TargetCompleted and %d ActionExecuted events, want 1 each", len(s.Completed), len(s.Actions))
			}
			c := s.Completed[0]
			if c.Label != "//:uses_bad" || c.Success || !c.HasPayload {
				t.Fatalf("TargetCompleted %+v, want the failed //:uses_bad", c)
			}
			if d := c.FailureDetail; d == nil || d.Category != "spawn" || d.Code != "NON_ZERO_EXIT" || d.SpawnExitCode != 1 ||
				!strings.HasPrefix(d.Message, "bash failed: error executing Genrule command (from target //:bad)") {
				t.Fatalf("failure detail %+v, want spawn NON_ZERO_EXIT, exit 1, with Bazel's message", d)
			}
			if !slices.Equal(c.RootCauses, []bep.ActionID{cause}) {
				t.Fatalf("root causes %+v, want %+v", c.RootCauses, cause)
			}
			if c.Stderr == nil || c.Stderr.Kind != bep.FileURI || c.Stderr.URI != stderr || c.Stderr.Name != "stderr" {
				t.Fatalf("stderr %+v, want the root cause's %s", c.Stderr, stderr)
			}
			a := s.Actions[0]
			if a.ID != cause || a.Success || a.ExitCode != 1 || a.Type != "Genrule" || a.Stderr == nil || a.Stderr.URI != stderr ||
				a.FailureDetail == nil || a.FailureDetail.Code != "NON_ZERO_EXIT" {
				t.Fatalf("ActionExecuted %+v, want //:bad's failed Genrule", a)
			}
		})
	}
	t.Run("a root cause the stream does not hold", func(t *testing.T) {
		t.Parallel()
		s, err := bep.Read(strings.NewReader(capturedFailedTarget + "\n"))
		if err != nil {
			t.Fatal(err)
		}
		if c := s.Completed[0]; c.Stderr != nil || c.FailureDetail == nil || len(c.RootCauses) != 1 {
			t.Fatalf("TargetCompleted %+v, want its failure detail and root cause, and no stderr", c)
		}
	})
	t.Run("a spawn killed by a signal", func(t *testing.T) {
		t.Parallel()
		s, err := bep.Read(strings.NewReader(capturedKilledTarget + "\n"))
		if err != nil {
			t.Fatal(err)
		}
		if d := s.Completed[0].FailureDetail; d == nil || d.Category != "spawn" || d.Code != "NON_ZERO_EXIT" || d.SpawnExitCode != 137 {
			t.Fatalf("failure detail %+v, want spawn NON_ZERO_EXIT with the spawn's exit 137", d)
		}
	})
	t.Run("a successful target", func(t *testing.T) {
		t.Parallel()
		for _, c := range readShape(t, "cold").Completed {
			if c.FailureDetail != nil || c.Stderr != nil || len(c.RootCauses) != 0 {
				t.Fatalf("successful %s carries %+v, %+v, %+v", c.Label, c.FailureDetail, c.Stderr, c.RootCauses)
			}
		}
	})
}
