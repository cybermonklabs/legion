package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/legion/tools/bazelci/bep"
)

type reportObservation struct {
	Name        string        `json:"name"`
	Side        string        `json:"side"`
	Package     string        `json:"package"`
	BEP         *bep.ResultID `json:"bep_result,omitempty"`
	Conversion  []string      `json:"conversion,omitempty"`
	Events      int           `json:"events"`
	Terminal    string        `json:"terminal"`
	FailedTests int           `json:"failed_tests,omitempty"`
	SHA256      string        `json:"sha256"`
}

func sameProducer(files *sourceFiles, a, b inputRef) bool {
	x, y := files.specs[a.Source], files.specs[b.Source]
	return x.Key != "" && y.Key != "" && x.RunID == y.RunID && x.Attempt == y.Attempt && x.JobID == y.JobID && x.HeadSHA == y.HeadSHA
}

// An sh_test may be a Go test's public wrapper: the tools, tagged, checked and deadline
// wrappers in bazel/go/defs.bzl, or a two-build scenario in packages/envoy/scripts/defs.bzl.
// Its own test.log contains the inner binary's output under the public label; no inner result
// is required in the BEP. A shell harness is also an sh_test, so this rule kind alone establishes
// no Go test: prepareReports accepts it only through its own log with Go test-level results.
const (
	goTestKind  = "go_test rule"
	wrapperKind = "sh_test rule"
)

// incompleteInvocation says the build events are no complete invocation: they have no start, no
// finish with an exit code, or no last message.
func incompleteInvocation(s *bep.Stream) bool {
	return s.Started == nil || s.Finished == nil || !s.Finished.HasExitCode || !s.LastMessage
}

// executedResult finds the result of a complete invocation that ran in this invocation, not one
// missing, aborted or reused, with a status the profiles read.
func executedResult(stream *bep.Stream, id bep.ResultID) (*bep.TestResult, error) {
	if incompleteInvocation(stream) {
		return nil, fmt.Errorf("BEP invocation is incomplete")
	}
	results := make(map[bep.ResultID]*bep.TestResult, len(stream.TestResults))
	for i := range stream.TestResults {
		r := &stream.TestResults[i]
		if results[r.ID] != nil {
			return nil, fmt.Errorf("BEP repeats result %+v", r.ID)
		}
		results[r.ID] = r
	}
	for _, announced := range stream.AnnouncedTests {
		if results[announced] == nil {
			return nil, fmt.Errorf("BEP is missing announced result %+v", announced)
		}
	}
	r := results[id]
	if r == nil || !r.HasPayload || r.Aborted != nil || r.CachedLocally || r.ExecutionInfo.CachedRemotely {
		return nil, fmt.Errorf("BEP result %+v is missing, aborted or reused", id)
	}
	if r.Status != "PASSED" && r.Status != "FLAKY" && r.Status != "FAILED" {
		return nil, fmt.Errorf("BEP result %+v has unsupported status %q", id, r.Status)
	}
	return r, nil
}

// targetKinds says whether the result's label is configured as a go_test and as an sh_test, and
// whether its target completed in the result's configuration.
func targetKinds(stream *bep.Stream, id bep.ResultID) (goTest, shTest, completed bool) {
	for _, c := range stream.Configured {
		if c.Label == id.Label && c.TargetKind == goTestKind {
			goTest = true
		}
		if c.Label == id.Label && c.TargetKind == wrapperKind {
			shTest = true
		}
	}
	for _, c := range stream.Completed {
		if c.Label == id.Label && c.Configuration == id.Configuration && c.Aspect == "" && c.HasPayload && c.Aborted == nil {
			completed = true
		}
	}
	return goTest, shTest, completed
}

// findResult returns the bound executed result and whether it needs wrapper-log conversion.
func findResult(stream *bep.Stream, id bep.ResultID) (*bep.TestResult, bool, error) {
	r, err := executedResult(stream, id)
	if err != nil {
		return nil, false, err
	}
	goTest, shTest, completed := targetKinds(stream, id)
	if !(goTest || shTest) || !completed {
		return nil, false, fmt.Errorf("BEP result has no configured Go test (a go_test, or a wrapper's sh_test)/completed target binding")
	}
	return r, shTest && !goTest, nil
}

// verifyOutputBinding binds an archive member to the result's testActionOutput of that name: the
// member and the stream are of one producer, its path is the producer's testlogs layout of the
// output's URI, and its digest and length are those Bazel supplies.
func verifyOutputBinding(files *sourceFiles, stream, member inputRef, result *bep.TestResult, output string) error {
	if !sameProducer(files, stream, member) {
		what := output
		if output == "test.log" {
			// The Go profiles name their bound test.log the log.
			what = "log"
		}
		return fmt.Errorf("BEP and %s have different source producers", what)
	}
	name, err := files.get(member)
	if err != nil {
		return err
	}
	var selected *bep.File
	for i := range result.Outputs {
		if result.Outputs[i].Name == output {
			if selected != nil {
				return fmt.Errorf("BEP result has multiple %s outputs", output)
			}
			selected = &result.Outputs[i]
		}
	}
	if selected == nil {
		return fmt.Errorf("BEP result has no %s output", output)
	}
	u, err := url.Parse(selected.URI)
	if err != nil || u.Scheme != "file" || !strings.Contains(u.Path, "/testlogs/") {
		return fmt.Errorf("%s URI does not match the producer's file/testlogs layout", output)
	}
	_, suffix, _ := strings.Cut(u.Path, "/testlogs/")
	expected := path.Join(path.Dir(stream.Member), "testlogs", suffix)
	if member.Member != expected {
		return fmt.Errorf("%s member %q does not match producer path %q", output, member.Member, expected)
	}
	digest, size, err := hashFile(name)
	if err != nil {
		return err
	}
	if selected.Digest != "" && selected.Digest != digest {
		return fmt.Errorf("%s differs from BEP output digest", output)
	}
	if selected.Length < 0 || ((selected.Length > 0 || selected.Digest != "") && selected.Length != size) {
		return fmt.Errorf("%s differs from BEP output length", output)
	}
	return nil
}

// The producer copies the original proto ID into executed.jsonl, including its configuration
// object. This is an association file, not another build-event parser.
func verifyEventsMapping(files *sourceFiles, r reportInput) error {
	b := r.BEP
	if !sameProducer(files, b.Stream, r.Data) || !sameProducer(files, b.Stream, *b.Executed) {
		return fmt.Errorf("events and BEP have different source producers")
	}
	name, err := files.get(*b.Executed)
	if err != nil {
		return err
	}
	f, err := os.Open(name)
	if err != nil {
		return err
	}
	defer f.Close()
	d := json.NewDecoder(f)
	matches := 0
	for {
		var row struct {
			ID struct {
				Label         string `json:"label"`
				Configuration struct {
					ID string `json:"id"`
				} `json:"configuration"`
				Run     int32 `json:"run"`
				Shard   int32 `json:"shard"`
				Attempt int32 `json:"attempt"`
			} `json:"id"`
			Events string `json:"events"`
		}
		err := d.Decode(&row)
		if err == io.EOF {
			break
		}
		if err != nil {
			return fmt.Errorf("executed.jsonl: %w", err)
		}
		id := bep.ResultID{Label: row.ID.Label, Configuration: row.ID.Configuration.ID, Run: row.ID.Run, Shard: row.ID.Shard, Attempt: row.ID.Attempt}
		if id != b.Result {
			continue
		}
		if !validMember(row.Events) {
			return fmt.Errorf("executed mapping has invalid events path")
		}
		root := path.Dir(path.Dir(path.Dir(b.Executed.Member)))
		if path.Join(root, row.Events) != r.Data.Member {
			return fmt.Errorf("executed mapping names another report")
		}
		matches++
	}
	if matches != 1 {
		return fmt.Errorf("executed mapping has %d matching results, expected one", matches)
	}
	return nil
}

func convertLog(ctx context.Context, log, dst, pkg string, duration time.Duration) error {
	in, err := os.Open(log)
	if err != nil {
		return err
	}
	out, err := openPrivate(dst)
	if err != nil {
		return errors.Join(err, in.Close())
	}
	cmd := exec.CommandContext(ctx, "go", "tool", "test2json", "-t", "-p", pkg)
	cmd.Env = childEnv("GOTOOLCHAIN=local", "GOPROXY=off", "GOSUMDB=off")
	cmd.Stdin, cmd.Stdout, cmd.Stderr = in, out, os.Stderr
	err = cmd.Run()
	if err := errors.Join(err, in.Close(), out.Close()); err != nil {
		return err
	}
	// Convert once per result; only conversion-time fields and package duration change.
	in, err = os.Open(dst)
	if err != nil {
		return err
	}
	normalized := dst + ".normalized"
	out, err = openPrivate(normalized)
	if err != nil {
		return errors.Join(err, in.Close())
	}
	d, encoder := json.NewDecoder(in), json.NewEncoder(out)
	for {
		var event map[string]json.RawMessage
		err = d.Decode(&event)
		if err == io.EOF {
			err = nil
			break
		}
		if err != nil {
			break
		}
		delete(event, "Time")
		if len(event["Test"]) == 0 && (string(event["Action"]) == `"pass"` || string(event["Action"]) == `"fail"` || string(event["Action"]) == `"skip"`) {
			event["Elapsed"], err = json.Marshal(duration.Seconds())
			if err != nil {
				break
			}
		}
		if err = encoder.Encode(event); err != nil {
			break
		}
	}
	if err := errors.Join(err, in.Close(), out.Close()); err != nil {
		return err
	}
	return os.Rename(normalized, dst)
}

// inspectEvents reads a report's test2json events: their count, the package's terminal action,
// and of the tests' own results how many there are and how many failed.
func inspectEvents(name, pkg string, timed bool) (events int, terminal string, tests, failedTests int, err error) {
	f, err := os.Open(name)
	if err != nil {
		return 0, "", 0, 0, err
	}
	defer func() { err = errors.Join(err, f.Close()) }()
	d := json.NewDecoder(bufio.NewReader(f))
	for {
		var e struct {
			Package    string
			ImportPath string
			Test       string
			Action     string
			Elapsed    *float64
			Output     string
		}
		err = d.Decode(&e)
		if err == io.EOF {
			err = nil
			break
		}
		if err != nil {
			return
		}
		// go test -json reports the build of the package's test binary under its ImportPath, with
		// no Package. Such an event is no test event; a failed build still fails the package below.
		if e.Package == "" && (e.Action == "build-output" || e.Action == "build-fail") {
			if e.ImportPath != pkg && e.ImportPath != pkg+".test" && e.ImportPath != pkg+" ["+pkg+".test]" {
				err = fmt.Errorf("events contain a build of another package %q", e.ImportPath)
				return
			}
			continue
		}
		if e.Package != pkg || e.Action == "" || strings.Contains(e.Output, "(cached)") {
			err = fmt.Errorf("events contain another package, cached data or no action")
			return
		}
		events++
		if e.Action == "pass" || e.Action == "fail" || e.Action == "skip" {
			if e.Test == "" {
				if terminal != "" {
					err = fmt.Errorf("multiple package results in one report")
					return
				}
				terminal = e.Action
			} else {
				tests++
				if e.Action == "fail" {
					failedTests++
				}
				if timed && (e.Elapsed == nil || *e.Elapsed < 0) {
					err = fmt.Errorf("test result lacks its own nonnegative Elapsed; -t is required")
					return
				}
			}
		}
	}
	switch {
	case events == 0 || terminal == "":
		err = fmt.Errorf("empty or incomplete go test report")
	case terminal == "fail" && failedTests == 0:
		err = fmt.Errorf("package failed without test-level fail events")
	case terminal != "fail" && failedTests > 0:
		err = fmt.Errorf("test-level fail events disagree with package terminal %s", terminal)
	}
	return
}

// goModules is the provider's known workspace module layout, most specific directory first.
var goModules = []struct{ directory, importPath string }{
	{"packages/daemon", "github.com/sjawhar/legion/daemon"},
	{"packages/envoy/infra", "github.com/sjawhar/envoy/infra"},
	{"packages/envoy", "github.com/sjawhar/envoy"},
	{"tools", "github.com/sjawhar/legion/tools"},
}

// envoyPrefix is the module prefix kept.py strips: an Envoy package is named relative to it.
const envoyPrefix = "github.com/sjawhar/envoy/"

func packageForLabel(label string) (string, error) {
	directory, err := labelDirectory(label)
	if err != nil {
		return "", err
	}
	for _, module := range goModules {
		if directory == module.directory {
			return module.importPath, nil
		}
		if suffix, ok := strings.CutPrefix(directory, module.directory+"/"); ok {
			return module.importPath + "/" + suffix, nil
		}
	}
	return "", fmt.Errorf("target %s is outside the provider's known workspace module layout", label)
}

func labelDirectory(label string) (string, error) {
	target, ok := strings.CutPrefix(label, "//")
	if !ok {
		return "", fmt.Errorf("report needs a repository-local Go target")
	}
	directory, _, ok := strings.Cut(target, ":")
	if !ok {
		return "", fmt.Errorf("Go target has no explicit rule name")
	}
	return directory, nil
}

// packageDirectory is the repository directory of a comparator package name: an Envoy package
// relative to envoyPrefix, any other package by its full import path in goModules.
func packageDirectory(pkg string) (string, error) {
	if !strings.HasPrefix(pkg, "github.com/") {
		pkg = envoyPrefix + pkg
	}
	for _, module := range goModules {
		directory := ""
		if pkg == module.importPath {
			directory = module.directory
		} else if suffix, ok := strings.CutPrefix(pkg, module.importPath+"/"); ok {
			directory = module.directory + "/" + suffix
		}
		if directory != "" {
			if !validMember(directory) {
				return "", fmt.Errorf("package %s has no valid repository directory", pkg)
			}
			return directory, nil
		}
	}
	return "", fmt.Errorf("package %s is outside the provider's known workspace module layout", pkg)
}

// raceAPILeg says the source is the BEP artifact of a leg of ci.yaml's test-arm64 job, the legs
// that run the Dispatch API's race tests (api_test and its parts, race = "on", no class tag): the
// job is named `test-arm64 (<leg>)`, as GitHub names a leg of its matrix, and the artifact is the
// one that leg uploads, `bazel-bep-test-arm64-<leg>` (ci.yaml's step "Keep this leg's evidence").
// acquireSource holds the job to the run and the artifact to the job.
func raceAPILeg(s sourceInput) bool {
	rest, ok := strings.CutPrefix(s.JobName, "test-arm64 (")
	if !ok {
		return false
	}
	leg, ok := strings.CutSuffix(rest, ")")
	if !ok || leg == "" || leg[0] == '0' {
		return false
	}
	for _, digit := range leg {
		if digit < '0' || digit > '9' {
			return false
		}
	}
	return s.Artifact != nil && s.Artifact.Name == "bazel-bep-test-arm64-"+leg
}

type reportDataKey struct {
	source sourcePhysicalID
	member string
}

// preparedReport is one validated executed report: its manifest entry, its source, the events
// file the readers consume and, for a BEP binding, its stream.
type preparedReport struct {
	input  reportInput
	source sourceInput
	path   string
	stream *bep.Stream
}

// comparisonPackage is a report's package as the comparators name it: Envoy-relative, any other
// package by its full import path.
func comparisonPackage(r reportInput) string {
	return strings.TrimPrefix(r.Package, envoyPrefix)
}

func prepareReports(ctx context.Context, m *proofManifest, files *sourceFiles, src *sourceRepo, scratch string, record *invocation) ([]preparedReport, error) {
	seen := make(map[string]bool)
	data := make(map[reportDataKey]string)
	streams := make(map[inputRef]*bep.Stream)
	measured := false
	prepared := make([]preparedReport, 0, len(m.Reports))
	for i, r := range m.Reports {
		s := files.specs[r.Data.Source]
		switch {
		case r.Side == "head" && s.HeadSHA == m.HeadSHA, r.Side == "base" && s.HeadSHA == m.BaseSHA:
		case r.Side == "base" && s.HeadSHA == m.Binding.MeasurementCommit:
			measured = true
		default:
			return nil, fmt.Errorf("report %s source head is not its declared comparison side", r.Name)
		}
		if m.Profile == "race-api-976" && (r.Side != "head" || r.BEP == nil || r.Package != "github.com/sjawhar/envoy/internal/dispatch/api" || !raceAPILeg(files.specs[r.BEP.Stream.Source]) || !strings.HasPrefix(r.BEP.Result.Label, "//packages/envoy/internal/dispatch/api:")) {
			return nil, fmt.Errorf("race report %s needs exact-head executed API results from the BEP artifact of a test-arm64 leg: job test-arm64 (<leg>), artifact bazel-bep-test-arm64-<leg>", r.Name)
		}
		dk := reportDataKey{source: physicalSourceID(s), member: r.Data.Member}
		if first, ok := data[dk]; ok {
			return nil, fmt.Errorf("report %s repeats report %s's bound input: each report needs its own individual run or result", r.Name, first)
		}
		data[dk] = r.Name
		name, err := files.get(r.Data)
		if err != nil {
			return nil, err
		}
		obs := reportObservation{Name: r.Name, Side: r.Side, Package: r.Package}
		var result *bep.TestResult
		var stream *bep.Stream
		var wrapped bool
		if b := r.BEP; b != nil {
			expectedPackage, err := packageForLabel(b.Result.Label)
			if err != nil {
				return nil, err
			}
			if r.Package != expectedPackage {
				return nil, fmt.Errorf("report %s package does not match its BEP target's module path", r.Name)
			}
			streamPath, err := files.get(b.Stream)
			if err != nil {
				return nil, err
			}
			stream = streams[b.Stream]
			if stream == nil {
				stream, err = bep.ReadFile(streamPath)
				if err != nil {
					return nil, err
				}
				streams[b.Stream] = stream
			}
			result, wrapped, err = findResult(stream, b.Result)
			if err != nil {
				return nil, fmt.Errorf("report %s: %w", r.Name, err)
			}
			if wrapped && r.Format != "test-log" {
				return nil, fmt.Errorf("report %s: %s is an sh_test, a wrapped go_test's public test, and only its own test.log shows its Go tests: give the report format test-log", r.Name, b.Result.Label)
			}
			identity := fmt.Sprintf("%s/%d/%d/%d/%s/%+v", r.Side, s.RunID, s.Attempt, s.JobID, b.Stream.Member, b.Result)
			if seen[identity] {
				return nil, fmt.Errorf("same executed result supplied more than once on one comparison side")
			}
			seen[identity] = true
			if err := verifyOutputBinding(files, b.Stream, b.Log, result, "test.log"); err != nil {
				return nil, err
			}
			obs.BEP = &b.Result
			if r.Format == "test-log" {
				if r.Data != b.Log {
					return nil, fmt.Errorf("test-log data must be the bound result's log")
				}
				if result.Duration <= 0 {
					return nil, fmt.Errorf("conversion needs positive BEP attempt duration")
				}
				converted := filepath.Join(scratch, fmt.Sprintf("report-%d.jsonl", i))
				if err := convertLog(ctx, name, converted, r.Package, result.Duration); err != nil {
					return nil, err
				}
				name = converted
				obs.Conversion = []string{"go", "tool", "test2json", "-t", "-p", r.Package}
				if err := record.inventory("test2json-derived", r.Data.Source, r.Name, name); err != nil {
					return nil, err
				}
			} else if err := verifyEventsMapping(files, r); err != nil {
				return nil, err
			}
		} else {
			count := false
			if len(r.NativeCommand) < 3 || r.NativeCommand[0] != "go" || r.NativeCommand[1] != "test" || !slices.Contains(r.NativeCommand, "-json") {
				return nil, fmt.Errorf("native report needs its actual go test -json command")
			}
			for _, arg := range r.NativeCommand[2:] {
				if strings.HasPrefix(arg, "-count") {
					if arg != "-count=1" {
						return nil, fmt.Errorf("native producer must pass only -count=1")
					}
					count = true
				}
			}
			if !count {
				return nil, fmt.Errorf("native producer must pass -count=1")
			}
		}
		var tests int
		obs.Events, obs.Terminal, tests, obs.FailedTests, err = inspectEvents(name, r.Package, m.Profile == "race-api-976")
		if err == nil && wrapped && tests == 0 {
			err = fmt.Errorf("its events hold no test's result")
		}
		if err != nil {
			if wrapped {
				err = fmt.Errorf("%s is an sh_test whose test.log is no Go test output of %s, so it is no wrapped go_test's result: %w", r.BEP.Result.Label, r.Package, err)
			}
			return nil, fmt.Errorf("report %s: %w", r.Name, err)
		}
		if result != nil {
			if (result.Status == "FAILED") != (obs.Terminal == "fail") {
				return nil, fmt.Errorf("report %s: BEP status %s disagrees with package terminal %s", r.Name, result.Status, obs.Terminal)
			}
		}
		if m.Profile == "race-api-976" && (obs.Terminal != "pass" || obs.FailedTests != 0 || result.Status == "FAILED") {
			return nil, fmt.Errorf("report %s: race model requires passing BEP and event results (status %s, terminal %s, %d failed tests)", r.Name, result.Status, obs.Terminal, obs.FailedTests)
		}
		obs.SHA256, _, err = hashFile(name)
		if err != nil {
			return nil, err
		}
		record.Reports = append(record.Reports, obs)
		if err := record.save(); err != nil {
			return nil, err
		}
		prepared = append(prepared, preparedReport{input: r, source: s, path: name, stream: stream})
	}
	if measured {
		if err := verifyMeasurement(ctx, m, src); err != nil {
			return nil, err
		}
	}
	if m.Profile == "race-api-976" {
		for ref, stream := range streams {
			for _, result := range stream.TestResults {
				if !strings.HasPrefix(result.ID.Label, "//packages/envoy/internal/dispatch/api:") {
					continue
				}
				bound := false
				for _, report := range m.Reports {
					if report.BEP.Stream == ref && report.BEP.Result == result.ID {
						bound = true
						break
					}
				}
				if !bound {
					return nil, fmt.Errorf("API result %+v has no individual executed report", result.ID)
				}
			}
		}
	}
	return prepared, nil
}

// verifyMeasurement reads the bound measurement commit itself: a measurement report stands on the
// base side only for a commit whose sole parent is the exact merge base, base_sha, and whose every
// changed file is a BUILD file that only adds the `external` tag to test rules.
func verifyMeasurement(ctx context.Context, m *proofManifest, src *sourceRepo) error {
	b := m.Binding
	if b.OriginalBaseSHA != m.BaseSHA {
		return fmt.Errorf("a measurement report needs binding original_base_sha equal to base_sha")
	}
	commit, err := src.commit(ctx, b.MeasurementCommit)
	if err != nil {
		return err
	}
	if len(commit.Parents) != 1 || commit.Parents[0] != m.BaseSHA {
		return fmt.Errorf("measurement commit %s has parents %v, not the sole parent %s", b.MeasurementCommit, commit.Parents, m.BaseSHA)
	}
	changes, err := src.measurementFiles(ctx, m.BaseSHA, b.MeasurementCommit)
	if err != nil {
		return err
	}
	if other := otherPaths(changes); len(other) > 0 {
		return fmt.Errorf("measurement commit %s changes more than an external tag: %s", b.MeasurementCommit, strings.Join(other, "; "))
	}
	return nil
}

// absenceObservation is a changed package that has no base report because the provider found no
// test target for it at the bound base commits.
type absenceObservation struct {
	Package   string   `json:"package"`
	Directory string   `json:"directory"`
	Commits   []string `json:"commits"`
}

// keptPopulation checks that the reports cover the complete changed-package list and returns the
// comparator's base and head paths. A package with no base report stands only where the base
// commit's own tree shows no test target for it: kept.py then prints its UNKNOWN base line.
func keptPopulation(ctx context.Context, m *proofManifest, reports []preparedReport, src *sourceRepo, record *invocation) (base, head []string, err error) {
	populations := map[string]map[string]bool{"base": {}, "head": {}}
	for _, p := range reports {
		pkg := comparisonPackage(p.input)
		if !slices.Contains(m.Options.Packages, pkg) {
			return nil, nil, fmt.Errorf("report package %s is absent from complete changed-package list", pkg)
		}
		populations[p.input.Side][pkg] = true
		if p.input.Side == "base" {
			base = append(base, p.path)
		} else {
			head = append(head, p.path)
		}
	}
	commits := []string{m.BaseSHA}
	if o := m.Binding.OriginalBaseSHA; o != "" && o != m.BaseSHA {
		commits = append(commits, o)
	}
	for _, pkg := range m.Options.Packages {
		if !populations["head"][pkg] {
			return nil, nil, fmt.Errorf("UNKNOWN %s head: no executed head report", pkg)
		}
		absent := !populations["base"][pkg]
		if absent {
			directory, err := packageDirectory(pkg)
			if err != nil {
				return nil, nil, fmt.Errorf("UNKNOWN %s base: no executed base report: %w", pkg, err)
			}
			for _, commit := range commits {
				evidence, err := src.testTargetEvidence(ctx, commit, directory)
				if err != nil {
					return nil, nil, fmt.Errorf("UNKNOWN %s base: no executed base report: %w", pkg, err)
				}
				if len(evidence) > 0 {
					return nil, nil, fmt.Errorf("UNKNOWN %s base: no executed base report, and %s has its test target (%s)", pkg, commit, strings.Join(evidence, ", "))
				}
			}
			record.AbsentBase = append(record.AbsentBase, absenceObservation{Package: pkg, Directory: directory, Commits: commits})
			if err := record.save(); err != nil {
				return nil, nil, err
			}
		}
		for _, seed := range m.Binding.Seeds {
			for _, side := range []string{"base", "head"} {
				if side == "base" && absent {
					continue
				}
				bound := slices.ContainsFunc(reports, func(p preparedReport) bool {
					return p.input.Side == side && comparisonPackage(p.input) == pkg && p.input.Seed != nil && *p.input.Seed == seed
				})
				if !bound {
					return nil, nil, fmt.Errorf("UNKNOWN %s %s seed %d: missing report", pkg, side, seed)
				}
			}
		}
	}
	return base, head, nil
}
