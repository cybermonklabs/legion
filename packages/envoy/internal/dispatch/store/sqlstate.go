package store

import (
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5/pgconn"
)

type SQLState struct {
	code string
	err  *pgconn.PgError
}

func ReadSQLState(err error) SQLState {
	pgErr, ok := errors.AsType[*pgconn.PgError](err)
	if !ok || pgErr == nil {
		return SQLState{}
	}
	return SQLState{code: pgErr.Code, err: pgErr}
}

func SQLStateOf(code string) SQLState { return SQLState{code: code} }

func (s SQLState) PgError() *pgconn.PgError { return s.err }

func (s SQLState) Is(codes ...string) bool { return s.code != "" && slices.Contains(codes, s.code) }

func (s SQLState) DataException() bool {
	return pgerrcode.IsDataException(s.code) || strings.HasPrefix(s.code, pgerrcode.DataException[:2])
}

func (s SQLState) IntegrityConstraintViolation() bool {
	return pgerrcode.IsIntegrityConstraintViolation(s.code) || strings.HasPrefix(s.code, pgerrcode.IntegrityConstraintViolation[:2])
}

func (s SQLState) TransactionRollback() bool {
	return pgerrcode.IsTransactionRollback(s.code) || strings.HasPrefix(s.code, pgerrcode.TransactionRollback[:2])
}

func (s SQLState) ObjectNotInPrerequisiteState() bool {
	return pgerrcode.IsObjectNotInPrerequisiteState(s.code) || strings.HasPrefix(s.code, pgerrcode.ObjectNotInPrerequisiteState[:2])
}

func (s SQLState) ConnectionException() bool {
	return pgerrcode.IsConnectionException(s.code) || strings.HasPrefix(s.code, pgerrcode.ConnectionException[:2])
}

func (s SQLState) InsufficientResources() bool {
	return pgerrcode.IsInsufficientResources(s.code) || strings.HasPrefix(s.code, pgerrcode.InsufficientResources[:2])
}

func (s SQLState) OperatorIntervention() bool {
	return pgerrcode.IsOperatorIntervention(s.code) || strings.HasPrefix(s.code, pgerrcode.OperatorIntervention[:2])
}

func (s SQLState) SystemError() bool {
	return pgerrcode.IsSystemError(s.code) || strings.HasPrefix(s.code, pgerrcode.SystemError[:2])
}

func (s SQLState) SyntaxErrorOrAccessRuleViolation() bool {
	return pgerrcode.IsSyntaxErrororAccessRuleViolation(s.code) || strings.HasPrefix(s.code, pgerrcode.SyntaxErrorOrAccessRuleViolation[:2])
}

func (s SQLState) ProgramLimitExceeded() bool {
	return pgerrcode.IsProgramLimitExceeded(s.code) || strings.HasPrefix(s.code, pgerrcode.ProgramLimitExceeded[:2])
}

type Cancellation int

const (
	NotCanceled Cancellation = iota
	TimedOut
	CallerLeft
)

// ReadCancellation reads err as the end of a statement: a 57014 (query_canceled) is CallerLeft
// where ctx ended canceled, and TimedOut where ctx is live or ended at its own deadline, since a
// statement bound set from that deadline, as a bounded transaction sets Postgres's timers, can end
// the statement just after it; any other error is NotCanceled.
func ReadCancellation(ctx context.Context, err error) Cancellation {
	if !ReadSQLState(err).Is(pgerrcode.QueryCanceled) {
		return NotCanceled
	}
	if ctx.Err() == context.Canceled {
		return CallerLeft
	}
	return TimedOut
}

// ClientLeft reports whether err ended a statement because the request it ran for was ended by its
// caller: err is context.Canceled, or a 57014 that came back once ctx had ended canceled, which is
// how the server's cancel of a request its client ended answers, or pgconn.ErrConnClosed once ctx
// had ended canceled, which is how a statement answers on the connection that cancel's handler
// closed for not keeping it. A 57014 on a live ctx, or on one that ended at its own deadline, is
// the statement's own bound, and a closed connection on such a ctx is a fault.
func ClientLeft(ctx context.Context, err error) bool {
	return errors.Is(err, context.Canceled) || ReadCancellation(ctx, err) == CallerLeft ||
		errors.Is(err, pgconn.ErrConnClosed) && ctx.Err() == context.Canceled
}

// cancelRequested reports whether err's chain holds Postgres's 57014 "canceling statement due to
// user request", the answer to a cancel request, as against a statement_timeout's, which shares the
// code: the request-abort handler keeps a connection only on its own cancel's answer. A server
// whose lc_messages words it in another language answers false, and its connection closes.
func cancelRequested(err error) bool {
	pgErr, ok := errors.AsType[*pgconn.PgError](err)
	return ok && pgErr.Code == pgerrcode.QueryCanceled && pgErr.Message == "canceling statement due to user request"
}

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
