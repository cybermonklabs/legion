package runner

import (
	"fmt"
	"path/filepath"
	"time"

	"github.com/sjawhar/legion/tools/models/internal/verdict"
)

type outcomeStatus string

const (
	outcomePass      outcomeStatus = "pass"
	outcomeFail      outcomeStatus = "fail"
	outcomeNoResult  outcomeStatus = "noresult"
	outcomeNotRun    outcomeStatus = "notrun"
	outcomeContinues outcomeStatus = "continues"
)

// rowOutcome is outcome.json, the result of one Runner.Run invocation for the row in row.json.
// Its fields and status meanings are documented in tests/models/README.md, "Continuation".
// ExitCode is the command's exit code, not a checker's, and Rows retain report order and verdicts.
type rowOutcome struct {
	rowRecord
	Status   outcomeStatus
	ExitCode int
	Rows     []outcomeRow
	Written  time.Time
}

type outcomeRow struct {
	Status string
	Line   string
}

// outcomeStatus keeps the report's failure and exit semantics. It distinguishes a NORESULT that
// only waits for the row's next Job from an unrelated missing result; neither is a pass.
func (s *session) outcomeStatus(code int, runErr error) outcomeStatus {
	pending, missing, notrun := false, false, false
	for _, row := range s.results.Rows {
		switch row.Verdict.Status {
		case verdict.Fail:
			return outcomeFail
		case verdict.NoResult:
			if _, continues := s.leftToNextJob(row.Verdict); continues {
				pending = true
			} else {
				missing = true
			}
		case verdict.NotRun:
			notrun = true
		}
	}
	if runErr != nil || s.results.Interrupted || len(s.results.Rows) == 0 || missing {
		return outcomeNoResult
	}
	// ExitCode already decides the report's NOTRUN and success cases. Continuation changes
	// neither: its NORESULT rows still make the command exit 1.
	switch code {
	case 0:
		return outcomePass
	case 3:
		return outcomeNotRun
	default:
		if pending && !notrun {
			return outcomeContinues
		}
		return outcomeNoResult
	}
}

func (s *session) writeOutcome(code int, runErr error) error {
	ck := s.options.Checkpoints
	outcome := rowOutcome{
		rowRecord: rowRecord{ck.Model, ck.Depth, ck.Row, ck.Commit},
		Status:    s.outcomeStatus(code, runErr),
		ExitCode:  code,
		Rows:      make([]outcomeRow, 0, len(s.results.Rows)),
		Written:   time.Now().UTC(),
	}
	for _, row := range s.results.Rows {
		outcome.Rows = append(outcome.Rows, outcomeRow{Status: row.Verdict.Status, Line: row.Line()})
	}
	path := filepath.Join(ck.Dir, "outcome.json")
	if err := writeJSON(path, outcome); err != nil {
		return fmt.Errorf("write row outcome %s: %w", path, err)
	}
	return nil
}
