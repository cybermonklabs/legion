package telemetry

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"time"
)

// ExperimentMergeFactsRead is the store's scoped merge facts read, the one object Dispatch reads
// an experiment's merges from: a parameterized read of one project's experiment ID over a period.
// The store binds the ID to the experiment's launch, resolves the launch's registered sources and
// their windows, and authorizes each against the caller.
const ExperimentMergeFactsRead = "events.experiment_merge_facts_scoped"

const experimentMergeFactsStatement = "SELECT kind, project, measure, experiment_id, run_key, registration_version,\n" +
	"repository_id, repo, version, run_at, covered_from, covered_until, extended_at, state, reason, sha, first_parent, pr,\n" +
	"pr_state, merged_at, committed_at, evidence, files\nFROM " + ExperimentMergeFactsRead +
	"(project = {project:String}, experiment_id = {experiment_id:String}, since = {since:Int64}, until = {until:Int64})"

// ExperimentMergeFile is one changed Lean or Rocq file of a merge or a commit as the merge facts
// give it: its old and new path (nil for a side that does not exist), its status, its placeholder
// counts before and after (nil where the file does not exist on that side or could not be
// counted), whether the facts read and counted it with certainty, and its Declarations on each
// side. HasDeclarations is whether the facts give the declarations at all: a file they give none
// for has no declaration evidence, while an empty list is a file with no declaration. Reason is
// the code the facts give for a file they did not count with certainty, such as rocq_not_read,
// and empty for one they did; it only explains, and no kind is read from it.
type ExperimentMergeFile struct {
	OldPath, NewPath *string
	Status           string
	Before, After    *uint32
	Complete         bool
	HasDeclarations  bool
	Declarations     []ExperimentMergeDeclaration
	Reason           string
}

// ExperimentMergeDeclaration is one declaration of a changed file on one Side, before or after the
// change: its Kind, such as theorem, def or Lemma, its full Name (nil where it has none), and the
// placeholders it holds, Count.
type ExperimentMergeDeclaration struct {
	Side, Kind string
	Name       *string
	Count      uint32
}

// UnmarshalJSON reads the file as a tuple, which ClickHouse writes as an array where the read's
// body names no element and as an object where it names them. An empty path is a side that does
// not exist. The declarations are the seventh element or the member declarations; a tuple of six
// elements, an object with no such member, and a null give no declarations. The reason is the
// eighth element or the member reason; a tuple of six or seven elements and an object with no
// such member give none.
func (f *ExperimentMergeFile) UnmarshalJSON(data []byte) error {
	var oldPath, newPath, reason string
	var complete uint8
	var declarations json.RawMessage
	if isJSONArray(data) {
		var elements []json.RawMessage
		if err := json.Unmarshal(data, &elements); err != nil {
			return err
		}
		into := []any{&oldPath, &newPath, &f.Status, &f.Before, &f.After, &complete}
		switch len(elements) {
		case len(into) + 1:
			into = append(into, &declarations)
		case len(into) + 2:
			into = append(into, &declarations, &reason)
		}
		if err := unmarshalTuple(data, into...); err != nil {
			return err
		}
	} else {
		var named struct {
			OldPath      string          `json:"old_path"`
			NewPath      string          `json:"new_path"`
			Status       string          `json:"status"`
			Before       *uint32         `json:"before_count"`
			After        *uint32         `json:"after_count"`
			Complete     uint8           `json:"complete"`
			Declarations json.RawMessage `json:"declarations"`
			Reason       string          `json:"reason"`
		}
		if err := json.Unmarshal(data, &named); err != nil {
			return err
		}
		oldPath, newPath, f.Status, f.Before, f.After, complete = named.OldPath, named.NewPath, named.Status, named.Before, named.After, named.Complete
		declarations, reason = named.Declarations, named.Reason
	}
	f.OldPath, f.NewPath, f.Complete, f.Reason = nonEmpty(oldPath), nonEmpty(newPath), complete == 1, reason
	f.HasDeclarations, f.Declarations = false, nil
	if len(declarations) > 0 && string(declarations) != "null" {
		f.Declarations = []ExperimentMergeDeclaration{}
		if err := json.Unmarshal(declarations, &f.Declarations); err != nil {
			return err
		}
		f.HasDeclarations = true
	}
	return nil
}

// UnmarshalJSON reads the declaration as a tuple, an array where the read's body names no element
// and an object where it names them.
func (d *ExperimentMergeDeclaration) UnmarshalJSON(data []byte) error {
	if isJSONArray(data) {
		return unmarshalTuple(data, &d.Side, &d.Kind, &d.Name, &d.Count)
	}
	var named struct {
		Side  string  `json:"side"`
		Kind  string  `json:"kind"`
		Name  *string `json:"name"`
		Count uint32  `json:"count"`
	}
	if err := json.Unmarshal(data, &named); err != nil {
		return err
	}
	d.Side, d.Kind, d.Name, d.Count = named.Side, named.Kind, named.Name, named.Count
	return nil
}

func nonEmpty(text string) *string {
	if text == "" {
		return nil
	}
	return &text
}

// ExperimentMergeFact is one row of events.experiment_merge_facts_scoped. Every row names the
// Project, the ExperimentID asked for, the launch's RunKey the store resolved, and its segment: the
// Measure, the RegistrationVersion, and the repository (RepositoryID and Repo, for display and
// audit), with the segment's publication Version and RunAt. Kind coverage is the segment's one row:
// the covered period of GitHub merge times (CoveredFrom to CoveredUntil, half-open), and its State
// and Reason. Kind merge is a merge commit with its pull request and merge time, and kind commit is
// a commit pushed outside a known pull request, with its PRState and commit time; both give their
// Evidence (declarations_complete, declarations_incomplete, or no_lean_or_rocq_file for a complete
// diff that changes no Lean or Rocq file) and their changed Lean and Rocq files.
type ExperimentMergeFact struct {
	Kind, Project, ExperimentID           string
	Measure, RunKey, RegistrationVersion  *string
	RepositoryID                          *uint64
	Repo, Version                         string
	RunAt                                 time.Time
	CoveredFrom, CoveredUntil, ExtendedAt *time.Time
	State, Reason                         *string
	SHA, FirstParent                      *string
	PR                                    *uint64
	PRState                               *string
	MergedAt, CommittedAt                 *time.Time
	Evidence                              *string
	Files                                 []ExperimentMergeFile
}

// ExperimentMergeFacts reads events.experiment_merge_facts_scoped for the experiment ID
// experimentID of project over [since, until), and answers its rows as the store gives them, each
// segment's coverage row included. The project is the caller's authorized project key, checked by
// the caller, and the ID is the label's, unchanged; the store resolves the launch and authorizes it
// again. An error the store answers, such as a read that does not exist (code 46 or 60) or a
// refused grant (code 497), is returned as it is.
func (r *Reader) ExperimentMergeFacts(ctx context.Context, project, experimentID string, since, until time.Time) ([]ExperimentMergeFact, error) {
	params := map[string]string{
		"project": paramString(project), "experiment_id": paramString(experimentID),
		"since": strconv.FormatInt(since.UnixMilli(), 10), "until": strconv.FormatInt(until.UnixMilli(), 10),
	}
	type row struct {
		Kind                string                `json:"kind"`
		Project             string                `json:"project"`
		Measure             storedText            `json:"measure"`
		ExperimentID        string                `json:"experiment_id"`
		RunKey              storedText            `json:"run_key"`
		RegistrationVersion storedText            `json:"registration_version"`
		RepositoryID        *uint64               `json:"repository_id"`
		Repo                string                `json:"repo"`
		Version             string                `json:"version"`
		RunAt               storedTime            `json:"run_at"`
		CoveredFrom         storedInstant         `json:"covered_from"`
		CoveredUntil        storedInstant         `json:"covered_until"`
		ExtendedAt          storedInstant         `json:"extended_at"`
		State               *string               `json:"state"`
		Reason              *string               `json:"reason"`
		SHA                 *string               `json:"sha"`
		FirstParent         *string               `json:"first_parent"`
		PR                  *uint64               `json:"pr"`
		PRState             *string               `json:"pr_state"`
		MergedAt            storedTime            `json:"merged_at"`
		CommittedAt         storedTime            `json:"committed_at"`
		Evidence            *string               `json:"evidence"`
		Files               []ExperimentMergeFile `json:"files"`
	}
	rows, err := queryWith[row](ctx, r, ExperimentMergeFactsRead, experimentMergeFactsStatement, params)
	if err != nil {
		return nil, err
	}
	facts := make([]ExperimentMergeFact, len(rows))
	for i, row := range rows {
		fact := ExperimentMergeFact{
			Kind: row.Kind, Project: row.Project, ExperimentID: row.ExperimentID, Measure: row.Measure.text, RunKey: row.RunKey.text,
			RegistrationVersion: row.RegistrationVersion.text, Repo: row.Repo, Version: row.Version, RunAt: row.RunAt.value(),
			State: row.State, Reason: row.Reason,
			SHA: row.SHA, FirstParent: row.FirstParent, PRState: row.PRState, MergedAt: row.MergedAt.at,
			CommittedAt: row.CommittedAt.at, Evidence: row.Evidence, Files: row.Files,
		}
		fact.RepositoryID, fact.PR = row.RepositoryID, row.PR
		fact.CoveredFrom, fact.CoveredUntil, fact.ExtendedAt = row.CoveredFrom.at, row.CoveredUntil.at, row.ExtendedAt.at
		facts[i] = fact
	}
	return facts, nil
}

// storedInstant decodes a time the merge facts give either as Unix milliseconds or as a
// DateTime64(3, 'UTC') column, NULL as nil.
type storedInstant struct{ at *time.Time }

func (s *storedInstant) UnmarshalJSON(data []byte) error {
	var ms int64
	if string(data) == "null" {
		s.at = nil
		return nil
	}
	if err := json.Unmarshal(data, &ms); err == nil {
		s.at = new(time.UnixMilli(ms).UTC())
		return nil
	}
	var text storedTime
	if err := json.Unmarshal(data, &text); err != nil {
		return err
	}
	s.at = text.at
	return nil
}

// storedText decodes a column the store may give as text or as a number, such as a registration
// version, as its text; NULL is nil.
type storedText struct{ text *string }

func (s *storedText) UnmarshalJSON(data []byte) error {
	if string(data) == "null" {
		s.text = nil
		return nil
	}
	var text string
	if err := json.Unmarshal(data, &text); err == nil {
		s.text = &text
		return nil
	}
	var number json.Number
	if err := json.Unmarshal(data, &number); err != nil {
		return fmt.Errorf("a text or a number: %w", err)
	}
	s.text = new(number.String())
	return nil
}
