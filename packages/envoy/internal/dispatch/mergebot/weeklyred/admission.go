package weeklyred

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"time"
)

// State is the controller's view after ingesting immutable receipts. A scanner failure never removes a red.
type State struct {
	Version       int64
	Latest        time.Time
	IncompleteAt  time.Time
	Checked       time.Time
	Problem       string
	Seen          map[string]time.Time
	Reds          map[Key]Red `json:"-"`
	Pending       *Submission
	Queued        []Record
	QueuedProblem *string
}

// Apply adds an unseen receipt to the set. A pass or partial run carries no authority to clear a red.
func (s *State) Apply(record Record) {
	if _, seen := s.Seen[record.ID]; seen {
		return
	}
	if s.Seen == nil {
		s.Seen = make(map[string]time.Time)
	}
	if s.Reds == nil {
		s.Reds = make(map[Key]Red)
	}
	for _, key := range record.Reds {
		known, found := s.Reds[key]
		if found && s.Seen[known.RunID].After(record.Created) {
			continue
		}
		s.Reds[key] = Red{Key: key, RunID: record.ID}
	}
	s.Seen[record.ID] = record.Created
	if record.Complete && record.Created.After(s.Latest) {
		s.Latest = record.Created
	}
	if !record.Complete && record.Created.After(s.IncompleteAt) {
		s.IncompleteAt = record.Created
	}
	s.Version++
}

// Clear validates the entire conditional update before clearing any named entries.
func (s *State) Clear(version int64, fixes []Red) bool {
	if s.Version != version || len(fixes) == 0 {
		return false
	}
	for _, red := range fixes {
		if current, exists := s.Reds[red.Key]; !exists || current != red {
			return false
		}
	}
	for _, red := range fixes {
		delete(s.Reds, red.Key)
	}
	s.Version++
	return true
}

type stateFields State

type storedState struct {
	stateFields
	Reds []Red
}

func (s State) MarshalJSON() ([]byte, error) {
	stored := storedState{stateFields: stateFields(s), Reds: make([]Red, 0, len(s.Reds))}
	for _, red := range s.Reds {
		stored.Reds = append(stored.Reds, red)
	}
	return json.Marshal(stored)
}

func (s *State) UnmarshalJSON(data []byte) error {
	var stored storedState
	if err := json.Unmarshal(data, &stored); err != nil {
		return err
	}
	if stored.Reds == nil {
		return errors.New("weekly state does not contain a red list")
	}
	decoded := State(stored.stateFields)
	decoded.Reds = make(map[Key]Red, len(stored.Reds))
	for _, red := range stored.Reds {
		if _, seen := decoded.Seen[red.RunID]; !seen {
			return errors.New("weekly state contains a red without a receipt")
		}
		if _, duplicate := decoded.Reds[red.Key]; duplicate {
			return errors.New("weekly state repeats a red")
		}
		decoded.Reds[red.Key] = red
	}
	*s = decoded
	return nil
}

// Candidate identifies the proposed merge by repository, exact base commit, and resulting tree.
type Candidate struct{ Repo, Base, Tree string }

// Execution comes from the trusted runner's case report. For a target without case output,
// Executed means that the target ran. It is false for an absent or skipped case.
type Execution struct {
	Uncached bool   `json:"uncached"`
	Executed bool   `json:"executed"`
	Status   string `json:"status"`
	TestXML  string `json:"test_xml"`
}

// Fix maps one unresolved case to the runner-observed case on the candidate. Base and Tree
// enumerate every attempt at the original and replacement case, respectively.
type Fix struct {
	Red  Red         `json:"red"`
	At   Key         `json:"at"`
	Base []Execution `json:"base_attempts"`
	Tree []Execution `json:"tree_attempts"`
}

type Proof struct {
	Candidate
	Version  int64 `json:"set_version"`
	Complete bool  `json:"complete"`
	Fixes    []Fix `json:"fixes"`
}

func ReadProof(r io.Reader) (Proof, error) {
	var proof Proof
	err := decode(r, &proof)
	return proof, err
}

type Permit struct {
	Candidate
	Version int64
	Fixes   []Red
}

// Submission survives the lease while GitHub holds a request or its answer is unknown.
type Submission struct {
	Permit    Permit
	Staging   string
	Stack     bool
	MergeID   int64
	Heads     []string
	StatusID  string
	Posting   string
	PostingAt time.Time
	Revoked   int
	External  *ExternalWrite
}

// ExternalWrite identifies the TRAIN squash while GitHub might still apply it.
type ExternalWrite struct {
	Number       int
	Head, Branch string
	Sent         bool
	SentUntil    time.Time
}

type ReadFix func(context.Context, Candidate, int64) (Proof, error)

func (s State) Current(now time.Time, maxAge time.Duration) error {
	switch {
	case s.Problem != "":
		return errors.New(s.Problem)
	case s.Version < 1 || s.Latest.IsZero():
		return errors.New("no weekly receipt has been recorded")
	case !s.IncompleteAt.IsZero() && !s.IncompleteAt.Before(s.Latest):
		return errors.New("the newest weekly receipt is incomplete")
	case s.Latest.After(now):
		return errors.New("weekly receipt is dated in the future")
	case maxAge <= 0 || !now.Before(s.Latest.Add(maxAge)):
		return errors.New("weekly receipt is overdue")
	default:
		return nil
	}
}

func Admit(ctx context.Context, state State, candidate Candidate, now time.Time, maxAge time.Duration, readFix ReadFix) (Permit, error) {
	if err := state.Current(now, maxAge); err != nil {
		return Permit{}, err
	}
	permit := Permit{Candidate: candidate, Version: state.Version}
	if len(state.Reds) == 0 {
		return permit, nil
	}
	if readFix == nil {
		return Permit{}, errors.New("unresolved weekly failures need verified fix evidence")
	}
	proof, err := readFix(ctx, candidate, state.Version)
	if err != nil {
		return Permit{}, fmt.Errorf("cannot read verified fix evidence: %w", err)
	}
	if proof.Candidate != candidate || candidate.Tree == "" || proof.Version != state.Version || !proof.Complete || len(proof.Fixes) == 0 {
		return Permit{}, errors.New("fix evidence does not bind to this base, tree and unresolved set")
	}
	named := make(map[Key]bool, len(proof.Fixes))
	for _, fix := range proof.Fixes {
		red, exists := state.Reds[fix.Red.Key]
		if !exists || red != fix.Red || named[red.Key] || !fix.verified() {
			return Permit{}, fmt.Errorf("missing executed fix evidence for %s", fix.Red.Key.Target)
		}
		named[red.Key] = true
		permit.Fixes = append(permit.Fixes, red)
	}
	return permit, nil
}

func (f Fix) verified() bool {
	key := f.Red.Key
	if !validLabel(f.At.Target) || key.Configuration != f.At.Configuration || key.Shard != f.At.Shard ||
		key.Classname != f.At.Classname || key.Name != f.At.Name || len(f.Tree) == 0 {
		return false
	}
	reproduced := false
	for _, run := range f.Base {
		failed := run.Status == "FAILED" || run.Status == "TIMEOUT"
		if !run.matches(key) || (!failed && run.Status != "PASSED") {
			return false
		}
		reproduced = reproduced || failed
	}
	for _, run := range f.Tree {
		if !run.matches(f.At) || run.Status != "PASSED" {
			return false
		}
	}
	return reproduced
}

type caseResult struct {
	Classname string     `xml:"classname,attr"`
	Name      string     `xml:"name,attr"`
	Failures  []struct{} `xml:"failure"`
	Errors    []struct{} `xml:"error"`
	Skipped   []struct{} `xml:"skipped"`
}

type suiteResult struct {
	XMLName xml.Name
	Suites  []suiteResult `xml:"testsuite"`
	Cases   []caseResult  `xml:"testcase"`
}

func (e Execution) matches(key Key) bool {
	if !e.Uncached || !e.Executed {
		return false
	}
	if key.Name == "" {
		return true
	}
	var suite suiteResult
	if err := xml.Unmarshal([]byte(e.TestXML), &suite); err != nil ||
		(suite.XMLName.Local != "testsuite" && suite.XMLName.Local != "testsuites") {
		return false
	}
	var matching []caseResult
	var collect func(suiteResult)
	collect = func(s suiteResult) {
		for _, child := range s.Suites {
			collect(child)
		}
		for _, c := range s.Cases {
			if c.Classname == key.Classname && c.Name == key.Name {
				matching = append(matching, c)
			}
		}
	}
	collect(suite)
	if len(matching) == 0 {
		return false
	}
	failed := false
	for _, c := range matching {
		if len(c.Skipped) != 0 {
			return false
		}
		failed = failed || len(c.Failures) != 0 || len(c.Errors) != 0
	}
	return e.Status == "PASSED" && !failed || (e.Status == "FAILED" || e.Status == "TIMEOUT") && failed
}
