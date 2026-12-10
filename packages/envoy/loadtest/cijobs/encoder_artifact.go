package cijobs

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// CandidateDriver is the committed same-package driver of an artifact-held candidate encoder. The
// gate copies these bytes, never a file read at run time, beside the verified encoder source.
//
//go:embed testdata/compact_driver/candidate_driver_test.go
var CandidateDriver []byte

const (
	RevisionCommit   = "commit"
	RevisionArtifact = "artifact"
)

// EncoderRevision names one compact-encoder revision, a tagged choice: a source commit, or a
// Dispatch file artifact's version with the SHA-256 of that version's whole file. The hash of a
// member inside the file never stands in for the file's.
type EncoderRevision struct {
	Kind     string            `json:"kind"`
	Commit   *CommitRevision   `json:"commit,omitempty"`
	Artifact *ArtifactRevision `json:"artifact,omitempty"`
}

// CommitRevision is an encoder held in a repository at a full commit: the gate checks the commit
// out into its own scratch directory and builds the encoder package there with the driver beside it.
type CommitRevision struct {
	Repository string `json:"repository"`
	Commit     string `json:"commit"`
	Module     string `json:"module"`
	Package    string `json:"package"`
}

// ArtifactRevision is an encoder held in one version of a Dispatch file artifact.
type ArtifactRevision struct {
	Reference  string `json:"reference"`
	Version    int    `json:"version"`
	FileSHA256 string `json:"file_sha256"`
}

// MemberIdentity is one file inside a revision (an archive member, or a path at a commit) and the
// SHA-256 of its exact bytes.
type MemberIdentity struct {
	Member string `json:"member"`
	SHA256 string `json:"sha256"`
}

// DriverIdentity is the driver the gate builds beside the encoder: its repository path, the commit
// that holds it once one does, and the SHA-256 of its bytes.
type DriverIdentity struct {
	Path       string `json:"path"`
	Commit     string `json:"commit,omitempty"`
	FileSHA256 string `json:"file_sha256"`
}

// EncoderCandidate is an encoder revision with the format it writes, the source it is built from
// (secondary provenance: the format and the revision's own hash identify it) and its driver. An
// artifact-held candidate also names Manifest, the member whose recorded hashes, with the source's
// candidateHash constant, link the source to the format; a commit-held one names none.
type EncoderCandidate struct {
	Revision EncoderRevision `json:"revision"`
	Format   MemberIdentity  `json:"format"`
	Source   MemberIdentity  `json:"source"`
	Manifest string          `json:"manifest,omitempty"`
	Driver   DriverIdentity  `json:"driver"`
}

var (
	sha256Pattern     = regexp.MustCompile(`^[0-9a-f]{64}$`)
	artifactReference = regexp.MustCompile(`^dispatch://([A-Z][A-Z0-9]*-[1-9][0-9]*)/artifact/([a-z0-9]+(?:-[a-z0-9]+)*)$`)
)

// localMember is a clean slash path that stays inside its root.
func localMember(p string) bool {
	return p != "" && p != "." && path.Clean(p) == p && filepath.IsLocal(filepath.FromSlash(p))
}

func (r *EncoderRevision) UnmarshalJSON(raw []byte) error {
	type plain EncoderRevision
	var p plain
	if err := strictDataRow(raw, &p); err != nil {
		return err
	}
	if err := EncoderRevision(p).Validate(); err != nil {
		return err
	}
	*r = EncoderRevision(p)
	return nil
}

// Validate holds a revision to exactly one tagged form.
func (r EncoderRevision) Validate() error {
	switch r.Kind {
	case RevisionArtifact:
		if r.Artifact == nil || r.Commit != nil {
			return errors.New("an artifact revision names its artifact and no commit")
		}
		return r.Artifact.validate()
	case RevisionCommit:
		if r.Commit == nil || r.Artifact != nil {
			return errors.New("a commit revision names its commit and no artifact")
		}
		return r.Commit.validate()
	}
	return fmt.Errorf("encoder revision kind %q is neither %q nor %q", r.Kind, RevisionCommit, RevisionArtifact)
}

func (a ArtifactRevision) validate() error {
	switch {
	case !artifactReference.MatchString(a.Reference):
		return fmt.Errorf("artifact reference %q is not dispatch://<issue>/artifact/<slug>", a.Reference)
	case a.Version < 1:
		return errors.New("an artifact revision names its integer version")
	case !sha256Pattern.MatchString(a.FileSHA256):
		return errors.New("an artifact revision names the SHA-256 of its version's whole file")
	}
	return nil
}

// FetchPath is the Dispatch route that serves the version's file bytes.
func (a ArtifactRevision) FetchPath() (string, error) {
	if err := a.validate(); err != nil {
		return "", err
	}
	m := artifactReference.FindStringSubmatch(a.Reference)
	return "/api/v1/issues/" + m[1] + "/artifacts/" + m[2] + "/versions/" + strconv.Itoa(a.Version), nil
}

func (c CommitRevision) validate() error {
	switch {
	case c.Repository == "":
		return errors.New("a commit revision names its repository")
	case !fullCommit.MatchString(c.Commit):
		return fmt.Errorf("commit %q is not a full 40-hex commit", c.Commit)
	case c.Module != "." && !localMember(c.Module) || !localMember(c.Package):
		return errors.New("a commit revision names its module and package as paths inside the checkout")
	}
	return nil
}

func (m MemberIdentity) validate(what string) error {
	if !localMember(m.Member) || !sha256Pattern.MatchString(m.SHA256) {
		return fmt.Errorf("the %s names its member path and SHA-256", what)
	}
	return nil
}

// Validate holds a candidate to a complete identity of its own tagged form.
func (c EncoderCandidate) Validate() error {
	if err := c.Revision.Validate(); err != nil {
		return err
	}
	if err := c.Format.validate("format"); err != nil {
		return err
	}
	if err := c.Source.validate("encoder source"); err != nil {
		return err
	}
	if !localMember(c.Driver.Path) || !sha256Pattern.MatchString(c.Driver.FileSHA256) || c.Driver.Commit != "" && !fullCommit.MatchString(c.Driver.Commit) {
		return errors.New("the driver names its path, its file SHA-256 and, once committed, its full commit")
	}
	switch {
	case c.Revision.Kind == RevisionArtifact && !localMember(c.Manifest):
		return errors.New("an artifact-held candidate names the manifest member that links its source to its format")
	case c.Revision.Kind == RevisionCommit && c.Manifest != "":
		return errors.New("a commit-held candidate names no artifact manifest")
	}
	return nil
}

// Stages and statuses of the gate's log. Every run passes fetch, the revision's comparison and the
// format comparison, in that order, before anything else; only then may it read its cache, prepare
// an execution directory, build, check conformance or execute.
const (
	StageFetch       = "fetch"
	StageArtifact    = "artifact-comparison"
	StageCommit      = "commit-comparison"
	StageFormat      = "format-comparison"
	StageCache       = "cache"
	StageConformance = "conformance"
	StageExecution   = "execution"

	StatusStart        = "start"
	StatusPass         = "pass"
	StatusFail         = "fail"
	StatusSkip         = "skip"
	StatusMiss         = "miss"
	StatusReused       = "reused"
	StatusBuilt        = "built"
	StatusEncoderStart = "encoder-start"
)

// EncoderStage is one line of the gate's stage log, which it also appends to stages.jsonl.
type EncoderStage struct {
	Stage  string    `json:"stage"`
	Status string    `json:"status"`
	At     time.Time `json:"at"`
	Detail string    `json:"detail,omitempty"`
}

// EncoderGateError is a method failure: an unverifiable fetch, a byte comparison that failed or a
// conformance run that did not reproduce the candidate's pinned rows. It stops the gate with
// nothing executed past it, no cached result and no fallback; the caller exits nonzero.
type EncoderGateError struct {
	Stage, Detail string
}

func (e *EncoderGateError) Error() string { return e.Stage + ": " + e.Detail }

type stageLog struct {
	path   string
	now    func() time.Time
	stages []EncoderStage
}

func (l *stageLog) add(stage, status, detail string) error {
	s := EncoderStage{Stage: stage, Status: status, At: l.now().UTC(), Detail: detail}
	l.stages = append(l.stages, s)
	b, err := json.Marshal(s)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(l.path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(append(b, '\n'))
	if err == nil {
		err = f.Sync()
	}
	return errors.Join(err, f.Close())
}

// fail logs a failed stage and answers the method failure.
func (l *stageLog) fail(stage, format string, args ...any) error {
	detail := fmt.Sprintf(format, args...)
	return errors.Join(&EncoderGateError{Stage: stage, Detail: detail}, l.add(stage, StatusFail, detail))
}

// ArtifactFetcher writes the bytes of the artifact version to dest, a file that does not exist yet.
type ArtifactFetcher func(ctx context.Context, r ArtifactRevision, dest string) error

// DispatchFetcher fetches a version's file as `dispatch api --path <route>` prints it on stdout.
// env is the dispatch command's own environment; nothing else reaches it.
func DispatchFetcher(binary string, env []string) ArtifactFetcher {
	return func(ctx context.Context, r ArtifactRevision, dest string) error {
		route, err := r.FetchPath()
		if err != nil {
			return err
		}
		f, err := os.OpenFile(dest, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err != nil {
			return err
		}
		var stderr bytes.Buffer
		cmd := exec.CommandContext(ctx, binary, "api", "--path", route)
		cmd.Env, cmd.Stdout, cmd.Stderr = env, f, &stderr
		runErr := cmd.Run()
		if err = errors.Join(f.Sync(), f.Close()); runErr != nil {
			return fmt.Errorf("%s api --path %s: %v: %s", binary, route, runErr, strings.TrimSpace(stderr.String()))
		}
		return err
	}
}

// EncoderRunner is the execution the projection calls for one encoder candidate: fresh fetch, both
// byte comparisons, then cache, conformance and the encoding of every line of the stream.
type EncoderRunner interface {
	Encode(ctx context.Context, streamDir string, stream EncoderStreamManifest) (*EncoderRun, error)
}

var _ EncoderRunner = (*EncoderGate)(nil)

// EncoderGate runs one candidate over a private encoder-input stream. Work is a fresh private
// directory the gate owns; Cache, when set, holds completed computations by their identity.
type EncoderGate struct {
	Candidate EncoderCandidate
	Driver    []byte
	Fetch     ArtifactFetcher
	Go        string
	// Env is the environment the builds and git are given, after the gate keeps only the
	// toolchain's and the proxy's own variables of it; the encoder runs get none of it.
	Env    []string
	Work   string
	Cache  string
	Budget time.Duration
	Now    func() time.Time
}

// DefaultEncoderBudget bounds one invocation's execution inside the pod's three-minute bound.
const DefaultEncoderBudget = 150 * time.Second

// EncoderComputation is a computation's identity: the candidate with its driver, the toolchain and
// the exact stream, whose manifest binds its framing, parts and every line's used-input marks.
type EncoderComputation struct {
	Candidate    EncoderCandidate `json:"candidate"`
	GoVersion    string           `json:"go_version"`
	StreamSHA256 string           `json:"stream_sha256"`
	Framing      string           `json:"framing"`
}

// ID is the SHA-256 of the computation's identity.
func (c EncoderComputation) ID() string {
	b, _ := json.Marshal(c)
	return sha256Hex(b)
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// EncoderFile is one output file of a run, named inside the run's directory.
type EncoderFile struct {
	Path   string `json:"path"`
	Bytes  int64  `json:"bytes"`
	Rows   int    `json:"rows"`
	SHA256 string `json:"sha256"`
}

// EncoderOutput is the encoder's output for one input part.
type EncoderOutput struct {
	Input  DataPart    `json:"input"`
	Output EncoderFile `json:"output"`
}

// EncoderOutputLine is one outcome the driver writes: for an input line, its line number; for a
// conformance row, its sample id, corpus and whether the row is pinned. An encoded line carries the
// payload and final Envelope JSON byte counts and digests and the subject's byte count; an
// unsupported or failed one carries its error and no size.
type EncoderOutputLine struct {
	Line           int64    `json:"line,omitempty"`
	SampleID       string   `json:"sample_id,omitempty"`
	Corpus         string   `json:"corpus,omitempty"`
	Pinned         bool     `json:"pinned,omitempty"`
	Kind           string   `json:"kind"`
	Action         string   `json:"action"`
	Status         string   `json:"status"`
	Error          string   `json:"error,omitempty"`
	Mismatches     []string `json:"mismatches,omitempty"`
	PayloadBytes   int      `json:"payload_json_bytes,omitempty"`
	EnvelopeBytes  int      `json:"envelope_json_bytes,omitempty"`
	SubjectBytes   int      `json:"subject_utf8_bytes,omitempty"`
	PayloadSHA256  string   `json:"payload_sha256,omitempty"`
	EnvelopeSHA256 string   `json:"envelope_sha256,omitempty"`
}

// StoredBytes is an encoded message's stored size on the common framing: its final Envelope JSON,
// its subject and the Nats-Msg-Id-only header block, without JetStream's own overhead.
func (o EncoderOutputLine) StoredBytes() int {
	return o.EnvelopeBytes + o.SubjectBytes + storedHeaderBytes(o.SubjectBytes)
}

func (o EncoderOutputLine) validEncoded() bool {
	return o.PayloadBytes > 0 && o.EnvelopeBytes > o.PayloadBytes && o.SubjectBytes > 0 && sha256Pattern.MatchString(o.PayloadSHA256) && sha256Pattern.MatchString(o.EnvelopeSHA256) && o.Error == ""
}

// KindOutcome counts one kind's encoded, unsupported and failed lines. A kind is usable only when
// every one of its lines encoded: a failed or unsupported line is never dropped from a number.
type KindOutcome struct {
	Lines       int    `json:"lines"`
	Encoded     int    `json:"encoded"`
	Unsupported int    `json:"unsupported"`
	Failed      int    `json:"failed"`
	FirstError  string `json:"first_error,omitempty"`
}

func (k KindOutcome) Usable() bool { return k.Lines > 0 && k.Encoded == k.Lines }

// EncoderRun is what one invocation of the gate established. Failure names why a verified
// candidate did not build or run; its kinds are then unusable and none is numeric. Done is false
// while stream parts remain for a later invocation to encode.
type EncoderRun struct {
	ComputationID string                 `json:"computation_id"`
	Computation   EncoderComputation     `json:"computation"`
	Stages        []EncoderStage         `json:"stages"`
	BinarySHA256  string                 `json:"binary_sha256,omitempty"`
	Dir           string                 `json:"-"`
	Conformance   *EncoderFile           `json:"conformance,omitempty"`
	Outputs       []EncoderOutput        `json:"outputs"`
	Kinds         map[string]KindOutcome `json:"kinds"`
	Done          bool                   `json:"done"`
	Failure       string                 `json:"failure,omitempty"`
}

// Usable answers whether kind's compact sizes may come from this run.
func (r *EncoderRun) Usable(kind string) bool {
	return r.Done && r.Failure == "" && r.Kinds[kind].Usable()
}

// WalkOutputs reads every output line in stream order, after checking each file's bytes.
func (r *EncoderRun) WalkOutputs(visit func(EncoderOutputLine) error) error {
	for _, o := range r.Outputs {
		if err := walkEncoderFile(filepath.Join(r.Dir, o.Output.Path), o.Output, visit); err != nil {
			return err
		}
	}
	return nil
}

func walkEncoderFile(path string, want EncoderFile, visit func(EncoderOutputLine) error) error {
	n, sum, err := partDigest(path)
	if err != nil {
		return err
	}
	if n != want.Bytes || sum != want.SHA256 {
		return fmt.Errorf("%s bytes or sha256 differ from the run's record", filepath.Base(path))
	}
	rows := 0
	err = walkJSONL(path, func(raw []byte) error {
		var line EncoderOutputLine
		if err := strictDataRow(raw, &line); err != nil {
			return err
		}
		rows++
		return visit(line)
	})
	if err == nil && rows != want.Rows {
		err = fmt.Errorf("%s holds %d rows, not %d", filepath.Base(path), rows, want.Rows)
	}
	return err
}

func walkJSONL(path string, visit func([]byte) error) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	return scanJSONL(f, visit)
}

// scanJSONL visits each line of r, up to a part's size; an empty line is an error.
func scanJSONL(r io.Reader, visit func([]byte) error) error {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 1<<16), int(MaxPartBytes))
	for scanner.Scan() {
		if len(scanner.Bytes()) == 0 {
			return errors.New("empty JSONL row")
		}
		if err := visit(scanner.Bytes()); err != nil {
			return err
		}
	}
	return scanner.Err()
}

// verifiedSource is what both comparisons established: the artifact's checked bytes, or the
// checked-out commit.
type verifiedSource struct {
	archive     []byte
	source      []byte
	sampleCount int
	checkout    string
}

const (
	maxArtifactBytes      = 64 << 20
	maxExtractedBytes     = 256 << 20
	encoderCacheEntryFile = "entry.json"
	commitDriverFile      = "zz_compact_candidate_driver_test.go"
)

// Encode fetches the candidate, compares the fetched file's and its format's bytes with the
// identity, and only then reads its cache, builds, checks conformance and encodes each stream part.
func (g *EncoderGate) Encode(ctx context.Context, streamDir string, stream EncoderStreamManifest) (*EncoderRun, error) {
	now := g.Now
	if now == nil {
		now = time.Now
	}
	start := now()
	run := &EncoderRun{Kinds: map[string]KindOutcome{}, Outputs: []EncoderOutput{}}
	if err := freshDirectory(g.Work); err != nil {
		return run, err
	}
	log := &stageLog{path: filepath.Join(g.Work, "stages.jsonl"), now: now}
	finish := func(err error) (*EncoderRun, error) {
		run.Stages = slices.Clone(log.stages)
		return run, err
	}
	if err := g.Candidate.Validate(); err != nil {
		return finish(&EncoderGateError{Stage: "identity", Detail: err.Error()})
	}
	if err := stream.validate(); err != nil {
		return finish(err)
	}
	var src *verifiedSource
	var err error
	if g.Candidate.Revision.Kind == RevisionArtifact {
		src, err = g.verifyArtifact(ctx, log)
	} else {
		src, err = g.verifyCommit(ctx, log)
	}
	if err != nil {
		return finish(err)
	}

	// Both comparisons passed: the computation's identity, then its cache.
	version, err := commandOutput(ctx, g.goCommand(), g.Work, slices.Concat(g.buildEnv(), []string{"GOTOOLCHAIN=local", "GOENV=off"}), "env", "GOVERSION")
	if err != nil {
		return finish(fmt.Errorf("read the toolchain version: %w", err))
	}
	streamSHA, err := stream.SHA256()
	if err != nil {
		return finish(err)
	}
	run.Computation = EncoderComputation{Candidate: g.Candidate, GoVersion: version, StreamSHA256: streamSHA, Framing: stream.Framing}
	run.ComputationID = run.Computation.ID()
	entry, err := g.readCache(run)
	if err != nil {
		return finish(errors.Join(err, log.add(StageCache, StatusFail, err.Error())))
	}
	reused := map[string]EncoderOutput{}
	if entry != nil {
		for _, o := range entry.Outputs {
			reused[o.Input.SHA256] = o
		}
		run.Dir, run.BinarySHA256, run.Conformance = filepath.Join(g.Cache, run.ComputationID), entry.BinarySHA256, entry.Conformance
	}
	missing := 0
	for _, part := range stream.Parts {
		if _, ok := reused[part.SHA256]; !ok {
			missing++
		}
	}
	if entry == nil {
		err = log.add(StageCache, StatusMiss, "no completed computation "+run.ComputationID)
	} else {
		err = log.add(StageCache, StatusReused, fmt.Sprintf("computation %s holds %d of %d stream parts", run.ComputationID, len(stream.Parts)-missing, len(stream.Parts)))
	}
	if err != nil {
		return finish(err)
	}
	if missing == 0 && (entry != nil || len(stream.Parts) == 0) && (run.Conformance != nil || g.Candidate.Revision.Kind == RevisionCommit) {
		for _, part := range stream.Parts {
			run.Outputs = append(run.Outputs, reused[part.SHA256])
		}
		if err = run.tally(); err != nil {
			return finish(err)
		}
		run.Done = true
		return finish(nil)
	}

	// Prepare, build and check conformance before the first stream line is encoded.
	exe, err := g.prepare(src)
	if err != nil {
		return finish(err)
	}
	if g.Cache != "" {
		run.Dir = filepath.Join(g.Cache, run.ComputationID)
		if err = os.MkdirAll(run.Dir, 0o700); err != nil {
			return finish(err)
		}
	} else {
		run.Dir = exe.dir
	}
	buildStage := StageConformance
	if g.Candidate.Revision.Kind == RevisionCommit {
		buildStage = StageExecution
	}
	argv := append([]string{g.goCommand()}, exe.build...)
	if err = log.add(buildStage, StatusStart, "build: "+strings.Join(exe.fixedEnv, " ")+" "+strings.Join(argv, " ")); err != nil {
		return finish(err)
	}
	if out, err := commandOutput(ctx, g.goCommand(), exe.buildDir, exe.buildEnv, exe.build...); err != nil {
		run.Failure = "the verified candidate did not build: " + err.Error() + ": " + tail(out)
		run.markFailed(stream, run.Failure)
		return finish(log.add(buildStage, StatusFail, run.Failure))
	}
	_, binarySHA, err := partDigest(exe.tool)
	if err != nil {
		return finish(err)
	}
	// The binary records the directory it was built in, so each fresh work directory gives
	// another hash: the run records this build's, and the computation binds outputs, not it.
	run.BinarySHA256 = binarySHA
	if err = log.add(buildStage, StatusBuilt, "binary sha256 "+binarySHA); err != nil {
		return finish(err)
	}
	if g.Candidate.Revision.Kind == RevisionArtifact {
		if err = g.conformance(ctx, log, run, exe, src); err != nil {
			return finish(err)
		}
	} else if err = log.add(StageConformance, StatusSkip, "a commit-held revision carries no pinned conformance rows"); err != nil {
		return finish(err)
	}
	if err = g.saveCache(run, reused, stream); err != nil {
		return finish(err)
	}

	budget := g.Budget
	if budget <= 0 {
		budget = DefaultEncoderBudget
	}
	ran := false
	for i, part := range stream.Parts {
		if o, ok := reused[part.SHA256]; ok {
			run.Outputs = append(run.Outputs, o)
			continue
		}
		if ran && now().Sub(start) >= budget {
			if err = run.tally(); err != nil {
				return finish(err)
			}
			return finish(log.add(StageExecution, StatusPass, fmt.Sprintf("paused at the budget with %d of %d parts encoded", len(run.Outputs), len(stream.Parts))))
		}
		ran = true
		o, failure, err := g.encodePart(ctx, log, run, exe, streamDir, i, part)
		if err != nil {
			return finish(err)
		}
		if failure != "" {
			run.Failure = failure
			run.markFailed(stream, failure)
			return finish(log.add(StageExecution, StatusFail, failure))
		}
		run.Outputs = append(run.Outputs, o)
		reused[part.SHA256] = o
		if err = g.saveCache(run, reused, stream); err != nil {
			return finish(err)
		}
	}
	if err = run.tally(); err != nil {
		return finish(err)
	}
	run.Done = true
	return finish(log.add(StageExecution, StatusPass, fmt.Sprintf("%d parts, %d lines", len(stream.Parts), stream.Lines)))
}

func (g *EncoderGate) goCommand() string {
	if g.Go != "" {
		return g.Go
	}
	return "go"
}

// buildEnv keeps the toolchain's, the user's cache and the proxy's variables of Env, so no
// credential of the calling process reaches a build or git.
func (g *EncoderGate) buildEnv() []string {
	base := g.Env
	if base == nil {
		base = os.Environ()
	}
	var out []string
	for _, kv := range base {
		name, _, _ := strings.Cut(kv, "=")
		switch name {
		case "PATH", "HOME", "TMPDIR", "GOCACHE", "GOPATH", "GOROOT", "GOMODCACHE", "XDG_CACHE_HOME", "HTTPS_PROXY", "HTTP_PROXY", "NO_PROXY", "https_proxy", "http_proxy", "no_proxy":
			out = append(out, kv)
		}
	}
	return out
}

// commandOutput runs a toolchain or git command in dir with exactly env, and answers its output.
func commandOutput(ctx context.Context, binary, dir string, env []string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, binary, args...)
	cmd.Dir, cmd.Env = dir, env
	out, err := cmd.CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

func tail(s string) string {
	if len(s) > 2000 {
		return "…" + s[len(s)-2000:]
	}
	return s
}

// freshDirectory makes dir, or accepts an existing empty one: a directory holding anything else
// could let an earlier run's file stand for one this run did not write.
func freshDirectory(dir string) error {
	if dir == "" {
		return errors.New("name a private work directory")
	}
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return os.MkdirAll(dir, 0o700)
	}
	if err != nil {
		return err
	}
	if len(entries) > 0 {
		return fmt.Errorf("%s is not empty: give each run a fresh work directory", dir)
	}
	return nil
}

func (g *EncoderGate) verifyArtifact(ctx context.Context, log *stageLog) (*verifiedSource, error) {
	c := g.Candidate
	a := *c.Revision.Artifact
	route, err := a.FetchPath()
	if err != nil {
		return nil, log.fail(StageFetch, "%v", err)
	}
	if g.Fetch == nil {
		return nil, log.fail(StageFetch, "no fetch route for %s version %d", a.Reference, a.Version)
	}
	dir := filepath.Join(g.Work, "artifact")
	if err = os.Mkdir(dir, 0o700); err != nil {
		return nil, log.fail(StageFetch, "%v", err)
	}
	dest := filepath.Join(dir, "version-"+strconv.Itoa(a.Version))
	if err = g.Fetch(ctx, a, dest); err != nil {
		return nil, log.fail(StageFetch, "%s version %d by %s: %v", a.Reference, a.Version, route, err)
	}
	info, err := os.Stat(dest)
	if err != nil || info.Size() > maxArtifactBytes {
		return nil, log.fail(StageFetch, "the fetched file is missing or larger than %d bytes: %v", maxArtifactBytes, err)
	}
	raw, err := os.ReadFile(dest)
	if err != nil {
		return nil, log.fail(StageFetch, "%v", err)
	}
	if err = log.add(StageFetch, StatusPass, fmt.Sprintf("%d bytes of %s version %d by %s", len(raw), a.Reference, a.Version, route)); err != nil {
		return nil, err
	}
	if sum := sha256Hex(raw); sum != a.FileSHA256 {
		return nil, log.fail(StageArtifact, "the fetched file's sha256 is %s; the identity names %s", sum, a.FileSHA256)
	}
	if err = log.add(StageArtifact, StatusPass, "file sha256 "+a.FileSHA256); err != nil {
		return nil, err
	}
	members, err := archiveMembers(raw, c.Format.Member, c.Source.Member, c.Manifest)
	if err != nil {
		return nil, log.fail(StageFormat, "%v", err)
	}
	if sum := sha256Hex(members[c.Format.Member]); sum != c.Format.SHA256 {
		return nil, log.fail(StageFormat, "format member %s has sha256 %s; the identity names %s", c.Format.Member, sum, c.Format.SHA256)
	}
	source := members[c.Source.Member]
	if sum := sha256Hex(source); sum != c.Source.SHA256 {
		return nil, log.fail(StageFormat, "source member %s has sha256 %s; the identity names %s", c.Source.Member, sum, c.Source.SHA256)
	}
	linked, err := sourceConstant(source, "candidateHash")
	if err != nil || linked != c.Format.SHA256 {
		return nil, log.fail(StageFormat, "the source's candidateHash names %q, not the format's sha256 %s: %v", linked, c.Format.SHA256, err)
	}
	var manifest struct {
		Candidate   string `json:"candidate_sha256"`
		SampleCount int    `json:"sample_count"`
		Inputs      []struct {
			Role   string `json:"role"`
			SHA256 string `json:"sha256"`
		} `json:"inputs_and_references"`
	}
	if err = json.Unmarshal(members[c.Manifest], &manifest); err != nil {
		return nil, log.fail(StageFormat, "manifest %s: %v", c.Manifest, err)
	}
	roles := map[string]bool{}
	for _, in := range manifest.Inputs {
		roles[in.Role+"\x00"+in.SHA256] = true
	}
	if manifest.Candidate != c.Format.SHA256 || !roles["frozen_candidate\x00"+c.Format.SHA256] || !roles["reference_encoder_source\x00"+c.Source.SHA256] || manifest.SampleCount <= 0 {
		return nil, log.fail(StageFormat, "manifest %s does not link the format %s and the source %s with its pinned sample count", c.Manifest, c.Format.SHA256, c.Source.SHA256)
	}
	if sum := sha256Hex(g.Driver); sum != c.Driver.FileSHA256 {
		return nil, log.fail(StageFormat, "the driver's sha256 is %s; the identity names %s", sum, c.Driver.FileSHA256)
	}
	if err = log.add(StageFormat, StatusPass, fmt.Sprintf("format %s %s, source %s %s linked by candidateHash and %s, driver %s", c.Format.Member, c.Format.SHA256, c.Source.Member, c.Source.SHA256, c.Manifest, c.Driver.FileSHA256)); err != nil {
		return nil, err
	}
	return &verifiedSource{archive: raw, source: source, sampleCount: manifest.SampleCount}, nil
}

// archiveMembers reads the named regular-file members of a gzip tar, refusing a name that is
// missing, repeated or not a regular file, without extracting or running anything.
func archiveMembers(raw []byte, names ...string) (map[string][]byte, error) {
	want := map[string]bool{}
	for _, n := range names {
		want[n] = true
	}
	out := map[string][]byte{}
	err := walkArchive(raw, func(name string, h *tar.Header, r io.Reader) error {
		if !want[name] {
			return nil
		}
		if _, seen := out[name]; seen {
			return fmt.Errorf("member %s is repeated", name)
		}
		if h.Typeflag != tar.TypeReg || h.Size > maxArtifactBytes {
			return fmt.Errorf("member %s is not a regular file of bounded size", name)
		}
		b, err := io.ReadAll(io.LimitReader(r, maxArtifactBytes))
		out[name] = b
		return err
	})
	if err != nil {
		return nil, err
	}
	for _, n := range names {
		if _, ok := out[n]; !ok {
			return nil, fmt.Errorf("the archive has no member %s", n)
		}
	}
	return out, nil
}

func walkArchive(raw []byte, visit func(name string, h *tar.Header, r io.Reader) error) error {
	g, err := gzip.NewReader(bytes.NewReader(raw))
	if err != nil {
		return err
	}
	defer g.Close()
	t := tar.NewReader(g)
	for {
		h, err := t.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		name := strings.TrimPrefix(h.Name, "./")
		if h.Typeflag == tar.TypeDir {
			name = strings.TrimSuffix(name, "/")
		}
		if err = visit(name, h, t); err != nil {
			return err
		}
	}
}

// extractArchive writes the verified archive's directories and regular files under root, refusing
// any other entry or a path that would leave root.
func extractArchive(raw []byte, root string) error {
	total := int64(0)
	return walkArchive(raw, func(name string, h *tar.Header, r io.Reader) error {
		if !localMember(name) {
			return fmt.Errorf("archive entry %q leaves its root", h.Name)
		}
		dest := filepath.Join(root, filepath.FromSlash(name))
		switch h.Typeflag {
		case tar.TypeDir:
			return os.MkdirAll(dest, 0o700)
		case tar.TypeReg:
			total += h.Size
			if total > maxExtractedBytes {
				return errors.New("the archive extracts to more than its bound")
			}
			if err := os.MkdirAll(filepath.Dir(dest), 0o700); err != nil {
				return err
			}
			f, err := os.OpenFile(dest, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
			if err != nil {
				return err
			}
			_, err = io.Copy(f, io.LimitReader(r, h.Size))
			return errors.Join(err, f.Close())
		}
		return fmt.Errorf("archive entry %q is neither a directory nor a regular file", h.Name)
	})
}

// sourceConstant reads a string constant of a Go source file without compiling or running it.
func sourceConstant(src []byte, name string) (string, error) {
	f, err := parser.ParseFile(token.NewFileSet(), "source.go", src, parser.SkipObjectResolution)
	if err != nil {
		return "", err
	}
	for _, decl := range f.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok || gen.Tok != token.CONST {
			continue
		}
		for _, spec := range gen.Specs {
			v := spec.(*ast.ValueSpec)
			for i, ident := range v.Names {
				if ident.Name != name || i >= len(v.Values) {
					continue
				}
				lit, ok := v.Values[i].(*ast.BasicLit)
				if !ok || lit.Kind != token.STRING {
					return "", fmt.Errorf("constant %s is not a string literal", name)
				}
				return strconv.Unquote(lit.Value)
			}
		}
	}
	return "", fmt.Errorf("the source declares no constant %s", name)
}

// gitEnv is git's whole environment: the gate's own home and no system or user configuration.
func (g *EncoderGate) gitEnv() []string {
	env := []string{"HOME=" + g.Work, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + os.DevNull, "GIT_TERMINAL_PROMPT=0"}
	for _, kv := range g.buildEnv() {
		if name, _, _ := strings.Cut(kv, "="); name != "HOME" && name != "TMPDIR" && !strings.HasPrefix(name, "GO") && name != "XDG_CACHE_HOME" {
			env = append(env, kv)
		}
	}
	return env
}

func (g *EncoderGate) verifyCommit(ctx context.Context, log *stageLog) (*verifiedSource, error) {
	c := g.Candidate
	rev := *c.Revision.Commit
	checkout := filepath.Join(g.Work, "checkout")
	env := g.gitEnv()
	if out, err := commandOutput(ctx, "git", g.Work, env, "clone", "--quiet", "--no-checkout", "--filter=blob:none", "--", rev.Repository, checkout); err != nil {
		return nil, log.fail(StageFetch, "clone %s: %v: %s", rev.Repository, err, tail(out))
	}
	if out, err := commandOutput(ctx, "git", checkout, env, "checkout", "--quiet", "--detach", rev.Commit); err != nil {
		return nil, log.fail(StageFetch, "check out %s: %v: %s", rev.Commit, err, tail(out))
	}
	if err := log.add(StageFetch, StatusPass, "checked out "+rev.Repository+" at "+rev.Commit); err != nil {
		return nil, err
	}
	head, err := commandOutput(ctx, "git", checkout, env, "rev-parse", "--verify", "HEAD^{commit}")
	if err != nil || head != rev.Commit {
		return nil, log.fail(StageCommit, "the checkout's HEAD is %q; the identity names %s: %v", head, rev.Commit, err)
	}
	if err = log.add(StageCommit, StatusPass, "HEAD "+head); err != nil {
		return nil, err
	}
	for _, m := range []MemberIdentity{c.Format, c.Source} {
		path := filepath.Join(checkout, filepath.FromSlash(m.Member))
		info, err := os.Lstat(path)
		if err != nil || !info.Mode().IsRegular() {
			return nil, log.fail(StageFormat, "%s is not a regular file at %s: %v", m.Member, rev.Commit, err)
		}
		if _, sum, err := partDigest(path); err != nil || sum != m.SHA256 {
			return nil, log.fail(StageFormat, "%s at %s has sha256 %s; the identity names %s: %v", m.Member, rev.Commit, sum, m.SHA256, err)
		}
	}
	if sum := sha256Hex(g.Driver); sum != c.Driver.FileSHA256 {
		return nil, log.fail(StageFormat, "the driver's sha256 is %s; the identity names %s", sum, c.Driver.FileSHA256)
	}
	if err = log.add(StageFormat, StatusPass, fmt.Sprintf("format %s %s, source %s %s, driver %s", c.Format.Member, c.Format.SHA256, c.Source.Member, c.Source.SHA256, c.Driver.FileSHA256)); err != nil {
		return nil, err
	}
	return &verifiedSource{checkout: checkout}, nil
}

// execution is a prepared execution directory and the build that makes its driver binary.
type execution struct {
	dir, bundle, buildDir, tool string
	build, buildEnv, fixedEnv   []string
}

// prepare makes the execution directory: for an artifact, the verified bundle and a build
// directory of the unchanged source beside the driver; for a commit, the driver in the checkout.
func (g *EncoderGate) prepare(src *verifiedSource) (*execution, error) {
	e := &execution{dir: filepath.Join(g.Work, "exec")}
	if err := os.Mkdir(e.dir, 0o700); err != nil {
		return nil, err
	}
	for _, d := range []string{"tool", "tmp"} {
		if err := os.Mkdir(filepath.Join(e.dir, d), 0o700); err != nil {
			return nil, err
		}
	}
	e.tool = filepath.Join(e.dir, "tool", "compact-candidate-driver")
	e.fixedEnv = []string{"GOWORK=off", "GOPROXY=off", "GOSUMDB=off", "GOTOOLCHAIN=local", "GOMAXPROCS=1", "GOENV=off", "GOFLAGS="}
	if g.Candidate.Revision.Kind == RevisionArtifact {
		e.bundle, e.buildDir = filepath.Join(e.dir, "bundle"), filepath.Join(e.dir, "build")
		if err := extractArchive(src.archive, e.bundle); err != nil {
			return nil, err
		}
		if err := os.Mkdir(e.buildDir, 0o700); err != nil {
			return nil, err
		}
		for name, body := range map[string][]byte{"reference_encoder.go": src.source, "candidate_driver_test.go": g.Driver} {
			if err := os.WriteFile(filepath.Join(e.buildDir, name), body, 0o600); err != nil {
				return nil, err
			}
		}
		e.fixedEnv = append(e.fixedEnv, "GO111MODULE=off")
		e.buildEnv = slices.Concat(g.buildEnv(), e.fixedEnv)
		e.build = []string{"test", "-c", "-o", e.tool, "reference_encoder.go", "candidate_driver_test.go"}
		return e, nil
	}
	rev := g.Candidate.Revision.Commit
	e.buildDir = filepath.Join(src.checkout, filepath.FromSlash(rev.Module))
	driver := filepath.Join(e.buildDir, filepath.FromSlash(rev.Package), commitDriverFile)
	f, err := os.OpenFile(driver, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, fmt.Errorf("place the driver in the checked-out package: %w", err)
	}
	_, err = f.Write(g.Driver)
	if err = errors.Join(err, f.Close()); err != nil {
		return nil, err
	}
	e.fixedEnv = append(e.fixedEnv, "GO111MODULE=on")
	e.buildEnv = slices.Concat(g.buildEnv(), e.fixedEnv)
	e.build = []string{"test", "-c", "-o", e.tool, "./" + rev.Package}
	return e, nil
}

// runDriver runs the built driver binary for one named entry point, with only its own variables.
func runDriver(ctx context.Context, e *execution, test string, vars ...string) (string, error) {
	cmd := exec.CommandContext(ctx, e.tool, "-test.run", "^"+test+"$", "-test.count=1")
	cmd.Dir = e.dir
	cmd.Env = append([]string{"GOMAXPROCS=1", "TMPDIR=" + filepath.Join(e.dir, "tmp")}, vars...)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func (g *EncoderGate) conformance(ctx context.Context, log *stageLog, run *EncoderRun, e *execution, src *verifiedSource) error {
	out := filepath.Join(e.dir, "conformance.jsonl")
	if err := log.add(StageConformance, StatusEncoderStart, "CI_ENCODER_BUNDLE_ROOT=<bundle> CI_ENCODER_OUTPUT=<conformance.jsonl> compact-candidate-driver -test.run '^TestReferenceEncoderDriverMatchesPinnedRows$' -test.count=1"); err != nil {
		return err
	}
	if stdout, err := runDriver(ctx, e, "TestReferenceEncoderDriverMatchesPinnedRows", "CI_ENCODER_BUNDLE_ROOT="+e.bundle, "CI_ENCODER_OUTPUT="+out); err != nil {
		return log.fail(StageConformance, "the driver did not reproduce the pinned rows: %v: %s", err, tail(stdout))
	}
	pinned, derived := 0, 0
	ids := map[string]bool{}
	err := walkJSONL(out, func(raw []byte) error {
		var row EncoderOutputLine
		if err := strictDataRow(raw, &row); err != nil {
			return err
		}
		if len(row.Mismatches) != 0 {
			return fmt.Errorf("%s: %v", row.SampleID, row.Mismatches)
		}
		if !row.Pinned {
			derived++
			return nil
		}
		if row.SampleID == "" || ids[row.SampleID] || row.Status != "encoded" || !row.validEncoded() {
			return fmt.Errorf("pinned row %q is repeated or not encoded with its sizes and digests", row.SampleID)
		}
		ids[row.SampleID] = true
		pinned++
		return nil
	})
	if err == nil && pinned != src.sampleCount {
		err = fmt.Errorf("%d pinned rows reproduced; the verified manifest pins %d", pinned, src.sampleCount)
	}
	if err != nil {
		return log.fail(StageConformance, "%v", err)
	}
	file, err := g.keep(run, out, "conformance")
	if err != nil {
		return err
	}
	if run.Conformance != nil && run.Conformance.SHA256 != file.SHA256 {
		return log.fail(StageConformance, "the conformance output %s differs from the cached computation's %s", file.SHA256, run.Conformance.SHA256)
	}
	file.Rows = pinned + derived
	run.Conformance = &file
	return log.add(StageConformance, StatusPass, fmt.Sprintf("%d of %d pinned rows reproduced, %d derived cases, output sha256 %s", pinned, src.sampleCount, derived, file.SHA256))
}

// keep content-addresses a verified output file into the run's directory.
func (g *EncoderGate) keep(run *EncoderRun, path, name string) (EncoderFile, error) {
	n, sum, err := partDigest(path)
	if err != nil {
		return EncoderFile{}, err
	}
	file := EncoderFile{Path: name + "-" + sum + ".jsonl", Bytes: n, SHA256: sum}
	dest := filepath.Join(run.Dir, file.Path)
	if dest == path {
		return file, nil
	}
	err = os.Link(path, dest)
	switch {
	case errors.Is(err, os.ErrExist):
		if n2, sum2, e := partDigest(dest); e != nil || n2 != n || sum2 != sum {
			return file, fmt.Errorf("%s holds other bytes: %v", dest, e)
		}
		err = nil
	case err != nil:
		err = copyNewFile(path, dest)
	}
	return file, err
}

// copyNewFile copies src to dest, a file that must not exist yet, where a hard link cannot reach.
func copyNewFile(src, dest string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dest, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	if err == nil {
		err = out.Sync()
	}
	return errors.Join(err, out.Close())
}

// encodePart encodes one stream part and checks its output line for line. A driver that does
// not run, or whose output does not answer each input line in order, is a failure of the run.
func (g *EncoderGate) encodePart(ctx context.Context, log *stageLog, run *EncoderRun, e *execution, streamDir string, i int, part DataPart) (EncoderOutput, string, error) {
	input := filepath.Join(streamDir, part.Path)
	if n, sum, err := partDigest(input); err != nil || n != part.Bytes || sum != part.SHA256 {
		return EncoderOutput{}, "", fmt.Errorf("stream part %s differs from its manifest: %v", part.Path, err)
	}
	// The driver reads plain JSONL: it gets the part decompressed in its execution directory, a
	// file that lives until the driver has run and its output is checked.
	plain := filepath.Join(e.dir, fmt.Sprintf("input-%05d.jsonl", i+1))
	defer os.Remove(plain)
	if err := decompressStreamPart(input, plain); err != nil {
		return EncoderOutput{}, "", fmt.Errorf("decompress stream part %s: %w", part.Path, err)
	}
	out := filepath.Join(e.dir, fmt.Sprintf("output-%05d.jsonl", i+1))
	if err := log.add(StageExecution, StatusEncoderStart, "CI_ENCODER_INPUT=<"+part.Path+"> CI_ENCODER_OUTPUT=<output> compact-candidate-driver -test.run '^TestEncodeInputs$' -test.count=1"); err != nil {
		return EncoderOutput{}, "", err
	}
	if stdout, err := runDriver(ctx, e, "TestEncodeInputs", "CI_ENCODER_INPUT="+plain, "CI_ENCODER_OUTPUT="+out); err != nil {
		return EncoderOutput{}, fmt.Sprintf("the driver did not encode %s: %v: %s", part.Path, err, tail(stdout)), nil
	}
	var lines []EncoderInputLine
	if err := walkStreamPart(streamDir, part, func(l EncoderInputLine) error {
		lines = append(lines, EncoderInputLine{Line: l.Line, Kind: l.Kind, Action: l.Action})
		return nil
	}); err != nil {
		return EncoderOutput{}, "", err
	}
	rows := 0
	err := walkJSONL(out, func(raw []byte) error {
		var o EncoderOutputLine
		if err := strictDataRow(raw, &o); err != nil {
			return err
		}
		if rows >= len(lines) || o.Line != lines[rows].Line || o.Kind != lines[rows].Kind || o.Action != lines[rows].Action {
			return fmt.Errorf("output row %d does not answer input line %d", rows+1, rows+1)
		}
		switch o.Status {
		case "encoded":
			if !o.validEncoded() {
				return fmt.Errorf("line %d is encoded without its sizes and digests", o.Line)
			}
		case "unsupported", "failed":
			if o.Error == "" || o.EnvelopeBytes != 0 {
				return fmt.Errorf("line %d is %s without its error, or with a size", o.Line, o.Status)
			}
		default:
			return fmt.Errorf("line %d has status %q", o.Line, o.Status)
		}
		rows++
		return nil
	})
	if err == nil && rows != len(lines) {
		err = fmt.Errorf("the output answers %d of %d input lines", rows, len(lines))
	}
	if err != nil {
		return EncoderOutput{}, "the driver's output of " + part.Path + " is not one outcome for each input line: " + err.Error(), nil
	}
	file, err := g.keep(run, out, fmt.Sprintf("output-%05d", i+1))
	if err != nil {
		return EncoderOutput{}, "", err
	}
	file.Rows = rows
	return EncoderOutput{Input: part, Output: file}, "", nil
}

// tally counts every output line by kind, re-reading each output's verified bytes.
func (r *EncoderRun) tally() error {
	kinds := map[string]KindOutcome{}
	err := r.WalkOutputs(func(o EncoderOutputLine) error {
		k := kinds[o.Kind]
		k.Lines++
		switch o.Status {
		case "encoded":
			k.Encoded++
		case "unsupported":
			k.Unsupported++
		default:
			k.Failed++
		}
		if o.Error != "" && k.FirstError == "" {
			k.FirstError = fmt.Sprintf("line %d: %s", o.Line, o.Error)
		}
		kinds[o.Kind] = k
		return nil
	})
	r.Kinds = kinds
	return err
}

// markFailed records a run that did not complete as a failure of every kind the stream holds.
func (r *EncoderRun) markFailed(stream EncoderStreamManifest, failure string) {
	r.Kinds = map[string]KindOutcome{}
	for _, k := range stream.Kinds {
		r.Kinds[k.Kind] = KindOutcome{Lines: int(k.Lines), Failed: int(k.Lines), FirstError: failure}
	}
	r.Outputs, r.Done = []EncoderOutput{}, false
}

type encoderCacheEntry struct {
	ComputationID string             `json:"computation_id"`
	Computation   EncoderComputation `json:"computation"`
	BinarySHA256  string             `json:"binary_sha256"`
	Conformance   *EncoderFile       `json:"conformance,omitempty"`
	Outputs       []EncoderOutput    `json:"outputs"`
}

// readCache reads the computation's entry, after the comparisons only, and checks every file it
// names. An entry that names other bytes is refused rather than recomputed over.
func (g *EncoderGate) readCache(run *EncoderRun) (*encoderCacheEntry, error) {
	if g.Cache == "" {
		return nil, nil
	}
	dir := filepath.Join(g.Cache, run.ComputationID)
	raw, err := os.ReadFile(filepath.Join(dir, encoderCacheEntryFile))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var entry encoderCacheEntry
	if err = strictDataRow(raw, &entry); err != nil {
		return nil, fmt.Errorf("cache entry %s: %w", run.ComputationID, err)
	}
	if entry.ComputationID != run.ComputationID || !reflect.DeepEqual(entry.Computation, run.Computation) {
		return nil, fmt.Errorf("cache entry %s names another computation", run.ComputationID)
	}
	files := []EncoderFile{}
	if entry.Conformance != nil {
		files = append(files, *entry.Conformance)
	}
	for _, o := range entry.Outputs {
		files = append(files, o.Output)
	}
	for _, f := range files {
		if n, sum, err := partDigest(filepath.Join(dir, f.Path)); err != nil || n != f.Bytes || sum != f.SHA256 {
			return nil, fmt.Errorf("cache entry %s: %s differs from its record: %v", run.ComputationID, f.Path, err)
		}
	}
	return &entry, nil
}

// saveCache records the computation's conformance and every part output it knows, reused or new,
// in stream order, so a pause never drops an output an earlier invocation kept.
func (g *EncoderGate) saveCache(run *EncoderRun, known map[string]EncoderOutput, stream EncoderStreamManifest) error {
	if g.Cache == "" {
		return nil
	}
	entry := encoderCacheEntry{ComputationID: run.ComputationID, Computation: run.Computation, BinarySHA256: run.BinarySHA256, Conformance: run.Conformance, Outputs: []EncoderOutput{}}
	for _, part := range stream.Parts {
		if o, ok := known[part.SHA256]; ok {
			entry.Outputs = append(entry.Outputs, o)
		}
	}
	return atomicJSON(filepath.Join(g.Cache, run.ComputationID, encoderCacheEntryFile), entry)
}
