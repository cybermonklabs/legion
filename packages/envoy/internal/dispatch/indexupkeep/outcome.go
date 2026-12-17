package indexupkeep

import (
	"context"
	"errors"
	"strings"

	"github.com/jackc/pgx/v5/pgconn"
)

// Outcome is how a maintenance statement ended.
type Outcome string

const (
	OutcomeCompleted           Outcome = "completed"
	OutcomeCompletedFound      Outcome = "completed_found"
	OutcomeCancelled           Outcome = "cancelled"
	OutcomeTerminated          Outcome = "terminated"
	OutcomeRestart             Outcome = "restart"
	OutcomeFailure             Outcome = "failure"
	OutcomeUnfinished          Outcome = "unfinished"
	OutcomeUnknown             Outcome = "unknown"
	OutcomeSharedMemoryRefused Outcome = "shared_memory_refused"
	OutcomeRunning             Outcome = "running"
)

// Evidence is what the server can read of a statement's end: the process that sent it reads its
// response; otherwise a later pass reads the catalog and the record.
type Evidence struct {
	Statement            Statement
	KeyHeld              bool  // a backend holds UPKP now
	Responded            bool  // this process read the statement's response
	Err                  error // the response's error, or a lost connection
	Parallel             bool  // the rebuild ran with workers > 0
	InstanceStartChanged bool
	OIDChanged           bool // rebuild: the index's OID differs from its record
	OwnVacuumCounted     bool // cycle cleanup: vacuum_count's advance since the start exceeds the advance of index_upkeep_freeze_vacuums.vacuums
	StatementTimeout     bool // the response is SQLSTATE 57014 for statement_timeout
}

// Classify decides a statement's end by the Design's table "How a rebuild or a cleanup vacuum
// ends", the first matching row deciding, with its added rows: a backend holding the key is a
// running statement; a response's success is completed; a statement timeout, which only a
// CleanupVacuum call sets, is a failure; another SQLSTATE 57014, a give-way, the near-limit cancel,
// an operator's cancel or the end of the caller's context, is cancelled; class 57P or a lost
// connection is a restart where the instance's start changed and a termination otherwise; 53100
// from a rebuild with workers is shared_memory_refused, the cycle then building serially; any other
// error is a failure. With no response, a changed instance start is a restart; a rebuild whose
// index's OID changed is completed_found; a cycle's cleanup whose own vacuum counted is
// completed_found; otherwise a rebuild is unfinished and a cleanup unknown. A cleanup_vacuum call
// takes the cleanup's rows but the found completion, since it does not outlive its call.
func Classify(e Evidence) Outcome {
	if e.KeyHeld {
		return OutcomeRunning
	}
	if e.Responded {
		var pgErr *pgconn.PgError
		switch {
		case e.Err == nil:
			return OutcomeCompleted
		case errors.As(e.Err, &pgErr):
			switch {
			case e.StatementTimeout || isStatementTimeout(pgErr):
				return OutcomeFailure
			case pgErr.Code == "57014":
				return OutcomeCancelled
			case strings.HasPrefix(pgErr.Code, "57P"):
				return restartOr(e, OutcomeTerminated)
			case pgErr.Code == "53100" && e.Statement == StatementRebuild && e.Parallel:
				return OutcomeSharedMemoryRefused
			}
			return OutcomeFailure
		case errors.Is(e.Err, context.Canceled) || errors.Is(e.Err, context.DeadlineExceeded):
			return OutcomeCancelled
		}
		return restartOr(e, OutcomeTerminated)
	}
	switch {
	case e.InstanceStartChanged:
		return OutcomeRestart
	case e.Statement == StatementRebuild && e.OIDChanged:
		return OutcomeCompletedFound
	case e.Statement == StatementCleanup && e.OwnVacuumCounted:
		return OutcomeCompletedFound
	case e.Statement == StatementRebuild:
		return OutcomeUnfinished
	}
	return OutcomeUnknown
}

// restartOr is a restart where e's instance start changed, and otherwise.
func restartOr(e Evidence, otherwise Outcome) Outcome {
	if e.InstanceStartChanged {
		return OutcomeRestart
	}
	return otherwise
}

// isStatementTimeout reports whether pgErr is PostgreSQL's cancel for statement_timeout rather than
// a cancel signal (pg_cancel_backend), both SQLSTATE 57014, by the message PostgreSQL gives it
// ("canceling statement due to statement timeout"), as pgmigrate's lock watch tells them apart.
func isStatementTimeout(pgErr *pgconn.PgError) bool {
	return pgErr.Code == "57014" && strings.Contains(pgErr.Message, "statement timeout")
}
