package store

import (
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5/pgconn"
)

// SQLState holds the code of a Postgres error or a code recorded as text.
// Its zero value has no code or error.
type SQLState struct {
	code string
	err  *pgconn.PgError
}

// ReadSQLState reads the first *pgconn.PgError in err's chain. If there is none, it returns the zero value.
func ReadSQLState(err error) SQLState {
	pgErr, ok := errors.AsType[*pgconn.PgError](err)
	if !ok || pgErr == nil {
		return SQLState{}
	}
	return SQLState{code: pgErr.Code, err: pgErr}
}

// SQLStateOf reads a code recorded as text. It carries no Postgres error.
func SQLStateOf(code string) SQLState { return SQLState{code: code} }

// PgError returns the original Postgres error, or nil if the state has none.
func (s SQLState) PgError() *pgconn.PgError { return s.err }

// Is reports whether the state has one of the given pgerrcode codes.
func (s SQLState) Is(codes ...string) bool { return s.code != "" && slices.Contains(codes, s.code) }

// Each class also accepts codes with its prefix that pgerrcode does not list.

// DataException reports whether the code belongs to the data exception class.
func (s SQLState) DataException() bool {
	return pgerrcode.IsDataException(s.code) || strings.HasPrefix(s.code, pgerrcode.DataException[:2])
}

// IntegrityConstraintViolation reports whether the code belongs to the integrity constraint violation class.
func (s SQLState) IntegrityConstraintViolation() bool {
	return pgerrcode.IsIntegrityConstraintViolation(s.code) || strings.HasPrefix(s.code, pgerrcode.IntegrityConstraintViolation[:2])
}

// TransactionRollback reports whether the code belongs to the transaction rollback class.
func (s SQLState) TransactionRollback() bool {
	return pgerrcode.IsTransactionRollback(s.code) || strings.HasPrefix(s.code, pgerrcode.TransactionRollback[:2])
}

// ObjectNotInPrerequisiteState reports whether the code belongs to the object not in prerequisite state class.
func (s SQLState) ObjectNotInPrerequisiteState() bool {
	return pgerrcode.IsObjectNotInPrerequisiteState(s.code) || strings.HasPrefix(s.code, pgerrcode.ObjectNotInPrerequisiteState[:2])
}

// ConnectionException reports whether the code belongs to the connection exception class.
func (s SQLState) ConnectionException() bool {
	return pgerrcode.IsConnectionException(s.code) || strings.HasPrefix(s.code, pgerrcode.ConnectionException[:2])
}

// InsufficientResources reports whether the code belongs to the insufficient resources class.
func (s SQLState) InsufficientResources() bool {
	return pgerrcode.IsInsufficientResources(s.code) || strings.HasPrefix(s.code, pgerrcode.InsufficientResources[:2])
}

// OperatorIntervention reports whether the code belongs to the operator intervention class.
func (s SQLState) OperatorIntervention() bool {
	return pgerrcode.IsOperatorIntervention(s.code) || strings.HasPrefix(s.code, pgerrcode.OperatorIntervention[:2])
}

// SystemError reports whether the code belongs to the system error class.
func (s SQLState) SystemError() bool {
	return pgerrcode.IsSystemError(s.code) || strings.HasPrefix(s.code, pgerrcode.SystemError[:2])
}

// SyntaxErrorOrAccessRuleViolation reports whether the code belongs to the syntax error or access rule violation class.
func (s SQLState) SyntaxErrorOrAccessRuleViolation() bool {
	return pgerrcode.IsSyntaxErrororAccessRuleViolation(s.code) || strings.HasPrefix(s.code, pgerrcode.SyntaxErrorOrAccessRuleViolation[:2])
}

// ProgramLimitExceeded reports whether the code belongs to the program limit exceeded class.
func (s SQLState) ProgramLimitExceeded() bool {
	return pgerrcode.IsProgramLimitExceeded(s.code) || strings.HasPrefix(s.code, pgerrcode.ProgramLimitExceeded[:2])
}

// Cancellation is what a Postgres query_canceled error means given the caller's context.
type Cancellation int

const (
	NotCanceled Cancellation = iota // No Postgres query_canceled error.
	TimedOut                        // Caller is still waiting: statement_timeout or pg_cancel_backend.
	CallerLeft                      // Caller's context ended: the caller's CancelRequest.
)

// ReadCancellation distinguishes a statement timeout from a caller that left.
// ctx is the caller's context, not a child context that sets the statement's bound.
func ReadCancellation(ctx context.Context, err error) Cancellation {
	if !ReadSQLState(err).Is(pgerrcode.QueryCanceled) {
		return NotCanceled
	}
	if ctx.Err() != nil {
		return CallerLeft
	}
	return TimedOut
}

// TextNamesSQLState reports whether a printed Postgres, pgx, or Dispatch message
// names any of codes as a complete token in the form "SQLSTATE <code>".
func TextNamesSQLState(text string, codes ...string) bool {
	const codeLen = 5
	for {
		before, after, found := strings.Cut(text, "SQLSTATE ")
		if !found {
			return false
		}
		text = after
		if len(before) != 0 && sqlStateWordByte(before[len(before)-1]) {
			continue
		}
		if len(after) < codeLen || len(after) > codeLen && sqlStateWordByte(after[codeLen]) {
			continue
		}
		code := after[:codeLen]
		valid := true
		for i := range codeLen {
			if !sqlStateCodeByte(code[i]) {
				valid = false
				break
			}
		}
		if valid && SQLStateOf(code).Is(codes...) {
			return true
		}
	}
}

func sqlStateCodeByte(c byte) bool { return '0' <= c && c <= '9' || 'A' <= c && c <= 'Z' }

func sqlStateWordByte(c byte) bool { return sqlStateCodeByte(c) || 'a' <= c && c <= 'z' || c == '_' }
