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

// goTestEvents is what the producer keeps as go-json events for goTestLog's result.
const goTestEvents = `{"Action":"start","Package":"` + apiPackage + `"}
{"Action":"run","Package":"` + apiPackage + `","Test":"TestAlpha"}
{"Action":"pass","Package":"` + apiPackage + `","Test":"TestAlpha","Elapsed":0.25}
{"Action":"run","Package":"` + apiPackage + `","Test":"TestBeta"}
{"Action":"pass","Package":"` + apiPackage + `","Test":"TestBeta","Elapsed":0.5}
{"Action":"pass","Package":"` + apiPackage + `","Elapsed":1.5}
`

type object = map[string]any

// bindingCase is one report bound to one executed BEP result, using the test-arm64 leg's
// artifact and its ordinary/bep.json, testlogs and Go events layout. Both wrapper evidence and
// current producer binding use this fixture.
type bindingCase struct {
	kind   string // the target kind its TargetConfigured event names
	log    string
	events string // a go-json report when set, otherwise a test-log report
}

// prepare writes the source members and runs prepareReports on a manifest that validate accepts,
// as diagnose does after extracting those members.
func (c bindingCase) prepare(t *testing.T) (*invocation, []string, error) {
	t.Helper()
	if _, err := exec.LookPath("go"); err != nil {
		t.Fatalf("the reader converts a test.log with go tool test2json, and no go is on PATH: %v", err)
	}
	dir := t.TempDir()
	source := sourceInput{Key: "head-tests", RunID: 1, Attempt: 1, HeadSHA: fixtureHead, JobID: 11,
		JobName:  "test-arm64 (2)",
		Artifact: &artifactInput{ID: 101, Name: "bazel-bep-test-arm64-2", SHA256: strings.Repeat("4", 64), Bytes: 1}}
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

	id := bep.ResultID{Label: apiTestLabel, Configuration: fixtureConfig, Run: 1, Shard: 1, Attempt: 1}
	logSuffix := "packages/envoy/internal/dispatch/api/api_test/test.log"
	logRef := write("ordinary/testlogs/"+logSuffix, c.log)
	logSum := sha256.Sum256([]byte(c.log))
	configuration := object{"id": id.Configuration}
	resultID := object{"label": id.Label, "configuration": configuration, "run": id.Run, "shard": id.Shard, "attempt": id.Attempt}
	events := []object{{"id": object{"started": object{}}, "started": object{"uuid": "fixture", "command": "test"}},
		{"id": object{"targetConfigured": object{"label": id.Label}}, "configured": object{"targetKind": c.kind}}}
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
	report := reportInput{Name: "api", Side: "head", Package: apiPackage, Format: "test-log", Data: logRef, Configuration: "race",
		BEP: &bepBinding{Stream: write("ordinary/bep.json", stream.String()), Result: id, Log: logRef}}
	if c.events != "" {
		row, err := json.Marshal(object{"id": resultID, "events": "api_test.jsonl"})
		if err != nil {
			t.Fatal(err)
		}
		executed := write("ordinary/go-test-events/bazel/leg/executed.jsonl", string(row)+"\n")
		report.Format, report.Data, report.BEP.Executed = "go-json", write("ordinary/go-test-events/api_test.jsonl", c.events), &executed
	}

	m := &proofManifest{Schema: 1, Repository: proofRepository, Profile: "race-api-976", HeadSHA: fixtureHead, Reports: []reportInput{report},
		Binding: consumerBinding{Consumer: "fixture", Population: "one executed API result"}}
	m.Race = &raceInput{TestList: write("api-list.txt", "TestAlpha\nTestBeta\n"), ParallelTest: "TestAlpha", PassLog: logRef}
	m.Sources = []sourceInput{source}
	files.specs[source.Key] = source
	if err := m.validate(); err != nil {
		t.Fatalf("fixture manifest: %v", err)
	}
	record := &invocation{output: t.TempDir()}
	// The fixture binds no measurement commit, so prepareReports reads no source repository.
	prepared, err := prepareReports(context.Background(), m, files, nil, t.TempDir(), record)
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

func TestGoTestResultBindsAsBefore(t *testing.T) {
	t.Parallel()
	t.Run("test-log", func(t *testing.T) {
		t.Parallel()
		requireAccepted(t, bindingCase{kind: "go_test rule", log: goTestLog})
	})
	t.Run("go-json", func(t *testing.T) {
		t.Parallel()
		requireAccepted(t, bindingCase{kind: "go_test rule", log: goTestLog, events: goTestEvents})
	})
}

// verifyOutputBinding holds the member and the stream to one producer itself: an output of the
// same path and bytes in another job's artifact is refused.
func TestVerifyOutputBindingRefusesAMemberOfAnotherProducer(t *testing.T) {
	t.Parallel()
	member := "testlogs/packages/contracts/bun_test/test.xml"
	name := filepath.Join(t.TempDir(), "test.xml")
	if err := os.WriteFile(name, []byte("<testsuites/>\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	result := &bep.TestResult{Outputs: []bep.File{{Name: "test.xml", URI: "file:///b/execroot/_main/bazel-out/k8-fastbuild/" + member}}}
	for _, c := range []struct {
		name string
		job  int64
		want string
	}{
		{"the stream's own job", 11, ""},
		{"another job", 12, "BEP and test.xml have different source producers"},
	} {
		files := &sourceFiles{paths: map[inputRef]string{{"other", member}: name}, specs: map[string]sourceInput{
			"leg":   {Key: "leg", RunID: 1, Attempt: 1, JobID: 11, HeadSHA: fixtureHead},
			"other": {Key: "other", RunID: 1, Attempt: 1, JobID: c.job, HeadSHA: fixtureHead},
		}}
		err := verifyOutputBinding(files, inputRef{"leg", "bep.json"}, inputRef{"other", member}, result, "test.xml")
		if c.want == "" && err != nil || c.want != "" && (err == nil || err.Error() != c.want) {
			t.Errorf("%s: %v, want %q", c.name, err, c.want)
		}
	}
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
