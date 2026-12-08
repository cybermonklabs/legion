package cijobs

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// derivedEncoderSource is a derived stand-in for a compact encoder, written for these tests and
// no candidate: its "encoding" is a record's bytes plus 100, which the tests read back.
const derivedEncoderSource = `package main

// A derived stand-in written for the encoder gate's tests; it is no compact encoder.
const candidateHash = "%s"

var roster = map[string]bool{"workflow_job": true}

func size(record []byte) int { return len(record) + 100 }

func main() {}
`

// derivedEncoderDriver is the derived stand-in's companion: it writes the pinned-row count its
// bundle's manifest names, and one outcome line for each input line, as the real driver does.
const derivedEncoderDriver = `package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

var derivedDigest = strings.Repeat("d", 64)

func TestReferenceEncoderDriverMatchesPinnedRows(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join(os.Getenv("CI_ENCODER_BUNDLE_ROOT"), "compact-size-probe", "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err = json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	out, err := os.Create(os.Getenv("CI_ENCODER_OUTPUT"))
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	for i := 1; i <= int(m["sample_count"].(float64)); i++ {
		fmt.Fprintf(out, "{\"sample_id\":\"sample-%03d\",\"pinned\":true,\"kind\":\"workflow_job\",\"action\":\"completed\",\"status\":\"encoded\",\"payload_json_bytes\":1,\"envelope_json_bytes\":2,\"subject_utf8_bytes\":3,\"payload_sha256\":%q,\"envelope_sha256\":%q}\n", i, derivedDigest, derivedDigest)
	}
}

func TestEncodeInputs(t *testing.T) {
	in, err := os.Open(os.Getenv("CI_ENCODER_INPUT"))
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	out, err := os.Create(os.Getenv("CI_ENCODER_OUTPUT"))
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	s := bufio.NewScanner(in)
	s.Buffer(make([]byte, 1<<16), 1<<24)
	for s.Scan() {
		var l struct {
			Line   int64           ` + "`json:\"line\"`" + `
			Kind   string          ` + "`json:\"kind\"`" + `
			Action string          ` + "`json:\"action\"`" + `
			Record json.RawMessage ` + "`json:\"record\"`" + `
		}
		if err := json.Unmarshal(s.Bytes(), &l); err != nil {
			t.Fatal(err)
		}
		if !roster[l.Kind] {
			fmt.Fprintf(out, "{\"line\":%d,\"kind\":%q,\"action\":%q,\"status\":\"unsupported\",\"error\":\"the derived roster lacks this kind\"}\n", l.Line, l.Kind, l.Action)
			continue
		}
		fmt.Fprintf(out, "{\"line\":%d,\"kind\":%q,\"action\":%q,\"status\":\"encoded\",\"payload_json_bytes\":%d,\"envelope_json_bytes\":%d,\"subject_utf8_bytes\":7,\"payload_sha256\":%q,\"envelope_sha256\":%q}\n", l.Line, l.Kind, l.Action, size(l.Record), size(l.Record)+1, derivedDigest, derivedDigest)
	}
	if err := s.Err(); err != nil {
		t.Fatal(err)
	}
}
`

// oneCharacter changes the first character of a hex digest, as controls C8a and C8b do.
func oneCharacter(s string) string {
	c := byte('0')
	if s[0] == '0' {
		c = '1'
	}
	return string(c) + s[1:]
}

func derivedTarGz(t *testing.T, members [][2]string) []byte {
	t.Helper()
	var b bytes.Buffer
	g := gzip.NewWriter(&b)
	w := tar.NewWriter(g)
	for _, m := range members {
		if err := w.WriteHeader(&tar.Header{Name: m[0], Mode: 0o600, Size: int64(len(m[1])), Typeflag: tar.TypeReg, ModTime: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)}); err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(m[1])); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if err := g.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// derivedArtifact is a small derived encoder artifact and the candidate identity naming it.
type derivedArtifact struct {
	bytes     []byte
	candidate EncoderCandidate
}

func newDerivedArtifact(t *testing.T, sourceHash func(format string) string, extra ...string) derivedArtifact {
	t.Helper()
	format := "Derived compact format for the encoder gate's tests; no producer writes it.\n"
	formatSHA := sha256Hex([]byte(format))
	source := fmt.Sprintf(derivedEncoderSource, sourceHash(formatSHA)) + strings.Join(extra, "")
	sourceSHA := sha256Hex([]byte(source))
	manifest, err := json.Marshal(map[string]any{"candidate_sha256": formatSHA, "sample_count": 2, "inputs_and_references": []any{
		map[string]any{"role": "frozen_candidate", "sha256": formatSHA},
		map[string]any{"role": "reference_encoder_source", "sha256": sourceSHA},
	}})
	if err != nil {
		t.Fatal(err)
	}
	raw := derivedTarGz(t, [][2]string{{"compact-ci-format-draft-v1.txt", format}, {"compact-size-probe/reference_encoder.go", source}, {"compact-size-probe/manifest.json", string(manifest)}})
	return derivedArtifact{bytes: raw, candidate: EncoderCandidate{
		Revision: EncoderRevision{Kind: RevisionArtifact, Artifact: &ArtifactRevision{Reference: "dispatch://TEST-1/artifact/derived-encoder-tar-gz", Version: 1, FileSHA256: sha256Hex(raw)}},
		Format:   MemberIdentity{Member: "compact-ci-format-draft-v1.txt", SHA256: formatSHA},
		Source:   MemberIdentity{Member: "compact-size-probe/reference_encoder.go", SHA256: sourceSHA},
		Manifest: "compact-size-probe/manifest.json",
		Driver:   DriverIdentity{Path: "derived/candidate_driver_test.go", FileSHA256: sha256Hex([]byte(derivedEncoderDriver))},
	}}
}

// storeFetcher is the fetch boundary over a local store of artifact versions: it writes the bytes
// stored for the revision's reference and version, whatever hash the revision names.
func storeFetcher(stored []byte) ArtifactFetcher {
	return func(_ context.Context, r ArtifactRevision, dest string) error {
		if r.Version != 1 {
			return fmt.Errorf("no version %d", r.Version)
		}
		return os.WriteFile(dest, stored, 0o600)
	}
}

// derivedStream is a small hand-labelled input stream: two workflow_job lines the derived roster
// encodes and one check_run line it does not, in parts of about target bytes.
func derivedStream(t *testing.T, dir string, target int64) EncoderStreamManifest {
	t.Helper()
	w := newStreamParts(dir, "ci-encoder-input", target)
	repo := EncoderRepository{Name: "owner-a/repo-0001", ID: json.RawMessage(`9007199254740997`), Source: InputSource{Part: "ci-raw-0000000042-00001.tar.gz", SHA256: strings.Repeat("a", 64), Seq: 3, Record: "run:101:repository"}, Mark: Measured}
	for i, l := range []struct{ kind, action, record string }{
		{"workflow_job", "completed", `{"id":9007199254740993,"status":"completed","conclusion":null}`},
		{"workflow_job", "queued", `{"id":9007199254740995,"status":"completed","labels":[]}`},
		{"check_run", "completed", `{"id":9001,"app":{"id":1}}`},
	} {
		line := EncoderInputLine{Line: int64(i + 1), Kind: l.kind, Action: l.action, Record: json.RawMessage(l.record), RecordSHA256: sha256Hex([]byte(l.record)), Source: InputSource{Part: "ci-raw-0000000042-00001.tar.gz", SHA256: strings.Repeat("a", 64), Seq: uint64(10 + i), Record: fmt.Sprintf("record:%d", i)}, Repository: repo, Framing: syntheticFraming(int64(i+1), time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)),
			Weights: []RepresentedWeight{{Repository: "repository-000000000001", Axis: l.kind + "." + l.action, Component: "derived", Messages: 1, Mark: Model}}}
		if err := w.add(line); err != nil {
			t.Fatal(err)
		}
	}
	parts, err := w.finish()
	if err != nil {
		t.Fatal(err)
	}
	kinds := []EncoderStreamKind{{Kind: "check_run", Lines: 1, SourceRecords: 1, LineMessages: 1}, {Kind: "workflow_job", Lines: 2, SourceRecords: 2, LineMessages: 2}, {Kind: "workflow_run"}}
	return EncoderStreamManifest{Schema: EncoderInputSchema, Complete: true, Framing: CommonFraming, Parts: parts, Lines: 3, UsedInputs: []UsedInput{}, Represented: []RepresentedMass{}, Kinds: kinds, Components: []EncoderStreamComponent{}, States: []StateEvidence{}}
}

func goForTest(t *testing.T) string {
	t.Helper()
	path, err := exec.LookPath("go")
	if err != nil {
		t.Fatalf("the encoder gate builds its driver with the go command: %v", err)
	}
	return path
}

func stageIndex(stages []EncoderStage, stage, status string) int {
	return slices.IndexFunc(stages, func(s EncoderStage) bool { return s.Stage == stage && s.Status == status })
}

// requireNoEncoderStart holds a refused run to its comparison: no cache path, no encoder start,
// no execution directory and no numeric output.
func requireNoEncoderStart(t *testing.T, run *EncoderRun, work string) {
	t.Helper()
	for _, s := range run.Stages {
		if s.Status == StatusEncoderStart || s.Stage == StageCache || s.Stage == StageConformance || s.Stage == StageExecution {
			t.Fatalf("a refused identity reached %s %s: %+v", s.Stage, s.Status, run.Stages)
		}
	}
	if _, err := os.Stat(filepath.Join(work, "exec")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a refused identity prepared an execution directory: %v", err)
	}
	if len(run.Outputs) != 0 || run.Conformance != nil || len(run.Kinds) != 0 {
		t.Fatalf("a refused identity carries numeric evidence: %+v", run)
	}
	logged, err := os.ReadFile(filepath.Join(work, "stages.jsonl"))
	if err != nil || bytes.Contains(logged, []byte(StatusEncoderStart)) {
		t.Fatalf("the saved stage log is missing or names an encoder start: %v\n%s", err, logged)
	}
}

// seedCache files a prior computation's complete numeric evidence under another computation's id,
// as a cache carried from an earlier projection would hold it.
func seedCache(t *testing.T, cache string, from, to EncoderComputation) {
	t.Helper()
	src, dst := filepath.Join(cache, from.ID()), filepath.Join(cache, to.ID())
	if err := os.MkdirAll(dst, 0o700); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(src)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		b, err := os.ReadFile(filepath.Join(src, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		if e.Name() == encoderCacheEntryFile {
			var entry encoderCacheEntry
			if err = json.Unmarshal(b, &entry); err != nil {
				t.Fatal(err)
			}
			entry.ComputationID, entry.Computation = to.ID(), to
			if b, err = json.Marshal(entry); err != nil {
				t.Fatal(err)
			}
		}
		if err = os.WriteFile(filepath.Join(dst, e.Name()), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func TestArtifactEncoderChecksBytesBeforeExecution(t *testing.T) {
	t.Parallel()
	goBin := goForTest(t)
	artifact := newDerivedArtifact(t, func(format string) string { return format })
	streamDir := t.TempDir()
	stream := derivedStream(t, streamDir, DefaultPartBytes)
	cache := t.TempDir()
	gate := func(c EncoderCandidate, fetch ArtifactFetcher, cache string) (*EncoderGate, string) {
		work := filepath.Join(t.TempDir(), "work")
		return &EncoderGate{Candidate: c, Driver: []byte(derivedEncoderDriver), Fetch: fetch, Go: goBin, Env: os.Environ(), Work: work, Cache: cache}, work
	}

	// A valid derived artifact reaches the real executable, whose output is the derived rule.
	g, work := gate(artifact.candidate, storeFetcher(artifact.bytes), cache)
	run, err := g.Encode(t.Context(), streamDir, stream)
	if err != nil {
		t.Fatal(err)
	}
	fetched, compared, formatted, started := stageIndex(run.Stages, StageFetch, StatusPass), stageIndex(run.Stages, StageArtifact, StatusPass), stageIndex(run.Stages, StageFormat, StatusPass), stageIndex(run.Stages, StageConformance, StatusEncoderStart)
	if fetched < 0 || compared <= fetched || formatted <= compared || started <= formatted || stageIndex(run.Stages, StageExecution, StatusEncoderStart) <= started {
		t.Fatalf("stages out of order: %+v", run.Stages)
	}
	logged, err := os.ReadFile(filepath.Join(work, "stages.jsonl"))
	if err != nil || bytes.Count(logged, []byte("\n")) != len(run.Stages) {
		t.Fatalf("the saved stage log differs from the run's stages: %v\n%s", err, logged)
	}
	if !run.Done || run.Failure != "" || run.Conformance == nil || run.Conformance.Rows != 2 || len(run.Outputs) != 1 {
		t.Fatalf("valid derived artifact did not run to its end: %+v", run)
	}
	records := map[int64]int{}
	if err = WalkEncoderInputs(streamDir, stream, func(l EncoderInputLine) error {
		records[l.Line] = len(l.Record)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	var outputs []EncoderOutputLine
	if err = run.WalkOutputs(func(o EncoderOutputLine) error {
		outputs = append(outputs, o)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if len(outputs) != 3 || outputs[0].EnvelopeBytes != records[1]+101 || outputs[1].EnvelopeBytes != records[2]+101 || outputs[2].Status != "unsupported" {
		t.Fatalf("the executable's output is not the derived encoder's over this stream: %+v (record bytes %v)", outputs, records)
	}
	if k := run.Kinds["workflow_job"]; !k.Usable() || k.Encoded != 2 {
		t.Fatalf("workflow_job outcome %+v", k)
	}
	if k := run.Kinds["check_run"]; k.Usable() || k.Unsupported != 1 {
		t.Fatalf("an unsupported kind is usable: %+v", k)
	}

	// The same identity again: fresh fetch and both comparisons, then the cached computation.
	g, _ = gate(artifact.candidate, storeFetcher(artifact.bytes), cache)
	again, err := g.Encode(t.Context(), streamDir, stream)
	if err != nil {
		t.Fatal(err)
	}
	reused := stageIndex(again.Stages, StageCache, StatusReused)
	if stageIndex(again.Stages, StageFormat, StatusPass) < 0 || reused <= stageIndex(again.Stages, StageFormat, StatusPass) || !again.Done || len(again.Outputs) != 1 || again.Outputs[0].Output.SHA256 != run.Outputs[0].Output.SHA256 {
		t.Fatalf("the cached computation was not reused after fresh comparisons: %+v", again.Stages)
	}
	for _, s := range again.Stages {
		if s.Status == StatusEncoderStart {
			t.Fatalf("a fully cached computation started the encoder: %+v", again.Stages)
		}
	}

	// C8a and C8b: one changed character stops at its comparison, also beside cached evidence
	// filed under the changed identity. Corrupt fetched bytes under the valid identity, whose
	// cache entry exists, stop at the artifact comparison too.
	wrongFile := artifact.candidate
	wrongFile.Revision.Artifact = &ArtifactRevision{Reference: artifact.candidate.Revision.Artifact.Reference, Version: 1, FileSHA256: oneCharacter(artifact.candidate.Revision.Artifact.FileSHA256)}
	wrongFormat := artifact.candidate
	wrongFormat.Format.SHA256 = oneCharacter(artifact.candidate.Format.SHA256)
	corrupt := append(slices.Clone(artifact.bytes[:len(artifact.bytes)-1]), artifact.bytes[len(artifact.bytes)-1]^1)
	for _, row := range []struct {
		name      string
		candidate EncoderCandidate
		bytes     []byte
		stage     string
	}{
		{"C8a artifact-file sha", wrongFile, artifact.bytes, StageArtifact},
		{"C8b inner format sha", wrongFormat, artifact.bytes, StageFormat},
		{"corrupt fetched bytes", artifact.candidate, corrupt, StageArtifact},
	} {
		for _, cached := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s cached=%v", row.name, cached), func(t *testing.T) {
				dir := ""
				if cached {
					dir = t.TempDir()
					changed := run.Computation
					changed.Candidate = row.candidate
					if err := os.CopyFS(dir, os.DirFS(cache)); err != nil {
						t.Fatal(err)
					}
					seedCache(t, dir, run.Computation, changed)
				}
				g, work := gate(row.candidate, storeFetcher(row.bytes), dir)
				refused, err := g.Encode(t.Context(), streamDir, stream)
				var gateErr *EncoderGateError
				if !errors.As(err, &gateErr) || gateErr.Stage != row.stage {
					t.Fatalf("got %v; want a refusal at %s", err, row.stage)
				}
				if last := refused.Stages[len(refused.Stages)-1]; last.Stage != row.stage || last.Status != StatusFail {
					t.Fatalf("the stage log does not end at the failed %s: %+v", row.stage, refused.Stages)
				}
				requireNoEncoderStart(t, refused, work)
			})
		}
	}

	// A source whose candidateHash names another format is no verified link to the format.
	unlinked := newDerivedArtifact(t, oneCharacter)
	g, work = gate(unlinked.candidate, storeFetcher(unlinked.bytes), "")
	refused, err := g.Encode(t.Context(), streamDir, stream)
	var gateErr *EncoderGateError
	if !errors.As(err, &gateErr) || gateErr.Stage != StageFormat || !strings.Contains(gateErr.Detail, "candidateHash") {
		t.Fatalf("an unlinked source was not refused at the format comparison: %v", err)
	}
	requireNoEncoderStart(t, refused, work)

	// A verified candidate that does not build is no integrity failure: it runs nothing, its
	// failure is recorded and every kind of the stream is unusable rather than numeric.
	broken := newDerivedArtifact(t, func(format string) string { return format }, "\nvar broken int = \"not an int\"\n")
	g, _ = gate(broken.candidate, storeFetcher(broken.bytes), "")
	failed, err := g.Encode(t.Context(), streamDir, stream)
	if err != nil || !strings.Contains(failed.Failure, "did not build") || failed.Done || len(failed.Outputs) != 0 || stageIndex(failed.Stages, StageConformance, StatusFail) < 0 || stageIndex(failed.Stages, StageConformance, StatusEncoderStart) >= 0 {
		t.Fatalf("a non-building candidate: %v %+v", err, failed)
	}
	if k := failed.Kinds["workflow_job"]; k.Usable() || k.Failed != 2 || failed.Usable("workflow_job") {
		t.Fatalf("a non-building candidate left workflow_job usable: %+v", k)
	}
}

func TestEncoderGateResumesItsPartsAfterFreshComparisons(t *testing.T) {
	t.Parallel()
	goBin := goForTest(t)
	artifact := newDerivedArtifact(t, func(format string) string { return format })
	streamDir := t.TempDir()
	stream := derivedStream(t, streamDir, 1)
	if len(stream.Parts) != 3 {
		t.Fatalf("want one part a line, got %d parts", len(stream.Parts))
	}
	encode := func(cache string, budget time.Duration) *EncoderRun {
		t.Helper()
		g := &EncoderGate{Candidate: artifact.candidate, Driver: []byte(derivedEncoderDriver), Fetch: storeFetcher(artifact.bytes), Go: goBin, Env: os.Environ(), Work: filepath.Join(t.TempDir(), "work"), Cache: cache, Budget: budget}
		run, err := g.Encode(t.Context(), streamDir, stream)
		if err != nil {
			t.Fatal(err)
		}
		return run
	}
	whole := encode(t.TempDir(), 0)
	cache := t.TempDir()
	var runs []*EncoderRun
	for run := (*EncoderRun)(nil); run == nil || !run.Done; {
		if len(runs) > 3 {
			t.Fatal("the gate made no progress")
		}
		run = encode(cache, time.Nanosecond)
		runs = append(runs, run)
	}
	if len(runs) != 3 || !whole.Done {
		t.Fatalf("%d invocations encoded three one-line parts under a spent budget", len(runs))
	}
	for i, run := range runs {
		cached := slices.IndexFunc(run.Stages, func(s EncoderStage) bool { return s.Stage == StageCache })
		if formatted := stageIndex(run.Stages, StageFormat, StatusPass); formatted < 0 || cached <= formatted || stageIndex(run.Stages, StageArtifact, StatusPass) < 0 {
			t.Fatalf("invocation %d reached its cache before its own comparisons: %+v", i+1, run.Stages)
		}
		if len(run.Outputs) != i+1 {
			t.Fatalf("invocation %d holds %d outputs", i+1, len(run.Outputs))
		}
	}
	last := runs[len(runs)-1]
	for i := range whole.Outputs {
		if whole.Outputs[i].Output.SHA256 != last.Outputs[i].Output.SHA256 {
			t.Fatalf("part %d encoded across invocations differs from one invocation's", i+1)
		}
	}
	if !maps.Equal(whole.Kinds, last.Kinds) {
		t.Fatalf("kinds %+v; one invocation %+v", last.Kinds, whole.Kinds)
	}
}

// commitFixture is a derived module at two commits: a small encoder package and its format file.
type commitFixture struct {
	repo, first, second string
	format, source      []byte
}

func gitInFixture(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + t.TempDir(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + os.DevNull, "GIT_AUTHOR_NAME=fixture", "GIT_AUTHOR_EMAIL=fixture@example.invalid", "GIT_COMMITTER_NAME=fixture", "GIT_COMMITTER_EMAIL=fixture@example.invalid", "GIT_AUTHOR_DATE=2026-12-01T00:00:00Z", "GIT_COMMITTER_DATE=2026-12-01T00:00:00Z"}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

const derivedCommitEncoder = `// Package encoder is a derived stand-in written for the commit route's test; it is no encoder.
package encoder

// Size is the derived rule the test reads back.
func Size(record []byte) int { return 2*len(record) + 3 }
`

const derivedCommitAdapter = `package encoder

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
)

func TestEncodeInputs(t *testing.T) {
	in, err := os.Open(os.Getenv("CI_ENCODER_INPUT"))
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	out, err := os.Create(os.Getenv("CI_ENCODER_OUTPUT"))
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	d := strings.Repeat("e", 64)
	s := bufio.NewScanner(in)
	s.Buffer(make([]byte, 1<<16), 1<<24)
	for s.Scan() {
		var l map[string]json.RawMessage
		if err := json.Unmarshal(s.Bytes(), &l); err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(out, "{\"line\":%s,\"kind\":%s,\"action\":%s,\"status\":\"encoded\",\"payload_json_bytes\":1,\"envelope_json_bytes\":%d,\"subject_utf8_bytes\":5,\"payload_sha256\":%q,\"envelope_sha256\":%q}\n", l["line"], l["kind"], l["action"], Size(l["record"]), d, d)
	}
}
`

func newCommitFixture(t *testing.T) commitFixture {
	t.Helper()
	repo := t.TempDir()
	f := commitFixture{repo: repo, format: []byte("Derived commit-held format, first revision.\n"), source: []byte(derivedCommitEncoder)}
	write := func(name string, body []byte) {
		path := filepath.Join(repo, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, body, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("mod/go.mod", []byte("module example.invalid/derived\n\ngo 1.21\n"))
	write("mod/encoder/encoder.go", f.source)
	write("docs/format.txt", f.format)
	gitInFixture(t, repo, "init", "-q", "-b", "main")
	gitInFixture(t, repo, "add", "-A")
	gitInFixture(t, repo, "commit", "-q", "-m", "derived encoder")
	f.first = gitInFixture(t, repo, "rev-parse", "HEAD")
	write("docs/format.txt", []byte("Derived commit-held format, second revision.\n"))
	gitInFixture(t, repo, "commit", "-q", "-am", "derived format change")
	f.second = gitInFixture(t, repo, "rev-parse", "HEAD")
	return f
}

func TestCommitEncoderRunsFromItsPinnedCheckout(t *testing.T) {
	t.Parallel()
	goBin := goForTest(t)
	f := newCommitFixture(t)
	streamDir := t.TempDir()
	stream := derivedStream(t, streamDir, DefaultPartBytes)
	candidate := func(commit string) EncoderCandidate {
		return EncoderCandidate{
			Revision: EncoderRevision{Kind: RevisionCommit, Commit: &CommitRevision{Repository: f.repo, Commit: commit, Module: "mod", Package: "encoder"}},
			Format:   MemberIdentity{Member: "docs/format.txt", SHA256: sha256Hex(f.format)},
			Source:   MemberIdentity{Member: "mod/encoder/encoder.go", SHA256: sha256Hex(f.source)},
			Driver:   DriverIdentity{Path: "derived/adapter_test.go", FileSHA256: sha256Hex([]byte(derivedCommitAdapter))},
		}
	}
	gate := func(c EncoderCandidate) (*EncoderGate, string) {
		work := filepath.Join(t.TempDir(), "work")
		return &EncoderGate{Candidate: c, Driver: []byte(derivedCommitAdapter), Go: goBin, Env: os.Environ(), Work: work}, work
	}
	g, _ := gate(candidate(f.first))
	run, err := g.Encode(t.Context(), streamDir, stream)
	if err != nil {
		t.Fatal(err)
	}
	if stageIndex(run.Stages, StageCommit, StatusPass) < 0 || stageIndex(run.Stages, StageConformance, StatusSkip) < 0 || stageIndex(run.Stages, StageExecution, StatusEncoderStart) <= stageIndex(run.Stages, StageFormat, StatusPass) {
		t.Fatalf("stages: %+v", run.Stages)
	}
	var outputs []EncoderOutputLine
	if err = run.WalkOutputs(func(o EncoderOutputLine) error {
		outputs = append(outputs, o)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	lengths := []int{}
	if err = WalkEncoderInputs(streamDir, stream, func(l EncoderInputLine) error {
		lengths = append(lengths, len(l.Record))
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if !run.Done || len(outputs) != 3 || outputs[0].EnvelopeBytes != 2*lengths[0]+3 || outputs[2].EnvelopeBytes != 2*lengths[2]+3 {
		t.Fatalf("the pinned checkout's encoder did not run over the stream: %+v", outputs)
	}

	// The second commit's format differs from the format hash the identity names.
	g, work := gate(candidate(f.second))
	refused, err := g.Encode(t.Context(), streamDir, stream)
	var gateErr *EncoderGateError
	if !errors.As(err, &gateErr) || gateErr.Stage != StageFormat {
		t.Fatalf("a commit whose format differs was not refused at the format comparison: %v", err)
	}
	requireNoEncoderStart(t, refused, work)

	// A commit the repository does not hold cannot be checked out, so nothing builds.
	g, work = gate(candidate(oneCharacter(f.first)))
	refused, err = g.Encode(t.Context(), streamDir, stream)
	if !errors.As(err, &gateErr) || gateErr.Stage != StageFetch && gateErr.Stage != StageCommit {
		t.Fatalf("an unknown commit was not refused before building: %v", err)
	}
	requireNoEncoderStart(t, refused, work)
}

func TestEncoderRevisionIsOneTaggedChoice(t *testing.T) {
	t.Parallel()
	sha := strings.Repeat("a", 64)
	commit := strings.Repeat("b", 40)
	for _, row := range []struct {
		name, raw string
		ok        bool
	}{
		{"artifact", `{"kind":"artifact","artifact":{"reference":"dispatch://TEST-1/artifact/derived-encoder-tar-gz","version":1,"file_sha256":"` + sha + `"}}`, true},
		{"commit", `{"kind":"commit","commit":{"repository":"https://example.invalid/derived.git","commit":"` + commit + `","module":".","package":"encoder"}}`, true},
		{"both", `{"kind":"artifact","artifact":{"reference":"dispatch://TEST-1/artifact/derived-encoder-tar-gz","version":1,"file_sha256":"` + sha + `"},"commit":{"repository":"r","commit":"` + commit + `","module":".","package":"encoder"}}`, false},
		{"neither", `{"kind":"artifact"}`, false},
		{"untagged", `{"artifact":{"reference":"dispatch://TEST-1/artifact/derived-encoder-tar-gz","version":1,"file_sha256":"` + sha + `"}}`, false},
		{"source hash for the file", `{"kind":"artifact","artifact":{"reference":"dispatch://TEST-1/artifact/derived-encoder-tar-gz","version":1,"source_sha256":"` + sha + `"}}`, false},
		{"no version", `{"kind":"artifact","artifact":{"reference":"dispatch://TEST-1/artifact/derived-encoder-tar-gz","file_sha256":"` + sha + `"}}`, false},
		{"short commit", `{"kind":"commit","commit":{"repository":"r","commit":"bbbbbbb","module":".","package":"encoder"}}`, false},
	} {
		var r EncoderRevision
		err := json.Unmarshal([]byte(row.raw), &r)
		if (err == nil) != row.ok {
			t.Errorf("%s: got %v", row.name, err)
		}
	}
	a := ArtifactRevision{Reference: "dispatch://INFRA-8063/artifact/compact-ci-size-model-evidence-tar-gz", Version: 1, FileSHA256: sha}
	if route, err := a.FetchPath(); err != nil || route != "/api/v1/issues/INFRA-8063/artifacts/compact-ci-size-model-evidence-tar-gz/versions/1" {
		t.Fatalf("fetch route %q: %v", route, err)
	}
}

func TestEncoderMarksRequireDeployedFormatAndUsedInputs(t *testing.T) {
	t.Parallel()
	formatSHA := strings.Repeat("f", 64)
	encoder := CompactSource{Kind: CompactEncoder, Encoder: &EncoderCandidate{
		Revision: EncoderRevision{Kind: RevisionArtifact, Artifact: &ArtifactRevision{Reference: "dispatch://TEST-1/artifact/derived-encoder-tar-gz", Version: 1, FileSHA256: strings.Repeat("a", 64)}},
		Format:   MemberIdentity{Member: "format.txt", SHA256: formatSHA},
		Source:   MemberIdentity{Member: "encoder.go", SHA256: strings.Repeat("b", 64)},
		Manifest: "manifest.json",
		Driver:   DriverIdentity{Path: "driver_test.go", FileSHA256: strings.Repeat("c", 64)},
	}}
	fieldList := CompactSource{Kind: CompactFieldList, FieldList: &FieldListIdentity{Document: "dispatch://TEST-1/artifact/derived-field-list-md", Version: 1, TransformationCommit: strings.Repeat("d", 40)}}
	// A derived all-measured input set: no current candidate input is measured.
	measured := []UsedInput{
		{ID: "record", Purpose: "record", SizeOrWeightUse: true, Mark: Measured},
		{ID: "action-window", Purpose: "action and window", CountUse: true, TimingUse: true, Mark: Measured},
		{ID: "repository", Purpose: "repository identity", SizeOrWeightUse: true, Mark: Measured},
		{ID: "framing", Purpose: "Envelope framing", SizeOrWeightUse: true, Mark: Measured},
		{ID: "headers", Purpose: "subject and header basis", SizeOrWeightUse: true, Mark: Measured},
		{ID: "weights", Purpose: "distribution weights", SizeOrWeightUse: true, Mark: Measured},
		{ID: "representation", Purpose: "representation", SizeOrWeightUse: true, Mark: Measured},
	}
	deployed := &DeployedFormat{State: DeployObserved, Build: "derived-build-1", ByteSource: "derived: the format file the build serves", ReadCommand: "derived read command", ReadAt: time.Date(2026, 12, 8, 0, 0, 0, 0, time.UTC), FormatSHA256: formatSHA}
	if mark, basis := CompactMark(encoder, deployed, measured); mark != Measured || !strings.Contains(basis, formatSHA) {
		t.Fatalf("equal deployed hash and measured inputs gave %s (%s)", mark, basis)
	}
	if err := CheckCompactMark(Measured, encoder, deployed, measured); err != nil {
		t.Fatal(err)
	}
	if err := CheckCompactMark(Model, encoder, deployed, measured); err != nil {
		t.Fatalf("a conservative MODEL under a matching deployed format was refused: %v", err)
	}
	for i := range measured {
		flipped := slices.Clone(measured)
		flipped[i].Mark = Model
		if mark, _ := CompactMark(encoder, deployed, flipped); mark != Model {
			t.Errorf("a MODEL %s input left the size %s", flipped[i].Purpose, mark)
		}
		if err := CheckCompactMark(Measured, encoder, deployed, flipped); err == nil {
			t.Errorf("a MEASURED claim over a MODEL %s input was accepted", flipped[i].Purpose)
		}
	}
	other := *deployed
	other.FormatSHA256 = oneCharacter(formatSHA)
	unavailable := DeployedFormat{State: DeployHashUnavailable, Build: "derived-build-1"}
	metadataOnly := DeployedFormat{State: DeployObserved, Build: "derived-build-1@sha256:" + strings.Repeat("9", 64), FormatSHA256: formatSHA}
	for name, d := range map[string]*DeployedFormat{"no deployment read": nil, "no format deployed": {State: DeployNone}, "hash unavailable": &unavailable, "mismatched format": &other, "commit or OCI metadata alone": &metadataOnly} {
		if mark, _ := CompactMark(encoder, d, measured); mark != Model {
			t.Errorf("%s gave %s", name, mark)
		}
		if err := CheckCompactMark(Model, encoder, d, measured); err != nil {
			t.Errorf("%s refused an honest MODEL: %v", name, err)
		}
		if err := CheckCompactMark(Measured, encoder, d, measured); err == nil {
			t.Errorf("%s accepted a MEASURED claim", name)
		}
	}
	if mark, basis := CompactMark(fieldList, deployed, measured); mark != Model || !strings.Contains(basis, "dispatch://TEST-1/artifact/derived-field-list-md") || !strings.Contains(basis, strings.Repeat("d", 40)) {
		t.Fatalf("a field-list size is %s (%s)", mark, basis)
	}
	if err := CheckCompactMark(Measured, fieldList, deployed, measured); err == nil {
		t.Fatal("a MEASURED field-list size was accepted")
	}
	// A MODEL catalogue entry that this size does not use leaves it measured; the size that uses it is MODEL.
	unused := UsedInput{ID: "unused-default", Purpose: "a catalogue default", SizeOrWeightUse: true, Mark: Model}
	if mark, _ := CompactMark(encoder, deployed, measured); mark != Measured {
		t.Fatal("an unused MODEL default tainted an unrelated size")
	}
	if mark, _ := CompactMark(encoder, deployed, append(slices.Clone(measured), unused)); mark != Model {
		t.Fatal("a used MODEL default left the size measured")
	}
}
