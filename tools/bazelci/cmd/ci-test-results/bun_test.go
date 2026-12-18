package main

import (
	"archive/zip"
	"bytes"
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

// junit is a report as bun 1.4.4's JUnit reporter writes it: a file's suite, holding each test, a
// test named `<describe> > <test>` inside its describe's suite.
func junit(file string, cases ...bunCase) string {
	var b strings.Builder
	fmt.Fprintf(&b, "<?xml version=\"1.0\" encoding=\"UTF-8\"?>\n<testsuites name=\"bun test\" tests=\"%d\">\n  <testsuite name=%q file=%q>\n", len(cases), file, file)
	for i, c := range cases {
		describe, name, nested := strings.Cut(c.name, " > ")
		if !nested {
			name = describe
		}
		body := map[string]string{"pass": "", "fail": "<failure type=\"AssertionError\" />", "skip": "<skipped />"}[c.status]
		testcase := fmt.Sprintf("<testcase name=%q classname=%q time=\"0.001\" file=%q line=\"%d\" assertions=\"1\">%s</testcase>", name, describe, file, i+1, body)
		if nested {
			testcase = fmt.Sprintf("<testsuite name=%q file=%q line=\"%d\">%s</testsuite>", describe, file, i+1, testcase)
		}
		b.WriteString("    " + testcase + "\n")
	}
	b.WriteString("  </testsuite>\n</testsuites>\n")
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

// bepResult is a testResult event and its target's events: its configured kind and completed build.
type bepResult struct {
	id      bep.ResultID
	kind    string
	payload map[string]any
}

// executed is the PASSED result of an executed run of the label whose test.xml is at the member,
// as a leg of .github/actions/bazel-test gives it: its id names run, shard and attempt 1, and its
// outputs name only their URIs, with no digest or length.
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

// bepStream is a complete invocation of `bazel test` that started at legStart, with the results.
func bepStream(results ...bepResult) string {
	lines := []string{event(map[string]any{"id": map[string]any{"started": map[string]any{}}, "started": map[string]any{"uuid": "u", "command": "test", "startTimeMillis": strconv.FormatInt(legStart.UnixMilli(), 10)}})}
	for _, r := range results {
		lines = append(lines,
			event(map[string]any{"id": map[string]any{"targetConfigured": map[string]any{"label": r.id.Label}}, "configured": map[string]any{"targetKind": r.kind}}),
			event(map[string]any{"id": map[string]any{"targetCompleted": map[string]any{"label": r.id.Label, "configuration": map[string]any{"id": r.id.Configuration}}}, "completed": map[string]any{"success": true}}))
		id := map[string]any{"label": r.id.Label, "configuration": map[string]any{"id": r.id.Configuration}, "run": r.id.Run, "attempt": r.id.Attempt}
		if r.id.Shard != 0 {
			id["shard"] = r.id.Shard
		}
		lines = append(lines, event(map[string]any{"id": map[string]any{"testResult": id}, "testResult": r.payload}))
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
		Artifact: &artifactInput{ID: job * 10, Name: name, SHA256: strings.Repeat("a", 64), Bytes: 1}}
	for _, p := range slices.Sorted(maps.Keys(members)) {
		file := filepath.Join(f.dir, fmt.Sprintf("member-%d", len(f.files.paths)))
		if err := os.WriteFile(file, []byte(members[p]), 0o600); err != nil {
			f.t.Fatal(err)
		}
		s.Artifact.Members = append(s.Artifact.Members, memberInput{Path: p, SHA256: sha(members[p]), Bytes: int64(len(members[p]))})
		f.files.paths[inputRef{key, p}] = file
		f.files.archived[key] = append(f.files.archived[key], p)
	}
	f.files.archived[key] = append(f.files.archived[key], extra...)
	f.files.specs[key] = s
	f.m.Sources = append(f.m.Sources, s)
	attempt := runKey{run, 1}
	f.files.jobs[attempt] = append(f.files.jobs[attempt], jobObservation{ID: job, RunID: run, RunAttempt: 1, HeadSHA: commit, Name: jobName, Status: "completed", Conclusion: "success",
		StartedAt: jobStart, CompletedAt: jobStart.Add(30 * time.Minute), Steps: steps})
	return s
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

// contracts adds the contracts leg of the commit as .github/actions/bazel-test uploads it, and
// binds the first result: bep.json with the results, targets.txt, and the target's testlogs, its
// test.xml holding xml and its test.log bound, and test-results.jsonl and test.cache_status, which
// the reader does not read, unbound.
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

// root writes the side's root as bunRoot does for the contracts package: its BUILD file.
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
	rows, unsupported, err := parseBunRead(status, out, diagnostics)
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
// is no complete invocation, a file the reader reads that the manifest does not bind, and a result
// that is not an executed bun_test result of its own report.
func TestBunStoreRefusesALegItCannotBind(t *testing.T) {
	t.Parallel()
	slow := executed("//packages/contracts:bun_test_slow", contractsConfig, "testlogs/packages/contracts/bun_test_slow/test.xml")
	one := func(r bepResult) []bepResult { return []bepResult{r} }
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
		{"one name under two configurations", func(r bepResult) []bepResult {
			other := r
			other.id.Configuration = "k8-opt-cfg"
			return []bepResult{r, other}
		}, nil, "differ only in their configuration"},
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
		if held := f.holds("head"); !slices.Equal(held, want) {
			t.Errorf("%v: store holds\n%q\nwant\n%q", runs, held, want)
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
		map[string]string{sharedReport: junit("src/b.test.ts", bunCase{"shared works", "pass"}), sharedReport + ".run": "bun test\n", sharedReport + ".exit": `{"status": 0, "errors": 0}` + "\n"},
		extra...)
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
		keys = append(keys, bunKey(r)+" "+r.Status)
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
			got = append(got, r.Report+" "+bunKey(r)+" "+r.Status)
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

// bunCommits makes a Git repository of two commits, the base and the head, each holding the
// contracts package's BUILD file, which runKeptBun reads at each side's commit, and this tree's
// .github/scripts/BUILD.bazel with the family files it loads, which declare the harnesses
// bun_test_reports_test and bun_test_steps_test.
func bunCommits(t *testing.T) (gitDir, base, head string) {
	t.Helper()
	dir := t.TempDir()
	git := func(args ...string) string {
		cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false"}, args...)...)
		cmd.Env = childEnv()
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
	write("packages/contracts/BUILD.bazel", contractsBuild)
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
	git("add", "-A")
	git("commit", "-q", "-m", "base")
	base = git("rev-parse", "HEAD")
	write("packages/contracts/src/a.test.ts", "test(\"top\", () => {})\n")
	git("add", "-A")
	git("commit", "-q", "-m", "head")
	return filepath.Join(dir, ".git"), base, git("rev-parse", "HEAD")
}

// runKeptBun reads a current leg on each side through the embedded reader and the BUILD files of
// the side's commit. With the leg's job listed as `<job> (<leg>)` and running when the leg's Bazel
// command started, each test that passed at the base and passes at the head is kept, with no
// UNSUPPORTED row and exit 0. A head leg with ordinary/ and fresh/ is read run by run, so a test
// that fails in fresh/ alone is lost, and a manifest that binds only its ordinary/ run refuses the
// leg by name, so that failure never reads as kept. A job whose times do not hold the Bazel start
// leaves each leg the reader's unknown line, which fails the result. Executed results of the
// harnesses that .github/scripts' family files declare need no report and are left out; one of a
// bun_test-named target that no file declares with another rule refuses its leg.
func TestKeptBunReadsACurrentLegThroughTheEmbeddedReader(t *testing.T) {
	t.Parallel()
	python(t)
	repo, base, head := bunCommits(t)
	failed := junit("src/a.test.ts", bunCase{"group > works", "pass"}, bunCase{"top", "fail"})
	for _, c := range []struct {
		name         string
		runs         []string
		fresh        string
		late         bool
		unbound      []string
		status       int
		want         []string
		ordinaryOnly bool
		// empty is nil for no head leg of an empty part, else the entries its archive holds
		// beside empty-part.
		empty []string
		shows string
	}{
		{"a pass at both sides", []string{"ordinary"}, "", false, nil, 0, []string{
			`KEPT "packages/contracts/src/a.test.ts: group > works"`,
			`KEPT "packages/contracts/src/a.test.ts: top"`,
			"KEPT-BUN base_pass=2 kept=2 lost=0 unsupported=0",
		}, false, nil, ""},
		{"a head failure in fresh/ alone", []string{"ordinary", "fresh"}, failed, false, nil, 1, []string{
			`KEPT "packages/contracts/src/a.test.ts: group > works"`,
			`LOST "packages/contracts/src/a.test.ts: top" head=fail,pass`,
			"KEPT-BUN base_pass=2 kept=1 lost=1 unsupported=0",
		}, false, nil, ""},
		{"a head failure in fresh/ alone, with only ordinary/ bound", []string{"ordinary", "fresh"}, failed, false, nil, 1, []string{
			`LOST "packages/contracts/src/a.test.ts: group > works" head=absent`,
			`LOST "packages/contracts/src/a.test.ts: top" head=absent`,
			"KEPT-BUN base_pass=2 kept=0 lost=2 unsupported=2",
		}, true, nil, "UNSUPPORTED head head-leg: the reader reads the run fresh/, and the manifest does not bind fresh/bep.json"},
		{"a job that started after the Bazel command", []string{"ordinary"}, "", true, nil, 1, []string{
			`KEPT "packages/contracts/src/a.test.ts: group > works"`,
			`KEPT "packages/contracts/src/a.test.ts: top"`,
			"KEPT-BUN base_pass=2 kept=2 lost=0 unsupported=2",
		}, false, nil, ""},
		{"the harnesses .github/scripts' family files declare, with no report", []string{"ordinary"}, "", false,
			[]string{"//.github/scripts:bun_test_reports_test", "//.github/scripts:bun_test_steps_test"}, 0, []string{
				`KEPT "packages/contracts/src/a.test.ts: group > works"`,
				`KEPT "packages/contracts/src/a.test.ts: top"`,
				"KEPT-BUN base_pass=2 kept=2 lost=0 unsupported=0",
			}, false, nil, ""},
		{"a bun_test-named target no file declares with another rule, with no report", []string{"ordinary"}, "", false,
			[]string{"//.github/scripts:bun_test_other_test"}, 1, []string{
				"KEPT-BUN base_pass=0 kept=0 lost=0 unsupported=4",
			}, false, nil, ""},
		{"a leg of a validated empty part beside the head leg", []string{"ordinary"}, "", false, nil, 0, []string{
			`KEPT "packages/contracts/src/a.test.ts: group > works"`,
			`KEPT "packages/contracts/src/a.test.ts: top"`,
			"KEPT-BUN base_pass=2 kept=2 lost=0 unsupported=0",
		}, false, []string{}, "artifact=bazel-bep-test-x86_64-4 empty-part"},
		{"a leg bound as an empty part's whose archive also holds a run", []string{"ordinary"}, "", false, nil, 1, []string{
			`KEPT "packages/contracts/src/a.test.ts: group > works"`,
			`KEPT "packages/contracts/src/a.test.ts: top"`,
			"KEPT-BUN base_pass=2 kept=2 lost=0 unsupported=1",
		}, false, []string{"ordinary/test-results.jsonl"}, "UNSUPPORTED head head-empty: the manifest binds the artifact as the leg of an empty part, and it holds ordinary/test-results.jsonl beside empty-part"},
		{"a leg bound as an empty part's whose archive also holds files at its root", []string{"ordinary"}, "", false, nil, 1, []string{
			`KEPT "packages/contracts/src/a.test.ts: group > works"`,
			`KEPT "packages/contracts/src/a.test.ts: top"`,
			"KEPT-BUN base_pass=2 kept=2 lost=0 unsupported=1",
		}, false, []string{"testlogs/packages/pi-legion/bun_test/test.xml", "test-results.jsonl"}, "UNSUPPORTED head head-empty: the manifest binds the artifact as the leg of an empty part, and it holds testlogs/packages/pi-legion/bun_test/test.xml beside empty-part"},
		{"a leg bound as an empty part's whose archive also holds a directory entry", []string{"ordinary"}, "", false, nil, 1, []string{
			`KEPT "packages/contracts/src/a.test.ts: group > works"`,
			`KEPT "packages/contracts/src/a.test.ts: top"`,
			"KEPT-BUN base_pass=2 kept=2 lost=0 unsupported=1",
		}, false, []string{"ordinary/"}, "UNSUPPORTED head head-empty: the manifest binds the artifact as the leg of an empty part, and it holds ordinary/ beside empty-part"},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newBunFixture(t)
			f.m.BaseSHA, f.m.HeadSHA = base, head
			results := []bepResult{executed(contractsLabel, contractsConfig, contractsXML)}
			for _, label := range c.unbound {
				name := strings.SplitN(label, ":", 2)[1]
				results = append(results, executed(label, contractsConfig, "testlogs/.github/scripts/"+name+"/test.xml"))
			}
			f.current("base-leg", "base", base, 1, contractsJUnit, []string{"ordinary"}, results...)
			s := f.current("head-leg", "head", head, 2, contractsJUnit, c.runs, results...)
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
			if c.late {
				for attempt, jobs := range f.files.jobs {
					for i := range jobs {
						jobs[i].StartedAt, jobs[i].CompletedAt = legStart.Add(time.Minute), legStart.Add(time.Hour)
					}
					f.files.jobs[attempt] = jobs
				}
			}
			f.acquire()
			src, err := newSourceRepo(context.Background(), f.dir, repo, false)
			if err != nil {
				t.Fatal(err)
			}
			output := filepath.Join(f.dir, "output")
			if err := os.MkdirAll(output, 0o700); err != nil {
				t.Fatal(err)
			}
			status, err := runKeptBun(context.Background(), f.m, f.files, src, filepath.Join(f.dir, "work"), output, &invocation{output: output})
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

func rowLine(file, name, status string) string {
	return event(map[string]any{"job_id": 601, "job": contractsJob, "attempt": 1, "report": contractsLeg + " " + contractsLabel, "file": file, "name": name, "status": status, "seconds": 0.001, "line": 1})
}

// An unknown line is an UNSUPPORTED row, which fails the invocation's result; an exit 1 with no
// unknown line, a traceback or a line that is no row leaves the read incomplete.
func TestBunReadMakesAnUnknownLineUnsupportedAndAnUnexplainedExitIncomplete(t *testing.T) {
	t.Parallel()
	pass := rowLine("packages/contracts/src/a.test.ts", "top", "pass")
	unknown := `{"run": null, "unknown": "no record of the run holds an entry of the required file packages/contracts/src/a.test.ts, so whether its tests ran is unknown"}`
	rows, unsupported, err := parseBunRead(1, []byte(pass+"\n"+unknown+"\n"), []byte("bun_test_reports: 1 record(s) UNKNOWN\n"))
	if err != nil || len(rows) != 1 || len(unsupported) != 1 || unsupported[0].Reason != unknown {
		t.Fatalf("rows %+v, unsupported %+v, err %v; want the row and the unknown line", rows, unsupported, err)
	}
	output := t.TempDir()
	m := &proofManifest{BaseSHA: bunBaseSHA, HeadSHA: bunHeadSHA, RequireFiles: []string{"packages/contracts/src/a.test.ts"}}
	base := bunSideRead{Side: "base", rows: rows}
	head := bunSideRead{Side: "head", Unsupported: []bunRefusal{{Side: "head", Subject: "reader", Reason: unknown}}, rows: rows}
	status, err := writeKeptBun(m, base, head, output, &invocation{output: output})
	report, _ := os.ReadFile(filepath.Join(output, "report.txt"))
	if err != nil || status != 1 || !strings.Contains(string(report), "UNSUPPORTED head reader: "+unknown+"\n") || !strings.Contains(string(report), "KEPT-BUN base_pass=1 kept=1 lost=0 unsupported=1\n") {
		t.Errorf("status %d, err %v, report.txt:\n%s\nwant exit 1 with the UNSUPPORTED row", status, err, report)
	}

	reused := strings.TrimSuffix(pass, "}") + `, "execution": "reused-remote"}`
	if rows, unsupported, err := parseBunRead(0, []byte(reused+"\n"), nil); err != nil || len(rows) != 0 || len(unsupported) != 1 || unsupported[0].Subject != "reused" {
		t.Errorf("a reused row: rows %+v, unsupported %+v, err %v; want it UNSUPPORTED", rows, unsupported, err)
	}
	for _, c := range []struct {
		name   string
		status int
		stdout string
		stderr string
	}{
		{"exit 1 with no unknown line", 1, pass + "\n", ""},
		{"a traceback", 1, unknown + "\n", "Traceback (most recent call last):\n  File \"bun_test_reports.py\"\nKeyError: 'steps'\n"},
		{"a usage error", 2, "", "usage: bun_test_reports.py\n"},
		{"a line that is no row", 0, "not json\n", ""},
		{"exit 0 with an unknown line", 0, unknown + "\n", ""},
	} {
		if _, _, err := parseBunRead(c.status, []byte(c.stdout), []byte(c.stderr)); err == nil {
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
	status, err := writeKeptBun(m, bunSideRead{Side: "base", rows: base}, bunSideRead{Side: "head", rows: head}, output, &invocation{output: output})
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
	m := &proofManifest{BaseSHA: bunBaseSHA, HeadSHA: bunHeadSHA, RequireFiles: []string{a, b}}
	base, head := bunRows(rowLine(a, "old name", "pass")), bunRows(rowLine(b, "new name", "pass"))
	if tests, _ := keptBun(m, base, head); len(tests) != 1 || tests[0].Result != "lost" {
		t.Fatalf("without a move: %+v, want the test lost", tests)
	}
	m.Moves = []moveInput{{From: a + ": old name", To: b + ": new name"}, {From: a + ": never ran", To: b + ": never ran"}}
	output := t.TempDir()
	status, err := writeKeptBun(m, bunSideRead{Side: "base", rows: base}, bunSideRead{Side: "head", rows: head}, output, &invocation{output: output})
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
