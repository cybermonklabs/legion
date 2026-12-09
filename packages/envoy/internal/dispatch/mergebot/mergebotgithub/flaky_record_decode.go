package mergebotgithub

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"
)

// MainRecord is the public retry record. Only this file knows its JSON schema.
// DecodeMainRecord reads a publication's cutoff even if its version or completeness
// cannot authorize a retry. SelectMainRecord validates the selected publication.
type MainRecord struct {
	Version        int           `json:"version"`
	Repository     string        `json:"repository"`
	ReadFrom       time.Time     `json:"read_from"`
	ReadThrough    time.Time     `json:"read_through"`
	Complete       bool          `json:"complete"`
	ConfirmedFlaky []FlakyTarget `json:"confirmed_flaky"`
	FailingOnMain  []MainFailure `json:"failing_on_main"`
}

type RecordWitness struct {
	Run     int64 `json:"run"`
	Attempt int   `json:"attempt"`
}
type RecordConfirmation struct {
	At      time.Time `json:"at"`
	Run     int64     `json:"run"`
	Attempt int       `json:"attempt"`
}
type FlakyTarget struct {
	Target       string             `json:"target"`
	InputKey     string             `json:"input_key"`
	MainCommit   string             `json:"main_commit"`
	ExcludedRuns []int64            `json:"excluded_runs"`
	Confirmation RecordConfirmation `json:"confirmation"`
	Failed       RecordWitness      `json:"failed"`
	Passed       RecordWitness      `json:"passed"`
}
type MainFailure struct {
	Target   string `json:"target"`
	InputKey string `json:"input_key"`
	SinceRun int64  `json:"since_run"`
}

// DecodeMainRecord decodes one main-record.json, including a readable but
// unsupported or incomplete publication so it can supersede an older cutoff.
func DecodeMainRecord(data []byte) (MainRecord, error) {
	var r MainRecord
	if err := json.Unmarshal(data, &r); err != nil {
		return r, fmt.Errorf("decode main record: %w", err)
	}
	if r.ReadThrough.IsZero() {
		return r, errors.New("main record has no read_through")
	}
	return r, nil
}

func (r MainRecord) validate(repo string) error {
	if r.Version != 1 {
		return fmt.Errorf("unsupported main record version %d", r.Version)
	}
	if !r.Complete {
		return errors.New("main record is incomplete")
	}
	if r.Repository != repo {
		return errors.New("main record is for another repository")
	}
	if r.ReadFrom.IsZero() || !r.ReadFrom.Before(r.ReadThrough) {
		return errors.New("main record has no valid source interval")
	}
	if r.ConfirmedFlaky == nil || r.FailingOnMain == nil {
		return errors.New("main record is missing target lists")
	}
	for _, row := range r.ConfirmedFlaky {
		if row.Target == "" || !lowerHex(row.InputKey, 64) || !lowerHex(row.MainCommit, 40) || row.Confirmation.At.IsZero() || row.Confirmation.Run <= 0 || row.Confirmation.Attempt < 1 || row.Failed.Run <= 0 || row.Failed.Attempt < 1 || row.Passed.Run <= 0 || row.Passed.Attempt < 1 || len(row.ExcludedRuns) == 0 {
			return errors.New("main record has an incomplete flaky target")
		}
		if !slices.Contains(row.ExcludedRuns, row.Failed.Run) || !slices.Contains(row.ExcludedRuns, row.Passed.Run) {
			return errors.New("main record omits witness runs from exclusions")
		}
		for _, run := range row.ExcludedRuns {
			if run <= 0 {
				return errors.New("main record has an invalid excluded run")
			}
		}
	}
	for _, row := range r.FailingOnMain {
		if row.Target == "" || !lowerHex(row.InputKey, 64) || row.SinceRun <= 0 {
			return errors.New("main record has an incomplete main failure")
		}
	}
	return nil
}
func lowerHex(value string, size int) bool {
	if len(value) != size {
		return false
	}
	for i := range len(value) {
		c := value[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// Confirmed admits only a whole target at its exact input key, established by the
// original failure's start. Case-level confirmations never authorize a target.
func (r MainRecord) Confirmed(repo, target, key string, failureRun int64, failedAt time.Time) (bool, error) {
	if failureRun <= 0 || failedAt.IsZero() || !lowerHex(key, 64) {
		return false, errors.New("retry has no original run, start or complete key")
	}
	if err := r.validate(repo); err != nil {
		return false, err
	}
	found := false
	for _, row := range r.ConfirmedFlaky {
		if row.Target != target || row.InputKey != key {
			continue
		}
		if row.Confirmation.At.After(failedAt) {
			return false, nil
		}
		if slices.Contains(row.ExcludedRuns, failureRun) {
			return false, nil
		}
		found = true
	}
	return found, nil
}
