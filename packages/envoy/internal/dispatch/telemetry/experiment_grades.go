package telemetry

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"time"
)

// ExperimentGradeFactsRead is the store's scoped grade read, the one object Dispatch reads an
// experiment's CI grades from: a parameterized read of one project's experiment ID over a period.
// The store binds the ID to the experiment's launch, resolves its registered sources, lists their
// graded runs by exact push time, and authorizes each against the caller.
const ExperimentGradeFactsRead = "events.experiment_grade_facts_scoped"

const experimentGradeFactsStatement = "SELECT kind, project, measure, experiment_id, run_key, state, reason,\n" +
	"covered_from, covered_until, listed_at, repository_id, repo, branch, `commit`, release_slug, release_commit, run_id,\n" +
	"run_attempt, pushed_at, graded_at, loaded_at, decision_url, grade_failed, checked, totals, evidence\nFROM " +
	ExperimentGradeFactsRead +
	"(project = {project:String}, experiment_id = {experiment_id:String}, since = {since:Int64}, until = {until:Int64})"

// ExperimentGradeFact is one row of events.experiment_grade_facts_scoped. Every row names the
// Project, the ExperimentID asked for, the launch's RunKey the store resolved, the Measure, and a
// State with its safe Reason. Kind coverage is a measure's listing: the period of push times it
// covers (CoveredFrom to CoveredUntil, half-open) and when it was made (ListedAt). Kind grade is
// one graded run of a source: its repository (RepositoryID and Repo, for display and audit), the
// Branch and Commit pushed, the release, the workflow run (RunID and RunAttempt), its times, the
// DecisionURL, whether the grade failed (GradeFailed), and the grader's Checked and Totals counts
// and Evidence statuses by key, as the store gives them (nil where the state supplies none).
type ExperimentGradeFact struct {
	Kind, Project, ExperimentID         string
	Measure, RunKey, State, Reason      *string
	CoveredFrom, CoveredUntil, ListedAt *time.Time
	RepositoryID                        *uint64
	Repo, Branch, Commit                *string
	ReleaseSlug, ReleaseCommit          *string
	RunID                               *string
	RunAttempt                          *uint64
	PushedAt, GradedAt, LoadedAt        *time.Time
	DecisionURL                         *string
	GradeFailed                         *bool
	Checked, Totals                     map[string]*float64
	Evidence                            map[string]string
}

// ExperimentGradeFacts reads events.experiment_grade_facts_scoped for the experiment ID
// experimentID of project over [since, until), and answers its rows as the store gives them, each
// measure's coverage rows included. The project is the caller's authorized project key, checked by
// the caller, and the ID is the label's, unchanged; the store resolves the launch and authorizes it
// again. An error the store answers, such as a read that does not exist (code 46 or 60) or a
// refused grant (code 497), is returned as it is.
func (r *Reader) ExperimentGradeFacts(ctx context.Context, project, experimentID string, since, until time.Time) ([]ExperimentGradeFact, error) {
	params := map[string]string{
		"project": paramString(project), "experiment_id": paramString(experimentID),
		"since": strconv.FormatInt(since.UnixMilli(), 10), "until": strconv.FormatInt(until.UnixMilli(), 10),
	}
	type row struct {
		Kind          string        `json:"kind"`
		Project       string        `json:"project"`
		Measure       storedText    `json:"measure"`
		ExperimentID  string        `json:"experiment_id"`
		RunKey        storedText    `json:"run_key"`
		State         *string       `json:"state"`
		Reason        *string       `json:"reason"`
		CoveredFrom   storedInstant `json:"covered_from"`
		CoveredUntil  storedInstant `json:"covered_until"`
		ListedAt      storedInstant `json:"listed_at"`
		RepositoryID  *uint64       `json:"repository_id"`
		Repo          *string       `json:"repo"`
		Branch        *string       `json:"branch"`
		Commit        *string       `json:"commit"`
		ReleaseSlug   *string       `json:"release_slug"`
		ReleaseCommit *string       `json:"release_commit"`
		RunID         storedText    `json:"run_id"`
		RunAttempt    *uint64       `json:"run_attempt"`
		PushedAt      storedInstant `json:"pushed_at"`
		GradedAt      storedInstant `json:"graded_at"`
		LoadedAt      storedInstant `json:"loaded_at"`
		DecisionURL   *string       `json:"decision_url"`
		GradeFailed   storedFlag    `json:"grade_failed"`
		Checked       storedCounts  `json:"checked"`
		Totals        storedCounts  `json:"totals"`
		Evidence      storedLabels  `json:"evidence"`
	}
	rows, err := queryWith[row](ctx, r, ExperimentGradeFactsRead, experimentGradeFactsStatement, params)
	if err != nil {
		return nil, err
	}
	facts := make([]ExperimentGradeFact, len(rows))
	for i, row := range rows {
		facts[i] = ExperimentGradeFact{
			Kind: row.Kind, Project: row.Project, ExperimentID: row.ExperimentID, Measure: row.Measure.text,
			RunKey: row.RunKey.text, State: row.State, Reason: row.Reason, CoveredFrom: row.CoveredFrom.at,
			CoveredUntil: row.CoveredUntil.at, ListedAt: row.ListedAt.at, RepositoryID: row.RepositoryID, Repo: row.Repo,
			Branch: row.Branch, Commit: row.Commit, ReleaseSlug: row.ReleaseSlug, ReleaseCommit: row.ReleaseCommit,
			RunID: row.RunID.text, RunAttempt: row.RunAttempt, PushedAt: row.PushedAt.at, GradedAt: row.GradedAt.at,
			LoadedAt: row.LoadedAt.at, DecisionURL: row.DecisionURL, GradeFailed: row.GradeFailed.flag,
			Checked: row.Checked.counts, Totals: row.Totals.counts, Evidence: row.Evidence.labels,
		}
	}
	return facts, nil
}

// storedFlag decodes a column the store may give as a Bool or as 0 or 1; NULL is nil.
type storedFlag struct{ flag *bool }

func (s *storedFlag) UnmarshalJSON(data []byte) error {
	if string(data) == "null" {
		s.flag = nil
		return nil
	}
	var flag bool
	if err := json.Unmarshal(data, &flag); err == nil {
		s.flag = &flag
		return nil
	}
	var number int
	if err := json.Unmarshal(data, &number); err != nil || number < 0 || number > 1 {
		return fmt.Errorf("a Bool, 0 or 1, not %s", data)
	}
	s.flag = new(number == 1)
	return nil
}

// storedCounts decodes counts by key, which the store may give as a map, a named tuple or a JSON
// text of one, each count a number, a quoted number or NULL; NULL as a whole is nil.
type storedCounts struct{ counts map[string]*float64 }

func (s *storedCounts) UnmarshalJSON(data []byte) error {
	object, err := storedObject(data)
	if err != nil || object == nil {
		s.counts = nil
		return err
	}
	s.counts = make(map[string]*float64, len(object))
	for key, raw := range object {
		var count json.Number
		if string(raw) == "null" {
			s.counts[key] = nil
			continue
		}
		if err := json.Unmarshal(raw, &count); err != nil {
			var text string
			if json.Unmarshal(raw, &text) != nil {
				return fmt.Errorf("count %s: %w", key, err)
			}
			count = json.Number(text)
		}
		value, err := count.Float64()
		if err != nil {
			return fmt.Errorf("count %s: %w", key, err)
		}
		s.counts[key] = &value
	}
	return nil
}

// storedLabels decodes statuses by key, which the store may give as a map, a named tuple or a
// JSON text of one; NULL as a whole is nil, and a NULL status is left out.
type storedLabels struct{ labels map[string]string }

func (s *storedLabels) UnmarshalJSON(data []byte) error {
	object, err := storedObject(data)
	if err != nil || object == nil {
		s.labels = nil
		return err
	}
	s.labels = make(map[string]string, len(object))
	for key, raw := range object {
		var label *string
		if err := json.Unmarshal(raw, &label); err != nil {
			return fmt.Errorf("status %s: %w", key, err)
		}
		if label != nil {
			s.labels[key] = *label
		}
	}
	return nil
}

func storedObject(data []byte) (map[string]json.RawMessage, error) {
	if string(data) == "null" {
		return nil, nil
	}
	var text string
	if json.Unmarshal(data, &text) == nil {
		data = []byte(text)
	}
	var object map[string]json.RawMessage
	if err := json.Unmarshal(data, &object); err != nil {
		return nil, fmt.Errorf("an object: %w", err)
	}
	return object, nil
}
