package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"path"
	"regexp"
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
	Schema     int             `json:"schema"`
	Repository string          `json:"repository"`
	Profile    string          `json:"profile"`
	BaseSHA    string          `json:"base_sha,omitempty"`
	HeadSHA    string          `json:"head_sha,omitempty"`
	Options    readerOptions   `json:"options"`
	Sources    []sourceInput   `json:"sources"`
	Reports    []reportInput   `json:"reports"`
	Race       *raceInput      `json:"race,omitempty"`
	Reading    *readingInput   `json:"reading,omitempty"`
	Binding    consumerBinding `json:"binding"`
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
	case m.Profile != "kept-go-v9" && m.Profile != "race-api-976":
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
	if len(m.Options.Base) != 0 || len(m.Options.Head) != 0 {
		return fmt.Errorf("manifest options cannot name local report paths; use bound references")
	}
	refs := make(map[inputRef]bool)
	keys := make(map[string]bool)
	physical := make(map[sourcePhysicalID]string)
	for _, s := range m.Sources {
		if s.Key == "" || keys[s.Key] || s.RunID < 1 || s.Attempt < 1 || s.JobID < 1 || s.JobName == "" || !commitPattern.MatchString(s.HeadSHA) {
			return fmt.Errorf("source %q needs unique key, run, attempt, exact head and job id/name", s.Key)
		}
		keys[s.Key] = true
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
	if !commitPattern.MatchString(m.HeadSHA) || len(m.Reports) == 0 {
		return fmt.Errorf("comparison needs exact head_sha and nonempty reports")
	}
	if m.Profile == "kept-go-v9" {
		if !commitPattern.MatchString(m.BaseSHA) || m.Race != nil {
			return fmt.Errorf("kept profile needs base_sha and no race options")
		}
		o := m.Options
		o.Base, o.Head = []string{"bound-base"}, []string{"bound-head"}
		if _, err := readerArguments(m.Profile, o); err != nil {
			return err
		}
	} else {
		if m.BaseSHA != "" || len(m.Options.Packages) != 0 || m.Race == nil || m.Race.ParallelTest == "" {
			return fmt.Errorf("race profile needs race inputs, no base or package-list options")
		}
		if err := check(m.Race.TestList); err != nil {
			return err
		}
		if err := check(m.Race.PassLog); err != nil {
			return err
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
		if r.Format != "go-json" && r.Format != "test-log" {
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
