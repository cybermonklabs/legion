package main

import (
	"bufio"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/bazelci/bep"
)

const (
	apiPackage    = "github.com/sjawhar/envoy/internal/dispatch/api"
	apiTestLabel  = "//packages/envoy/internal/dispatch/api:api_test"
	fixtureHead   = "1111111111111111111111111111111111111111"
	fixtureBase   = "2222222222222222222222222222222222222222"
	fixtureConfig = "3333333333333333333333333333333333333333333333333333333333333333"
)

// goTestLog is the test.log of a Go test binary under Bazel: test-setup.sh's header, then the
// binary's verbose output, whose framing lines -test.v=test2json starts with \x16.
const goTestLog = "exec ${PAGER:-/usr/bin/less} \"$0\" || exit 1\n" +
	"Executing tests from " + apiTestLabel + "\n" +
	"-----------------------------------------------------------------------------\n" +
	"\x16=== RUN   TestAlpha\n" +
	"\x16--- PASS: TestAlpha (0.25s)\n" +
	"\x16=== RUN   TestBeta\n" +
	"\x16--- PASS: TestBeta (0.50s)\n" +
	"\x16PASS\n"

// plainGoTestLog is ordinary -test.v output without test2json framing.
const plainGoTestLog = "exec ${PAGER:-/usr/bin/less} \"$0\" || exit 1\n" +
	"Executing tests from " + apiTestLabel + "\n" +
	"-----------------------------------------------------------------------------\n" +
	"=== RUN   TestAlpha\n" +
	"--- PASS: TestAlpha (0.25s)\n" +
	"PASS\n"

// shellTestLog is the test.log of a passing sh_test whose program is no Go test binary.
const shellTestLog = "exec ${PAGER:-/usr/bin/less} \"$0\" || exit 1\n" +
	"Executing tests from " + apiTestLabel + "\n" +
	"-----------------------------------------------------------------------------\n" +
	"checking the API contract documents\n" +
	"ok: 12 documents\n"

// goTestEvents is what the producer keeps as go-json events for goTestLog's result.
func goTestEvents(pkg string) string {
	return `{"Action":"start","Package":"` + pkg + `"}
{"Action":"run","Package":"` + pkg + `","Test":"TestAlpha"}
{"Action":"pass","Package":"` + pkg + `","Test":"TestAlpha","Elapsed":0.25}
{"Action":"run","Package":"` + pkg + `","Test":"TestBeta"}
{"Action":"pass","Package":"` + pkg + `","Test":"TestBeta","Elapsed":0.5}
{"Action":"pass","Package":"` + pkg + `","Elapsed":1.5}
`
}

type object = map[string]any

// bindingCase is one report bound to one executed BEP result, using the test-arm64 leg's
// artifact and its ordinary/bep.json, testlogs and Go events layout. Both wrapper evidence and
// current producer binding use this fixture; old envoy-go-race-api sources remain refusal cases.
// The report ran on a commit of a fixture repository whose go.work uses modules' directories,
// each go.mod naming its module path.
type bindingCase struct {
	profile  string            // race-api-976 when empty
	pkg      string            // apiPackage when empty
	label    string            // apiTestLabel when empty
	modules  map[string]string // fixtureModules when nil
	kind     string            // no TargetConfigured event when empty
	log      string
	events   string // a go-json report when set, otherwise a test-log report
	job      string // test-arm64 (2) when empty
	artifact string // bazel-bep-test-arm64-2 when empty
}

// fixtureModules is the module layout of a fixture commit that names no other.
var fixtureModules = map[string]string{
	"packages/envoy":       "github.com/sjawhar/envoy",
	"packages/envoy/infra": "github.com/sjawhar/envoy/infra",
}

// layoutRepo commits a go.work that uses each directory of modules, and each directory's go.mod
// naming its module path, to a repository of its own, and returns its Git directory and the
// commit.
func layoutRepo(t *testing.T, modules map[string]string) (gitDir, sha string) {
	t.Helper()
	dir, home := t.TempDir(), t.TempDir()
	// No GIT_* variable of the caller's reaches the fixture's git, since one such as GIT_DIR or
	// GIT_INDEX_FILE would aim its add and commit at the caller's repository, and no configuration
	// but the fixture's own.
	env := slices.DeleteFunc(os.Environ(), func(entry string) bool {
		key, _, _ := strings.Cut(entry, "=")
		return strings.HasPrefix(key, "GIT_") || key == "HOME" || key == "XDG_CONFIG_HOME"
	})
	env = append(env, "HOME="+home, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_AUTHOR_NAME=fixture", "GIT_AUTHOR_EMAIL=fixture@example.invalid",
		"GIT_COMMITTER_NAME=fixture", "GIT_COMMITTER_EMAIL=fixture@example.invalid")
	run := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir, cmd.Env = dir, env
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	directories := slices.Sorted(maps.Keys(modules))
	work := "go 1.27\n\nuse (\n"
	for _, directory := range directories {
		work += "\t./" + directory + "\n"
		name := filepath.Join(dir, filepath.FromSlash(directory), "go.mod")
		if err := os.MkdirAll(filepath.Dir(name), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(name, []byte("module "+modules[directory]+"\n\ngo 1.27\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "go.work"), []byte(work+")\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	run("init", "--quiet")
	run("add", "-A")
	run("commit", "--quiet", "-m", "layout")
	return filepath.Join(dir, ".git"), run("rev-parse", "HEAD")
}

// prepare writes the source members and runs prepareReports on a manifest that validate accepts,
// as diagnose does after extracting those members. The returned invocation lets refusal cases
// also check that rejected evidence was not recorded as a successful observation.
func (c bindingCase) prepare(t *testing.T) (*invocation, []string, error) {
	t.Helper()
	if _, err := exec.LookPath("go"); err != nil {
		t.Fatalf("the reader converts a test.log with go tool test2json, and no go is on PATH: %v", err)
	}
	profile, pkg := cmp.Or(c.profile, "race-api-976"), cmp.Or(c.pkg, apiPackage)
	modules := c.modules
	if modules == nil {
		modules = fixtureModules
	}
	gitDir, commit := layoutRepo(t, modules)
	dir := t.TempDir()
	source := sourceInput{Key: "head-tests", RunID: 1, Attempt: 1, HeadSHA: commit, JobID: 11,
		JobName:  cmp.Or(c.job, "test-arm64 (2)"),
		Artifact: &artifactInput{ID: 101, Name: cmp.Or(c.artifact, "bazel-bep-test-arm64-2"), SHA256: strings.Repeat("4", 64), Bytes: 1}}
	files := &sourceFiles{paths: map[inputRef]string{}, specs: map[string]sourceInput{}}
	write := func(member, content string) inputRef {
		t.Helper()
		name := filepath.Join(dir, "source", filepath.FromSlash(member))
		if err := os.MkdirAll(filepath.Dir(name), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(name, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256([]byte(content))
		source.Artifact.Members = append(source.Artifact.Members, memberInput{member, hex.EncodeToString(sum[:]), int64(len(content))})
		ref := inputRef{source.Key, member}
		files.paths[ref] = name
		return ref
	}

	label := cmp.Or(c.label, apiTestLabel)
	id := bep.ResultID{Label: label, Configuration: fixtureConfig, Run: 1, Shard: 1, Attempt: 1}
	target, name, _ := strings.Cut(strings.TrimPrefix(label, "//"), ":")
	logSuffix := target + "/" + name + "/test.log"
	logRef := write("ordinary/testlogs/"+logSuffix, c.log)
	logSum := sha256.Sum256([]byte(c.log))
	configuration := object{"id": id.Configuration}
	resultID := object{"label": id.Label, "configuration": configuration, "run": id.Run, "shard": id.Shard, "attempt": id.Attempt}
	events := []object{{"id": object{"started": object{}}, "started": object{"uuid": "fixture", "command": "test"}}}
	if c.kind != "" {
		events = append(events, object{"id": object{"targetConfigured": object{"label": id.Label}}, "configured": object{"targetKind": c.kind}})
	}
	events = append(events,
		object{"id": object{"targetCompleted": object{"label": id.Label, "configuration": configuration}}, "completed": object{"success": true},
			"children": []object{{"testResult": resultID}}},
		object{"id": object{"testResult": resultID}, "testResult": object{
			"status": "PASSED", "testAttemptDuration": "1.500s", "executionInfo": object{"strategy": "linux-sandbox"},
			"testActionOutput": []object{{
				"name": "test.log", "uri": "file:///home/runner/.cache/bazel/execroot/_main/bazel-out/k8-fastbuild/testlogs/" + logSuffix,
				"digest": hex.EncodeToString(logSum[:]), "length": strconv.Itoa(len(c.log)),
			}},
		}},
		object{"id": object{"buildFinished": object{}}, "finished": object{"overallSuccess": true, "exitCode": object{"name": "SUCCESS"}}, "lastMessage": true},
	)
	var stream strings.Builder
	for _, event := range events {
		line, err := json.Marshal(event)
		if err != nil {
			t.Fatal(err)
		}
		stream.Write(append(line, '\n'))
	}
	report := reportInput{Name: "api", Side: "head", Package: pkg, Format: "test-log", Data: logRef, Configuration: "race",
		BEP: &bepBinding{Stream: write("ordinary/bep.json", stream.String()), Result: id, Log: logRef}}
	if c.events != "" {
		row, err := json.Marshal(object{"id": resultID, "events": "api_test.jsonl"})
		if err != nil {
			t.Fatal(err)
		}
		executed := write("ordinary/go-test-events/bazel/leg/executed.jsonl", string(row)+"\n")
		report.Format, report.Data, report.BEP.Executed = "go-json", write("ordinary/go-test-events/api_test.jsonl", c.events), &executed
	}

	m := &proofManifest{Schema: 1, Repository: proofRepository, Profile: profile, HeadSHA: commit, Reports: []reportInput{report},
		Binding: consumerBinding{Consumer: "fixture", Population: "one executed API result"}}
	if profile == "race-api-976" {
		m.Race = &raceInput{TestList: write("api-list.txt", "TestAlpha\nTestBeta\n"), ParallelTest: "TestAlpha", PassLog: logRef}
	} else {
		m.BaseSHA, m.Options.Packages = fixtureBase, []string{strings.TrimPrefix(pkg, "github.com/sjawhar/envoy/")}
	}
	m.Sources = []sourceInput{source}
	files.specs[source.Key] = source
	if err := m.validate(); err != nil {
		t.Fatalf("fixture manifest: %v", err)
	}
	record := &invocation{output: t.TempDir()}
	src, err := newSourceRepo(context.Background(), "", gitDir, false)
	if err != nil {
		t.Fatal(err)
	}
	prepared, err := prepareReports(context.Background(), m, files, src, t.TempDir(), record)
	var head []string
	for _, p := range prepared {
		if p.input.Side == "head" {
			head = append(head, p.path)
		}
	}
	return record, head, err
}

// requireAccepted checks that the one report bound and converted to passing Go test events, and
// returns its observation and its events file.
func requireAccepted(t *testing.T, c bindingCase) (reportObservation, string) {
	t.Helper()
	record, head, err := c.prepare(t)
	if err != nil {
		t.Fatalf("refused: %v", err)
	}
	if len(head) != 1 || len(record.Reports) != 1 {
		t.Fatalf("%d head reports and %d observations, want one each", len(head), len(record.Reports))
	}
	obs := record.Reports[0]
	if obs.BEP == nil || obs.Terminal != "pass" || obs.FailedTests != 0 || obs.Events == 0 {
		t.Errorf("observation %+v, want a BEP-bound passing report", obs)
	}
	return obs, head[0]
}

func requireRefused(t *testing.T, c bindingCase, reasons ...string) {
	t.Helper()
	record, _, err := c.prepare(t)
	if err == nil {
		t.Fatal("accepted")
	}
	for _, reason := range reasons {
		if !strings.Contains(err.Error(), reason) {
			t.Errorf("refused with %q, want the reason %q", err, reason)
		}
	}
	if len(record.Reports) != 0 {
		t.Errorf("refused result was observed as %+v", record.Reports)
	}
}

// api_test is a wrapped go_test: an sh_test that runs the go_test api_test_inner, so the Go test
// binary writes the public test's own test.log.
func TestWrapperResultBindsThroughItsOwnGoTestLog(t *testing.T) {
	t.Parallel()
	obs, events := requireAccepted(t, bindingCase{kind: "sh_test rule", log: goTestLog})
	if want := []string{"go", "tool", "test2json", "-t", "-p", apiPackage}; !slices.Equal(obs.Conversion, want) {
		t.Errorf("conversion %v, want %v", obs.Conversion, want)
	}
	if count, terminal, tests, failed, err := inspectEvents(events, apiPackage, true); err != nil || count != obs.Events || terminal != "pass" || tests != 2 || failed != 0 {
		t.Errorf("converted events: %d events, terminal %q, %d tests, %d failed, error %v", count, terminal, tests, failed, err)
	}
}

func TestWrapperResultWhoseLogIsNotGoTestOutputIsRefused(t *testing.T) {
	t.Parallel()
	requireRefused(t, bindingCase{kind: "sh_test rule", log: shellTestLog}, "is an sh_test whose test.log is no Go test output of "+apiPackage)
}

// test2json -p labels converted events with the report's package. The binding must establish
// that this package is the target's package; the log text alone cannot establish it.
func TestWrapperResultWithEventsOfAnotherPackageIsRefused(t *testing.T) {
	t.Parallel()
	other := "github.com/sjawhar/envoy/internal/dispatch/other"
	t.Run("kept-go-v9", func(t *testing.T) {
		t.Parallel()
		requireRefused(t, bindingCase{profile: "kept-go-v9", pkg: other, kind: "sh_test rule", log: goTestLog},
			"package does not match its BEP target's module path")
	})
	t.Run("race-api-976", func(t *testing.T) {
		t.Parallel()
		requireRefused(t, bindingCase{pkg: other, kind: "sh_test rule", log: goTestLog}, "needs exact-head executed API results")
	})
}

func TestWrapperResultBindsOnlyThroughItsOwnLog(t *testing.T) {
	t.Parallel()
	requireRefused(t, bindingCase{kind: "sh_test rule", log: goTestLog, events: goTestEvents(apiPackage)},
		"only its own test.log shows its Go tests", "format test-log")
}

func TestResultOfAnotherKindIsRefused(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"", "genrule", "py_test rule", "sh_binary rule"} {
		t.Run(cmp.Or(kind, "no TargetConfigured"), func(t *testing.T) {
			t.Parallel()
			requireRefused(t, bindingCase{kind: kind, log: goTestLog}, "completed target binding")
		})
	}
}

func TestGoTestResultBindsAsBefore(t *testing.T) {
	t.Parallel()
	t.Run("test-log", func(t *testing.T) {
		t.Parallel()
		requireAccepted(t, bindingCase{kind: "go_test rule", log: goTestLog})
	})
	t.Run("go-json", func(t *testing.T) {
		t.Parallel()
		requireAccepted(t, bindingCase{kind: "go_test rule", log: goTestLog, events: goTestEvents(apiPackage)})
	})
	t.Run("events of another package", func(t *testing.T) {
		t.Parallel()
		requireRefused(t, bindingCase{kind: "go_test rule", log: goTestLog, events: goTestEvents("github.com/sjawhar/envoy/internal/dispatch/other")},
			"events contain another package")
	})
}

func TestARaceAPIResultOfAWrappedGoTestBindsAndReadsItsOwnLog(t *testing.T) {
	for _, kind := range []string{"sh_test rule", "go_test rule"} {
		for _, log := range []struct {
			name string
			text string
		}{{"framed", goTestLog}, {"plain", plainGoTestLog}} {
			t.Run(kind+"/"+log.name, func(t *testing.T) {
				obs, events := requireAccepted(t, bindingCase{kind: kind, log: log.text})
				if obs.BEP.Label != apiTestLabel || len(obs.Conversion) == 0 {
					t.Errorf("observation %+v, want the public label bound and converted", obs)
				}
				file, err := os.Open(events)
				if err != nil {
					t.Fatal(err)
				}
				defer file.Close()
				passed := false
				scanner := bufio.NewScanner(file)
				for scanner.Scan() {
					var event struct{ Package, Test, Action string }
					if err := json.Unmarshal(scanner.Bytes(), &event); err != nil {
						t.Fatal(err)
					}
					passed = passed || (event.Package == apiPackage && event.Test == "TestAlpha" && event.Action == "pass")
				}
				if err := scanner.Err(); err != nil {
					t.Fatal(err)
				}
				if !passed {
					t.Errorf("converted events hold no passing TestAlpha of %s", apiPackage)
				}
			})
		}
	}
}

func TestARaceAPIResultThatIsNoGoTestIsRefusedByName(t *testing.T) {
	for _, c := range []struct {
		name, kind, log, events string
		want                    []string
	}{
		{name: "a harness log", kind: "sh_test rule", log: shellTestLog,
			want: []string{"report api: " + apiTestLabel + " is an sh_test whose test.log is no Go test output of " + apiPackage, "incomplete go test report"}},
		{name: "a harness printing PASS without a test", kind: "sh_test rule", log: "checking the things\nPASS\n",
			want: []string{"is an sh_test", "no test's result"}},
		{name: "producer events instead of the wrapper's log", kind: "sh_test rule", log: goTestLog, events: goTestEvents(apiPackage),
			want: []string{"is an sh_test", "format test-log"}},
		{name: "another rule kind", kind: "py_test rule", log: goTestLog,
			want: []string{"BEP result has no configured Go test"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			requireRefused(t, bindingCase{kind: c.kind, log: c.log, events: c.events}, c.want...)
		})
	}
}

func TestARaceAPIResultIsReadOnlyFromATestArm64LegsOwnArtifact(t *testing.T) {
	for _, c := range []struct {
		name, job, artifact string
		read                bool
	}{
		{name: "a test-arm64 leg's own artifact", job: "test-arm64 (3)", artifact: "bazel-bep-test-arm64-3", read: true},
		{name: "the deleted job", job: "envoy-go-race-api (leg 1)", artifact: "bazel-bep-test-arm64-1"},
		{name: "another test job", job: "test-x86_64 (1)", artifact: "bazel-bep-test-x86_64-1"},
		{name: "another leg's artifact", job: "test-arm64 (2)", artifact: "bazel-bep-test-arm64-1"},
		{name: "no leg number", job: "test-arm64", artifact: "bazel-bep-test-arm64-"},
		{name: "a called-workflow prefix", job: "ci / test-arm64 (1)", artifact: "bazel-bep-test-arm64-1"},
	} {
		t.Run(c.name, func(t *testing.T) {
			cse := bindingCase{kind: "sh_test rule", log: goTestLog, job: c.job, artifact: c.artifact}
			if c.read {
				requireAccepted(t, cse)
				return
			}
			requireRefused(t, cse, "race report api needs exact-head executed API results from the BEP artifact of a test-arm64 leg")
		})
	}
}

const docsPackage = "github.com/sjawhar/envoy/internal/dispatch/docs"

func writeEvents(t *testing.T, lines ...string) string {
	t.Helper()
	name := filepath.Join(t.TempDir(), "events.jsonl")
	if err := os.WriteFile(name, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return name
}

// passingDocs are the events of one passing test of docsPackage and the package's result.
var passingDocs = []string{
	`{"Action":"start","Package":"` + docsPackage + `"}`,
	`{"Action":"run","Package":"` + docsPackage + `","Test":"TestA"}`,
	`{"Action":"pass","Package":"` + docsPackage + `","Test":"TestA","Elapsed":0.1}`,
	`{"Action":"pass","Package":"` + docsPackage + `","Elapsed":0.2}`,
}

// go test -json reports the build of a package's test binary under its ImportPath, with no
// Package; these events must not count as test events.
func TestInspectEventsReadsATestBinarysBuildEventsAsNoTestEvent(t *testing.T) {
	t.Parallel()
	for _, importPath := range []string{docsPackage, docsPackage + ".test", docsPackage + " [" + docsPackage + ".test]"} {
		build := `{"ImportPath":"` + importPath + `","Action":"build-output","Output":"# ` + importPath + `\ncheckfinalizers: queue: 0 finalizers + 0 cleanups\n"}`
		events, terminal, tests, failed, err := inspectEvents(writeEvents(t, append([]string{build}, passingDocs...)...), docsPackage, false)
		if err != nil || events != len(passingDocs) || terminal != "pass" || tests != 1 || failed != 0 {
			t.Errorf("%s: events=%d terminal=%q tests=%d failed=%d err=%v, want %d events, pass, 1 test, 0 failed", importPath, events, terminal, tests, failed, err, len(passingDocs))
		}
	}
}

// A test binary that does not build fails its package with no test-level fail event, and its
// report is refused as before.
func TestInspectEventsRefusesAFailedBuild(t *testing.T) {
	t.Parallel()
	variant := docsPackage + " [" + docsPackage + ".test]"
	name := writeEvents(t,
		`{"ImportPath":"`+variant+`","Action":"build-output","Output":"# `+variant+`\ndocs_test.go:1:1: undefined: x\n"}`,
		`{"ImportPath":"`+variant+`","Action":"build-fail"}`,
		`{"Action":"start","Package":"`+docsPackage+`"}`,
		`{"Action":"output","Package":"`+docsPackage+`","Output":"FAIL\t`+docsPackage+` [build failed]\n"}`,
		`{"Action":"fail","Package":"`+docsPackage+`","Elapsed":0,"FailedBuild":"`+variant+`"}`,
	)
	if _, _, _, _, err := inspectEvents(name, docsPackage, false); err == nil || !strings.Contains(err.Error(), "package failed without test-level fail events") {
		t.Errorf("err = %v, want the refusal of a package failure with no test-level fail event", err)
	}
}

func TestInspectEventsRefusesAnotherPackagesBuildEvent(t *testing.T) {
	t.Parallel()
	other := "github.com/sjawhar/envoy/internal/dispatch/api"
	build := `{"ImportPath":"` + other + `.test","Action":"build-output","Output":"# ` + other + `.test\n"}`
	if _, _, _, _, err := inspectEvents(writeEvents(t, append([]string{build}, passingDocs...)...), docsPackage, false); err == nil || !strings.Contains(err.Error(), "build of another package") {
		t.Errorf("err = %v, want the refusal of another package's build event", err)
	}
}

// A report's package is read against the module layout of the commit it ran on: the modules that
// commit's go.work uses, each named by its own go.mod. A target of a module go.work gains binds with
// no edit to the reader, and the same target on a commit whose go.work lacks the module is refused.
func TestAReportIsReadAgainstTheModulesItsCommitsGoWorkUses(t *testing.T) {
	t.Parallel()
	const (
		label = "//packages/github/internal/pgschema:pgschema_test"
		pkg   = "github.com/sjawhar/legion/github/internal/pgschema"
	)
	t.Run("a module the commit's go.work uses", func(t *testing.T) {
		t.Parallel()
		withGitHub := maps.Clone(fixtureModules)
		withGitHub["packages/github"] = "github.com/sjawhar/legion/github"
		requireAccepted(t, bindingCase{profile: "kept-go-v9", pkg: pkg, label: label, modules: withGitHub, kind: "go_test rule", log: goTestLog})
	})
	t.Run("a module the commit's go.work does not use", func(t *testing.T) {
		t.Parallel()
		requireRefused(t, bindingCase{profile: "kept-go-v9", pkg: pkg, label: label, kind: "go_test rule", log: goTestLog},
			"target "+label+" is in no module the commit's go.work uses")
	})
}

// A module inside another's directory names the packages under it, whatever its module path, and
// a package is under the module whose path is its import path's longest prefix, wherever that
// module's directory is.
func TestTheModuleLayoutNamesAPackageByItsInnermostModule(t *testing.T) {
	t.Parallel()
	gitDir, commit := layoutRepo(t, map[string]string{
		"packages/envoy":       "github.com/sjawhar/envoy",
		"packages/envoy/infra": "example.com/infra",
		"modules/inner":        "github.com/sjawhar/envoy/x",
	})
	src, err := newSourceRepo(context.Background(), "", gitDir, false)
	if err != nil {
		t.Fatal(err)
	}
	layout, err := src.layout(context.Background(), commit)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ label, pkg, directory string }{
		{"//packages/envoy/infra/gcp:gcp_test", "example.com/infra/gcp", "packages/envoy/infra/gcp"},
		{"//modules/inner/y:y_test", "github.com/sjawhar/envoy/x/y", "modules/inner/y"},
		{"//packages/envoy/internal/dispatch/api:api_test", apiPackage, "packages/envoy/internal/dispatch/api"},
	} {
		if got, err := layout.packageForLabel(c.label); err != nil || got != c.pkg {
			t.Errorf("packageForLabel(%s) = %q, %v; want %q", c.label, got, err, c.pkg)
		}
		if got, err := layout.packageDirectory(c.pkg); err != nil || got != c.directory {
			t.Errorf("packageDirectory(%s) = %q, %v; want %q", c.pkg, got, err, c.directory)
		}
	}
	if got, err := layout.packageDirectory("internal/dispatch/api"); err != nil || got != "packages/envoy/internal/dispatch/api" {
		t.Errorf("an Envoy-relative package reads as %q, %v; want its directory under packages/envoy", got, err)
	}
}
