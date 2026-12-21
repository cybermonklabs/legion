package main

import (
	"archive/zip"
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/tools/bazelci/bep"
	gh "github.com/sjawhar/legion/tools/bazelci/github"
)

const (
	bunBaseSHA = "1111111111111111111111111111111111111111"
	bunHeadSHA = "2222222222222222222222222222222222222222"
	// The contracts leg: its artifact, job, bun_test target and the target's test.xml.
	contractsLeg    = "bazel-bep-contracts-contracts-1"
	contractsJob    = "contracts / contracts (leg 1)"
	contractsLabel  = "//packages/contracts:bun_test"
	contractsXML    = "testlogs/packages/contracts/bun_test/test.xml"
	contractsConfig = "k8-fastbuild-cfg"
	// The third leg of the x86_64 test job, as a current leg uploads it.
	currentLeg = "bazel-bep-test-x86_64-3"
	currentJob = "test-x86_64 (3)"
	// The pi-shared wrapper job and its report, with the reader's upload step.
	sharedJob    = "pi-shared / pi-shared"
	sharedReport = "packages/pi-shared/test.xml"
)

// The jobs' times bracket the leg's Bazel command, which starts at legStart.
var (
	jobStart = time.Date(2026, 12, 8, 3, 0, 0, 0, time.UTC)
	legStart = jobStart.Add(10 * time.Minute)
)

type bunCase struct{ name, status string }

// bunSuite is a file's tests.
type bunSuite struct {
	file  string
	cases []bunCase
}

// junit is a report as bun 1.4.4's JUnit reporter writes it of one file: see junitSuites.
func junit(file string, cases ...bunCase) string {
	return junitSuites(bunSuite{file, cases})
}

// junitSuites is a report as bun 1.4.4's JUnit reporter writes it: each file's suite, holding each
// test, a test named `<describe> > <test>` inside its describe's suite.
func junitSuites(suites ...bunSuite) string {
	var b strings.Builder
	tests := 0
	for _, s := range suites {
		tests += len(s.cases)
	}
	fmt.Fprintf(&b, "<?xml version=\"1.0\" encoding=\"UTF-8\"?>\n<testsuites name=\"bun test\" tests=\"%d\">\n", tests)
	for _, s := range suites {
		fmt.Fprintf(&b, "  <testsuite name=%q file=%q>\n", s.file, s.file)
		for i, c := range s.cases {
			describe, name, nested := strings.Cut(c.name, " > ")
			if !nested {
				name = describe
			}
			body := map[string]string{"pass": "", "fail": "<failure type=\"AssertionError\" />", "skip": "<skipped />"}[c.status]
			testcase := fmt.Sprintf("<testcase name=%q classname=%q time=\"0.001\" file=%q line=\"%d\" assertions=\"1\">%s</testcase>", name, describe, s.file, i+1, body)
			if nested {
				testcase = fmt.Sprintf("<testsuite name=%q file=%q line=\"%d\">%s</testsuite>", describe, s.file, i+1, testcase)
			}
			b.WriteString("    " + testcase + "\n")
		}
		b.WriteString("  </testsuite>\n")
	}
	b.WriteString("</testsuites>\n")
	return b.String()
}

func sha(content string) string {
	sum := sha256.Sum256([]byte(content))
	return hex.EncodeToString(sum[:])
}

func event(v map[string]any) string {
	line, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return string(line)
}

// bepResult is a testResult event and its target's events: its configured kind and tags, the ids
// its targetConfigured event announces, its completed build, and any events after the result.
type bepResult struct {
	id       bep.ResultID
	kind     string
	tags     []string
	children []map[string]any
	payload  map[string]any
	events   []map[string]any
}

// executed is the PASSED result of an executed run of the label whose test.xml is at the member,
// as a leg gives it: its id names run, shard and attempt 1, and its outputs name only their URIs,
// with no digest or length.
func executed(label, config, member string) bepResult {
	return bepResult{
		id:   bep.ResultID{Label: label, Configuration: config, Run: 1, Shard: 1, Attempt: 1},
		kind: wrapperKind,
		payload: map[string]any{"status": "PASSED", "testAttemptDurationMillis": "100", "testActionOutput": []map[string]any{
			{"name": "test.log", "uri": "file:///b/execroot/_main/bazel-out/k8-fastbuild/" + strings.TrimSuffix(member, ".xml") + ".log"},
			{"name": "test.xml", "uri": "file:///b/execroot/_main/bazel-out/k8-fastbuild/" + member},
		}},
	}
}

// idIn is the build event id of the kind (targetCompleted, testSummary or testResult) that names
// the label in the configuration.
func idIn(kind, label, config string) map[string]any {
	return map[string]any{kind: map[string]any{"label": label, "configuration": map[string]any{"id": config}}}
}

// bepStream is a complete invocation of `bazel test` that started at legStart, with the results.
func bepStream(results ...bepResult) string {
	lines := []string{event(map[string]any{"id": map[string]any{"started": map[string]any{}}, "started": map[string]any{"uuid": "u", "command": "test", "startTimeMillis": strconv.FormatInt(legStart.UnixMilli(), 10)}})}
	for _, r := range results {
		configured := map[string]any{"id": map[string]any{"targetConfigured": map[string]any{"label": r.id.Label}}, "configured": map[string]any{"targetKind": r.kind}}
		if r.tags != nil {
			configured["configured"].(map[string]any)["tag"] = r.tags
		}
		if r.children != nil {
			configured["children"] = r.children
		}
		lines = append(lines, event(configured),
			event(map[string]any{"id": idIn("targetCompleted", r.id.Label, r.id.Configuration), "completed": map[string]any{"success": true}}))
		id := map[string]any{"label": r.id.Label, "configuration": map[string]any{"id": r.id.Configuration}, "run": r.id.Run, "attempt": r.id.Attempt}
		if r.id.Shard != 0 {
			id["shard"] = r.id.Shard
		}
		lines = append(lines, event(map[string]any{"id": map[string]any{"testResult": id}, "testResult": r.payload}))
		for _, e := range r.events {
			lines = append(lines, event(e))
		}
	}
	lines = append(lines, event(map[string]any{"id": map[string]any{"buildFinished": map[string]any{}}, "finished": map[string]any{"overallSuccess": true, "exitCode": map[string]any{"name": "SUCCESS"}}, "lastMessage": true}))
	return strings.Join(lines, "\n") + "\n"
}

// bunFixture is a kept-bun-v1 manifest and its sources' files as acquireSources leaves them, with
// the live job listing of each source's attempt.
type bunFixture struct {
	t     *testing.T
	dir   string
	m     *proofManifest
	files *sourceFiles
}

func newBunFixture(t *testing.T) *bunFixture {
	t.Helper()
	return &bunFixture{t: t, dir: t.TempDir(),
		m: &proofManifest{Schema: 1, Repository: proofRepository, Profile: "kept-bun-v1", BaseSHA: bunBaseSHA, HeadSHA: bunHeadSHA,
			RequireFiles: []string{"packages/contracts/src/a.test.ts"}, Binding: consumerBinding{Consumer: "bun-retention", Population: "the changed Bun test files"}},
		files: &sourceFiles{paths: map[inputRef]string{}, specs: map[string]sourceInput{}, archived: map[string][]string{}, runs: map[runKey]runObservation{}, jobs: map[runKey][]jobObservation{}},
	}
}

// artifact adds a source of the job's artifact: the archive holds each member, bound, and each
// extra entry, which the manifest does not bind. The job's listing gives it the steps.
func (f *bunFixture) artifact(key, name, commit string, run, job int64, jobName string, steps []gh.Step, members map[string]string, extra ...string) sourceInput {
	f.t.Helper()
	s := sourceInput{Key: key, RunID: run, Attempt: 1, HeadSHA: commit, JobID: job, JobName: jobName,
		Artifact: &artifactInput{ID: run*10000 + job, Name: name, SHA256: strings.Repeat("a", 64), Bytes: 1}}
	for _, p := range slices.Sorted(maps.Keys(members)) {
		f.member(s, p, members[p])
	}
	f.files.archived[key] = append(f.files.archived[key], extra...)
	f.files.specs[key] = s
	f.m.Sources = append(f.m.Sources, s)
	attempt := runKey{run, 1}
	f.files.jobs[attempt] = append(f.files.jobs[attempt], jobObservation{ID: job, RunID: run, RunAttempt: 1, HeadSHA: commit, Name: jobName, Status: "completed", Conclusion: "success",
		StartedAt: jobStart, CompletedAt: jobStart.Add(30 * time.Minute), Steps: steps})
	return s
}

// member adds to the source's archive a member at the path holding the content, bound.
func (f *bunFixture) member(s sourceInput, p, content string) {
	f.t.Helper()
	file := filepath.Join(f.dir, fmt.Sprintf("member-%d", len(f.files.paths)))
	if err := os.WriteFile(file, []byte(content), 0o600); err != nil {
		f.t.Fatal(err)
	}
	s.Artifact.Members = append(s.Artifact.Members, memberInput{Path: p, SHA256: sha(content), Bytes: int64(len(content))})
	f.files.paths[inputRef{s.Key, p}] = file
	f.files.archived[s.Key] = append(f.files.archived[s.Key], p)
}

// target adds to each of the runs of the current leg s the test.xml of the result r holding xml, and
// binds it where bound is set.
func (f *bunFixture) target(s sourceInput, side string, runs []string, r bepResult, xml string, bound bool) {
	f.t.Helper()
	_, name, _ := strings.Cut(r.id.Label, ":")
	for _, run := range runs {
		events, _ := bunRunMembers(currentLeg, run)
		member := run + "/testlogs/" + bunLabel.FindStringSubmatch(r.id.Label)[1] + "/" + name + "/test.xml"
		f.member(s, member, xml)
		if bound {
			f.reportIn(s.Key+"-"+run+"-"+name, side, s, events, r.id, member)
		}
	}
}

// report binds the result of the source's bep.json and its test.xml at the member.
func (f *bunFixture) report(name, side string, s sourceInput, id bep.ResultID, member string) {
	f.reportIn(name, side, s, bunStream, id, member)
}

// reportIn binds the result of the source's build events at events and its test.xml at the member.
func (f *bunFixture) reportIn(name, side string, s sourceInput, events string, id bep.ResultID, member string) {
	pkg := bunLabel.FindStringSubmatch(id.Label)[1]
	f.m.Reports = append(f.m.Reports, reportInput{Name: name, Side: side, Package: pkg, Format: "bun-junit", Configuration: "bun", Data: inputRef{s.Key, member},
		BEP: &bepBinding{Stream: inputRef{s.Key, events}, Result: id}})
}

// contracts adds the contracts leg of the commit as an older leg uploads it, and binds the first
// result: bep.json with the results, targets.txt, and the target's testlogs, its test.xml holding
// xml and its test.log bound, and test-results.jsonl and test.cache_status, which the reader does
// not read, unbound.
func (f *bunFixture) contracts(key, side, commit string, run int64, xml string, results ...bepResult) sourceInput {
	f.t.Helper()
	s := f.artifact(key, contractsLeg, commit, run, 601, contractsJob, nil,
		map[string]string{bunStream: bepStream(results...), contractsXML: xml, bunTargets: contractsLabel + "\n", "testlogs/packages/contracts/bun_test/test.log": "log\n"},
		"test-results.jsonl", "testlogs/packages/contracts/bun_test/test.cache_status")
	f.report(key+"-contracts", side, s, results[0].id, contractsXML)
	return s
}

// current adds the x86_64 test job's third leg of the commit as a current leg uploads it
// (.github/scripts/ci-leg.sh), with a directory for each of the runs, and binds the first result in
// each run. Each run holds its bep.json with the results, the target's test.xml holding xml and its
// Go ledger's targets.txt, bound; and the ledger's copy of its bep.json, the target's test.log and
// its test-results.jsonl, which the reader does not read, unbound.
func (f *bunFixture) current(key, side, commit string, run int64, xml string, runs []string, results ...bepResult) sourceInput {
	f.t.Helper()
	stream := bepStream(results...)
	members := make(map[string]string)
	var extra []string
	for _, r := range runs {
		events, targets := bunRunMembers(currentLeg, r)
		members[events], members[r+"/"+contractsXML], members[targets] = stream, xml, contractsLabel+"\n"
		extra = append(extra, strings.TrimSuffix(targets, bunTargets)+bunStream, r+"/testlogs/packages/contracts/bun_test/test.log", r+"/test-results.jsonl")
	}
	s := f.artifact(key, currentLeg, commit, run, 701, currentJob, nil, members, extra...)
	for _, r := range runs {
		events, _ := bunRunMembers(currentLeg, r)
		f.reportIn(key+"-"+r, side, s, events, results[0].id, r+"/"+contractsXML)
	}
	return s
}

// emptyLeg adds the x86_64 test job's fourth leg of the commit as a leg of a validated empty part
// uploads it (.github/scripts/ci-leg.sh validate): its empty-part, bound, and each extra entry.
func (f *bunFixture) emptyLeg(key, commit string, run int64, extra ...string) sourceInput {
	f.t.Helper()
	return f.artifact(key, "bazel-bep-test-x86_64-4", commit, run, 704, "test-x86_64 (4)", nil,
		map[string]string{bunEmptyPart: strings.Repeat("c", 64) + "\n"}, extra...)
}

// acquire writes each source's archive as a real zip, holding every entry the fixture says it holds
// (a bound member's content, else a line of its own; an entry ending in / is a directory), sets the
// source's archive and member hashes and lengths to those of the zip, and reads the sources back
// through acquireSources as diagnose does, keeping the fixture's job listing.
func (f *bunFixture) acquire() {
	f.t.Helper()
	captures := make(map[string]string)
	for _, s := range f.m.Sources {
		var archive bytes.Buffer
		w := zip.NewWriter(&archive)
		for _, entry := range f.files.archived[s.Key] {
			content := []byte("unbound " + entry + "\n")
			if file, ok := f.files.paths[inputRef{s.Key, entry}]; ok {
				read, err := os.ReadFile(file)
				if err != nil {
					f.t.Fatal(err)
				}
				content = read
				for i := range s.Artifact.Members {
					if s.Artifact.Members[i].Path == entry {
						s.Artifact.Members[i].SHA256, s.Artifact.Members[i].Bytes = sha(string(read)), int64(len(read))
					}
				}
			}
			out, err := w.Create(entry)
			if err == nil && !strings.HasSuffix(entry, "/") {
				_, err = out.Write(content)
			}
			if err != nil {
				f.t.Fatal(err)
			}
		}
		if err := w.Close(); err != nil {
			f.t.Fatal(err)
		}
		name := filepath.Join(f.dir, s.Key+".zip")
		if err := os.WriteFile(name, archive.Bytes(), 0o600); err != nil {
			f.t.Fatal(err)
		}
		s.Artifact.SHA256, s.Artifact.Bytes = sha(archive.String()), int64(archive.Len())
		captures[s.Key] = name
	}
	scratch := filepath.Join(f.dir, "acquired")
	if err := os.MkdirAll(scratch, 0o700); err != nil {
		f.t.Fatal(err)
	}
	files, err := acquireSources(context.Background(), f.m, scratch, captures, &invocation{output: scratch})
	if err != nil {
		f.t.Fatal(err)
	}
	files.runs, files.jobs = f.files.runs, f.files.jobs
	f.files = files
}

func (f *bunFixture) store(side string) bunStoreRead {
	f.t.Helper()
	p, err := bunStore(f.m, f.files, side, filepath.Join(f.dir, side, "store"), nil)
	if err != nil {
		f.t.Fatal(err)
	}
	return p
}

// holds lists the files of the side's store, each from the store's root.
func (f *bunFixture) holds(side string) []string {
	f.t.Helper()
	store := filepath.Join(f.dir, side, "store")
	var held []string
	if err := filepath.WalkDir(store, func(name string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			relative, _ := filepath.Rel(store, name)
			held = append(held, filepath.ToSlash(relative))
		}
		return err
	}); err != nil {
		f.t.Fatal(err)
	}
	slices.Sort(held)
	return held
}

// contractsBuild is the contracts package's BUILD file, with its bun_test call.
const contractsBuild = "load(\"//bazel/bun:defs.bzl\", \"bun_test\")\n\nbun_test(\n    name = \"bun_test\",\n    srcs = [\"src/a.test.ts\"],\n)\n"

// root writes the side's root with the contracts package's BUILD file.
func (f *bunFixture) root(side string) {
	f.t.Helper()
	root := filepath.Join(f.dir, side, "root", "packages", "contracts")
	if err := os.MkdirAll(root, 0o700); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "BUILD.bazel"), []byte(contractsBuild), 0o600); err != nil {
		f.t.Fatal(err)
	}
}

// read runs the pinned reader at script on the side's store and root with the required files, and
// parses what it prints.
func (f *bunFixture) read(script, side string, require []string) (int, []bunRow, []bunRefusal, error) {
	f.t.Helper()
	stdout, stderr := filepath.Join(f.dir, "out.jsonl"), filepath.Join(f.dir, "out.stderr")
	status, err := runBunReader(context.Background(), script, filepath.Join(f.dir, side), require, stdout, stderr)
	if err != nil {
		f.t.Fatal(err)
	}
	out, _ := os.ReadFile(stdout)
	diagnostics, _ := os.ReadFile(stderr)
	rows, unsupported, _, err := parseBunRead(status, out, diagnostics)
	if err != nil {
		f.t.Logf("stdout:\n%s\nstderr:\n%s", out, diagnostics)
	}
	return status, rows, unsupported, err
}

// rewrite replaces what the source's archive holds at the member.
func (f *bunFixture) rewrite(s sourceInput, member, content string) {
	f.t.Helper()
	if err := os.WriteFile(f.files.paths[inputRef{s.Key, member}], []byte(content), 0o600); err != nil {
		f.t.Fatal(err)
	}
}

var contractsJUnit = junit("src/a.test.ts", bunCase{"group > works", "pass"}, bunCase{"top", "pass"})

func TestBunManifestValidates(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name   string
		change func(*proofManifest)
		want   string
	}{
		{"accepted", func(*proofManifest) {}, ""},
		{"a source of another commit", func(m *proofManifest) { m.Sources[0].HeadSHA = strings.Repeat("3", 40) }, "must be an artifact of head_sha"},
		{"a report with a log binding", func(m *proofManifest) { m.Reports[0].BEP.Log = inputRef{"head-leg", contractsXML} }, "no log or executed binding"},
		{"a report of the other side", func(m *proofManifest) { m.Reports[0].Side = "base" }, "of the head side"},
		{"a report whose package is not its target's", func(m *proofManifest) { m.Reports[0].Package = "packages/dispatch" }, "Bazel package of its target"},
		{"a move with a test", func(m *proofManifest) {
			m.Moves = []moveInput{{Test: "x", From: "packages/contracts/src/a.test.ts: top", To: "packages/contracts/src/a.test.ts: top2"}}
		}, "needs no test"},
		{"a move", func(m *proofManifest) {
			m.Moves = []moveInput{{From: "packages/contracts/src/a.test.ts: top", To: "packages/contracts/src/b.test.ts: top"}}
		}, ""},
		{"no required file", func(m *proofManifest) { m.RequireFiles = nil }, "require_files"},
		{"a bazel-results artifact", func(m *proofManifest) { m.Sources[0].Artifact.Name = "bazel-results-contracts-1" }, "per-invocation Bazel results or cache artifact"},
		{"a bazel-cache artifact", func(m *proofManifest) { m.Sources[0].Artifact.Name = "bazel-cache-contracts-1" }, "per-invocation Bazel results or cache artifact"},
		{"another job's wrapper artifact", func(m *proofManifest) { m.Sources[1].Artifact.Name = bunWrapperPrefix + "502" }, "wrapper artifact of job 502, and the source's job_id is 501"},
		{"a bazel-bep artifact with no bep.json", func(m *proofManifest) {
			a := m.Sources[0].Artifact
			a.Members = slices.DeleteFunc(a.Members, func(f memberInput) bool { return f.Path == bunStream })
		}, "declares no member bep.json"},
		{"an artifact of another name", func(m *proofManifest) { m.Sources[0].Artifact.Name = "playwright-report-contracts" }, "reads only bun-test-reports-<job id> and bazel-bep-* artifacts"},
		{"a bazel-bep name that leaves its directory", func(m *proofManifest) { m.Sources[0].Artifact.Name = "bazel-bep-x/../../escaped" }, "must be one path component"},
		{"a bazel-bep name with a backslash", func(m *proofManifest) { m.Sources[0].Artifact.Name = `bazel-bep-x\escaped` }, "must be one path component"},
		{"a bazel-bep name with a NUL", func(m *proofManifest) { m.Sources[0].Artifact.Name = "bazel-bep-x\x00" }, "must be one path component"},
		{"a bazel-bep name with nothing after its prefix", func(m *proofManifest) { m.Sources[0].Artifact.Name = bunLegPrefix }, "must be one path component"},
	} {
		f := newBunFixture(t)
		f.contracts("head-leg", "head", bunHeadSHA, 2, contractsJUnit, executed(contractsLabel, contractsConfig, contractsXML))
		f.shared("head-shared", bunHeadSHA, 2)
		c.change(f.m)
		err := f.m.validate()
		if c.want == "" && err != nil || c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)) {
			t.Errorf("%s: err = %v, want %q", c.name, err, c.want)
		}
	}
}

// A current leg's report binds its result in a run's bep.json, never in the Go ledger's copy of it,
// and a bazel-bep source declares the build events of at least one run.
func TestBunManifestValidatesACurrentLeg(t *testing.T) {
	t.Parallel()
	_, targets := bunRunMembers(currentLeg, "ordinary")
	ledger := strings.TrimSuffix(targets, bunTargets) + bunStream
	for _, c := range []struct {
		name   string
		runs   []string
		change func(*proofManifest)
		want   string
	}{
		{"an ordinary run", []string{"ordinary"}, func(*proofManifest) {}, ""},
		{"an ordinary and a fresh run", []string{"ordinary", "fresh"}, func(*proofManifest) {}, ""},
		{"a report of the ledger's copy of the build events", []string{"ordinary"}, func(m *proofManifest) {
			a := m.Sources[0].Artifact
			a.Members = append(a.Members, memberInput{Path: ledger, SHA256: strings.Repeat("b", 64), Bytes: 1})
			m.Reports[0].BEP.Stream.Member = ledger
		}, "binds its result in a run's build events"},
		{"a bazel-bep artifact with no run's build events", []string{"ordinary"}, func(m *proofManifest) {
			a := m.Sources[0].Artifact
			a.Members = slices.DeleteFunc(a.Members, func(f memberInput) bool { return f.Path == "ordinary/"+bunStream })
		}, "declares no member bep.json, ordinary/bep.json or fresh/bep.json"},
		{"a leg of a validated empty part beside it", []string{"ordinary"}, func(m *proofManifest) {
			m.Sources = append(m.Sources, sourceInput{Key: "head-empty", RunID: 2, Attempt: 1, HeadSHA: bunHeadSHA, JobID: 704, JobName: "test-x86_64 (4)",
				Artifact: &artifactInput{ID: 7040, Name: "bazel-bep-test-x86_64-4", SHA256: strings.Repeat("a", 64), Bytes: 1,
					Members: []memberInput{{Path: bunEmptyPart, SHA256: strings.Repeat("c", 64), Bytes: 65}}}})
		}, ""},
	} {
		f := newBunFixture(t)
		f.current("head-leg", "head", bunHeadSHA, 2, contractsJUnit, c.runs, executed(contractsLabel, contractsConfig, contractsXML))
		c.change(f.m)
		err := f.m.validate()
		if c.want == "" && err != nil || c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)) {
			t.Errorf("%s: err = %v, want %q", c.name, err, c.want)
		}
	}
}

// Each refusal is an UNSUPPORTED row and leaves the leg's artifact out of the store: a bep.json that
// is no complete invocation or holds an id the reader refuses, a file the reader reads that the
// manifest does not bind, a result that is not an executed bun_test result of its own report, and
// a bun_test label the build events name in a configuration that holds no result of it.
func TestBunStoreRefusesALegItCannotBind(t *testing.T) {
	t.Parallel()
	slow := executed("//packages/contracts:bun_test_slow", contractsConfig, "testlogs/packages/contracts/bun_test_slow/test.xml")
	one := func(r bepResult) []bepResult { return []bepResult{r} }
	xmlAt := func(uri string) func(r bepResult) []bepResult {
		return func(r bepResult) []bepResult {
			r.payload["testActionOutput"].([]map[string]any)[1]["uri"] = uri
			return []bepResult{r}
		}
	}
	both := func(a, b map[string]any) map[string]any {
		id := maps.Clone(a)
		maps.Copy(id, b)
		return id
	}
	inB := func(kind string) map[string]any { return idIn(kind, contractsLabel, "cfg-b") }
	for _, c := range []struct {
		name    string
		results func(r bepResult) []bepResult
		bind    func(f *bunFixture, s sourceInput)
		want    string
	}{
		{"reused from the local cache", func(r bepResult) []bepResult { r.payload["cachedLocally"] = true; return []bepResult{r} }, nil, "missing, aborted or reused"},
		{"reused from the remote cache", func(r bepResult) []bepResult {
			r.payload["executionInfo"] = map[string]any{"strategy": "remote cache hit", "cachedRemotely": true}
			return []bepResult{r}
		}, nil, "missing, aborted or reused"},
		{"a go_test", func(r bepResult) []bepResult { r.kind = "go_test rule"; return []bepResult{r} }, nil, "no configured bun_test target (sh_test rule, service_test rule, timed_service_test rule)/completed target binding"},
		{"an sh_test not named bun_test", func(r bepResult) []bepResult {
			r.id.Label = "//packages/contracts:lint"
			return []bepResult{r}
		}, nil, "//packages/contracts:lint is no bun_test target"},
		{"a bun_test result with no report", func(r bepResult) []bepResult { return []bepResult{r, slow} }, nil, "no report binds it"},
		{"one name under two configurations, each bound", func(r bepResult) []bepResult {
			other := r
			other.id.Configuration = "k8-opt-cfg"
			return []bepResult{r, other}
		}, func(f *bunFixture, s sourceInput) {
			id := f.m.Reports[0].BEP.Result
			id.Configuration = "k8-opt-cfg"
			f.report("head-leg-contracts-opt", "head", s, id, contractsXML)
		}, "differ only in their configuration"},
		{"a label announced in a second configuration with no result there", func(r bepResult) []bepResult {
			r.children = []map[string]any{idIn("targetCompleted", contractsLabel, contractsConfig), inB("targetCompleted")}
			return []bepResult{r}
		}, nil, `announce or complete //packages/contracts:bun_test in the configuration "cfg-b" and hold no result of it there`},
		{"a label completed in a second configuration with no result there", func(r bepResult) []bepResult {
			r.events = []map[string]any{{"id": inB("targetCompleted"), "aborted": map[string]any{"reason": "SKIPPED"}}}
			return []bepResult{r}
		}, nil, `in the configuration "cfg-b" and hold no result of it there`},
		{"a label whose test summary names a second configuration", func(r bepResult) []bepResult {
			r.events = []map[string]any{{"id": inB("testSummary"), "testSummary": map[string]any{"overallStatus": "PASSED"}}}
			return []bepResult{r}
		}, nil, `in the configuration "cfg-b" and hold no result of it there`},
		{"a label a test summary is announced for in a second configuration", func(r bepResult) []bepResult {
			r.children = []map[string]any{inB("testSummary")}
			return []bepResult{r}
		}, nil, `in the configuration "cfg-b" and hold no result of it there`},
		{"an event id of two keys", func(r bepResult) []bepResult {
			r.events = []map[string]any{{"id": both(idIn("testSummary", contractsLabel, contractsConfig), idIn("targetCompleted", contractsLabel, contractsConfig))}}
			return []bepResult{r}
		}, nil, "bep.json holds at line 5 an id of 2 keys"},
		{"an announced id of two keys", func(r bepResult) []bepResult {
			r.children = []map[string]any{both(idIn("testSummary", contractsLabel, contractsConfig), idIn("targetCompleted", contractsLabel, contractsConfig))}
			return []bepResult{r}
		}, nil, "bep.json holds at line 2 an id of 2 keys"},
		{"an event id of no key", func(r bepResult) []bepResult {
			r.events = []map[string]any{{"id": map[string]any{}}}
			return []bepResult{r}
		}, nil, "bep.json holds at line 5 an id of 0 keys"},
		{"a test.xml URI with a percent escape", xmlAt("file:///b/execroot/_main/bazel-out/k8-fastbuild/testlogs/packages/contracts/bun_test/test%2Exml"), nil,
			"is no file:/// URI without a percent escape, a .. segment, a ? or a #"},
		{"a test.xml URI with a .. segment", xmlAt("file:///b/execroot/_main/bazel-out/k8-fastbuild/testlogs/packages/contracts/other/../bun_test/test.xml"), nil,
			"is no file:/// URI without a percent escape, a .. segment, a ? or a #"},
		{"a test.xml URI whose path follows file:// with no third slash", xmlAt("file://testlogs/packages/contracts/bun_test/test.xml"), nil,
			"is no file:/// URI without a percent escape, a .. segment, a ? or a #"},
		{"a test.xml URI with a query", xmlAt("file:///b/execroot/_main/bazel-out/k8-fastbuild/testlogs/packages/contracts/bun_test/test.xml?x"), nil,
			"is no file:/// URI without a percent escape, a .. segment, a ? or a #"},
		{"a test.xml URI with a fragment", xmlAt("file:///b/execroot/_main/bazel-out/k8-fastbuild/testlogs/packages/contracts/bun_test/test.xml#x"), nil,
			"is no file:/// URI without a percent escape, a .. segment, a ? or a #"},
		{"a test.xml at another path", func(r bepResult) []bepResult { return []bepResult{r} }, func(f *bunFixture, s sourceInput) {
			other := "testlogs/packages/contracts/bun_test_other/test.xml"
			s.Artifact.Members = append(s.Artifact.Members, memberInput{Path: other, SHA256: sha(contractsJUnit), Bytes: int64(len(contractsJUnit))})
			f.files.paths[inputRef{s.Key, other}] = f.files.paths[inputRef{s.Key, contractsXML}]
			f.m.Reports[0].Data.Member = other
		}, "does not match producer path"},
		{"a test.xml of another digest", func(r bepResult) []bepResult {
			r.payload["testActionOutput"].([]map[string]any)[1]["digest"] = sha("other")
			return []bepResult{r}
		}, nil, "test.xml differs from BEP output digest"},
		{"a test.xml of another length", func(r bepResult) []bepResult {
			output := r.payload["testActionOutput"].([]map[string]any)[1]
			output["length"] = "1"
			return []bepResult{r}
		}, nil, "test.xml differs from BEP output length"},
		{"a result with no test.xml output", func(r bepResult) []bepResult {
			r.payload["testActionOutput"] = r.payload["testActionOutput"].([]map[string]any)[:1]
			return []bepResult{r}
		}, nil, "BEP result has no test.xml output"},
		{"a report of a result the BEP does not hold", one, func(f *bunFixture, s sourceInput) {
			f.m.Reports[0].BEP.Result.Attempt = 2
		}, "Attempt:2} is missing, aborted or reused"},
		{"a bep.json that is not JSON", one, func(f *bunFixture, s sourceInput) { f.rewrite(s, bunStream, "not json\n") }, "bep.json does not parse"},
		{"an incomplete invocation", one, func(f *bunFixture, s sourceInput) {
			stream := strings.TrimSuffix(bepStream(executed(contractsLabel, contractsConfig, contractsXML)), "\n")
			f.rewrite(s, bunStream, stream[:strings.LastIndex(stream, "\n")+1])
		}, "BEP invocation is incomplete"},
		{"an incomplete invocation that no report binds", one, func(f *bunFixture, s sourceInput) {
			stream := bepStream()
			f.rewrite(s, bunStream, stream[:strings.Index(stream, "\n")+1])
			f.m.Reports = nil
		}, "head-leg: BEP invocation is incomplete"},
		{"a targets.txt the manifest does not bind", one, func(f *bunFixture, s sourceInput) {
			s.Artifact.Members = slices.DeleteFunc(s.Artifact.Members, func(m memberInput) bool { return m.Path == bunTargets })
		}, "holds targets.txt, which the reader reads and the manifest does not bind"},
		{"a test.xml.t the manifest does not bind", one, func(f *bunFixture, s sourceInput) {
			f.files.archived[s.Key] = append(f.files.archived[s.Key], contractsXML+bunPattern)
		}, "holds " + contractsXML + bunPattern + ", which the reader reads and the manifest does not bind"},
	} {
		f := newBunFixture(t)
		s := f.contracts("head-leg", "head", bunHeadSHA, 2, contractsJUnit, c.results(executed(contractsLabel, contractsConfig, contractsXML))...)
		if c.bind != nil {
			c.bind(f, s)
		}
		p := f.store("head")
		var reasons []string
		for _, u := range p.refused {
			reasons = append(reasons, u.line())
		}
		if !slices.ContainsFunc(reasons, func(r string) bool { return strings.HasPrefix(r, "UNSUPPORTED head ") && strings.Contains(r, c.want) }) {
			t.Errorf("%s: refusals %q, want one with %q", c.name, reasons, c.want)
		}
		if len(p.inputs) != 0 {
			t.Errorf("%s: inputs %+v, want none", c.name, p.inputs)
		}
		if _, err := os.Stat(filepath.Join(f.dir, "head", "store", contractsLeg)); !os.IsNotExist(err) {
			t.Errorf("%s: the store holds the refused artifact (%v)", c.name, err)
		}
	}
}

// A store writes each file through bunPlace, so an artifact name that climbs out of the store,
// which validate refuses first, writes nothing outside it; bunPlace refuses any path that is not
// local to its root and makes no directory for it.
func TestBunStoreWritesNothingOutsideItsStore(t *testing.T) {
	t.Parallel()
	f := newBunFixture(t)
	s := f.contracts("head-leg", "head", bunHeadSHA, 2, contractsJUnit, executed(contractsLabel, contractsConfig, contractsXML))
	s.Artifact.Name = "bazel-bep-x/../../escaped"
	if _, err := bunStore(f.m, f.files, "head", filepath.Join(f.dir, "head", "store"), nil); err == nil || !strings.Contains(err.Error(), "names a path outside") {
		t.Errorf("bunStore: %v, want the path outside the store refused", err)
	}
	if entries, err := os.ReadDir(filepath.Join(f.dir, "head")); err != nil || len(entries) != 1 || entries[0].Name() != "store" {
		t.Errorf("the side's directory holds %v (%v), want the store alone", entries, err)
	}
	root := t.TempDir()
	for _, rel := range []string{"../escaped", "a/../../escaped", "/escaped", ""} {
		if name, err := bunPlace(filepath.Join(root, "store"), rel); err == nil {
			t.Errorf("bunPlace(%q) = %s, want it refused", rel, name)
		}
	}
	if entries, _ := os.ReadDir(root); len(entries) != 0 {
		t.Errorf("a refused path made %v", entries)
	}
	if name, err := bunPlace(filepath.Join(root, "store"), "bazel-bep-x/ordinary/bep.json"); err != nil || name != filepath.Join(root, "store", "bazel-bep-x", "ordinary", "bep.json") {
		t.Errorf("bunPlace of a path in the store: %s, %v", name, err)
	}
}

// A leg of executed results is accepted with no targets.txt, which the reader then does not read,
// with a test.xml whose digest and length Bazel supplies and the archive's copy matches, and from a
// bun_test with services, whose public test is a service_test or, with a deadline, a
// timed_service_test.
func TestBunStoreAcceptsALegOfExecutedResults(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name   string
		result func(r *bepResult)
		bind   func(f *bunFixture, s sourceInput)
	}{
		{"with no targets.txt", nil, func(f *bunFixture, s sourceInput) {
			s.Artifact.Members = slices.DeleteFunc(s.Artifact.Members, func(m memberInput) bool { return m.Path == bunTargets })
			f.files.archived[s.Key] = slices.DeleteFunc(f.files.archived[s.Key], func(p string) bool { return p == bunTargets })
		}},
		{"with a test.xml digest and length that match", func(r *bepResult) {
			output := r.payload["testActionOutput"].([]map[string]any)[1]
			output["digest"], output["length"] = sha(contractsJUnit), strconv.Itoa(len(contractsJUnit))
		}, nil},
		{"of a bun_test with services", func(r *bepResult) { r.kind = "service_test rule" }, nil},
		{"of a bun_test with services and a deadline", func(r *bepResult) { r.kind = "timed_service_test rule" }, nil},
	} {
		f := newBunFixture(t)
		r := executed(contractsLabel, contractsConfig, contractsXML)
		if c.result != nil {
			c.result(&r)
		}
		s := f.contracts("head-leg", "head", bunHeadSHA, 2, contractsJUnit, r)
		if c.bind != nil {
			c.bind(f, s)
		}
		p := f.store("head")
		if len(p.refused) != 0 || len(p.inputs) != 1 || p.inputs[0].Report != "head-leg-contracts" || *p.inputs[0].Result != r.id {
			t.Errorf("%s: refused %+v, inputs %+v; want the report's one input", c.name, p.refused, p.inputs)
		}
	}
}

// A current leg is read run by run: the store holds each run's bep.json, its Go ledger's
// targets.txt and its report's test.xml, at their paths in the artifact, and nothing else of it;
// each run's result is an input of its own, whose REPORT line names the run's build events.
func TestBunStoreAcceptsACurrentLeg(t *testing.T) {
	t.Parallel()
	for _, runs := range [][]string{{"ordinary"}, {"ordinary", "fresh"}} {
		f := newBunFixture(t)
		r := executed(contractsLabel, contractsConfig, contractsXML)
		f.current("head-leg", "head", bunHeadSHA, 2, contractsJUnit, runs, r)
		p := f.store("head")
		want := []string{"artifacts.json", "jobs.json"}
		var events []string
		for _, run := range runs {
			stream, targets := bunRunMembers(currentLeg, run)
			want = append(want, currentLeg+"/"+stream, currentLeg+"/"+targets, currentLeg+"/"+run+"/"+contractsXML)
			events = append(events, stream)
		}
		var got []string
		lines := make(map[string]bool)
		for _, in := range p.inputs {
			if *in.Result == r.id {
				got = append(got, in.Events)
			}
			lines[in.line()] = true
		}
		if len(p.refused) != 0 || !slices.Equal(got, events) || len(lines) != len(runs) {
			t.Errorf("%v: refused %+v, inputs %+v; want an input of the result in each of %q, each with its own REPORT line", runs, p.refused, p.inputs, events)
		}
		slices.Sort(want)
		held := f.holds("head")
		if !slices.Equal(held, want) {
			t.Errorf("%v: store holds\n%q\nwant\n%q", runs, held, want)
		}
		// The reader's run_members names the ledger's targets file so.
		if !slices.Contains(held, "bazel-bep-test-x86_64-3/ordinary/go-test-events/bazel/test-x86_64-3/targets.txt") {
			t.Errorf("%v: store holds %q, want the ordinary run's ledger targets.txt", runs, held)
		}
	}
}

// A current leg is refused whole for a run the reader reads that the manifest cannot bind: a run
// directory with no bep.json, or whose bep.json the source does not declare, a Go ledger's
// targets.txt the manifest does not bind, and a result of one run that no report of that run binds
// at that run's path.
func TestBunStoreRefusesACurrentLegItCannotBind(t *testing.T) {
	t.Parallel()
	_, targets := bunRunMembers(currentLeg, "ordinary")
	for _, c := range []struct {
		name string
		runs []string
		bind func(f *bunFixture, s sourceInput)
		want string
	}{
		{"a ledger targets.txt the manifest does not bind", []string{"ordinary"}, func(f *bunFixture, s sourceInput) {
			s.Artifact.Members = slices.DeleteFunc(s.Artifact.Members, func(m memberInput) bool { return m.Path == targets })
		}, "holds " + targets + ", which the reader reads and the manifest does not bind"},
		{"a fresh run whose bep.json the source does not declare", []string{"ordinary"}, func(f *bunFixture, s sourceInput) {
			f.files.archived[s.Key] = append(f.files.archived[s.Key], "fresh/"+bunStream, "fresh/"+contractsXML)
		}, "the reader reads the run fresh/, and the manifest does not bind fresh/bep.json"},
		{"an ordinary directory with no bep.json", []string{"fresh"}, func(f *bunFixture, s sourceInput) {
			f.files.archived[s.Key] = append(f.files.archived[s.Key], "ordinary/test-results.jsonl")
		}, "the reader reads the run ordinary/, and the artifact holds no ordinary/bep.json"},
		{"a fresh result that no report of the fresh run binds", []string{"ordinary", "fresh"}, func(f *bunFixture, s sourceInput) {
			f.m.Reports = slices.DeleteFunc(f.m.Reports, func(r reportInput) bool { return r.BEP.Stream.Member == "fresh/"+bunStream })
		}, "of fresh/bep.json, and no report binds it"},
		{"a fresh run with no ordinary run", []string{"fresh"}, func(*bunFixture, sourceInput) {}, "holds fresh/ and no ordinary/"},
		{"a fresh report of the ordinary run's test.xml", []string{"ordinary", "fresh"}, func(f *bunFixture, s sourceInput) {
			f.m.Reports[1].Data.Member = "ordinary/" + contractsXML
		}, "does not match producer path"},
	} {
		f := newBunFixture(t)
		s := f.current("head-leg", "head", bunHeadSHA, 2, contractsJUnit, c.runs, executed(contractsLabel, contractsConfig, contractsXML))
		c.bind(f, s)
		p := f.store("head")
		var reasons []string
		for _, u := range p.refused {
			reasons = append(reasons, u.line())
		}
		if !slices.ContainsFunc(reasons, func(r string) bool { return strings.HasPrefix(r, "UNSUPPORTED head ") && strings.Contains(r, c.want) }) {
			t.Errorf("%s: refusals %q, want one with %q", c.name, reasons, c.want)
		}
		if len(p.inputs) != 0 {
			t.Errorf("%s: inputs %+v, want none", c.name, p.inputs)
		}
		if _, err := os.Stat(filepath.Join(f.dir, "head", "store", currentLeg)); !os.IsNotExist(err) {
			t.Errorf("%s: the store holds the refused artifact (%v)", c.name, err)
		}
	}
}

// A wrapper artifact is read whole, so one entry the manifest does not bind refuses it.
func TestBunStoreRefusesAWrapperArtifactBoundInPart(t *testing.T) {
	t.Parallel()
	f := newBunFixture(t)
	f.shared("base-shared", bunBaseSHA, 1, "packages/pi-shared/other.xml")
	p := f.store("base")
	if len(p.refused) != 1 || !strings.Contains(p.refused[0].Reason, `"packages/pi-shared/other.xml", which the manifest does not bind`) {
		t.Errorf("refusals %+v, want the unbound entry", p.refused)
	}
}

func (f *bunFixture) shared(key, commit string, run int64, extra ...string) sourceInput {
	f.t.Helper()
	return f.artifact(key, bunWrapperPrefix+"501", commit, run, 501, sharedJob, []gh.Step{{Name: "Set up job", Conclusion: "success"}, {Name: "Keep the bun test reports", Conclusion: "success"}},
		sharedMembers(), extra...)
}

// sharedMembers is the pi-shared wrapper job's record of its one run, as the wrapper writes it.
func sharedMembers() map[string]string {
	return map[string]string{sharedReport: junit("src/b.test.ts", bunCase{"shared works", "pass"}), sharedReport + ".run": "bun test\n", sharedReport + ".exit": `{"status": 0, "errors": 0}` + "\n"}
}

func python(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("python3"); err != nil {
		t.Fatalf("the pinned reader needs python3: %v", err)
	}
}

// The store holds only the bound artifacts of its side and only the members the reader reads; the
// pinned reader accepts its jobs.json and reads both kinds of artifact from it.
func TestBunStoreHoldsOnlyBoundArtifactsAndThePinnedReaderReadsIt(t *testing.T) {
	t.Parallel()
	python(t)
	f := newBunFixture(t)
	f.m.RequireFiles = []string{"packages/contracts/src/a.test.ts", "packages/pi-shared/src/b.test.ts"}
	f.shared("base-shared", bunBaseSHA, 1)
	result := executed(contractsLabel, contractsConfig, contractsXML)
	f.contracts("base-leg", "base", bunBaseSHA, 1, contractsJUnit, result)
	// The head leg's test.xml does not parse.
	head := f.artifact("head-leg", contractsLeg, bunHeadSHA, 2, 602, contractsJob, nil, map[string]string{bunStream: bepStream(result), contractsXML: "<testsuites>\n"})
	f.report("head-leg-contracts", "head", head, result.id, contractsXML)

	p := f.store("base")
	if len(p.refused) != 0 || len(p.inputs) != 2 || !slices.Equal(p.packages, []string{"packages/contracts"}) {
		t.Fatalf("refused %+v, inputs %+v, packages %v; want two inputs and the contracts package", p.refused, p.inputs, p.packages)
	}
	store := filepath.Join(f.dir, "base", "store")
	want := []string{"artifacts.json", contractsLeg + "/" + bunStream, contractsLeg + "/" + contractsXML, contractsLeg + "/" + bunTargets, bunWrapperPrefix + "501/" + sharedReport, bunWrapperPrefix + "501/" + sharedReport + ".exit", bunWrapperPrefix + "501/" + sharedReport + ".run", "jobs.json"}
	slices.Sort(want)
	if held := f.holds("base"); !slices.Equal(held, want) {
		t.Errorf("store holds\n%q\nwant\n%q", held, want)
	}

	script, err := writeBunReader(filepath.Join(f.dir, "reader", ".github", "scripts"))
	if err != nil {
		t.Fatal(err)
	}
	check := exec.Command("python3", "-I", "-c", "import sys; from pathlib import Path; sys.path.insert(0, sys.argv[1]); import bun_test_reports; print(len(bun_test_reports.load_jobs(Path(sys.argv[2]))))", filepath.Dir(script), filepath.Join(store, "jobs.json"))
	check.Env = childEnv()
	if out, err := check.CombinedOutput(); err != nil || strings.TrimSpace(string(out)) != "2" {
		t.Fatalf("load_jobs: %v: %s, want 2 jobs", err, out)
	}
	// Each side's root holds the BUILD file of the contracts package, with its bun_test call.
	f.root("base")
	status, rows, unsupported, err := f.read(script, "base", f.m.RequireFiles)
	var keys []string
	for _, r := range rows {
		keys = append(keys, bunKeyOf(r).String()+" "+r.Status)
	}
	slices.Sort(keys)
	wantKeys := []string{"packages/contracts/src/a.test.ts: group > works pass", "packages/contracts/src/a.test.ts: top pass", "packages/pi-shared/src/b.test.ts: shared works pass"}
	if err != nil || status != 0 || len(unsupported) != 0 || !slices.Equal(keys, wantKeys) {
		t.Errorf("read: status %d, err %v, unsupported %+v, rows %q; want 0 and %q", status, err, unsupported, keys, wantKeys)
	}
	// A required file with no entry is the reader's unknown line, an UNSUPPORTED row.
	status, _, unsupported, err = f.read(script, "base", append(slices.Clone(f.m.RequireFiles), "packages/contracts/src/gone.test.ts"))
	if err != nil || status != 1 || len(unsupported) != 1 || !strings.Contains(unsupported[0].Reason, "required file packages/contracts/src/gone.test.ts") {
		t.Errorf("read with a missing file: status %d, err %v, unsupported %+v; want exit 1 and its unknown line", status, err, unsupported)
	}

	// A test.xml that does not parse is the reader's unknown line of its report, which it names as a
	// result Bazel ran once: exit 1 and an UNSUPPORTED row, not an incomplete read.
	if p := f.store("head"); len(p.refused) != 0 || len(p.inputs) != 1 {
		t.Fatalf("head store: refused %+v, inputs %+v; want the leg's one input", p.refused, p.inputs)
	}
	f.root("head")
	status, _, unsupported, err = f.read(script, "head", f.m.RequireFiles[:1])
	if err != nil || status != 1 || !slices.ContainsFunc(unsupported, func(u bunRefusal) bool {
		var line struct {
			Report string `json:"report"`
		}
		return u.Subject == "reader" && json.Unmarshal([]byte(u.Reason), &line) == nil && line.Report == contractsLeg+" "+contractsLabel
	}) {
		t.Errorf("read of a test.xml that does not parse: status %d, err %v, unsupported %+v; want exit 1 and an unknown line of its report", status, err, unsupported)
	}
}

// The pinned reader reads a store of a current leg's runs, and names each row by the artifact, the
// run's directory and the target.
func TestBunStoreOfACurrentLegIsReadByThePinnedReader(t *testing.T) {
	t.Parallel()
	python(t)
	f := newBunFixture(t)
	result := executed(contractsLabel, contractsConfig, contractsXML)
	sides := []struct {
		side string
		runs []string
	}{{"base", []string{"ordinary"}}, {"head", []string{"ordinary", "fresh"}}}
	f.current("base-leg", "base", bunBaseSHA, 1, contractsJUnit, sides[0].runs, result)
	f.current("head-leg", "head", bunHeadSHA, 2, contractsJUnit, sides[1].runs, result)
	script, err := writeBunReader(filepath.Join(f.dir, "reader", ".github", "scripts"))
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range sides {
		if p := f.store(c.side); len(p.refused) != 0 || len(p.inputs) != len(c.runs) {
			t.Fatalf("%s store: refused %+v, inputs %+v; want one input for each run", c.side, p.refused, p.inputs)
		}
		f.root(c.side)
		status, rows, unsupported, err := f.read(script, c.side, f.m.RequireFiles)
		var got, want []string
		for _, r := range rows {
			got = append(got, r.Report+" "+bunKeyOf(r).String()+" "+r.Status)
		}
		for _, run := range c.runs {
			for _, name := range []string{"group > works", "top"} {
				want = append(want, currentLeg+"/"+run+" "+contractsLabel+" packages/contracts/src/a.test.ts: "+name+" pass")
			}
		}
		slices.Sort(got)
		slices.Sort(want)
		if err != nil || status != 0 || len(unsupported) != 0 || !slices.Equal(got, want) {
			t.Errorf("%s read: status %d, err %v, unsupported %+v, rows\n%q\nwant 0 and\n%q", c.side, status, err, unsupported, got, want)
		}
	}
}

// A store that holds no artifact of a job or a leg is unknown, never a pass: the pinned reader
// prints a line naming the artifacts it looked for and exits 1, also with no file required.
func TestThePinnedReaderReadsAStoreOfNoArtifactAsUnknown(t *testing.T) {
	t.Parallel()
	python(t)
	f := newBunFixture(t)
	script, err := writeBunReader(filepath.Join(f.dir, "reader", ".github", "scripts"))
	if err != nil {
		t.Fatal(err)
	}
	if p := f.store("head"); len(p.refused) != 0 || len(p.inputs) != 0 {
		t.Fatalf("head store: refused %+v, inputs %+v; want none", p.refused, p.inputs)
	}
	f.root("head")
	status, rows, unsupported, err := f.read(script, "head", nil)
	if err != nil || status != 1 || len(rows) != 0 || len(unsupported) != 1 ||
		!strings.Contains(unsupported[0].Reason, "hold no bun-test-reports-<job id> or bazel-bep-<job>-<leg> artifact") {
		t.Errorf("read: status %d, err %v, rows %+v, unsupported %+v; want exit 1 and one unknown line naming the artifacts", status, err, rows, unsupported)
	}
}

// contractsTree is the contracts package at a commit: its BUILD file, with its bun_test call, and
// its test file.
var contractsTree = map[string]string{
	"packages/contracts/BUILD.bazel":   contractsBuild,
	"packages/contracts/src/a.test.ts": "test(\"top\", () => {})\n",
}

// withFiles is contractsTree with the files added or replaced.
func withFiles(files map[string]string) map[string]string {
	tree := maps.Clone(contractsTree)
	maps.Copy(tree, files)
	return tree
}

// The contracts package's files, each declaring bun_test-named targets in another way. lanesFiles
// holds a list comprehension's bun_test lanes, beside a loaded file whose
// uncalled function gives one lane's name to another rule. servicesFiles holds a bun_test with
// services, whose public target bazel/bun/defs.bzl leaves untagged, beside a harness of the same
// name pattern. suiteFiles gives a target's name only to a macro of a loaded file, which passes it
// to a function of a file that file loads; macroFiles has the loaded macro pass it to bun_test.
// aliasFiles calls bun_test under a name a load statement binds to it, and aliasSuiteFiles has the
// loaded macro do so with a literal name.
var (
	lanesFiles = map[string]string{
		"packages/contracts/BUILD.bazel": `load("//bazel/bun:defs.bzl", "bun_test")
load(":helpers.bzl", "unused")

bun_test(
    name = "bun_test",
    srcs = ["src/a.test.ts"],
)

[bun_test(name = "bun_test_" + lane, srcs = ["src/a.test.ts"]) for lane in ["visible", "hidden"]]
`,
		"packages/contracts/helpers.bzl": "def unused():\n    native.sh_test(name = \"bun_test_hidden\", srcs = [\"x.sh\"])\n",
	}
	servicesFiles = map[string]string{
		"packages/contracts/BUILD.bazel": `load("//bazel/bun:defs.bzl", "bun_test")
load("//bazel/sh:defs.bzl", "harness_test")

bun_test(
    name = "bun_test",
    srcs = ["src/a.test.ts"],
)

bun_test(
    name = "bun_test_service",
    srcs = ["src/a.test.ts"],
    services = [":db"],
)

harness_test(
    name = "bun_test_harness",
    src = "harness.sh",
)
`,
	}
	suiteFiles = map[string]string{
		"packages/contracts/BUILD.bazel": `load("//bazel/bun:defs.bzl", "bun_test")
load(":suite.bzl", "suite")

bun_test(
    name = "bun_test",
    srcs = ["src/a.test.ts"],
)

suite(name = "bun_test_suite")
`,
		"packages/contracts/suite.bzl": "load(\":inner.bzl\", \"inner\")\n\ndef suite(name):\n    inner(name = name)\n",
	}
	macroFiles = map[string]string{
		"packages/contracts/BUILD.bazel": suiteFiles["packages/contracts/BUILD.bazel"],
		"packages/contracts/suite.bzl":   "load(\"//bazel/bun:defs.bzl\", \"bun_test\")\n\ndef suite(name):\n    bun_test(name = name, srcs = [\"src/a.test.ts\"])\n",
	}
	aliasFiles = map[string]string{
		"packages/contracts/BUILD.bazel": `load("//bazel/bun:defs.bzl", "bun_test", service_bun = "bun_test")

bun_test(
    name = "bun_test",
    srcs = ["src/a.test.ts"],
)

service_bun(
    name = "bun_test_aliased",
    srcs = ["src/a.test.ts"],
    services = [":db"],
)
`,
	}
	// harnessFamilyFiles replaces .github/scripts/BUILD.bazel with one that calls the targets
	// function of a family file, which gives a bun_test-named target to a harness_test, as the
	// tree's families/*.bzl do.
	harnessFamilyFiles = map[string]string{
		".github/scripts/BUILD.bazel": "load(\":families/fixture.bzl\", \"fixture_targets\")\n\nfixture_targets()\n",
		".github/scripts/families/fixture.bzl": `load("//bazel/sh:defs.bzl", "harness_test")

def fixture_targets():
    harness_test(
        name = "bun_test_fixture_test",
        src = "fixture.test.sh",
    )
`,
	}
	aliasSuiteFiles = map[string]string{
		"packages/contracts/BUILD.bazel": suiteFiles["packages/contracts/BUILD.bazel"],
		"packages/contracts/suite.bzl":   "load(\"//bazel/bun:defs.bzl\", bun = \"bun_test\")\n\ndef suite(name):\n    bun(name = \"bun_test_suite\", srcs = [\"src/a.test.ts\"])\n",
	}
)

// fixtureGitEnv is the environment of a fixture's git: the process's, with no GIT_* variable, since
// an inherited GIT_DIR or GIT_WORK_TREE names the repository git acts on whatever directory it
// stands in.
func fixtureGitEnv() []string {
	return slices.DeleteFunc(childEnv(), func(kv string) bool { return strings.HasPrefix(kv, "GIT_") })
}

// bunCommits makes a Git repository of two commits, the base and the head, each holding its tree
// of files, which runKeptBun reads at each side's commit, and this tree's
// .github/scripts/BUILD.bazel with the family files it loads; harnessFamilyFiles replaces that
// BUILD file with one whose family file declares the harness bun_test_fixture_test.
func bunCommits(t *testing.T, baseTree, headTree map[string]string) (gitDir, base, head string) {
	t.Helper()
	dir := t.TempDir()
	git := func(args ...string) string {
		cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false"}, args...)...)
		cmd.Dir, cmd.Env = dir, fixtureGitEnv()
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %s: %v: %s", strings.Join(args, " "), err, out)
		}
		return strings.TrimSpace(string(out))
	}
	write := func(name, content string) {
		file := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	git("init", "-q")
	scripts := treeScripts(t)
	families, err := filepath.Glob(filepath.Join(scripts, "families", "*.bzl"))
	if err != nil || len(families) == 0 {
		t.Fatalf("no family file of .github/scripts beside %s (%v): the target holds //.github/scripts:build_files in its data", scripts, err)
	}
	for _, file := range append(families, filepath.Join(scripts, "BUILD.bazel")) {
		content, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		relative, _ := filepath.Rel(scripts, file)
		write(".github/scripts/"+filepath.ToSlash(relative), string(content))
	}
	for name, content := range baseTree {
		write(name, content)
	}
	git("add", "-A")
	git("commit", "-q", "-m", "base")
	base = git("rev-parse", "HEAD")
	for name := range baseTree {
		if _, kept := headTree[name]; !kept {
			if err := os.Remove(filepath.Join(dir, filepath.FromSlash(name))); err != nil {
				t.Fatal(err)
			}
		}
	}
	for name, content := range headTree {
		write(name, content)
	}
	git("add", "-A")
	git("commit", "-q", "--allow-empty", "-m", "head")
	return filepath.Join(dir, ".git"), base, git("rev-parse", "HEAD")
}

// legTarget is the result of a packages/contracts target that each leg holds beside the contracts
// result: its name, its kind (sh_test where empty) and configured tags, its test.xml at the base
// and at the head ("" for none), and whether a report binds it.
type legTarget struct {
	name, kind string
	tags       []string
	base, head string
	bound      bool
}

// runKeptBun reads a current leg on each side through the embedded reader and the BUILD files of
// the side's commit. With the leg's job listed as `<job> (<leg>)` and running when the leg's Bazel
// command started, each test that passed at the base and passes at the head is kept, with no
// UNSUPPORTED row and exit 0. A head leg with ordinary/ and fresh/ is read run by run, so a test
// that fails in fresh/ alone is lost, and a manifest that binds only its ordinary/ run refuses the
// leg by name, so that failure never reads as kept. A job whose times do not hold the Bazel start
// leaves each leg the reader's unknown line, which fails the result. Executed results of the
// harnesses that .github/scripts' family files declare need no report and are left out; one of a
// bun_test-named target that no file declares with another rule refuses its leg. A leg whose
// artifact name climbs out of the store is refused by validate, and writes nothing outside the
// store. A bun_test label the head names in a configuration that holds no result of it refuses
// its leg. A target is a harness only on positive evidence: a list comprehension's lane is read
// whatever a loaded file names, so its head failure is lost; a service bun_test, untagged, is read
// beside a harness of its name pattern, which is left out; a tagged target is read whatever
// declares it. A wrapper artifact of which the reader prints no line fails the comparison of the
// reader's reports with the profile's inputs.
func TestKeptBunReadsACurrentLegThroughTheEmbeddedReader(t *testing.T) {
	t.Parallel()
	python(t)
	repo, base, head := bunCommits(t, contractsTree, contractsTree)
	failed := junit("src/a.test.ts", bunCase{"group > works", "pass"}, bunCase{"top", "fail"})
	ordinary := []string{"ordinary"}
	runner := []string{bunRunnerTag}
	kept := func(count string) []string {
		return []string{`KEPT "packages/contracts/src/a.test.ts: group > works"`, `KEPT "packages/contracts/src/a.test.ts: top"`, count}
	}
	unreported := func(target string) string {
		return "UNSUPPORTED head head-leg: the reader reads the BEP result {Label://packages/contracts:" + target + " Configuration:" + contractsConfig + " Run:1 Shard:1 Attempt:1} of ordinary/bep.json, and no report binds it"
	}
	for _, c := range []struct {
		name string
		// runs are the head leg's run directories; the base leg has ordinary/ alone. fresh replaces
		// the contracts test.xml of the head's fresh/, and ordinaryOnly binds only its ordinary/.
		runs         []string
		fresh        string
		ordinaryOnly bool
		// late has each job start after the legs' Bazel command.
		late bool
		// unbound are labels of .github/scripts whose results each leg holds with no report.
		unbound []string
		// files are added to the tree at both commits, and targets are results of the contracts
		// package's targets that each leg holds beside the contracts result.
		files   map[string]string
		targets []legTarget
		// announce names the configurations the head's targetConfigured event of the contracts
		// target announces its completion in.
		announce []string
		// empty is nil for no head leg of an empty part, else the entries its archive holds beside
		// empty-part.
		empty []string
		// unlisted adds a head wrapper artifact whose job lists no step that uploads it.
		unlisted bool
		// rename gives the head leg's artifact this name; refused is the error validate gives, and
		// fails the one runKeptBun gives.
		rename, refused, fails string
		status                 int
		want                   []string
		shows                  string
	}{
		{name: "a pass at both sides", runs: ordinary, want: kept("KEPT-BUN base_pass=2 kept=2 lost=0 unsupported=0")},
		{name: "a head failure in fresh/ alone", runs: []string{"ordinary", "fresh"}, fresh: failed, status: 1, want: []string{
			`KEPT "packages/contracts/src/a.test.ts: group > works"`,
			`LOST "packages/contracts/src/a.test.ts: top" head=fail,pass`,
			"KEPT-BUN base_pass=2 kept=1 lost=1 unsupported=0",
		}},
		{name: "a head failure in fresh/ alone, with only ordinary/ bound", runs: []string{"ordinary", "fresh"}, fresh: failed, ordinaryOnly: true, status: 1, want: []string{
			`LOST "packages/contracts/src/a.test.ts: group > works" head=absent`,
			`LOST "packages/contracts/src/a.test.ts: top" head=absent`,
			"KEPT-BUN base_pass=2 kept=0 lost=2 unsupported=3",
		}, shows: "UNSUPPORTED head head-leg: the reader reads the run fresh/, and the manifest does not bind fresh/bep.json"},
		{name: "a job that started after the Bazel command", runs: ordinary, late: true, status: 1, want: kept("KEPT-BUN base_pass=2 kept=2 lost=0 unsupported=2")},
		{name: "the harnesses .github/scripts' family files declare, with no report", runs: ordinary, files: harnessFamilyFiles,
			unbound: []string{"//.github/scripts:bun_test_fixture_test"}, want: kept("KEPT-BUN base_pass=2 kept=2 lost=0 unsupported=0")},
		{name: "a bun_test-named target no file declares with another rule, with no report", runs: ordinary,
			unbound: []string{"//.github/scripts:bun_test_other_test"}, status: 1, want: []string{"KEPT-BUN base_pass=0 kept=0 lost=0 unsupported=6"}},
		{name: "a leg of a validated empty part beside the head leg", runs: ordinary, empty: []string{},
			want: kept("KEPT-BUN base_pass=2 kept=2 lost=0 unsupported=0"), shows: "artifact=bazel-bep-test-x86_64-4 empty-part"},
		{name: "a leg bound as an empty part's whose archive also holds a run", runs: ordinary, empty: []string{"ordinary/test-results.jsonl"}, status: 1,
			want:  kept("KEPT-BUN base_pass=2 kept=2 lost=0 unsupported=1"),
			shows: "UNSUPPORTED head head-empty: the manifest binds the artifact as the leg of an empty part, and it holds ordinary/test-results.jsonl beside empty-part"},
		{name: "a leg bound as an empty part's whose archive also holds files at its root", runs: ordinary, empty: []string{"testlogs/packages/pi-legion/bun_test/test.xml", "test-results.jsonl"}, status: 1,
			want:  kept("KEPT-BUN base_pass=2 kept=2 lost=0 unsupported=1"),
			shows: "UNSUPPORTED head head-empty: the manifest binds the artifact as the leg of an empty part, and it holds testlogs/packages/pi-legion/bun_test/test.xml beside empty-part"},
		{name: "a leg bound as an empty part's whose archive also holds a directory entry", runs: ordinary, empty: []string{"ordinary/"}, status: 1,
			want:  kept("KEPT-BUN base_pass=2 kept=2 lost=0 unsupported=1"),
			shows: "UNSUPPORTED head head-empty: the manifest binds the artifact as the leg of an empty part, and it holds ordinary/ beside empty-part"},
		{name: "a head leg whose artifact name climbs out of the store", runs: ordinary, rename: "bazel-bep-x/../../../../escaped",
			refused: "must be one path component", fails: "names a path outside"},
		{name: "a bun_test label the head announces in a second configuration that holds no result of it", runs: ordinary, announce: []string{contractsConfig, "cfg-b"}, status: 1, want: []string{
			`LOST "packages/contracts/src/a.test.ts: group > works" head=absent`,
			`LOST "packages/contracts/src/a.test.ts: top" head=absent`,
			"KEPT-BUN base_pass=2 kept=0 lost=2 unsupported=3",
		}, shows: `UNSUPPORTED head head-leg: the build events of ordinary/bep.json announce or complete //packages/contracts:bun_test in the configuration "cfg-b" and hold no result of it there`},
		{name: "a tagged lane of a list comprehension that a loaded file names, failing at the head", runs: ordinary, files: lanesFiles,
			targets: []legTarget{
				{name: "bun_test_visible", tags: runner, base: contractsJUnit, head: contractsJUnit, bound: true},
				{name: "bun_test_hidden", tags: runner, base: contractsJUnit, head: failed, bound: true},
			}, status: 1, want: []string{
				`KEPT "packages/contracts/src/a.test.ts: group > works"`,
				`LOST "packages/contracts/src/a.test.ts: top" head=fail,pass`,
				"KEPT-BUN base_pass=2 kept=1 lost=1 unsupported=0",
			}},
		{name: "a service bun_test called under a load alias, failing at the head", runs: ordinary, files: aliasFiles,
			targets: []legTarget{{name: "bun_test_aliased", kind: "service_test rule", base: contractsJUnit, head: failed, bound: true}},
			status:  1, want: []string{
				`KEPT "packages/contracts/src/a.test.ts: group > works"`,
				`LOST "packages/contracts/src/a.test.ts: top" head=fail,pass`,
				"KEPT-BUN base_pass=2 kept=1 lost=1 unsupported=0",
			}},
		{name: "a lane of a list comprehension that a loaded file names, with no report", runs: ordinary, files: lanesFiles,
			targets: []legTarget{{name: "bun_test_hidden"}}, status: 1, want: []string{"KEPT-BUN base_pass=0 kept=0 lost=0 unsupported=6"}, shows: unreported("bun_test_hidden")},
		{name: "a service bun_test beside a harness of its name pattern", runs: ordinary, files: servicesFiles,
			targets: []legTarget{{name: "bun_test_service", kind: "service_test rule", base: contractsJUnit, head: contractsJUnit, bound: true}, {name: "bun_test_harness"}},
			want:    kept("KEPT-BUN base_pass=2 kept=2 lost=0 unsupported=0")},
		{name: "a service bun_test with no report beside a harness of its name pattern", runs: ordinary, files: servicesFiles,
			targets: []legTarget{{name: "bun_test_service", kind: "service_test rule"}, {name: "bun_test_harness"}},
			status:  1, want: []string{"KEPT-BUN base_pass=0 kept=0 lost=0 unsupported=6"}, shows: unreported("bun_test_service")},
		{name: "a tagged target only another function's call names, with no report", runs: ordinary, files: suiteFiles,
			targets: []legTarget{{name: "bun_test_suite", tags: runner}}, status: 1, want: []string{"KEPT-BUN base_pass=0 kept=0 lost=0 unsupported=6"}, shows: unreported("bun_test_suite")},
		{name: "an untagged timed service target only another function's call names, failing at the head", runs: ordinary, files: suiteFiles,
			targets: []legTarget{{name: "bun_test_suite", kind: "timed_service_test rule", base: contractsJUnit, head: failed, bound: true}},
			status:  1, want: kept("KEPT-BUN base_pass=2 kept=2 lost=0 unsupported=2"),
			shows: "UNSUPPORTED head reader: {\"job_id\": 701, \"job\": \"test-x86_64 (3)\", \"attempt\": 1, \"report\": \"bazel-bep-test-x86_64-3/ordinary //packages/contracts:bun_test_suite\", \"unknown\": \"the directory bun ran it in is unknown"},
		{name: "an untagged lane of a list comprehension that a loaded file names, failing at the head", runs: ordinary, files: lanesFiles,
			targets: []legTarget{{name: "bun_test_hidden", base: contractsJUnit, head: failed, bound: true}},
			status:  1, want: []string{
				`KEPT "packages/contracts/src/a.test.ts: group > works"`,
				`LOST "packages/contracts/src/a.test.ts: top" head=fail,pass`,
				"KEPT-BUN base_pass=2 kept=1 lost=1 unsupported=0",
			}},
		{name: "a tagged target only another function's call names, bound", runs: ordinary, files: suiteFiles,
			targets: []legTarget{{name: "bun_test_suite", tags: runner, base: contractsJUnit, head: contractsJUnit, bound: true}},
			status:  1, want: kept("KEPT-BUN base_pass=2 kept=2 lost=0 unsupported=2"),
			shows: "UNSUPPORTED head reader: {\"job_id\": 701, \"job\": \"test-x86_64 (3)\", \"attempt\": 1, \"report\": \"bazel-bep-test-x86_64-3/ordinary //packages/contracts:bun_test_suite\", \"unknown\": \"the directory bun ran it in is unknown"},
		{name: "a report bound to a harness's result", runs: ordinary, files: servicesFiles,
			targets: []legTarget{{name: "bun_test_harness", base: contractsJUnit, head: contractsJUnit, bound: true}},
			status:  1, want: []string{"KEPT-BUN base_pass=0 kept=0 lost=0 unsupported=6"},
			shows: "UNSUPPORTED head head-leg-ordinary-bun_test_harness: it binds the result of //packages/contracts:bun_test_harness, a harness the reader leaves out and prints no line of"},
		{name: "a wrapper artifact of which the reader prints no line", runs: ordinary, unlisted: true, status: 1,
			want:  kept("KEPT-BUN base_pass=2 kept=2 lost=0 unsupported=2"),
			shows: "UNSUPPORTED head head-shared: the profile accepted the wrapper artifact bun-test-reports-501 whole, and the reader printed no line of its job 501"},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newBunFixture(t)
			repo, base, head := repo, base, head
			if c.files != nil {
				tree := withFiles(c.files)
				repo, base, head = bunCommits(t, tree, tree)
			}
			f.m.BaseSHA, f.m.HeadSHA = base, head
			results := []bepResult{executed(contractsLabel, contractsConfig, contractsXML)}
			for _, label := range c.unbound {
				name := strings.SplitN(label, ":", 2)[1]
				results = append(results, executed(label, contractsConfig, "testlogs/.github/scripts/"+name+"/test.xml"))
			}
			targets := make([]bepResult, len(c.targets))
			for i, x := range c.targets {
				targets[i] = executed("//packages/contracts:"+x.name, contractsConfig, "testlogs/packages/contracts/"+x.name+"/test.xml")
				targets[i].kind, targets[i].tags = cmp.Or(x.kind, wrapperKind), x.tags
			}
			results = append(results, targets...)
			headResults := slices.Clone(results)
			for _, config := range c.announce {
				headResults[0].children = append(headResults[0].children, idIn("targetCompleted", contractsLabel, config))
			}
			b := f.current("base-leg", "base", base, 1, contractsJUnit, ordinary, results...)
			s := f.current("head-leg", "head", head, 2, contractsJUnit, c.runs, headResults...)
			for i, x := range c.targets {
				if x.base != "" {
					f.target(b, "base", ordinary, targets[i], x.base, x.bound)
				}
				if x.head != "" {
					f.target(s, "head", c.runs, targets[i], x.head, x.bound)
				}
			}
			if c.fresh != "" {
				f.rewrite(s, "fresh/"+contractsXML, c.fresh)
			}
			if c.ordinaryOnly {
				s.Artifact.Members = slices.DeleteFunc(s.Artifact.Members, func(m memberInput) bool { return strings.HasPrefix(m.Path, "fresh/") })
				f.m.Reports = slices.DeleteFunc(f.m.Reports, func(r reportInput) bool { return r.BEP.Stream == inputRef{s.Key, "fresh/" + bunStream} })
			}
			if c.empty != nil {
				f.emptyLeg("head-empty", head, 2, c.empty...)
			}
			if c.unlisted {
				f.artifact("head-shared", bunWrapperPrefix+"501", head, 2, 501, sharedJob, []gh.Step{{Name: "Set up job", Conclusion: "success"}}, sharedMembers())
			}
			if c.rename != "" {
				s.Artifact.Name = c.rename
			}
			if c.late {
				for attempt, jobs := range f.files.jobs {
					for i := range jobs {
						jobs[i].StartedAt, jobs[i].CompletedAt = legStart.Add(time.Minute), legStart.Add(time.Hour)
					}
					f.files.jobs[attempt] = jobs
				}
			}
			f.acquire()
			if err := f.m.validate(); c.refused == "" && err != nil || c.refused != "" && (err == nil || !strings.Contains(err.Error(), c.refused)) {
				t.Errorf("validate: %v, want %q", err, c.refused)
			}
			src, err := newSourceRepo(context.Background(), f.dir, repo, false)
			if err != nil {
				t.Fatal(err)
			}
			output := filepath.Join(f.dir, "output")
			if err := os.MkdirAll(output, 0o700); err != nil {
				t.Fatal(err)
			}
			status, err := runKeptBun(context.Background(), f.m, f.files, src, filepath.Join(f.dir, "work"), output, &invocation{output: output})
			if c.fails != "" {
				if err == nil || !strings.Contains(err.Error(), c.fails) {
					t.Errorf("runKeptBun: %v, want %q", err, c.fails)
				}
				// Four .. above the head's store, beside the work directory.
				if _, err := os.Stat(filepath.Join(f.dir, "escaped")); !os.IsNotExist(err) {
					t.Errorf("runKeptBun wrote outside its work directory (%v)", err)
				}
				return
			}
			report, _ := os.ReadFile(filepath.Join(output, "report.txt"))
			var got []string
			for _, line := range strings.Split(strings.TrimSpace(string(report)), "\n") {
				if !strings.HasPrefix(line, "REPORT ") && !strings.HasPrefix(line, "UNSUPPORTED ") {
					got = append(got, line)
				}
			}
			if err != nil || status != c.status || !slices.Equal(got, c.want) {
				t.Errorf("status %d, err %v, report.txt:\n%s\nwant exit %d and the rows\n%s", status, err, report, c.status, strings.Join(c.want, "\n"))
			}
			if c.shows != "" && !strings.Contains(string(report), c.shows) {
				t.Errorf("report.txt:\n%s\nwant the row %q", report, c.shows)
			}
		})
	}
}

// A bun_test-named target is a harness, whose result needs no report, only on positive evidence:
// its configured tags lack bun-runner, its package's BUILD file or a .bzl file it loads gives its
// name as a literal to another function's call and to no bun_test call, and no bun_test call there
// gives a name that is no literal. Each target here has a result with no report, so a target read
// as a Bun test refuses its leg, and a harness refuses nothing.
func TestBunStoreTakesATargetForAHarnessOnlyOnPositiveEvidence(t *testing.T) {
	t.Parallel()
	runner := []string{bunRunnerTag}
	for _, c := range []struct {
		name   string
		files  map[string]string
		target string
		kind   string
		tags   []string
		read   bool
	}{
		{"a lane of a list comprehension that a loaded file names", lanesFiles, "bun_test_hidden", "", nil, true},
		{"a tagged lane of a list comprehension that a loaded file names", lanesFiles, "bun_test_hidden", "", runner, true},
		{"an untagged service bun_test", servicesFiles, "bun_test_service", "service_test rule", nil, true},
		{"a harness beside a service bun_test", servicesFiles, "bun_test_harness", "", nil, false},
		{"a tagged target only another function's call names", suiteFiles, "bun_test_suite", "", runner, true},
		{"an untagged target only another function's call names", suiteFiles, "bun_test_suite", "", nil, false},
		{"an untagged service target only another function's call names", suiteFiles, "bun_test_suite", "service_test rule", nil, true},
		{"an untagged timed service target only another function's call names", suiteFiles, "bun_test_suite", "timed_service_test rule", nil, true},
		{"a target a loaded macro passes its own name to bun_test for", macroFiles, "bun_test_suite", "", nil, true},
		{"an untagged service bun_test called under a load alias", aliasFiles, "bun_test_aliased", "service_test rule", nil, true},
		{"an untagged target an aliased bun_test call of a loaded file names", aliasSuiteFiles, "bun_test_suite", "", nil, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			tree := withFiles(c.files)
			repo, base, head := bunCommits(t, tree, tree)
			f := newBunFixture(t)
			f.m.BaseSHA, f.m.HeadSHA = base, head
			r := executed("//packages/contracts:"+c.target, contractsConfig, "testlogs/packages/contracts/"+c.target+"/test.xml")
			r.kind, r.tags = cmp.Or(c.kind, wrapperKind), c.tags
			f.current("head-leg", "head", head, 2, contractsJUnit, []string{"ordinary"}, executed(contractsLabel, contractsConfig, contractsXML), r)
			src, err := newSourceRepo(context.Background(), f.dir, repo, false)
			if err != nil {
				t.Fatal(err)
			}
			p, err := bunStore(f.m, f.files, "head", filepath.Join(f.dir, "head", "store"), newBunDeclarations(context.Background(), src, head).harness)
			if err != nil {
				t.Fatal(err)
			}
			var want, got []string
			if c.read {
				want = []string{fmt.Sprintf("UNSUPPORTED head head-leg: the reader reads the BEP result %+v of ordinary/bep.json, and no report binds it", r.id)}
			}
			for _, u := range p.refused {
				got = append(got, u.line())
			}
			if !slices.Equal(got, want) {
				t.Errorf("refusals %q, want %q", got, want)
			}
		})
	}
}

// Each side's reader requires the files of require_files its commit holds, the base each move's
// from file and the head each move's to file, so a renamed file listed by its base path passes by
// its moves. invocation.json records each side's reader command with its own list. A require_files
// entry the base does not hold is refused, a move's to file too.
func TestKeptBunRequiresOnEachSideTheFilesItsCommitHolds(t *testing.T) {
	t.Parallel()
	python(t)
	a, b, added, other := "packages/contracts/src/a.test.ts", "packages/contracts/src/b.test.ts", "packages/contracts/src/c.test.ts", "packages/contracts/src/d.test.ts"
	both := []bunCase{{"group > works", "pass"}, {"top", "pass"}}
	// The base holds a.test.ts and d.test.ts; the head renames a.test.ts to b.test.ts.
	baseTree := withFiles(map[string]string{other: "test(\"x\", () => {})\n"})
	renamed := map[string]string{"packages/contracts/BUILD.bazel": contractsBuild, b: "test(\"top\", () => {})\n"}
	moves := []moveInput{{From: a + ": group > works", To: b + ": group > works"}, {From: a + ": top", To: b + ": top"}}
	keptMoved := []string{
		`KEPT "packages/contracts/src/a.test.ts: group > works" -> "packages/contracts/src/b.test.ts: group > works" moved head_reports="bazel-bep-test-x86_64-3/ordinary //packages/contracts:bun_test"`,
		`KEPT "packages/contracts/src/a.test.ts: top" -> "packages/contracts/src/b.test.ts: top" moved head_reports="bazel-bep-test-x86_64-3/ordinary //packages/contracts:bun_test"`,
		"KEPT-BUN base_pass=2 kept=2 lost=0 unsupported=0",
	}
	for _, c := range []struct {
		name         string
		headTree     map[string]string
		headXML      string
		require      []string
		moves        []moveInput
		status       int
		want         []string
		baseRequires []string
		headRequires []string
		fails        string
	}{
		{"a renamed file listed by its base path, with its moves", renamed, junit("src/b.test.ts", both...), []string{a}, moves, 0, keptMoved, []string{a}, []string{b}, ""},
		{"a move from a base file require_files does not list", renamed, junit("src/b.test.ts", both...), []string{a},
			append(slices.Clone(moves), moveInput{From: other + ": x", To: b + ": x"}), 1, []string{
				`UNSUPPORTED base reader: {"run": null, "unknown": "no record of the run holds an entry of the required file packages/contracts/src/d.test.ts, so whether its tests ran is unknown"}`,
				keptMoved[0], keptMoved[1],
				`MOVE-UNUSED "packages/contracts/src/d.test.ts: x" -> "packages/contracts/src/b.test.ts: x": no base row of a required file passes as its from`,
				"KEPT-BUN base_pass=2 kept=2 lost=0 unsupported=1",
			}, []string{a, other}, []string{b}, ""},
		{"a renamed file listed by both paths, with its moves", renamed, junit("src/b.test.ts", both...), []string{a, b}, moves, 0, nil, nil, nil,
			"require_files entry packages/contracts/src/b.test.ts is no file of base_sha"},
		{"a renamed file listed by its head path, with its moves", renamed, junit("src/b.test.ts", both...), []string{b}, moves, 0, nil, nil, nil,
			"require_files entry packages/contracts/src/b.test.ts is no file of base_sha"},
		{"a renamed file listed by its head path, with another file's move into it", renamed, junit("src/b.test.ts", both...), []string{b, other},
			[]moveInput{{From: other + ": x", To: b + ": x"}}, 0, nil, nil, nil, "require_files entry packages/contracts/src/b.test.ts is no file of base_sha"},
		{"a renamed file listed by its base path alone, with no moves", renamed, junit("src/b.test.ts", both...), []string{a}, nil, 1, []string{
			`LOST "packages/contracts/src/a.test.ts: group > works" head=absent`,
			`LOST "packages/contracts/src/a.test.ts: top" head=absent`,
			"KEPT-BUN base_pass=2 kept=0 lost=2 unsupported=0",
		}, []string{a}, nil, ""},
		{"a renamed file listed by its head path, with no moves", renamed, junit("src/b.test.ts", both...), []string{b}, nil, 0, nil, nil, nil,
			"require_files entry packages/contracts/src/b.test.ts is no file of base_sha"},
		{"an added file", withFiles(map[string]string{added: "test(\"added\", () => {})\n"}),
			junitSuites(bunSuite{"src/a.test.ts", both}, bunSuite{"src/c.test.ts", []bunCase{{"added", "pass"}}}), []string{a, added}, nil, 0, nil, nil, nil,
			"require_files entry packages/contracts/src/c.test.ts is no file of base_sha"},
		{"a required file neither commit holds", contractsTree, contractsJUnit, []string{a, "packages/contracts/src/gone.test.ts"}, nil, 0, nil, nil, nil,
			"require_files entry packages/contracts/src/gone.test.ts is no file of base_sha"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			repo, base, head := bunCommits(t, baseTree, c.headTree)
			f := newBunFixture(t)
			f.m.BaseSHA, f.m.HeadSHA, f.m.RequireFiles, f.m.Moves = base, head, c.require, c.moves
			result := executed(contractsLabel, contractsConfig, contractsXML)
			f.current("base-leg", "base", base, 1, contractsJUnit, []string{"ordinary"}, result)
			f.current("head-leg", "head", head, 2, c.headXML, []string{"ordinary"}, result)
			f.acquire()
			if err := f.m.validate(); err != nil {
				t.Fatal(err)
			}
			src, err := newSourceRepo(context.Background(), f.dir, repo, false)
			if err != nil {
				t.Fatal(err)
			}
			output := filepath.Join(f.dir, "output")
			if err := os.MkdirAll(output, 0o700); err != nil {
				t.Fatal(err)
			}
			record := &invocation{output: output}
			status, err := runKeptBun(context.Background(), f.m, f.files, src, filepath.Join(f.dir, "work"), output, record)
			if c.fails != "" {
				if err == nil || !strings.Contains(err.Error(), c.fails) {
					t.Errorf("runKeptBun: %v, want %q", err, c.fails)
				}
				return
			}
			report, _ := os.ReadFile(filepath.Join(output, "report.txt"))
			var got []string
			for _, line := range strings.Split(strings.TrimSpace(string(report)), "\n") {
				if !strings.HasPrefix(line, "REPORT ") {
					got = append(got, line)
				}
			}
			if err != nil || status != c.status || !slices.Equal(got, c.want) {
				t.Errorf("status %d, err %v, report.txt:\n%s\nwant exit %d and the rows\n%s", status, err, report, c.status, strings.Join(c.want, "\n"))
			}
			for side, want := range map[string][]string{"base": c.baseRequires, "head": c.headRequires} {
				argv := record.SideArguments[side]
				var required []string
				for i, arg := range argv {
					if arg == "--require-file" && i+1 < len(argv) {
						required = append(required, argv[i+1])
					}
				}
				if !slices.Contains(argv, filepath.Join(f.dir, "work", side, "store")) || !slices.Equal(required, want) {
					t.Errorf("invocation.json's %s reader command %q, want its store and the required files %q", side, argv, want)
				}
			}
		})
	}
}

func rowLine(file, name, status string) string {
	return event(map[string]any{"job_id": 601, "job": contractsJob, "attempt": 1, "report": contractsLeg + " " + contractsLabel, "file": file, "name": name, "status": status, "seconds": 0.001, "line": 1})
}

// An unknown line is an UNSUPPORTED row, which fails the invocation's result; an exit 1 with no
// unknown line, a traceback or a line that is no row leaves the read incomplete.
func TestBunReadMakesAnUnknownLineUnsupportedAndAnUnexplainedExitIncomplete(t *testing.T) {
	t.Parallel()
	pass := rowLine("packages/contracts/src/a.test.ts", "top", "pass")
	unknown := `{"run": null, "unknown": "no record of the run holds an entry of the required file packages/contracts/src/a.test.ts, so whether its tests ran is unknown"}`
	rows, unsupported, _, err := parseBunRead(1, []byte(pass+"\n"+unknown+"\n"), []byte("bun_test_reports: 1 record(s) UNKNOWN\n"))
	if err != nil || len(rows) != 1 || len(unsupported) != 1 || unsupported[0].Reason != unknown {
		t.Fatalf("rows %+v, unsupported %+v, err %v; want the row and the unknown line", rows, unsupported, err)
	}
	output := t.TempDir()
	m := &proofManifest{BaseSHA: bunBaseSHA, HeadSHA: bunHeadSHA, RequireFiles: []string{"packages/contracts/src/a.test.ts"}}
	base := bunSideRead{Side: "base", RequireFiles: m.RequireFiles, rows: rows}
	head := bunSideRead{Side: "head", Unsupported: []bunRefusal{{Side: "head", Subject: "reader", Reason: unknown}}, rows: rows}
	status, err := writeKeptBun(m, base, head, output, &invocation{output: output})
	report, _ := os.ReadFile(filepath.Join(output, "report.txt"))
	if err != nil || status != 1 || !strings.Contains(string(report), "UNSUPPORTED head reader: "+unknown+"\n") || !strings.Contains(string(report), "KEPT-BUN base_pass=1 kept=1 lost=0 unsupported=1\n") {
		t.Errorf("status %d, err %v, report.txt:\n%s\nwant exit 1 with the UNSUPPORTED row", status, err, report)
	}

	reused := strings.TrimSuffix(pass, "}") + `, "execution": "reused-remote"}`
	if rows, unsupported, _, err := parseBunRead(0, []byte(reused+"\n"), nil); err != nil || len(rows) != 0 || len(unsupported) != 1 || unsupported[0].Subject != "reused" {
		t.Errorf("a reused row: rows %+v, unsupported %+v, err %v; want it UNSUPPORTED", rows, unsupported, err)
	}
	for _, c := range []struct {
		name   string
		status int
		stdout string
		stderr string
	}{
		{"exit 1 with no unknown line", 1, pass + "\n", ""},
		{"an unknown line whose report is neither a string nor null", 1, `{"job_id": 601, "report": 1, "unknown": "clause 2: it has no report"}` + "\n", ""},
		{"a traceback", 1, unknown + "\n", "Traceback (most recent call last):\n  File \"bun_test_reports.py\"\nKeyError: 'steps'\n"},
		{"a usage error", 2, "", "usage: bun_test_reports.py\n"},
		{"a line that is no row", 0, "not json\n", ""},
		{"exit 0 with an unknown line", 0, unknown + "\n", ""},
	} {
		if _, _, _, err := parseBunRead(c.status, []byte(c.stdout), []byte(c.stderr)); err == nil {
			t.Errorf("%s: no error, want the read incomplete", c.name)
		}
	}
}

func bunRows(lines ...string) []bunRow {
	var out []bunRow
	for _, line := range lines {
		var r bunRow
		if err := json.Unmarshal([]byte(line), &r); err != nil {
			panic(err)
		}
		out = append(out, r)
	}
	return out
}

// A base pass of a required file that fails or is absent at the head, or that one head report
// passes and another fails, is LOST; a test of another file, or that did not pass at the base, is
// not compared.
func TestKeptBunLosesABasePassThatDoesNotPassAtTheHead(t *testing.T) {
	t.Parallel()
	a := "packages/contracts/src/a.test.ts"
	m := &proofManifest{BaseSHA: bunBaseSHA, HeadSHA: bunHeadSHA, RequireFiles: []string{a}}
	base := bunRows(rowLine(a, "kept", "pass"), rowLine(a, "fails", "pass"), rowLine(a, "gone", "pass"), rowLine(a, "split", "pass"), rowLine(a, "skipped", "skip"), rowLine("packages/other/x.test.ts", "elsewhere", "pass"))
	head := bunRows(rowLine(a, "kept", "pass"), rowLine(a, "fails", "fail"), rowLine(a, "split", "pass"), rowLine(a, "skipped", "skip"))
	head = append(head, bunRow{Report: contractsLeg + " //packages/contracts:bun_test_slow", File: a, Name: "split", Status: "fail"})
	output := t.TempDir()
	status, err := writeKeptBun(m, bunSideRead{Side: "base", RequireFiles: m.RequireFiles, rows: base}, bunSideRead{Side: "head", rows: head}, output, &invocation{output: output})
	report, _ := os.ReadFile(filepath.Join(output, "report.txt"))
	want := strings.Join([]string{
		`LOST "packages/contracts/src/a.test.ts: fails" head=fail`,
		`LOST "packages/contracts/src/a.test.ts: gone" head=absent`,
		`KEPT "packages/contracts/src/a.test.ts: kept"`,
		`LOST "packages/contracts/src/a.test.ts: split" head=fail,pass`,
		"KEPT-BUN base_pass=4 kept=1 lost=3 unsupported=0",
	}, "\n") + "\n"
	if err != nil || status != 1 || string(report) != want {
		t.Errorf("status %d, err %v, report.txt:\n%s\nwant exit 1 and\n%s", status, err, report, want)
	}
}

// A test the manifest moves is kept by its pass at the head under its new file and name.
func TestKeptBunKeepsAMovedTest(t *testing.T) {
	t.Parallel()
	a, b := "packages/contracts/src/a.test.ts", "packages/contracts/src/b.test.ts"
	m := &proofManifest{BaseSHA: bunBaseSHA, HeadSHA: bunHeadSHA, RequireFiles: []string{a}}
	base, head := bunRows(rowLine(a, "old name", "pass")), bunRows(rowLine(b, "new name", "pass"))
	if tests, _ := keptBun(m, m.RequireFiles, base, head); len(tests) != 1 || tests[0].Result != "lost" {
		t.Fatalf("without a move: %+v, want the test lost", tests)
	}
	m.Moves = []moveInput{{From: a + ": old name", To: b + ": new name"}, {From: a + ": never ran", To: b + ": never ran"}}
	output := t.TempDir()
	status, err := writeKeptBun(m, bunSideRead{Side: "base", RequireFiles: m.RequireFiles, rows: base}, bunSideRead{Side: "head", rows: head}, output, &invocation{output: output})
	report, _ := os.ReadFile(filepath.Join(output, "report.txt"))
	want := strings.Join([]string{
		`KEPT "packages/contracts/src/a.test.ts: old name" -> "packages/contracts/src/b.test.ts: new name" moved head_reports="` + contractsLeg + ` ` + contractsLabel + `"`,
		`MOVE-UNUSED "packages/contracts/src/a.test.ts: never ran" -> "packages/contracts/src/b.test.ts: never ran": no base row of a required file passes as its from`,
		"KEPT-BUN base_pass=1 kept=1 lost=0 unsupported=0",
	}, "\n") + "\n"
	if err != nil || status != 0 || string(report) != want {
		t.Errorf("status %d, err %v, report.txt:\n%s\nwant exit 0 and\n%s", status, err, report, want)
	}
}

// A test is keyed by its file and its name, not by the two joined: a head row of file `<a>: y`
// and name `z` is not the base test of file `<a>` and name `y: z`.
func TestKeptBunKeysATestByItsFileAndName(t *testing.T) {
	t.Parallel()
	a := "packages/contracts/src/a.test.ts"
	m := &proofManifest{BaseSHA: bunBaseSHA, HeadSHA: bunHeadSHA, RequireFiles: []string{a}}
	tests, _ := keptBun(m, m.RequireFiles, bunRows(rowLine(a, "y: z", "pass")), bunRows(rowLine(a+": y", "z", "pass")))
	if len(tests) != 1 || tests[0].Result != "lost" || len(tests[0].Statuses) != 0 {
		t.Errorf("tests %+v, want the base test lost and absent at the head", tests)
	}
}

// The reports the reader printed on a side are compared with the inputs the profile accepted
// there: an accepted result under the reader's report of it, an accepted wrapper artifact under
// its job. Each printed report of no accepted input, and each accepted input of which no line is
// printed, is refused, but for a result whose test.xml declares no test, of which the reader
// prints nothing.
func TestBunSeamRefusesEachDifferenceBetweenTheReaderAndTheProfile(t *testing.T) {
	t.Parallel()
	result := bep.ResultID{Label: contractsLabel, Configuration: contractsConfig, Run: 1, Shard: 1, Attempt: 1}
	retried, empty := result, result
	retried.Attempt, empty.Label = 2, "//packages/contracts:bun_test_empty"
	inputs := []bunInput{
		{Source: "head-leg", JobID: 701, Artifact: currentLeg, Events: "ordinary/" + bunStream, Report: "head-leg-ordinary", Result: &result},
		{Source: "head-contracts", JobID: 601, Artifact: contractsLeg, Events: bunStream, Report: "head-contracts", Result: &retried},
		{Source: "head-leg", JobID: 701, Artifact: currentLeg, Events: "ordinary/" + bunStream, Report: "head-leg-empty", Result: &empty, noTests: true},
		{Source: "head-shared", JobID: 501, Artifact: bunWrapperPrefix + "501"},
		{Source: "head-empty", JobID: 704, Artifact: "bazel-bep-test-x86_64-4", EmptyPart: true},
	}
	row := func(job any, report string) string {
		return event(map[string]any{"job_id": job, "job": "j", "attempt": 1, "report": report, "file": "packages/contracts/src/a.test.ts", "name": "top", "status": "pass", "seconds": 0.001, "line": 1})
	}
	agreed := []string{
		row(701, currentLeg+"/ordinary "+contractsLabel),
		row(601, contractsLeg+" "+contractsLabel+" (run 1, shard 1, attempt 2)"),
		row(501, sharedReport),
		`{"job_id": 501, "job": "j", "attempt": 1, "report": null, "unknown": "the job ended cancelled"}`,
		`{"run": null, "unknown": "no record of the run holds an entry of the required file"}`,
	}
	unaccepted := func(report string) []string {
		return []string{fmt.Sprintf("UNSUPPORTED head reader report %q: the profile accepted no input of it", report)}
	}
	for _, c := range []struct {
		name  string
		lines []string
		want  []string
	}{
		{"a report of each accepted input", agreed, nil},
		{"a row of a result the profile did not accept", append(slices.Clone(agreed), row(701, currentLeg+"/ordinary //packages/contracts:bun_test_other")),
			unaccepted(currentLeg + "/ordinary //packages/contracts:bun_test_other")},
		{"an unknown line of a result the profile did not accept", append(slices.Clone(agreed), `{"job_id": null, "job": null, "attempt": null, "report": "`+currentLeg+`/fresh `+contractsLabel+`", "unknown": "clause 2: it has no report"}`),
			unaccepted(currentLeg + "/fresh " + contractsLabel)},
		{"a Bazel leg's report under a wrapper's job", append(slices.Clone(agreed), row(501, currentLeg+"/fresh "+contractsLabel)),
			unaccepted(currentLeg + "/fresh " + contractsLabel)},
		{"a report of a job no accepted wrapper is of", append(slices.Clone(agreed), row(502, "packages/other/test.xml")), unaccepted("packages/other/test.xml")},
		{"an accepted result of which no line is printed", agreed[1:], []string{
			`UNSUPPORTED head head-leg-ordinary: the profile accepted its result as the reader's report "bazel-bep-test-x86_64-3/ordinary //packages/contracts:bun_test", and the reader printed no line of it, though its test.xml does not declare zero tests`,
		}},
		{"an accepted wrapper of which no line is printed", slices.Delete(slices.Clone(agreed), 2, 3), []string{
			"UNSUPPORTED head head-shared: the profile accepted the wrapper artifact bun-test-reports-501 whole, and the reader printed no line of its job 501",
		}},
	} {
		_, _, printed, err := parseBunRead(1, []byte(strings.Join(c.lines, "\n")+"\n"), nil)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		var got []string
		for _, u := range bunSeam(inputs, printed) {
			u.Side = "head"
			got = append(got, u.line())
		}
		if !slices.Equal(got, c.want) {
			t.Errorf("%s: refusals\n%q\nwant\n%q", c.name, got, c.want)
		}
	}
}

// observeJob keeps a job's steps for the Bun profile alone, whose reader finds a wrapper artifact
// by its job's step, so no other profile's record, runs-recorded-v1's runs.json among them, holds
// steps.
func TestObserveJobKeepsStepsForTheBunProfileAlone(t *testing.T) {
	t.Parallel()
	j := &gh.Job{ID: 501, RunID: 2, RunAttempt: 1, HeadSHA: bunHeadSHA, Name: sharedJob, Status: "completed", Conclusion: "success",
		StartedAt: jobStart, CompletedAt: jobStart.Add(time.Hour), Steps: []gh.Step{{Name: "Keep the bun test reports", Conclusion: "success"}}}
	for _, profile := range supportedProfiles {
		content, err := json.Marshal(observeJob(j, profile))
		if err != nil {
			t.Fatal(err)
		}
		if got, want := strings.Contains(string(content), `"steps"`), profile == "kept-bun-v1"; got != want {
			t.Errorf("%s: %s, want steps %v", profile, content, want)
		}
	}
}

// bunScriptsEnv names the variable through which the test target gives the runfiles path of
// .github/scripts/bun_test_reports.py ($(rlocationpath //.github/scripts:bun_test_reports.py)):
// the target's data puts the record module, the BUILD file and its family files beside it.
const bunScriptsEnv = "BUN_TEST_REPORTS_SCRIPT"

// treeScripts is the tree's .github/scripts directory: under Bazel (TEST_SRCDIR set) the runfiles
// directory of the file bunScriptsEnv names, which a target that names none fails by name; outside
// Bazel the checkout's, four directories above this package.
func treeScripts(t *testing.T) string {
	t.Helper()
	srcdir := os.Getenv("TEST_SRCDIR")
	if srcdir == "" {
		return filepath.Join("..", "..", "..", "..", ".github", "scripts")
	}
	runfile := os.Getenv(bunScriptsEnv)
	if runfile == "" {
		t.Fatalf("%s is unset under Bazel: the target holds //.github/scripts:bun_test_reports.py in its data and names its rlocationpath in %s", bunScriptsEnv, bunScriptsEnv)
	}
	return filepath.Dir(filepath.Join(srcdir, runfile))
}

// The embedded Bun reader and record module are, byte for byte, the .github/scripts files of the
// same tree, and each pin holds its script's hash: a change to either script that is not copied
// here fails, so the profile never runs a reader its own tree does not hold.
func TestBunReaderCopiesAreTheTreesScripts(t *testing.T) {
	t.Parallel()
	for i, embedded := range [][]byte{bunReports, bunRecord} {
		pin := bunPins[i]
		script, err := os.ReadFile(filepath.Join(treeScripts(t), pin.Filename))
		if err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(script)
		copied := sha256.Sum256(embedded)
		if string(embedded) != string(script) {
			t.Errorf("tools/bazelci/cmd/ci-test-results/pinned/%s (sha256 %s) differs from .github/scripts/%s (sha256 %s): copy the script over it and set its pin's hash", pin.Filename, hex.EncodeToString(copied[:]), pin.Filename, hex.EncodeToString(sum[:]))
		}
		if hex.EncodeToString(sum[:]) != pin.SHA256 {
			t.Errorf("the pin of %s holds sha256 %s, and .github/scripts/%s has %s", pin.Filename, pin.SHA256, pin.Filename, hex.EncodeToString(sum[:]))
		}
	}
}
