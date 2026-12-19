package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/sjawhar/legion/tools/bazelci/bep"
)

const proofRepository = "cybermonklabs/legion"

var commitPattern = regexp.MustCompile(`^[0-9a-f]{40}$`)
var digestPattern = regexp.MustCompile(`^[0-9a-f]{64}$`)

// File references name only declared, hash-verified source members, never local filesystem paths.
type inputRef struct {
	Source string `json:"source"`
	Member string `json:"member,omitempty"`
}

type memberInput struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
	Bytes  int64  `json:"bytes"`
}

type artifactInput struct {
	ID      int64         `json:"id"`
	Name    string        `json:"name"`
	SHA256  string        `json:"sha256"`
	Bytes   int64         `json:"bytes"`
	Members []memberInput `json:"members"`
}

type sourceInput struct {
	Key      string         `json:"key"`
	RunID    int64          `json:"run_id"`
	Attempt  int            `json:"attempt"`
	HeadSHA  string         `json:"head_sha"`
	JobID    int64          `json:"job_id"`
	JobName  string         `json:"job_name"`
	Artifact *artifactInput `json:"artifact,omitempty"`
	Log      *memberInput   `json:"log,omitempty"`
}

type sourcePhysicalID struct {
	kind       string
	artifactID int64
	runID      int64
	attempt    int
	jobID      int64
}

func physicalSourceID(s sourceInput) sourcePhysicalID {
	if s.Artifact != nil {
		return sourcePhysicalID{kind: "artifact", artifactID: s.Artifact.ID}
	}
	return sourcePhysicalID{kind: "log", runID: s.RunID, attempt: s.Attempt, jobID: s.JobID}
}

type bepBinding struct {
	Stream   inputRef     `json:"stream"`
	Result   bep.ResultID `json:"result"`
	Log      inputRef     `json:"log"`
	Executed *inputRef    `json:"executed,omitempty"`
}

type reportInput struct {
	Name    string      `json:"name"`
	Side    string      `json:"side"`
	Package string      `json:"package"`
	Format  string      `json:"format"`
	Data    inputRef    `json:"data"`
	BEP     *bepBinding `json:"bep,omitempty"`
	// Command records the actual native producer; it is evidence, never executed by this tool.
	NativeCommand []string `json:"native_command,omitempty"`
	Flags         []string `json:"flags,omitempty"`
	Configuration string   `json:"configuration"`
	Seed          *int     `json:"seed,omitempty"`
}

type raceInput struct {
	TestList     inputRef `json:"test_list"`
	ParallelTest string   `json:"parallel_test"`
	PassLog      inputRef `json:"pass_log"`
}

// moveInput is one test the change moves: a LOST line of the consumer's kept reading that the
// consumer excuses as moved. For same-suite-v1, test is its name and from and to its packages,
// named as the kept profile names them. For kept-bun-v1, test is empty and from and to are the
// test at the base and at the head, each `<file>: <name>` as the Bun reader names its file and
// test.
type moveInput struct {
	Test string `json:"test"`
	From string `json:"from"`
	To   string `json:"to"`
}

// These declarations travel unchanged with the reader result. They do not assert that a
// consumer's allocation, fault experiment or source-closure review has been approved.
type consumerBinding struct {
	Consumer          string         `json:"consumer"`
	Population        string         `json:"population"`
	CheckoutSHA       string         `json:"checkout_sha,omitempty"`
	OriginalBaseSHA   string         `json:"original_base_sha,omitempty"`
	MeasurementCommit string         `json:"measurement_commit,omitempty"`
	SoleParentSHA     string         `json:"sole_parent_sha,omitempty"`
	RunnerJobs        int            `json:"runner_jobs,omitempty"`
	Seeds             []int          `json:"seeds,omitempty"`
	Counts            map[string]int `json:"counts,omitempty"`
	Evidence          []inputRef     `json:"evidence,omitempty"`
}

type proofManifest struct {
	Schema     int           `json:"schema"`
	Repository string        `json:"repository"`
	Profile    string        `json:"profile"`
	BaseSHA    string        `json:"base_sha,omitempty"`
	HeadSHA    string        `json:"head_sha,omitempty"`
	Options    readerOptions `json:"options"`
	Sources    []sourceInput `json:"sources"`
	Reports    []reportInput `json:"reports"`
	Race       *raceInput    `json:"race,omitempty"`
	Reading    *readingInput `json:"reading,omitempty"`
	Moves      []moveInput   `json:"moves,omitempty"`
	// RequireFiles are the changed Bun test files, each a file of base_sha: kept-bun-v1's base read
	// requires each and each move's from file, and its head read each its commit holds and each
	// move's to file (bunRequired).
	RequireFiles []string `json:"require_files,omitempty"`
	// PullRequest, Suites and InputExceptions are the run-provenance profile's candidate, the
	// consumer's declared suite set and the reports whose base and head inputs may differ.
	PullRequest     *pullRequestInput `json:"pull_request,omitempty"`
	Suites          []suiteInput      `json:"suites,omitempty"`
	InputExceptions []inputException  `json:"input_exceptions,omitempty"`
	Binding         consumerBinding   `json:"binding"`
}

type pullRequestInput struct {
	Number  int64  `json:"number"`
	BaseRef string `json:"base_ref"`
}

// suiteInput is a suite the consumer's check needs, with the class the consumer declares for it:
// a slow suite is held back from pull requests. The class is declared, not read from ci.yaml.
type suiteInput struct {
	Suite string `json:"suite"`
	Slow  bool   `json:"slow"`
}

// inputException names reports whose base and head runs may differ in the named dispatch inputs.
type inputException struct {
	Reports []string `json:"reports"`
	Keys    []string `json:"keys"`
}

func decodeStrict(content []byte, v any) error {
	d := json.NewDecoder(bytes.NewReader(content))
	d.DisallowUnknownFields()
	if err := d.Decode(v); err != nil {
		return err
	}
	var extra any
	if err := d.Decode(&extra); err != io.EOF {
		return fmt.Errorf("expected exactly one JSON value")
	}
	return nil
}

func validMember(p string) bool {
	return p != "" && p != "." && !strings.HasPrefix(p, "/") && path.Clean(p) == p && !strings.HasPrefix(p, "../") && !strings.ContainsAny(p, "\\\x00\r\n:")
}

func (m *proofManifest) validate() error {
	if m.Schema != 1 || m.Repository != proofRepository {
		return fmt.Errorf("schema must be 1 and repository must be %s", proofRepository)
	}
	switch {
	case isReadingProfile(m.Profile):
		return m.validateReading()
	case !slices.Contains(supportedProfiles, m.Profile):
		return fmt.Errorf("profile %q is unsupported; use profiles for the supported list", m.Profile)
	case m.Reading != nil:
		return fmt.Errorf("only a reading profile takes reading")
	}
	if m.Binding.Consumer == "" || m.Binding.Population == "" {
		return fmt.Errorf("binding needs consumer and reviewed complete population description")
	}
	if m.Binding.RunnerJobs < 0 || m.Binding.RunnerJobs > 98 {
		return fmt.Errorf("declared runner_jobs must remain within the 98-job consumer bound")
	}
	seeds := make(map[int]bool, len(m.Binding.Seeds))
	for _, seed := range m.Binding.Seeds {
		if seed < 0 || seeds[seed] {
			return fmt.Errorf("binding seeds must be distinct and nonnegative")
		}
		seeds[seed] = true
	}
	for name, count := range m.Binding.Counts {
		if name == "" || count < 0 {
			return fmt.Errorf("binding counts must have names and nonnegative values")
		}
	}
	for _, sha := range []string{m.Binding.CheckoutSHA, m.Binding.OriginalBaseSHA, m.Binding.MeasurementCommit, m.Binding.SoleParentSHA} {
		if sha != "" && !commitPattern.MatchString(sha) {
			return fmt.Errorf("binding commit must be 40 lowercase hexadecimal characters")
		}
	}
	if m.Binding.MeasurementCommit != "" && (m.Binding.OriginalBaseSHA == "" || m.Binding.SoleParentSHA != m.Binding.OriginalBaseSHA || m.Binding.CheckoutSHA == "") {
		return fmt.Errorf("measurement binding needs checkout, original base and that sole parent")
	}
	if c := m.Binding.MeasurementCommit; c != "" && c == m.HeadSHA {
		return fmt.Errorf("a measurement commit must differ from head_sha")
	}
	if len(m.Options.Base) != 0 || len(m.Options.Head) != 0 {
		return fmt.Errorf("manifest options cannot name local report paths; use bound references")
	}
	refs := make(map[inputRef]bool)
	sources := make(map[string]sourceInput, len(m.Sources))
	physical := make(map[sourcePhysicalID]string)
	for _, s := range m.Sources {
		if _, repeated := sources[s.Key]; s.Key == "" || repeated || s.RunID < 1 || s.Attempt < 1 || s.JobID < 1 || s.JobName == "" || !commitPattern.MatchString(s.HeadSHA) {
			return fmt.Errorf("source %q needs unique key, run, attempt, exact head and job id/name", s.Key)
		}
		sources[s.Key] = s
		if (s.Artifact == nil) == (s.Log == nil) {
			return fmt.Errorf("source %s needs exactly one artifact or job log", s.Key)
		}
		if a := s.Artifact; a != nil {
			if a.ID < 1 || a.Name == "" || a.Bytes < 1 || !digestPattern.MatchString(a.SHA256) || len(a.Members) == 0 {
				return fmt.Errorf("source %s needs artifact id/name, positive archive length, digest and members", s.Key)
			}
			pid := physicalSourceID(s)
			if first, ok := physical[pid]; ok {
				return fmt.Errorf("source %s repeats artifact id %d already declared by source %s", s.Key, a.ID, first)
			}
			physical[pid] = s.Key
			for _, f := range a.Members {
				r := inputRef{s.Key, f.Path}
				if !validMember(f.Path) || f.Bytes < 0 || !digestPattern.MatchString(f.SHA256) || refs[r] {
					return fmt.Errorf("source %s has invalid or repeated member %q", s.Key, f.Path)
				}
				refs[r] = true
			}
		} else {
			if s.Log.Path != "" || s.Log.Bytes < 1 || !digestPattern.MatchString(s.Log.SHA256) {
				return fmt.Errorf("source %s log needs positive length and digest, with no member path", s.Key)
			}
			pid := physicalSourceID(s)
			if first, ok := physical[pid]; ok {
				return fmt.Errorf("source %s repeats job log (%d/%d/%d) already declared by source %s", s.Key, s.RunID, s.Attempt, s.JobID, first)
			}
			physical[pid] = s.Key
			refs[inputRef{Source: s.Key}] = true
		}
	}
	check := func(r inputRef) error {
		if !refs[r] {
			return fmt.Errorf("undeclared input %s:%s", r.Source, r.Member)
		}
		return nil
	}
	for _, r := range m.Binding.Evidence {
		if err := check(r); err != nil {
			return err
		}
	}
	if !commitPattern.MatchString(m.HeadSHA) || len(m.Reports) == 0 && m.Profile != "kept-bun-v1" {
		return fmt.Errorf("comparison needs exact head_sha and nonempty reports")
	}
	if len(m.Moves) != 0 && m.Profile != "same-suite-v1" && m.Profile != "kept-bun-v1" {
		return fmt.Errorf("only the same-suite and Bun kept profiles take moves")
	}
	if len(m.RequireFiles) != 0 && m.Profile != "kept-bun-v1" {
		return fmt.Errorf("only the Bun kept profile takes require_files")
	}
	if (m.PullRequest != nil || len(m.Suites) != 0 || len(m.InputExceptions) != 0) && m.Profile != "runs-recorded-v1" {
		return fmt.Errorf("only the runs profile takes pull_request, suites and input_exceptions")
	}
	switch m.Profile {
	case "kept-go-v9":
		if !commitPattern.MatchString(m.BaseSHA) || m.Race != nil {
			return fmt.Errorf("kept profile needs base_sha and no race options")
		}
		o := m.Options
		o.Base, o.Head = []string{"bound-base"}, []string{"bound-head"}
		if _, err := readerArguments(m.Profile, o); err != nil {
			return err
		}
	case "race-api-976":
		if m.BaseSHA != "" || len(m.Options.Packages) != 0 || m.Race == nil || m.Race.ParallelTest == "" {
			return fmt.Errorf("race profile needs race inputs, no base or package-list options")
		}
		if err := check(m.Race.TestList); err != nil {
			return err
		}
		if err := check(m.Race.PassLog); err != nil {
			return err
		}
	case "same-suite-v1":
		if !commitPattern.MatchString(m.BaseSHA) || m.Race != nil || len(m.Options.Packages) != 0 || len(m.Moves) == 0 {
			return fmt.Errorf("same-suite profile needs base_sha and moves, and no race or package-list options")
		}
		moves := make(map[moveInput]bool, len(m.Moves))
		for _, mv := range m.Moves {
			if mv.Test == "" || strings.ContainsAny(mv.Test, "\r\n") || mv.From == "" || mv.To == "" || mv.From == mv.To || moves[mv] {
				return fmt.Errorf("move %+v needs a test name and two distinct packages, once each", mv)
			}
			for _, pkg := range []string{mv.From, mv.To} {
				if _, err := packageDirectory(pkg); err != nil {
					return err
				}
			}
			moves[mv] = true
		}
	case "runs-recorded-v1":
		if !commitPattern.MatchString(m.BaseSHA) || m.BaseSHA == m.HeadSHA || m.Race != nil || len(m.Options.Packages) != 0 {
			return fmt.Errorf("runs profile needs distinct base_sha and head_sha, and no race or package-list options")
		}
		if c := m.Binding.MeasurementCommit; c != "" && (c == m.HeadSHA || c == m.BaseSHA) {
			return fmt.Errorf("a measurement commit must differ from base_sha and head_sha")
		}
		if pr := m.PullRequest; pr == nil || pr.Number < 1 || !validMember(pr.BaseRef) || strings.ContainsAny(pr.BaseRef, " ~^?*[") {
			return fmt.Errorf("runs profile needs pull_request with a positive number and its base_ref branch")
		}
		suites := make(map[string]bool)
		for _, s := range m.Suites {
			if s.Suite == "" || strings.Contains(s.Suite, " / ") || suites[s.Suite] {
				return fmt.Errorf("suite %q must be named once, as a ci.yaml caller job", s.Suite)
			}
			suites[s.Suite] = true
		}
		if len(suites) == 0 {
			return fmt.Errorf("runs profile needs the declared suites")
		}
		for _, e := range m.InputExceptions {
			if len(e.Reports) == 0 || len(e.Keys) == 0 {
				return fmt.Errorf("an input exception names its reports and input keys")
			}
			for _, k := range e.Keys {
				if k != "as-pull-request-labels" && k != "migration-base" {
					return fmt.Errorf("input %q may not differ between base and head", k)
				}
			}
			for _, name := range e.Reports {
				if !slices.ContainsFunc(m.Reports, func(r reportInput) bool { return r.Name == name }) {
					return fmt.Errorf("input exception names unknown report %q", name)
				}
			}
		}
	case "kept-bun-v1":
		if !commitPattern.MatchString(m.BaseSHA) || m.BaseSHA == m.HeadSHA || m.Race != nil || len(m.Options.Packages) != 0 || len(m.Sources) == 0 || len(m.RequireFiles) == 0 {
			return fmt.Errorf("kept-bun-v1 needs distinct base_sha and head_sha, sources and require_files, and no race or package-list options")
		}
		if c := m.Binding.MeasurementCommit; c != "" && c == m.BaseSHA {
			return fmt.Errorf("a measurement commit must differ from base_sha and head_sha")
		}
		required := make(map[string]bool, len(m.RequireFiles))
		for _, f := range m.RequireFiles {
			if !validMember(f) || required[f] {
				return fmt.Errorf("require_files entry %q must be a distinct repository-relative file", f)
			}
			required[f] = true
		}
		moved := make(map[string]bool, len(m.Moves))
		for _, mv := range m.Moves {
			if mv.Test != "" || !bunIdentity(mv.From) || !bunIdentity(mv.To) || mv.From == mv.To || moved[mv.From] {
				return fmt.Errorf("Bun move %+v needs no test, and a from and a to that differ, each `<file>: <name>`, with each from once", mv)
			}
			moved[mv.From] = true
		}
		artifacts := make(map[[2]string]string)
		for _, s := range m.Sources {
			side := m.bunSide(s.HeadSHA)
			if side == "" || s.Artifact == nil {
				return fmt.Errorf("source %s must be an artifact of head_sha, base_sha or the bound measurement commit", s.Key)
			}
			if err := bunUnread(s); err != nil {
				return err
			}
			if !bunName(s.Artifact.Name) {
				return fmt.Errorf("source %s: artifact name %q must be one path component, %s<its job id> or %s followed by the leg it names, since it names a directory of its side's store", s.Key, s.Artifact.Name, bunWrapperPrefix, bunLegPrefix)
			}
			place := [2]string{side, s.Artifact.Name}
			if first, ok := artifacts[place]; ok {
				return fmt.Errorf("sources %s and %s both put artifact %s in the %s store", first, s.Key, s.Artifact.Name, side)
			}
			artifacts[place] = s.Key
		}
	}
	names := make(map[string]bool)
	for _, r := range m.Reports {
		if r.Name == "" || names[r.Name] || r.Package == "" || r.Configuration == "" || (r.Side != "base" && r.Side != "head") {
			return fmt.Errorf("report %q needs unique name, package, configuration and base/head side", r.Name)
		}
		names[r.Name] = true
		if err := check(r.Data); err != nil {
			return err
		}
		switch {
		case m.Profile == "kept-bun-v1":
			if r.Format != "bun-junit" {
				return fmt.Errorf("report %s: kept-bun-v1 takes only bun-junit reports", r.Name)
			}
		case r.Format != "go-json" && r.Format != "test-log":
			return fmt.Errorf("report %s: format must be go-json or test-log", r.Name)
		}
		if (r.BEP == nil) == (len(r.NativeCommand) == 0) {
			return fmt.Errorf("report %s needs exactly one BEP or native producer binding", r.Name)
		}
		if b := r.BEP; b != nil {
			if b.Result.Label == "" || b.Result.Configuration == "" || b.Result.Run < 1 || b.Result.Shard < 0 || b.Result.Attempt < 1 {
				return fmt.Errorf("report %s needs full BEP result id", r.Name)
			}
			if err := check(b.Stream); err != nil {
				return err
			}
			if r.Format == "bun-junit" {
				s := sources[b.Stream.Source]
				if !bunEvents(b.Stream.Member) || r.Data.Source != b.Stream.Source || !bunLeg(s) || b.Log != (inputRef{}) || b.Executed != nil {
					return fmt.Errorf("report %s: a bun-junit report binds its result in a run's build events of a bazel-bep artifact (bep.json, ordinary/bep.json or fresh/bep.json) and its test.xml in that artifact, with no log or executed binding", r.Name)
				}
				if side := m.bunSide(s.HeadSHA); side != r.Side {
					return fmt.Errorf("report %s: its artifact is of the %s side", r.Name, side)
				}
				if label := bunLabel.FindStringSubmatch(b.Result.Label); label == nil || label[1] != r.Package {
					return fmt.Errorf("report %s: package must be the Bazel package of its target %s", r.Name, b.Result.Label)
				}
				continue
			}
			if err := check(b.Log); err != nil {
				return err
			}
			if b.Executed != nil {
				if err := check(*b.Executed); err != nil {
					return err
				}
			}
			if r.Format == "go-json" && b.Executed == nil {
				return fmt.Errorf("report %s: supplied events need producer executed.jsonl binding", r.Name)
			}
		} else if r.Format != "go-json" {
			return fmt.Errorf("native report %s must be original go-json events", r.Name)
		}
	}
	return nil
}
