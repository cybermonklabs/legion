package sqlstate

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5/pgconn"
)

func TestSQLStateIsComparesTheNamedCode(t *testing.T) {
	t.Parallel()
	codes := []string{
		pgerrcode.UniqueViolation, pgerrcode.InvalidTextRepresentation, pgerrcode.UndefinedTable,
		pgerrcode.InsufficientPrivilege, pgerrcode.LockNotAvailable, pgerrcode.ObjectInUse, pgerrcode.QueryCanceled,
	}
	pgErr := &pgconn.PgError{Code: pgerrcode.QueryCanceled}
	type row struct {
		name string
		err  error
		want *pgconn.PgError
		code string
	}
	rows := []row{
		{"wrapped twice", fmt.Errorf("outer: %w", fmt.Errorf("inner: %w", pgErr)), pgErr, pgerrcode.QueryCanceled},
		{"other error", errors.New("statement failed"), nil, ""},
		{"nil error", nil, nil, ""},
		{"typed nil PgError", (*pgconn.PgError)(nil), nil, ""},
	}
	for _, code := range codes {
		e := &pgconn.PgError{Code: code, Message: "original message"}
		rows = append(rows, row{code, e, e, code})
	}
	for _, tt := range rows {
		t.Run(tt.name, func(t *testing.T) {
			s := Read(tt.err)
			if s.PgError() != tt.want {
				t.Fatalf("PgError() = %v, want original error %v", s.PgError(), tt.want)
			}
			for _, code := range codes {
				want := tt.code == code
				if got := s.Is(code); got != want {
					t.Errorf("Is(%s) = %v, want %v", code, got, want)
				}
			}
		})
	}
	if got := Read(&pgconn.PgError{Code: pgerrcode.InsufficientPrivilege, Message: "permission denied"}).PgError(); got == nil || got.Message != "permission denied" {
		t.Errorf("PgError() = %v, want the original permission message", got)
	}
	s := Of(pgerrcode.QueryCanceled)
	if s.PgError() != nil || !s.Is(pgerrcode.QueryCanceled) || !s.Is(pgerrcode.UniqueViolation, pgerrcode.QueryCanceled) || s.Is(pgerrcode.UniqueViolation, pgerrcode.UndefinedTable) || s.Is() {
		t.Error("a code recorded as text should match its own code, alone or in a list, and carry no PgError")
	}
}

func TestSQLStateReadsEachClassAsThePrefixDid(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		class    string
		classify func(State) bool
		listed   func(string) bool
		members  []string
		unlisted string
	}{
		{pgerrcode.CardinalityViolation, State.CardinalityViolation, pgerrcode.IsCardinalityViolation, []string{pgerrcode.CardinalityViolation}, "ZZZ"},
		{pgerrcode.DataException, State.DataException, pgerrcode.IsDataException, []string{pgerrcode.InvalidTextRepresentation}, "P07"},
		{pgerrcode.IntegrityConstraintViolation, State.IntegrityConstraintViolation, pgerrcode.IsIntegrityConstraintViolation, []string{pgerrcode.UniqueViolation}, "ZZZ"},
		{pgerrcode.TransactionRollback, State.TransactionRollback, pgerrcode.IsTransactionRollback, []string{pgerrcode.SerializationFailure, pgerrcode.DeadlockDetected}, "ZZZ"},
		{pgerrcode.ProgramLimitExceeded, State.ProgramLimitExceeded, pgerrcode.IsProgramLimitExceeded, []string{pgerrcode.ProgramLimitExceeded, pgerrcode.StatementTooComplex}, "ZZZ"},
		{pgerrcode.ObjectNotInPrerequisiteState, State.ObjectNotInPrerequisiteState, pgerrcode.IsObjectNotInPrerequisiteState, []string{pgerrcode.LockNotAvailable, pgerrcode.ObjectInUse}, "ZZZ"},
		{pgerrcode.ConnectionException, State.ConnectionException, pgerrcode.IsConnectionException, []string{pgerrcode.ConnectionFailure}, "ZZZ"},
		{pgerrcode.InsufficientResources, State.InsufficientResources, pgerrcode.IsInsufficientResources, []string{pgerrcode.TooManyConnections}, "ZZZ"},
		{pgerrcode.OperatorIntervention, State.OperatorIntervention, pgerrcode.IsOperatorIntervention, []string{pgerrcode.QueryCanceled, pgerrcode.AdminShutdown}, "ZZZ"},
		{pgerrcode.SystemError, State.SystemError, pgerrcode.IsSystemError, []string{pgerrcode.IOError}, "P03"},
		{pgerrcode.SyntaxErrorOrAccessRuleViolation, State.SyntaxErrorOrAccessRuleViolation, pgerrcode.IsSyntaxErrororAccessRuleViolation, []string{pgerrcode.UndefinedColumn, pgerrcode.InsufficientPrivilege}, "ZZZ"},
	} {
		t.Run(tt.class, func(t *testing.T) {
			prefix := tt.class[:2]
			unlisted := prefix + tt.unlisted
			if tt.listed(unlisted) {
				t.Fatalf("pgerrcode lists %s; the prefix fallback needs an unlisted code", unlisted)
			}
			for _, code := range append(tt.members, unlisted, pgerrcode.UndefinedTable, "") {
				if got, want := tt.classify(Of(code)), strings.HasPrefix(code, prefix); got != want {
					t.Errorf("class %s for %q = %v, want %v (the old prefix check)", prefix, code, got, want)
				}
			}
		})
	}
}

func TestTextNamesSQLStateFindsTheCodeAPrintedErrorNames(t *testing.T) {
	t.Parallel()
	two := "first SQLSTATE " + pgerrcode.UniqueViolation + "; second SQLSTATE " + pgerrcode.QueryCanceled
	for _, tt := range []struct {
		name, text string
		codes      []string
		want       bool
	}{
		{"first of two codes", two, []string{pgerrcode.UniqueViolation}, true},
		{"second of two codes", two, []string{pgerrcode.QueryCanceled}, true},
		{"a list names any one of its codes", two, []string{pgerrcode.UndefinedColumn, pgerrcode.QueryCanceled}, true},
		{"neither code", two, []string{pgerrcode.UndefinedColumn}, false},
		{"a code with no SQLSTATE before it names none", "SQLSTATE: missing; code " + pgerrcode.QueryCanceled, []string{pgerrcode.QueryCanceled}, false},
		{"fewer than five characters", "SQLSTATE " + pgerrcode.QueryCanceled[:4], []string{pgerrcode.QueryCanceled}, false},
		{"no SQLSTATE", "the statement failed", []string{pgerrcode.QueryCanceled}, false},
		{"code prefix of a longer word", "SQLSTATE " + pgerrcode.QueryCanceled + "X", []string{pgerrcode.QueryCanceled}, false},
		{"marker suffix of a longer word", "NOTSQLSTATE " + pgerrcode.QueryCanceled, []string{pgerrcode.QueryCanceled}, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := InText(tt.text, tt.codes...); got != tt.want {
				t.Errorf("InText(%q, %q) = %v, want %v", tt.text, tt.codes, got, tt.want)
			}
		})
	}
}

func TestReadCancellationTellsATimeoutFromACallerThatLeft(t *testing.T) {
	t.Parallel()
	live := context.Background()
	ended, cancel := context.WithCancel(live)
	cancel()
	spent, stop := context.WithDeadline(live, time.Now().Add(-time.Second))
	defer stop()
	canceled := fmt.Errorf("statement: %w", &pgconn.PgError{Code: pgerrcode.QueryCanceled})
	for _, tt := range []struct {
		name string
		ctx  context.Context
		err  error
		want Cancellation
	}{
		{"caller still waiting", live, canceled, TimedOut},
		{"caller canceled", ended, canceled, CallerLeft},
		{"caller deadline expired", spent, canceled, TimedOut},
		{"context error without SQLSTATE", ended, context.Canceled, NotCanceled},
		{"another SQLSTATE", live, &pgconn.PgError{Code: pgerrcode.UniqueViolation}, NotCanceled},
		{"no error", live, nil, NotCanceled},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := ReadCancellation(tt.ctx, tt.err); got != tt.want {
				t.Errorf("ReadCancellation(%v, %v) = %v, want %v", tt.ctx.Err(), tt.err, got, tt.want)
			}
		})
	}
}

// The server's cancel of a statement whose request's client ended it comes back as a 57014, not
// context.Canceled, so a reader of a client's close on a statement's error takes a 57014 that came
// back once the statement's context had ended canceled, and takes context.Canceled too; a 57014 on
// a live context, or on one that ended at its own deadline, is the statement's own bound. A
// statement_timeout that the close raced reads as the close, as the client has gone either way.
func TestClientLeftReadsACancelsAnswerOnAnEndedContext(t *testing.T) {
	t.Parallel()
	live := context.Background()
	ended, cancel := context.WithCancel(live)
	cancel()
	spent, stop := context.WithDeadline(live, time.Now().Add(-time.Second))
	defer stop()
	answered := fmt.Errorf("statement: %w", &pgconn.PgError{Code: pgerrcode.QueryCanceled, Message: "canceling statement due to user request"})
	timedOut := fmt.Errorf("statement: %w", &pgconn.PgError{Code: pgerrcode.QueryCanceled, Message: "canceling statement due to statement timeout"})
	for _, tt := range []struct {
		name string
		ctx  context.Context
		err  error
		want bool
	}{
		{"the cancel's answer once the context ended", ended, answered, true},
		{"the cancel's answer on a live context", live, answered, false},
		{"a statement timeout once the context's deadline passed", spent, timedOut, false},
		{"a statement timeout once the context ended", ended, timedOut, true},
		{"context canceled", ended, fmt.Errorf("statement: %w", context.Canceled), true},
		{"context canceled on a live context", live, context.Canceled, true},
		{"context deadline", ended, context.DeadlineExceeded, false},
		{"another SQLSTATE once the context ended", ended, &pgconn.PgError{Code: pgerrcode.UniqueViolation}, false},
		{"a statement on a closed connection once the context ended", ended, fmt.Errorf("statement: %w", pgconn.ErrConnClosed), true},
		{"a closed connection on a live context", live, fmt.Errorf("statement: %w", pgconn.ErrConnClosed), false},
		{"a closed connection once the context's deadline passed", spent, fmt.Errorf("statement: %w", pgconn.ErrConnClosed), false},
		{"no error", ended, nil, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := ClientLeft(tt.ctx, tt.err); got != tt.want {
				t.Errorf("ClientLeft(%v, %v) = %v, want %v", tt.ctx.Err(), tt.err, got, tt.want)
			}
		})
	}
}
