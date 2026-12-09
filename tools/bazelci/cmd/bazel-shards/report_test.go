package main

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/bazelci/bep"
)

// The targets of the fixture module's packages, under the labels the real ones have.
const proxyrulesTest = "//packages/envoy/internal/cipher/proxyrules:proxyrules_test"

const proxyrulesAirlockTest = "//packages/envoy/internal/cipher/proxyrules:proxyrules_airlock_test"

const holdrecordTest = "//packages/envoy/internal/holdrecord:holdrecord_test"

const dispatchAPITest = "//packages/envoy/internal/dispatch/api:api_test"

// ledgerTest is a target of a package neither report counts.
const ledgerTest = "//packages/envoy/internal/ledger:ledger_test"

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

// invocation is how collectAs writes one group's invocation: the run that made it, the directory
// that run's results were downloaded into, and how Bazel ended it.
type invocation struct {
	// results is the run's download; f.results where it is empty.
	results string
	// run, event and head are the origin's run, event and head; 7, pull_request and skipsHead
	// where they are zero.
	run   int64
	event string
	head  string
	// end is how the build events end: "" Bazel's last message after the build passed; failed,
	// that message after a test failed (TESTS_FAILED); interrupted, that message after Bazel was
	// interrupted (INTERRUPTED), as a cancel from outside the run ends it; cut, before Bazel's
	// last message, as a lost runner leaves them.
	end string
}

// collect writes the native files of one group's Bazel test command, each target passed, and
// collects them with bep.Bundle, as bazel-shards run does, into the group's invocation directory
// of the job's results artifact. A flat download extracts that artifact into f.results itself.
func (f *skipsFixture) collect(t *testing.T, entry string, attempt int, configuration string, targets ...skipsTarget) {
	t.Helper()
	f.collectAs(t, invocation{}, entry, attempt, configuration, targets...)
}

// collectAs is collect of the invocation as inv says.
func (f *skipsFixture) collectAs(t *testing.T, inv invocation, entry string, attempt int, configuration string, targets ...skipsTarget) {
	t.Helper()
	token := configuration + "-0000"
	native := filepath.Join(t.TempDir(), token)
	events := []map[string]any{{"id": map[string]any{"started": map[string]any{}}, "started": map[string]any{"uuid": f.uuid, "command": "test"}}}
	for _, target := range targets {
		events = append(events, map[string]any{"id": map[string]any{"targetConfigured": map[string]any{"label": target.label}}, "configured": map[string]any{"targetKind": "go_test rule"}})
	}
	status := "PASSED"
	if inv.end == "failed" {
		status = "FAILED"
	}
	for _, target := range targets {
		pkg, name, _ := strings.Cut(strings.TrimPrefix(target.label, "//"), ":")
		log := filepath.Join(native, "testlogs", filepath.FromSlash(pkg), name, "test.log")
		writeSkipsFile(t, log, target.log, 0o644)
		id := map[string]any{"label": target.label, "run": 1, "shard": 1, "attempt": 1, "configuration": map[string]any{"id": "arm64-fastbuild"}}
		output := map[string]any{"name": "test.log", "uri": "file://" + filepath.ToSlash(log)}
		events = append(events, map[string]any{"id": map[string]any{"testResult": id}, "testResult": map[string]any{"status": status, "testActionOutput": []any{output}}})
	}
	exit := map[string]map[string]any{
		"":            {"overallSuccess": true, "exitCode": map[string]any{"name": "SUCCESS"}},
		"failed":      {"overallSuccess": false, "exitCode": map[string]any{"name": "TESTS_FAILED", "code": 3}},
		"interrupted": {"overallSuccess": false, "exitCode": map[string]any{"name": "INTERRUPTED", "code": 8}},
	}
	if finished, ok := exit[inv.end]; ok {
		events = append(events, map[string]any{"id": map[string]any{"buildFinished": map[string]any{}}, "finished": finished})
		events = append(events, map[string]any{"id": map[string]any{"buildToolLogs": map[string]any{}}, "lastMessage": true})
	} else if inv.end != "cut" {
		t.Fatalf("an invocation ends %q", inv.end)
	}
	var stream bytes.Buffer
	for _, e := range events {
		line, err := json.Marshal(e)
		if err != nil {
			t.Fatal(err)
		}
		stream.Write(append(line, '\n'))
	}
	writeSkipsFile(t, filepath.Join(native, "bep.json"), stream.Bytes(), 0o644)
	results := cmp.Or(inv.results, f.results)
	artifact := filepath.Join(results, fmt.Sprintf("bazel-results-shard-%s-%d", entry, attempt))
	if f.flat && inv.results == "" {
		artifact = results
	}
	origin := bep.Origin{Repository: "example/legion", HeadSHA: cmp.Or(inv.head, skipsHead), Event: cmp.Or(inv.event, "pull_request"), RunID: cmp.Or(inv.run, 7),
		Attempt: attempt, Job: "shard-" + entry, Invocation: token, Architecture: "arm64", Command: "test"}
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
	return f.reportWith(plan, f.results)
}

// reportWith is report-skips over the plan and the results directory, with the flags given.
func (f *skipsFixture) reportWith(plan, results string, flags ...string) (int, string, string) {
	var stdout, stderr bytes.Buffer
	args := append([]string{"report-skips", "--plan", plan, "--configurations", f.configurations, "--workflow", f.workflow, "--results", results, "--root", f.root}, flags...)
	status := runWith(args, &stdout, &stderr, deps{})
	return status, stdout.String(), stderr.String()
}

// apiPackage adds the fixture package internal/dispatch/api, whose test file passes one test and
// skips each test that EXPECTED_SKIPS of the real database-skips.sh names in that package, so its
// log is one that envoy-go-race-api's report counts no skip in; answers that log.
func (f *skipsFixture) apiPackage(t *testing.T) skipsTarget {
	t.Helper()
	const dir = "internal/dispatch/api"
	counter, err := os.ReadFile(filepath.Join(f.root, "packages", "envoy", "scripts", "database-skips.sh"))
	if err != nil {
		t.Fatal(err)
	}
	_, expected, _ := strings.Cut(string(counter), "\nEXPECTED_SKIPS='")
	expected, _, _ = strings.Cut(expected, "'\n")
	source := "package api\n\nimport \"testing\"\n\nfunc TestServes(t *testing.T) {}\n"
	for _, line := range strings.Split(expected, "\n") {
		if fields := strings.Fields(line); len(fields) >= 2 && fields[0] == "github.com/sjawhar/envoy/"+dir {
			kind := "t *testing.T) { t"
			if strings.HasPrefix(fields[1], "Fuzz") {
				kind = "f *testing.F) { f"
			}
			source += fmt.Sprintf("\nfunc %s(%s.Skip(\"EXPECTED_SKIPS names it\") }\n", fields[1], kind)
		}
	}
	module := filepath.Join(f.root, "packages", "envoy")
	writeSkipsFile(t, filepath.Join(module, filepath.FromSlash(dir), "doc.go"), []byte("package api\n"), 0o644)
	writeSkipsFile(t, filepath.Join(module, filepath.FromSlash(dir), "api_test.go"), []byte(source), 0o644)
	f.bins[dir] = filepath.Join(t.TempDir(), "api.test")
	build := exec.Command("go", "test", "-c", "-o", f.bins[dir], "./"+dir)
	build.Dir = module
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("go test -c ./%s: %v\n%s", dir, err, out)
	}
	return skipsTarget{dispatchAPITest, f.log(t, dispatchAPITest, dir, "")}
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

// A request plans only its source job's pattern sets, so a configuration it leaves out ran no test
// in the run, whichever sources its sets come from; here arm64-api-race holds a set of test, a
// source no hold names, beside api-race's, and a request of cipher-legs plans no group
// of it. The reading of a pull request's plan, which leaves out only what a lane holds back,
// refuses that plan, and a merge group's plan leaves out no configuration at all. A replacement of
// browser-report plans no entry of its own: its report reads the plan of the run it replaces, and
// fails where that run's results did not arrive.
func TestReportSkipsReadsWhatARequestOrReplacementPlanLeavesOut(t *testing.T) {
	f := newSkipsFixture(t)
	setsOf := `[{"from": "api-race/legs", "patterns": ["//packages/envoy/internal/dispatch/api:api_test"]}]`
	mixed := strings.Replace(skipsConfigurations, setsOf,
		`[{"from": "api-race/legs", "patterns": ["//packages/envoy/internal/dispatch/api:api_test"]}, {"from": "test/race", "patterns": ["//packages/envoy/internal/dispatch/api:api_test"]}]`, 1)
	if mixed == skipsConfigurations {
		t.Fatal("the configuration file holds no api-race set to add test's beside")
	}
	writeSkipsFile(t, f.configurations, []byte(mixed), 0o644)
	envoy := []skipsTarget{
		{holdrecordTest, f.log(t, holdrecordTest, "internal/holdrecord", "")},
		{proxyrulesAirlockTest, f.log(t, proxyrulesAirlockTest, "internal/cipher/proxyrules", airlockTests)},
		{proxyrulesTest, f.log(t, proxyrulesTest, "internal/cipher/proxyrules", "^TestOrdinary$")},
	}
	envoyGroup := testGroup("arm64-cipher", holdrecordTest, proxyrulesAirlockTest, proxyrulesTest)
	requested := entry{Entry: "request_cipher-legs_arm64-cipher_1", Architecture: "arm64", RunsOn: "ubuntu-24.04-arm", Groups: []group{envoyGroup}}
	f.collect(t, requested.Entry, 1, "arm64-cipher", envoy...)
	request := f.plan(t, requested)

	status, stdout, stderr := f.reportWith(request, f.results, "--event-name", "workflow_dispatch", "--dispatch-mode", "request", "--requested-job", "cipher-legs")
	if status != 0 || !strings.Contains(stdout, "\ndatabase_skips=0\n") ||
		!strings.Contains(stdout, "dispatch-api (arm64-api-race): the request of cipher-legs plans no group of it, so it ran no test in this run") {
		t.Fatalf("the request of cipher-legs: exit %d\nstdout:\n%s\nstderr:\n%s", status, stdout, stderr)
	}
	status, stdout, stderr = f.report(request)
	if status != 1 || !strings.Contains(stderr, "dispatch-api (arm64-api-race): the plan runs no group of it, and no lane holds back its pattern set from test/race") {
		t.Fatalf("the same plan read as a pull request's: exit %d\nstdout:\n%s\nstderr:\n%s", status, stdout, stderr)
	}
	status, stdout, stderr = f.reportWith(request, f.results, "--event-name", "merge_group")
	if status != 1 || !strings.Contains(stderr, "dispatch-api (arm64-api-race): the plan runs no group of it, and the plan of a merge_group run leaves out no configuration that gives a target") {
		t.Fatalf("the same plan read as a merge group's: exit %d\nstdout:\n%s\nstderr:\n%s", status, stdout, stderr)
	}

	api := f.apiPackage(t)
	replaced := f.plan(t, arm64Entry(1, envoyGroup), arm64Entry(2, testGroup("arm64-api-race", dispatchAPITest)))
	original := t.TempDir()
	f.collectAs(t, invocation{results: original, run: replacedRun, event: "merge_group"}, "arm64-1", 1, "arm64-cipher", envoy...)
	f.collectAs(t, invocation{results: original, run: replacedRun, event: "merge_group"}, "arm64-2", 1, "arm64-api-race", api)
	reconcile := []string{"--event-name", "workflow_dispatch", "--dispatch-mode", "replacement", "--requested-job", "browser-report",
		"--replaces-plan", replaced, "--replaces-run", strconv.FormatInt(replacedRun, 10)}
	status, stdout, stderr = f.reportWith(f.plan(t), t.TempDir(), append(reconcile, "--source", fmt.Sprintf("%d=%s", replacedRun, original))...)
	if status != 0 || strings.Count(stdout, "\ndatabase_skips=0\n") != 2 {
		t.Fatalf("a replacement of browser-report over its replaced run's results: exit %d\nstdout:\n%s\nstderr:\n%s", status, stdout, stderr)
	}
	status, stdout, stderr = f.reportWith(f.plan(t), t.TempDir(), append(reconcile, "--source", fmt.Sprintf("%d=%s", replacedRun, t.TempDir()))...)
	if status != 1 || !strings.Contains(stderr, "broker (arm64-cipher): the replaced run's plan gives shard-arm64-1 a group of it, and no run of the replacement's family holds its invocation arm64-cipher-0000 complete") {
		t.Fatalf("a replacement of browser-report whose replaced run's results did not arrive: exit %d\nstdout:\n%s\nstderr:\n%s", status, stdout, stderr)
	}
}

// The producer runs as a process and its Bazel stand-in only removes Bazel's run envelope.
// The built CLI receives every report argument unchanged; its parser, mode reader, native
// invocation reader, test2json conversion and database-skips.sh counter decide each result.
func TestShardOwedInvokesTheRealSkipReport(t *testing.T) {
	reporter := os.Getenv("LEGION_TEST_BAZEL_SHARDS")
	if reporter == "" {
		t.Fatal("LEGION_TEST_BAZEL_SHARDS must name the built bazel-shards CLI (go -C tools build -o <binary> ./bazelci/cmd/bazel-shards)")
	}
	reporter, err := filepath.Abs(reporter)
	if err != nil {
		t.Fatal(err)
	}
	repo, err := filepath.Abs(filepath.Join("..", "..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	f := newSkipsFixture(t)
	// This local derivative uses the producer's recognized broker name, so the old producer
	// reaches the consumer's missing --workflow error rather than stopping at the separate
	// configuration-name defect. The shared renaming fixture above remains unchanged.
	configs := strings.NewReplacer(
		`"name": "arm64-envoy"`, `"name": "arm64-uncounted"`,
		`"name": "arm64-cipher"`, `"name": "arm64-envoy"`,
	).Replace(skipsConfigurations)
	// A request may omit this configuration even though one of its sets is not held back.
	// Reading that request as the empty-event pull-request default must therefore fail.
	configs = strings.Replace(configs,
		`[{"from": "api-race/legs", "patterns": ["//packages/envoy/internal/dispatch/api:api_test"]}]`,
		`[{"from": "api-race/legs", "patterns": ["//packages/envoy/internal/dispatch/api:api_test"]}, {"from": "test/race", "patterns": ["//packages/envoy/internal/dispatch/api:api_test"]}]`, 1)
	writeSkipsFile(t, f.configurations, []byte(configs), 0o644)
	for _, path := range []string{
		".github/scripts/shard-owed.sh",
		".github/scripts/gh-read.sh",
		".github/scripts/ci-replacement-family.sh",
		".github/actions/setup-bazel/collect-invocation.sh",
		".github/workflows/ci.yaml",
	} {
		data, err := os.ReadFile(filepath.Join(repo, filepath.FromSlash(path)))
		if err != nil {
			t.Fatal(err)
		}
		writeSkipsFile(t, filepath.Join(f.root, filepath.FromSlash(path)), data, 0o755)
	}
	bin := t.TempDir()
	writeSkipsFile(t, filepath.Join(bin, "bazel"), []byte(`#!/usr/bin/env bash
set -euo pipefail
while [ "$#" -gt 0 ] && [ "$1" != -- ]; do shift; done
[ "$#" -gt 0 ] || { echo "bazel run has no -- separator" >&2; exit 2; }
shift
exec "$LEGION_TEST_BAZEL_SHARDS" "$@"
`), 0o755)
	// Only the cache collector's HEAD lookup and cache bundle are stand-ins. The real
	// collect-invocation.sh still runs after the report, including a report that failed.
	writeSkipsFile(t, filepath.Join(bin, "git"), []byte(`#!/usr/bin/env bash
set -euo pipefail
[ "$*" = 'rev-parse HEAD' ] || { echo "unexpected git $*" >&2; exit 2; }
printf '%s\n' "$GITHUB_SHA"
`), 0o755)
	cache := filepath.Join(bin, "bazel-cache")
	writeSkipsFile(t, cache, []byte(`#!/usr/bin/env bash
set -euo pipefail
printf '%s %s %s\n' "$CACHE_JOB" "$CACHE_INVOCATION" "$*" >> "$CASE/collect.calls"
`), 0o755)
	if err := os.Symlink(filepath.Join(repo, ".github", "scripts", "testdata", "shard-owed", "gh.py"), filepath.Join(bin, "gh")); err != nil {
		t.Fatal(err)
	}
	clean := skipsTarget{holdrecordTest, f.log(t, holdrecordTest, "internal/holdrecord", "")}
	planted := skipsTarget{holdrecordTest, f.log(t, holdrecordTest, "internal/holdrecord", "", "REPORT_SKIPS_PLANT=1")}
	ordinary := skipsTarget{proxyrulesTest, f.log(t, proxyrulesTest, "internal/cipher/proxyrules", "^TestOrdinary$")}
	airlock := skipsTarget{proxyrulesAirlockTest, f.log(t, proxyrulesAirlockTest, "internal/cipher/proxyrules", airlockTests)}
	api := f.apiPackage(t)
	for _, tc := range []struct {
		name       string
		event      string
		mode       string
		job        string
		api        bool
		plant      bool
		wantStatus int
		wantZeros  int
		wantOutput string
		wantError  string
	}{
		{
			name: "both reports count real logs", event: "pull_request", api: true, wantZeros: 2,
			wantOutput: "dispatch-api (arm64-api-race): 1 test logs of 1 groups:",
		},
		{
			name: "merge group cannot omit a counted configuration", event: "merge_group", wantStatus: 1, wantZeros: 1,
			wantError: "dispatch-api (arm64-api-race): the plan runs no group of it, and the plan of a merge_group run leaves out no configuration that gives a target",
		},
		{
			name: "request legitimately omits the other counted configuration", event: "workflow_dispatch",
			mode: "request", job: "cipher-legs", wantZeros: 1,
			wantOutput: "dispatch-api (arm64-api-race): the request of cipher-legs plans no group of it, so it ran no test in this run",
		},
		{
			name: "the real counter refuses an unexpected skip", event: "merge_group", api: true, plant: true, wantStatus: 1, wantZeros: 1,
			wantOutput: "\nSKIP github.com/sjawhar/envoy/internal/holdrecord TestPlantedSkip\ndatabase_skips=1\n",
			wantError:  "broker (arm64-envoy): packages/envoy/scripts/database-skips.sh refused the count (exit 1)",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			state := t.TempDir()
			runner := filepath.Join(state, "temp")
			f.results = filepath.Join(state, "results")
			first, second := "arm64-1", "arm64-2"
			if tc.mode == "request" {
				first, second = "request_cipher-legs_arm64-envoy_1", "request_cipher-legs_arm64-envoy_2"
			}
			holdrecord := clean
			if tc.plant {
				holdrecord = planted
			}
			inv := invocation{run: 41, event: tc.event}
			f.collectAs(t, inv, first, 1, "arm64-envoy", holdrecord, ordinary)
			f.collectAs(t, inv, second, 1, "arm64-envoy", airlock)
			own := arm64Entry(1, testGroup("arm64-envoy", holdrecordTest, proxyrulesTest))
			other := arm64Entry(2, testGroup("arm64-envoy", proxyrulesAirlockTest))
			own.Entry, other.Entry = first, second
			if tc.api {
				other.Groups = append(other.Groups, testGroup("arm64-api-race", dispatchAPITest))
				// The API invocation shares an item with a recognized broker group, so it
				// reaches the consumer even before the producer's membership repair.
				f.collectAs(t, inv, second, 1, "arm64-api-race", api)
			}
			plan := f.plan(t, own, other)
			copyRunFixture(t, filepath.Dir(plan), filepath.Join(runner, "shard-plan"))
			copyRunFixture(t, filepath.Join(f.results, "bazel-results-shard-"+first+"-1"), filepath.Join(runner, "skip-count"))
			var jobs, artifacts bytes.Buffer
			for i, entry := range []string{first, second} {
				id := 201 + i
				copyRunFixture(t, filepath.Join(f.results, "bazel-results-shard-"+entry+"-1"), filepath.Join(state, "uploads", strconv.Itoa(id)))
				if err := json.NewEncoder(&jobs).Encode(map[string]any{
					"name": "shard (" + entry + ")", "status": "in_progress", "conclusion": nil, "started_at": "2026-12-01T10:00:00Z",
				}); err != nil {
					t.Fatal(err)
				}
				if err := json.NewEncoder(&artifacts).Encode(map[string]any{
					"id": id, "name": "skip-count-" + entry + "-1", "expired": false, "created_at": "2026-12-01T10:10:00Z",
				}); err != nil {
					t.Fatal(err)
				}
			}
			writeSkipsFile(t, filepath.Join(state, "jobs.jsonl"), jobs.Bytes(), 0o644)
			writeSkipsFile(t, filepath.Join(state, "artifacts.jsonl"), artifacts.Bytes(), 0o644)
			cacheLink := filepath.Join(runner, "bazel-ci-bin", "bazel-cache")
			if err := os.MkdirAll(filepath.Dir(cacheLink), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(cache, cacheLink); err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command("bash", filepath.Join(f.root, ".github", "scripts", "shard-owed.sh"), "skips")
			cmd.Dir = f.root
			cmd.Env = append(os.Environ(),
				"PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"),
				"LEGION_TEST_BAZEL_SHARDS="+reporter, "BUILD_WORKSPACE_DIRECTORY="+f.root, "BUILD_WORKING_DIRECTORY="+f.root,
				"CASE="+state, "RUNNER_TEMP="+runner, "TMPDIR="+runner, "ENTRY="+first, "RUN_OUTCOME=success",
				"GITHUB_REPOSITORY=example/legion", "GITHUB_RUN_ID=41", "GITHUB_RUN_ATTEMPT=1", "GITHUB_SHA="+skipsHead,
				"GITHUB_EVENT_NAME="+tc.event, "GITHUB_REF=refs/heads/fixture", "GH_TOKEN=fake",
				"DISPATCH_MODE="+tc.mode, "REQUESTED_JOB="+tc.job, "REPLACES_RUN=", "AUDIT=",
				"GH_RETRY_SECONDS=0", "JOB_TIMEOUT_MINUTES=60", "RUNNER_ARCH=ARM64",
				"GITHUB_STEP_SUMMARY="+filepath.Join(state, "summary"),
			)
			var stdout, stderr bytes.Buffer
			cmd.Stdout, cmd.Stderr = &stdout, &stderr
			status := 0
			if err := cmd.Run(); err != nil {
				exit, ok := err.(*exec.ExitError)
				if !ok {
					t.Fatal(err)
				}
				status = exit.ExitCode()
			}
			if status != tc.wantStatus || strings.Count(stdout.String(), "\ndatabase_skips=0\n") != tc.wantZeros ||
				!strings.Contains(stdout.String(), "broker (arm64-envoy): 3 test logs of 2 groups:") ||
				!strings.Contains(stdout.String(), tc.wantOutput) || !strings.Contains(stderr.String(), tc.wantError) {
				t.Fatalf("shard-owed.sh skips: exit %d (want %d)\nstdout:\n%s\nstderr:\n%s", status, tc.wantStatus, &stdout, &stderr)
			}
		})
	}
}

// The runs of a replacement's family (Decision 36): the merge group's run that lost arm64-2 and
// arm64-3, each lost unit's replacement, a second replacement of arm64-3, a later replacement of
// arm64-1, and a reconcile replacement of browser-report. GitHub's run ids grow with the time it
// made each run.
const (
	replacedRun        int64 = 47000000001
	arm64TwoRun        int64 = 47000000012
	arm64ThreeRun      int64 = 47000000013
	arm64OneRun        int64 = 47000000014
	arm64ThreeAgainRun int64 = 47000000015
	reconcileRun       int64 = 47000000020
)

// familyFixture is a replacement's family over the plan of its replaced merge group: arm64-cipher
// split over arm64-1 (holdrecord, proxyrules' ordinary test, and ledgerTest, which no report
// counts) and arm64-2 (proxyrules' expected skips), and arm64-api-race in arm64-3, with each run's
// results downloaded apart.
type familyFixture struct {
	*skipsFixture
	replaced string
	entries  []entry
	logs     map[int][]skipsTarget
	planted  skipsTarget
	dirs     map[int64]string
}

func newFamilyFixture(t *testing.T) *familyFixture {
	t.Helper()
	f := newSkipsFixture(t)
	ff := &familyFixture{skipsFixture: f, dirs: map[int64]string{}}
	ff.entries = []entry{
		arm64Entry(1, testGroup("arm64-cipher", holdrecordTest, ledgerTest, proxyrulesTest)),
		arm64Entry(2, testGroup("arm64-cipher", proxyrulesAirlockTest)),
		arm64Entry(3, testGroup("arm64-api-race", dispatchAPITest)),
	}
	ff.replaced = f.plan(t, ff.entries...)
	ff.logs = map[int][]skipsTarget{
		1: {{holdrecordTest, f.log(t, holdrecordTest, "internal/holdrecord", "")}, {ledgerTest, []byte("a test.log no report reads\n")},
			{proxyrulesTest, f.log(t, proxyrulesTest, "internal/cipher/proxyrules", "^TestOrdinary$")}},
		2: {{proxyrulesAirlockTest, f.log(t, proxyrulesAirlockTest, "internal/cipher/proxyrules", airlockTests)}},
		3: {f.apiPackage(t)},
	}
	ff.planted = skipsTarget{holdrecordTest, f.log(t, holdrecordTest, "internal/holdrecord", "", "REPORT_SKIPS_PLANT=1")}
	return ff
}

// dir is the run's download, made at its first use.
func (ff *familyFixture) dir(t *testing.T, run int64) string {
	if ff.dirs[run] == "" {
		ff.dirs[run] = t.TempDir()
	}
	return ff.dirs[run]
}

// ran writes the invocation of arm64-<n>'s group as run made it, its events ending as end says,
// into run's download: the replaced run's of a merge_group, every other's of a workflow_dispatch.
// targets stand for the entry's own where given.
func (ff *familyFixture) ran(t *testing.T, run int64, n int, end string, targets ...skipsTarget) {
	t.Helper()
	if len(targets) == 0 {
		targets = ff.logs[n]
	}
	event := "workflow_dispatch"
	if run == replacedRun {
		event = "merge_group"
	}
	e := ff.entries[n-1]
	ff.collectAs(t, invocation{results: ff.dir(t, run), run: run, event: event, end: end}, e.Entry, 1, e.Groups[0].Configuration, targets...)
}

// read is report-skips in run, the replacement of unit, whose own plan is the replay of the
// family's for that unit, its download as --results and each source's as its --source.
func (ff *familyFixture) read(t *testing.T, run int64, unit string, sources ...int64) (int, string, string) {
	t.Helper()
	var own []entry
	if job, name, ok := strings.Cut(unit, ":"); ok && job == "shard" {
		own = append(own, ff.entries[slices.IndexFunc(ff.entries, func(e entry) bool { return e.Entry == name })])
	}
	return ff.readPlan(t, ff.plan(t, own...), run, unit, sources...)
}

// readPlan is read with the plan given as run's own.
func (ff *familyFixture) readPlan(t *testing.T, plan string, run int64, unit string, sources ...int64) (int, string, string) {
	t.Helper()
	flags := []string{"--event-name", "workflow_dispatch", "--dispatch-mode", "replacement", "--requested-job", unit,
		"--replaces-plan", ff.replaced, "--replaces-run", strconv.FormatInt(replacedRun, 10)}
	for _, source := range sources {
		flags = append(flags, "--source", fmt.Sprintf("%d=%s", source, ff.dir(t, source)))
	}
	return ff.reportWith(plan, ff.dir(t, run), flags...)
}

// In a replacement, report-skips owes the replaced merge group's plan, and reads each of its groups
// from the newest run of the replacement's family that holds it complete. The replaced run's
// arm64-1 completed; a cancel from outside interrupted its Bazel in arm64-2, and a lost runner
// ended arm64-3 before it collected the group's invocation, so its results artifact holds none.
// arm64-3's first replacement lost its runner too, and cut its build events off. While no
// replacement of arm64-3 has ended complete, no run holds arm64-3 complete, and that report fails
// as missing evidence; once the second has, it and a reconcile replacement of browser-report each
// read arm64-1 from the replaced run and the lost units from their newest complete replacements,
// and pass. The same downloads read as this run's alone miss the groups of the other runs. A run
// at another head, a download that holds another run's artifact, and two runs' downloads in one
// directory are refused.
func TestReplacementReportUsesNewestCompleteSources(t *testing.T) {
	ff := newFamilyFixture(t)
	ff.ran(t, replacedRun, 1, "")
	ff.ran(t, replacedRun, 2, "interrupted")
	writeSkipsFile(t, filepath.Join(ff.dir(t, replacedRun), "bazel-results-shard-arm64-3-1", requestRecord), []byte("{}\n"), 0o644)
	ff.ran(t, arm64TwoRun, 2, "")
	ff.ran(t, arm64ThreeRun, 3, "cut")

	status, stdout, stderr := ff.read(t, arm64TwoRun, "shard:arm64-2", replacedRun, arm64ThreeRun)
	if status != 1 || !strings.Contains(stdout, "arm64-2 from run 47000000012, the newest of 1 runs that hold it complete") || !strings.Contains(stdout, "\ndatabase_skips=0\n") ||
		!strings.Contains(stderr, "dispatch-api (arm64-api-race): the replaced run's plan gives shard-arm64-3 a group of it, and no run of the replacement's family holds its invocation arm64-api-race-0000 complete: "+
			"bazel-results-shard-arm64-3-1 holds no invocation arm64-api-race-0000; run 47000000013's build events end before Bazel's last message") {
		t.Fatalf("no replacement of arm64-3 has ended complete: exit %d\nstdout:\n%s\nstderr:\n%s", status, stdout, stderr)
	}

	ff.ran(t, arm64ThreeAgainRun, 3, "")
	for _, row := range []struct {
		name    string
		run     int64
		unit    string
		sources []int64
	}{
		{"the second replacement of arm64-3, once it has ended", arm64ThreeAgainRun, "shard:arm64-3", []int64{replacedRun, arm64TwoRun, arm64ThreeRun}},
		{"a reconcile replacement of browser-report after its inputs complete", reconcileRun, "browser-report", []int64{replacedRun, arm64TwoRun, arm64ThreeRun, arm64ThreeAgainRun}},
	} {
		status, stdout, stderr := ff.read(t, row.run, row.unit, row.sources...)
		if status != 0 || strings.Count(stdout, "\ndatabase_skips=0\n") != 2 ||
			!strings.Contains(stdout, "arm64-1 from run 47000000001,") || !strings.Contains(stdout, "arm64-2 from run 47000000012,") || !strings.Contains(stdout, "arm64-3 from run 47000000015,") {
			t.Fatalf("%s: exit %d\nstdout:\n%s\nstderr:\n%s", row.name, status, stdout, stderr)
		}
	}
	status, stdout, stderr = ff.reportWith(ff.plan(t, ff.entries...), ff.dir(t, arm64ThreeAgainRun))
	if status != 1 || !strings.Contains(stderr, "no results artifact of that job (bazel-results-shard-arm64-1-<attempt>) was downloaded") {
		t.Fatalf("the second replacement of arm64-3's download read as an ordinary run's: exit %d\nstdout:\n%s\nstderr:\n%s", status, stdout, stderr)
	}

	const otherHead, otherRun, aliasRun int64 = 47000000030, 47000000031, 47000000032
	ff.collectAs(t, invocation{results: ff.dir(t, otherHead), run: otherHead, event: "workflow_dispatch", head: strings.Repeat("c", 40)}, "arm64-1", 1, "arm64-cipher", ff.logs[1]...)
	ff.collectAs(t, invocation{results: ff.dir(t, otherRun), run: arm64TwoRun, event: "workflow_dispatch"}, "arm64-2", 1, "arm64-cipher", ff.logs[2]...)
	ff.dirs[aliasRun] = ff.dir(t, arm64TwoRun)
	for _, row := range []struct {
		name   string
		source int64
		want   string
	}{
		{"a run at another head", otherHead, "its origin is job shard-arm64-1, attempt 1, invocation arm64-cipher-0000, head " + strings.Repeat("c", 40)},
		{"a download that holds another run's artifact", otherRun, "it is of run 47000000012, a workflow_dispatch run, and it was downloaded as the results of run 47000000031"},
		{"two runs' downloads in one directory", aliasRun, "it is of run 47000000012, a workflow_dispatch run, and it was downloaded as the results of run 47000000032"},
	} {
		status, stdout, stderr := ff.read(t, arm64ThreeAgainRun, "shard:arm64-3", replacedRun, arm64TwoRun, row.source)
		if status != 1 || !strings.Contains(stderr, row.want) {
			t.Fatalf("%s: exit %d\nstdout:\n%s\nstderr:\n%s", row.name, status, stdout, stderr)
		}
	}
}

// No source of a replacement's family clears a test failure or a skip the counter refuses, of any
// run. The replaced run lost arm64-2 and arm64-3, which their replacements ran; beside them, its
// arm64-1 failed, or counted a skip no EXPECTED_SKIPS line names. Either fails the report, and
// still fails it once a later replacement of arm64-1 passes it.
func TestReplacementReportKeepsRealFailures(t *testing.T) {
	ff := newFamilyFixture(t)
	for _, row := range []struct {
		name, end string
		targets   []skipsTarget
		failed    func(stdout, stderr string) bool
	}{
		{"a test failure beside the two lost units", "failed", nil, func(_, stderr string) bool {
			return strings.Contains(stderr, "broker (arm64-cipher): the group of arm64-1 in run 47000000001 (exit 3, TESTS_FAILED) did not pass, and no later run's source clears a test failure")
		}},
		{"a skip the counter refuses beside the two lost units", "", []skipsTarget{ff.planted, ff.logs[1][1], ff.logs[1][2]}, func(stdout, stderr string) bool {
			return strings.Contains(stdout, "\nSKIP github.com/sjawhar/envoy/internal/holdrecord TestPlantedSkip\ndatabase_skips=1\n") &&
				strings.Contains(stderr, "broker (arm64-cipher): packages/envoy/scripts/database-skips.sh refused the count (exit 1)")
		}},
	} {
		ff.dirs = map[int64]string{}
		ff.ran(t, replacedRun, 1, row.end, row.targets...)
		ff.ran(t, replacedRun, 2, "interrupted")
		ff.ran(t, replacedRun, 3, "cut")
		ff.ran(t, arm64TwoRun, 2, "")
		ff.ran(t, arm64ThreeRun, 3, "")
		status, stdout, stderr := ff.read(t, arm64ThreeRun, "shard:arm64-3", replacedRun, arm64TwoRun)
		if status != 1 || !row.failed(stdout, stderr) || !strings.Contains(stdout, "arm64-3 from run 47000000013,") {
			t.Fatalf("%s: exit %d\nstdout:\n%s\nstderr:\n%s", row.name, status, stdout, stderr)
		}
		ff.ran(t, arm64OneRun, 1, "")
		status, stdout, stderr = ff.read(t, arm64OneRun, "shard:arm64-1", replacedRun, arm64TwoRun, arm64ThreeRun)
		if status != 1 || !row.failed(stdout, stderr) {
			t.Fatalf("%s, then a later replacement of arm64-1 that passes: exit %d\nstdout:\n%s\nstderr:\n%s", row.name, status, stdout, stderr)
		}
	}
}

// A replacement runs its lost entry alone, as the replaced run had it, and its report takes no
// other work as evidence. The replacement of arm64-2 reads; one whose plan splits its entry anew,
// or runs another entry beside it, and one whose download holds another shard job, are refused,
// as is a source whose invocation of an owed group configures other labels than the replaced
// run's plan gives it. A replacement that names no download of its replaced run reads nothing.
func TestReplacementReplaysOnlyTheLostEntry(t *testing.T) {
	ff := newFamilyFixture(t)
	ff.ran(t, replacedRun, 1, "")
	ff.ran(t, replacedRun, 2, "interrupted")
	ff.ran(t, replacedRun, 3, "")
	ff.ran(t, arm64TwoRun, 2, "")
	if status, stdout, stderr := ff.read(t, arm64TwoRun, "shard:arm64-2", replacedRun); status != 0 || strings.Count(stdout, "\ndatabase_skips=0\n") != 2 {
		t.Fatalf("the replay of arm64-2: exit %d\nstdout:\n%s\nstderr:\n%s", status, stdout, stderr)
	}
	for _, row := range []struct {
		name string
		plan string
		want string
	}{
		{"a plan that splits the lost entry anew", ff.plan(t, arm64Entry(2, testGroup("arm64-cipher", proxyrulesAirlockTest, proxyrulesTest))),
			"this run's plan runs shard entries [arm64-2], and the replay of the replaced run's plan for shard:arm64-2 runs [arm64-2]"},
		{"a plan that runs another entry beside it", ff.plan(t, ff.entries[0], ff.entries[1]),
			"this run's plan runs shard entries [arm64-1 arm64-2], and the replay of the replaced run's plan for shard:arm64-2 runs [arm64-2]"},
	} {
		status, stdout, stderr := ff.readPlan(t, row.plan, arm64TwoRun, "shard:arm64-2", replacedRun)
		if status != 1 || !strings.Contains(stderr, row.want) {
			t.Fatalf("%s: exit %d\nstdout:\n%s\nstderr:\n%s", row.name, status, stdout, stderr)
		}
	}

	const resplit, again int64 = 47000000040, 47000000041
	ff.ran(t, again, 2, "")
	ff.ran(t, resplit, 1, "", ff.logs[1][0], ff.logs[1][2])
	status, stdout, stderr := ff.read(t, again, "shard:arm64-2", replacedRun, resplit)
	if status != 1 || !strings.Contains(stderr, "its build events configure no "+ledgerTest+", which the replaced run's plan gives the group of arm64-1: it is no run of that group") {
		t.Fatalf("a source of arm64-1 split anew: exit %d\nstdout:\n%s\nstderr:\n%s", status, stdout, stderr)
	}
	ff.ran(t, arm64TwoRun, 1, "")
	status, stdout, stderr = ff.read(t, arm64TwoRun, "shard:arm64-2", replacedRun)
	if status != 1 || !strings.Contains(stderr, "this run's results hold a results artifact of shard-arm64-1, and its plan, the replacement of shard:arm64-2, runs no such job") {
		t.Fatalf("a replacement of arm64-2 whose download holds arm64-1: exit %d\nstdout:\n%s\nstderr:\n%s", status, stdout, stderr)
	}
	status, stdout, stderr = ff.reportWith(ff.plan(t, ff.entries[1]), ff.dir(t, again), "--event-name", "workflow_dispatch", "--dispatch-mode", "replacement",
		"--requested-job", "shard:arm64-2", "--replaces-plan", ff.replaced, "--replaces-run", strconv.FormatInt(replacedRun, 10))
	if status != 2 || !strings.Contains(stderr, "its results as --source 47000000001=<dir>") {
		t.Fatalf("a replacement that names no download of its replaced run: exit %d\nstdout:\n%s\nstderr:\n%s", status, stdout, stderr)
	}
}
