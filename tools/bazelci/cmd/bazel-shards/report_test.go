package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/bazelci/bep"
)

// The targets of the fixture module's packages, under the labels the real ones have.
const proxyrulesTest = "//packages/envoy/internal/cipher/proxyrules:proxyrules_test"

const proxyrulesAirlockTest = "//packages/envoy/internal/cipher/proxyrules:proxyrules_airlock_test"

const holdrecordTest = "//packages/envoy/internal/holdrecord:holdrecord_test"

const dispatchAPITest = "//packages/envoy/internal/dispatch/api:api_test"

// airlockTests are the three proxyrules tests that EXPECTED_SKIPS of the real database-skips.sh
// names, which skip in every run that has no AIRLOCK_MODEL.
const airlockTests = "^(FuzzAirlock|TestModelAgreesOnHostShapes|TestTheModelRefusesAHostlessEntry)$"

// skipsHead is the fixture plan's head, and so every collected invocation's.
var skipsHead = strings.Repeat("a", 40)

// skipsPackages are the fixture module's packages, each a directory under packages/envoy and its
// test file. Each test compiles them and runs their tests, whose output is each target's test.log.
var skipsPackages = map[string]string{
	"internal/cipher/proxyrules": `package proxyrules

import "testing"

func TestOrdinary(t *testing.T) {}

func FuzzAirlock(f *testing.F) { f.Skip("needs AIRLOCK_MODEL") }

func TestModelAgreesOnHostShapes(t *testing.T) { t.Skip("needs AIRLOCK_MODEL") }

func TestTheModelRefusesAHostlessEntry(t *testing.T) { t.Skip("needs AIRLOCK_MODEL") }
`,
	"internal/holdrecord": `package holdrecord

import (
	"os"
	"testing"
)

func TestRecordsTheHold(t *testing.T) {}

func TestPlantedSkip(t *testing.T) {
	if os.Getenv("REPORT_SKIPS_PLANT") != "" {
		t.Skip("planted: a skip that no EXPECTED_SKIPS line names")
	}
}
`,
}

// skipsConfigurations is a configuration file whose two report configurations, arm64-cipher
// (broker) and arm64-api-race (dispatch-api), declare the report they feed under names other than
// the real ones, each held back on a pull request by its suite's lane, as
// .github/ci/configurations.json holds them. The configuration named arm64-envoy declares no
// database_skips, so it feeds no report.
const skipsConfigurations = `{
  "held_back_suites": {"cipher-legs": "cipher_legs", "api-race": "api_race"},
  "configurations": [
    {"name": "arm64-cipher", "architecture": "arm64", "job": "shard", "command": "test", "flags": ["--test_timeout=1200"], "database_skips": "broker",
     "pattern_sets": [{"from": "cipher-legs/legs", "patterns": ["//packages/envoy/..."]}]},
    {"name": "arm64-api-race", "architecture": "arm64", "job": "shard", "command": "test", "flags": ["--config=race", "--test_timeout=3000"], "database_skips": "dispatch-api",
     "pattern_sets": [{"from": "api-race/legs", "patterns": ["//packages/envoy/internal/dispatch/api:api_test"]}]},
    {"name": "arm64-envoy", "architecture": "arm64", "job": "shard", "command": "test", "flags": ["--test_timeout=1200"],
     "pattern_sets": [{"from": "envoy-go/legs", "patterns": ["//packages/envoy/..."]}]}
  ]
}
`

// skipsFixture is a checkout that holds the real database-skips.sh beside a module of the fixture
// packages, the test binaries of those packages, and the directory a browser-report job downloads
// the shard jobs' results artifacts into.
type skipsFixture struct {
	root           string
	configurations string
	workflow       string
	results        string
	flat           bool
	execLog        string
	uuid           string
	bins           map[string]string
}

// skipsTarget is one target of a group and the test.log of its one run.
type skipsTarget struct {
	label string
	log   []byte
}

func newSkipsFixture(t *testing.T) *skipsFixture {
	t.Helper()
	// The fixture's go test -c and the report's go tool test2json build into the go command's
	// build cache: the Go SDK of go.work's go line holds no built test2json in its pkg/tool, so go
	// tool builds it from the SDK's sources, which the go tool's runfiles hold, and a go that
	// cannot write its cache finds no such tool. The ci configuration passes the job's GOCACHE
	// (.bazelrc), which the sandbox mounts read-only, and a Bazel test outside it has none: under
	// Bazel such a test's go builds into a cache of its own under TEST_TMPDIR, empty at the
	// start. A test environment with no home gives go no default module cache either.
	if tmp := os.Getenv("TEST_TMPDIR"); tmp != "" && !writableDir(os.Getenv("GOCACHE")) {
		t.Setenv("GOCACHE", filepath.Join(tmp, "report-skips-gocache"))
	}
	if _, err := os.UserHomeDir(); err != nil && os.Getenv("GOPATH") == "" && os.Getenv("GOMODCACHE") == "" {
		t.Setenv("GOMODCACHE", filepath.Join(os.TempDir(), "report-skips-gomodcache"))
	}
	t.Setenv("GOWORK", "off")
	f := &skipsFixture{root: t.TempDir(), results: t.TempDir(), bins: map[string]string{}}
	module := filepath.Join(f.root, "packages", "envoy")
	writeSkipsFile(t, filepath.Join(module, "go.mod"), []byte("module github.com/sjawhar/envoy\n\ngo 1.22\n"), 0o644)
	counter, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "packages", "envoy", "scripts", "database-skips.sh"))
	if err != nil {
		t.Fatal(err)
	}
	writeSkipsFile(t, filepath.Join(module, "scripts", "database-skips.sh"), counter, 0o755)
	bins := t.TempDir()
	for dir, source := range skipsPackages {
		name := filepath.Base(dir)
		writeSkipsFile(t, filepath.Join(module, filepath.FromSlash(dir), "doc.go"), []byte("package "+name+"\n"), 0o644)
		writeSkipsFile(t, filepath.Join(module, filepath.FromSlash(dir), name+"_test.go"), []byte(source), 0o644)
		f.bins[dir] = filepath.Join(bins, name+".test")
		build := exec.Command("go", "test", "-c", "-o", f.bins[dir], "./"+dir)
		build.Dir = module
		if out, err := build.CombinedOutput(); err != nil {
			t.Fatalf("go test -c ./%s: %v\n%s", dir, err, out)
		}
	}
	f.configurations = filepath.Join(f.root, ".github", "ci", "configurations.json")
	writeSkipsFile(t, f.configurations, []byte(skipsConfigurations), 0o644)
	f.workflow = writeWorkflow(t)
	// The captured cold invocation's compact log stands for each group's: the reader holds it
	// whole and to the build events' BuildStarted.uuid.
	cold := filepath.Join("..", "..", "testdata", "bazel", "cold")
	stream, err := bep.ReadFile(filepath.Join(cold, "bep.json"))
	if err != nil {
		t.Fatal(err)
	}
	f.uuid = stream.Started.UUID
	f.execLog = filepath.Join(cold, "execution-log.binpb.zst")
	return f
}

// writableDir answers whether dir names a directory a file can be made in.
func writableDir(dir string) bool {
	if dir == "" {
		return false
	}
	probe, err := os.CreateTemp(dir, ".writable-")
	if err != nil {
		return false
	}
	probe.Close()
	return os.Remove(probe.Name()) == nil
}

func writeSkipsFile(t *testing.T, path string, data []byte, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, mode); err != nil {
		t.Fatal(err)
	}
}

// log is the test.log of a target of the fixture package dir that runs the tests run selects (every
// test where run is empty), with env added: the first lines Bazel's test runner writes, then the
// test binary's output under -test.v=test2json, as rules_go's wrapper runs it under .bazelrc's ci
// configuration (GO_TEST_WRAP_TESTV=1).
func (f *skipsFixture) log(t *testing.T, label, dir, run string, env ...string) []byte {
	t.Helper()
	args := []string{"-test.v=test2json"}
	if run != "" {
		args = append(args, "-test.run", run)
	}
	cmd := exec.Command(f.bins[dir], args...)
	cmd.Env = append(os.Environ(), env...)
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("%s %s: %v\n%s", f.bins[dir], strings.Join(args, " "), err, out)
	}
	header := fmt.Sprintf("exec ${PAGER:-/usr/bin/less} \"$0\" || exit 1\nExecuting tests from %s\n%s\n", label, strings.Repeat("-", 79))
	return append([]byte(header), out...)
}

// collect writes the native files of one group's Bazel test command, each target passed, and
// collects them with bep.Bundle, as bazel-shards run does, into the group's invocation directory
// of the job's results artifact. A flat download extracts that artifact into f.results itself.
func (f *skipsFixture) collect(t *testing.T, entry string, attempt int, configuration string, targets ...skipsTarget) {
	t.Helper()
	token := configuration + "-0000"
	native := filepath.Join(t.TempDir(), token)
	events := []map[string]any{{"id": map[string]any{"started": map[string]any{}}, "started": map[string]any{"uuid": f.uuid, "command": "test"}}}
	for _, target := range targets {
		events = append(events, map[string]any{"id": map[string]any{"targetConfigured": map[string]any{"label": target.label}}, "configured": map[string]any{"targetKind": "go_test rule"}})
	}
	for _, target := range targets {
		pkg, name, _ := strings.Cut(strings.TrimPrefix(target.label, "//"), ":")
		log := filepath.Join(native, "testlogs", filepath.FromSlash(pkg), name, "test.log")
		writeSkipsFile(t, log, target.log, 0o644)
		id := map[string]any{"label": target.label, "run": 1, "shard": 1, "attempt": 1, "configuration": map[string]any{"id": "arm64-fastbuild"}}
		output := map[string]any{"name": "test.log", "uri": "file://" + filepath.ToSlash(log)}
		events = append(events, map[string]any{"id": map[string]any{"testResult": id}, "testResult": map[string]any{"status": "PASSED", "testActionOutput": []any{output}}})
	}
	events = append(events, map[string]any{"id": map[string]any{"buildFinished": map[string]any{}}, "finished": map[string]any{"overallSuccess": true, "exitCode": map[string]any{"name": "SUCCESS"}}})
	events = append(events, map[string]any{"id": map[string]any{"buildToolLogs": map[string]any{}}, "lastMessage": true})
	var stream bytes.Buffer
	for _, e := range events {
		line, err := json.Marshal(e)
		if err != nil {
			t.Fatal(err)
		}
		stream.Write(append(line, '\n'))
	}
	writeSkipsFile(t, filepath.Join(native, "bep.json"), stream.Bytes(), 0o644)
	artifact := filepath.Join(f.results, fmt.Sprintf("bazel-results-shard-%s-%d", entry, attempt))
	if f.flat {
		artifact = f.results
	}
	origin := bep.Origin{Repository: "example/legion", HeadSHA: skipsHead, Event: "pull_request", RunID: 7, Attempt: attempt, Job: "shard-" + entry, Invocation: token, Architecture: "arm64", Command: "test"}
	in := bep.BundleInput{BEP: filepath.Join(native, "bep.json"), ExecLog: f.execLog, Results: filepath.Join(artifact, token), Cache: filepath.Join(t.TempDir(), token), Origin: origin}
	if _, err := bep.Bundle(in); err != nil {
		t.Fatal(err)
	}
}

// plan writes a shard plan of the given shard entries and answers its path.
func (f *skipsFixture) plan(t *testing.T, shard ...entry) string {
	t.Helper()
	p := &shardPlan{Head: skipsHead, CIBaseSHA: strings.Repeat("b", 40), RegistryMode: "head", Shard: shard, Browser: []entry{}, Lint: []entry{}}
	path := filepath.Join(t.TempDir(), "shard-plan.json")
	if err := writePlan(path, p); err != nil {
		t.Fatal(err)
	}
	return path
}

func (f *skipsFixture) report(plan string) (int, string, string) {
	var stdout, stderr bytes.Buffer
	args := []string{"report-skips", "--plan", plan, "--configurations", f.configurations, "--workflow", f.workflow, "--results", f.results, "--root", f.root}
	status := runWith(args, &stdout, &stderr, deps{})
	return status, stdout.String(), stderr.String()
}

// arm64Entry is the arm64 shard entry arm64-<n> with the given groups.
func arm64Entry(n int, groups ...group) entry {
	return entry{Entry: fmt.Sprintf("arm64-%d", n), Architecture: "arm64", RunsOn: "ubuntu-24.04-arm", Groups: groups}
}

// testGroup is a test group of the configuration with the given labels.
func testGroup(configuration string, labels ...string) group {
	return group{Configuration: configuration, Command: "test", StartupFlags: []string{}, Flags: []string{}, Labels: labels}
}

// The plan splits arm64-cipher's labels over two entries: proxyrules' ordinary test runs in arm64-1,
// and its three expected skips run in arm64-2. The real counter passes the two entries' logs read
// together. Read from arm64-1 alone, the same logs hold no test for the three EXPECTED_SKIPS lines,
// and the counter refuses them.
func TestReportSkipsCountsEveryEntrysLogsTogether(t *testing.T) {
	f := newSkipsFixture(t)
	f.collect(t, "arm64-1", 1, "arm64-cipher",
		skipsTarget{holdrecordTest, f.log(t, holdrecordTest, "internal/holdrecord", "")},
		skipsTarget{proxyrulesTest, f.log(t, proxyrulesTest, "internal/cipher/proxyrules", "^TestOrdinary$")})
	f.collect(t, "arm64-2", 1, "arm64-cipher",
		skipsTarget{proxyrulesAirlockTest, f.log(t, proxyrulesAirlockTest, "internal/cipher/proxyrules", airlockTests)})

	both := f.plan(t, arm64Entry(1, testGroup("arm64-cipher", holdrecordTest, proxyrulesTest)), arm64Entry(2, testGroup("arm64-cipher", proxyrulesAirlockTest)))
	if status, stdout, stderr := f.report(both); status != 0 || !strings.Contains(stdout, "\ndatabase_skips=0\n") {
		t.Fatalf("the two entries' logs together: exit %d\nstdout:\n%s\nstderr:\n%s", status, stdout, stderr)
	}
	first := f.plan(t, arm64Entry(1, testGroup("arm64-cipher", holdrecordTest, proxyrulesTest)))
	if status, stdout, stderr := f.report(first); status != 1 || !strings.Contains(stdout, "\ndatabase_skips=UNKNOWN\n") {
		t.Fatalf("arm64-1's logs alone: exit %d\nstdout:\n%s\nstderr:\n%s", status, stdout, stderr)
	}
}

// A skip that no EXPECTED_SKIPS line names fails the report: the counter names the test and
// counts it.
func TestReportSkipsFailsOnAnUnexpectedSkip(t *testing.T) {
	f := newSkipsFixture(t)
	f.collect(t, "arm64-1", 1, "arm64-cipher",
		skipsTarget{holdrecordTest, f.log(t, holdrecordTest, "internal/holdrecord", "", "REPORT_SKIPS_PLANT=1")})

	status, stdout, stderr := f.report(f.plan(t, arm64Entry(1, testGroup("arm64-cipher", holdrecordTest))))
	if status != 1 || !strings.Contains(stdout, "\nSKIP github.com/sjawhar/envoy/internal/holdrecord TestPlantedSkip\ndatabase_skips=1\n") {
		t.Fatalf("exit %d\nstdout:\n%s\nstderr:\n%s", status, stdout, stderr)
	}
}

// A re-run of a run's failed jobs uploads their results under the next attempt's number, and a job
// it did not re-run keeps its earlier one. Of shard-arm64-1 the report reads attempt 2 alone,
// whichever of the two attempts holds the planted skip, and of shard-arm64-2 its one attempt, 1.
func TestReportSkipsTakesEachJobsNewestAttempt(t *testing.T) {
	f := newSkipsFixture(t)
	clean := skipsTarget{holdrecordTest, f.log(t, holdrecordTest, "internal/holdrecord", "")}
	planted := skipsTarget{holdrecordTest, f.log(t, holdrecordTest, "internal/holdrecord", "", "REPORT_SKIPS_PLANT=1")}
	ordinary := skipsTarget{proxyrulesTest, f.log(t, proxyrulesTest, "internal/cipher/proxyrules", "^TestOrdinary$")}
	airlock := skipsTarget{proxyrulesAirlockTest, f.log(t, proxyrulesAirlockTest, "internal/cipher/proxyrules", airlockTests)}
	plan := f.plan(t, arm64Entry(1, testGroup("arm64-cipher", holdrecordTest)), arm64Entry(2, testGroup("arm64-cipher", proxyrulesAirlockTest, proxyrulesTest)))

	f.collect(t, "arm64-2", 1, "arm64-cipher", airlock, ordinary)
	f.collect(t, "arm64-1", 1, "arm64-cipher", planted)
	f.collect(t, "arm64-1", 2, "arm64-cipher", clean)
	if status, stdout, stderr := f.report(plan); status != 0 || !strings.Contains(stdout, "\ndatabase_skips=0\n") {
		t.Fatalf("the planted skip in attempt 1: exit %d\nstdout:\n%s\nstderr:\n%s", status, stdout, stderr)
	}

	f.results = t.TempDir()
	f.collect(t, "arm64-2", 1, "arm64-cipher", airlock, ordinary)
	f.collect(t, "arm64-1", 1, "arm64-cipher", clean)
	f.collect(t, "arm64-1", 2, "arm64-cipher", planted)
	if status, stdout, stderr := f.report(plan); status != 1 || !strings.Contains(stdout, "\nSKIP github.com/sjawhar/envoy/internal/holdrecord TestPlantedSkip\ndatabase_skips=1\n") {
		t.Fatalf("the planted skip in attempt 2: exit %d\nstdout:\n%s\nstderr:\n%s", status, stdout, stderr)
	}
}

// A pull request that holds api-race back plans no arm64-api-race group: the dispatch-api report
// has nothing to count, says it is held back by its configuration's name, and passes. Where the
// plan does give the suite a group, a results artifact that did not arrive is missing evidence,
// and fails that report, while the broker report still counts.
func TestReportSkipsHeldBackSuiteIsNoFailureButMissingEvidenceIs(t *testing.T) {
	f := newSkipsFixture(t)
	f.collect(t, "arm64-1", 1, "arm64-cipher",
		skipsTarget{holdrecordTest, f.log(t, holdrecordTest, "internal/holdrecord", "")},
		skipsTarget{proxyrulesAirlockTest, f.log(t, proxyrulesAirlockTest, "internal/cipher/proxyrules", airlockTests)},
		skipsTarget{proxyrulesTest, f.log(t, proxyrulesTest, "internal/cipher/proxyrules", "^TestOrdinary$")})
	envoy := arm64Entry(1, testGroup("arm64-cipher", holdrecordTest, proxyrulesAirlockTest, proxyrulesTest))

	if status, stdout, stderr := f.report(f.plan(t, envoy)); status != 0 || !strings.Contains(stdout, "\ndatabase_skips=0\n") ||
		!strings.Contains(stdout, "bazel-shards report-skips: dispatch-api (arm64-api-race): held back in this run") {
		t.Fatalf("held back: exit %d\nstdout:\n%s\nstderr:\n%s", status, stdout, stderr)
	}
	planned := f.plan(t, envoy, arm64Entry(2, testGroup("arm64-api-race", dispatchAPITest)))
	if status, stdout, stderr := f.report(planned); status != 1 || !strings.Contains(stdout, "\ndatabase_skips=0\n") ||
		!strings.Contains(stderr, "::error::bazel-shards report-skips: dispatch-api (arm64-api-race): ") {
		t.Fatalf("planned with no results: exit %d\nstdout:\n%s\nstderr:\n%s", status, stdout, stderr)
	}
}

// Under bazel run, the binary's env holds the go binding as Bazel declared it
// (bazel/tools/defs.bzl): GOROOT is the runfiles path of the Go SDK's root file, which
// LEGION_TOOL_DIRS lists, and no run-under command made it the SDK's directory, as
// //bazel/tools:with_tools made this test's. The report resolves it to the directory that holds
// that file, so go tool test2json and the counter's go list run on the Go SDK Bazel fetched and
// count the logs. REPORT_SKIPS_DECLARED_GOROOT is that same runfiles path, which with_tools leaves
// as declared because LEGION_TOOL_DIRS does not list it (BUILD.bazel), so only a Bazel test has it.
func TestReportSkipsResolvesDeclaredSDKRoot(t *testing.T) {
	declared := os.Getenv("REPORT_SKIPS_DECLARED_GOROOT")
	if declared == "" {
		if os.Getenv("TEST_SRCDIR") != "" {
			t.Fatal("under Bazel, REPORT_SKIPS_DECLARED_GOROOT must name the runfiles path of the Go SDK's root file (BUILD.bazel)")
		}
		t.Skip("REPORT_SKIPS_DECLARED_GOROOT, the runfiles path of the Go SDK's root file, is set only under Bazel (BUILD.bazel)")
	}
	f := newSkipsFixture(t)
	f.collect(t, "arm64-1", 1, "arm64-cipher",
		skipsTarget{holdrecordTest, f.log(t, holdrecordTest, "internal/holdrecord", "")},
		skipsTarget{proxyrulesAirlockTest, f.log(t, proxyrulesAirlockTest, "internal/cipher/proxyrules", airlockTests)},
		skipsTarget{proxyrulesTest, f.log(t, proxyrulesTest, "internal/cipher/proxyrules", "^TestOrdinary$")})
	plan := f.plan(t, arm64Entry(1, testGroup("arm64-cipher", holdrecordTest, proxyrulesAirlockTest, proxyrulesTest)))

	t.Setenv("GOROOT", declared)
	if status, stdout, stderr := f.report(plan); status != 0 || !strings.Contains(stdout, "\ndatabase_skips=0\n") {
		t.Fatalf("GOROOT %s as declared: exit %d\nstdout:\n%s\nstderr:\n%s", declared, status, stdout, stderr)
	}
}

// Each report reads the groups of the configuration whose database_skips names it, whatever that
// configuration is called, and no other: the group of arm64-envoy, which declares no
// database_skips, holds a planted skip that neither report reads. A report that no configuration
// declares fails, naming the field, and leaves the other report to count.
func TestReportSkipsReadsTheConfigurationItsFieldNames(t *testing.T) {
	f := newSkipsFixture(t)
	f.collect(t, "arm64-1", 1, "arm64-cipher",
		skipsTarget{holdrecordTest, f.log(t, holdrecordTest, "internal/holdrecord", "")},
		skipsTarget{proxyrulesAirlockTest, f.log(t, proxyrulesAirlockTest, "internal/cipher/proxyrules", airlockTests)},
		skipsTarget{proxyrulesTest, f.log(t, proxyrulesTest, "internal/cipher/proxyrules", "^TestOrdinary$")})
	f.collect(t, "arm64-1", 1, "arm64-envoy",
		skipsTarget{holdrecordTest, f.log(t, holdrecordTest, "internal/holdrecord", "", "REPORT_SKIPS_PLANT=1")})
	plan := f.plan(t, arm64Entry(1,
		testGroup("arm64-cipher", holdrecordTest, proxyrulesAirlockTest, proxyrulesTest),
		testGroup("arm64-envoy", holdrecordTest)))

	status, stdout, stderr := f.report(plan)
	if status != 0 || !strings.Contains(stdout, "bazel-shards report-skips: broker (arm64-cipher): 3 test logs of 1 groups: ") ||
		!strings.Contains(stdout, "\ndatabase_skips=0\n") || strings.Contains(stdout, "SKIP github.com/sjawhar/envoy/internal/holdrecord TestPlantedSkip") {
		t.Fatalf("exit %d\nstdout:\n%s\nstderr:\n%s", status, stdout, stderr)
	}

	undeclared := strings.Replace(skipsConfigurations, `, "database_skips": "dispatch-api"`, "", 1)
	writeSkipsFile(t, f.configurations, []byte(undeclared), 0o644)
	status, stdout, stderr = f.report(plan)
	if status != 1 || !strings.Contains(stdout, "\ndatabase_skips=0\n") ||
		!strings.Contains(stderr, `::error::bazel-shards report-skips: dispatch-api: no configuration of `+f.configurations+` declares "database_skips": "dispatch-api"`) {
		t.Fatalf("no configuration declares dispatch-api: exit %d\nstdout:\n%s\nstderr:\n%s", status, stdout, stderr)
	}
}

// A single matching artifact is extracted into the download path itself. Its manifest origins,
// including the driver's, identify one job attempt beside the job's request record.
func TestReportSkipsCountsAFlattenedSingleArtifact(t *testing.T) {
	f := newSkipsFixture(t)
	f.flat = true
	f.collect(t, "arm64-1", 2, "arm64-cipher",
		skipsTarget{holdrecordTest, f.log(t, holdrecordTest, "internal/holdrecord", "")},
		skipsTarget{proxyrulesAirlockTest, f.log(t, proxyrulesAirlockTest, "internal/cipher/proxyrules", airlockTests)},
		skipsTarget{proxyrulesTest, f.log(t, proxyrulesTest, "internal/cipher/proxyrules", "^TestOrdinary$")})
	f.collect(t, "arm64-1", 2, "driver")
	writeSkipsFile(t, filepath.Join(f.results, requestRecord), []byte("not build-event data\n"), 0o644)

	plan := f.plan(t, arm64Entry(1, testGroup("arm64-cipher", holdrecordTest, proxyrulesAirlockTest, proxyrulesTest)))
	if status, stdout, stderr := f.report(plan); status != 0 || !strings.Contains(stdout, "\ndatabase_skips=0\n") {
		t.Fatalf("flattened attempt 2: exit %d\nstdout:\n%s\nstderr:\n%s", status, stdout, stderr)
	}
}

func TestReportSkipsFlattenedArtifactFailsOnAnUnexpectedSkip(t *testing.T) {
	f := newSkipsFixture(t)
	f.flat = true
	f.collect(t, "arm64-1", 1, "arm64-cipher",
		skipsTarget{holdrecordTest, f.log(t, holdrecordTest, "internal/holdrecord", "", "REPORT_SKIPS_PLANT=1")})

	status, stdout, stderr := f.report(f.plan(t, arm64Entry(1, testGroup("arm64-cipher", holdrecordTest))))
	if status != 1 || !strings.Contains(stdout, "\nSKIP github.com/sjawhar/envoy/internal/holdrecord TestPlantedSkip\ndatabase_skips=1\n") {
		t.Fatalf("exit %d\nstdout:\n%s\nstderr:\n%s", status, stdout, stderr)
	}
}

// Even an invocation that neither report counts must agree on the single artifact's identity.
func TestReportSkipsFlattenedArtifactRejectsMixedOrigins(t *testing.T) {
	f := newSkipsFixture(t)
	f.flat = true
	f.collect(t, "arm64-1", 1, "arm64-cipher",
		skipsTarget{holdrecordTest, f.log(t, holdrecordTest, "internal/holdrecord", "")})
	f.collect(t, "arm64-1", 1, "driver")
	plan := f.plan(t, arm64Entry(1, testGroup("arm64-cipher", holdrecordTest)))
	path := filepath.Join(f.results, "driver-0000", "manifest.json")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name   string
		change func(*bep.Origin)
	}{
		{"job", func(o *bep.Origin) { o.Job = "shard-arm64-2" }},
		{"attempt", func(o *bep.Origin) { o.Attempt = 2 }},
		{"repository", func(o *bep.Origin) { o.Repository = "example/other" }},
		{"run", func(o *bep.Origin) { o.RunID = 8 }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var m bep.Manifest
			if err := json.Unmarshal(data, &m); err != nil {
				t.Fatal(err)
			}
			tc.change(&m.Origin)
			changed, err := json.Marshal(m)
			if err != nil {
				t.Fatal(err)
			}
			writeSkipsFile(t, path, changed, 0o644)
			if status, stdout, stderr := f.report(plan); status != 1 || !strings.Contains(stderr, "invocation origins disagree") {
				t.Fatalf("exit %d\nstdout:\n%s\nstderr:\n%s", status, stdout, stderr)
			}
		})
	}
}

func TestReportSkipsFlattenedArtifactLeavesAnotherPlannedJobMissing(t *testing.T) {
	f := newSkipsFixture(t)
	f.flat = true
	f.collect(t, "arm64-1", 1, "arm64-cipher",
		skipsTarget{holdrecordTest, f.log(t, holdrecordTest, "internal/holdrecord", "")})
	plan := f.plan(t, arm64Entry(1, testGroup("arm64-cipher", holdrecordTest)), arm64Entry(2, testGroup("arm64-api-race", dispatchAPITest)))
	status, stdout, stderr := f.report(plan)
	if status != 1 || !strings.Contains(stdout, "\ndatabase_skips=0\n") ||
		!strings.Contains(stderr, "no results artifact of that job (bazel-results-shard-arm64-2-<attempt>) was downloaded") {
		t.Fatalf("exit %d\nstdout:\n%s\nstderr:\n%s", status, stdout, stderr)
	}
}
