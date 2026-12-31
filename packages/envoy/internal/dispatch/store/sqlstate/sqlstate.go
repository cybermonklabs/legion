// Package sqlstate classifies the errors that Postgres answers by their SQLSTATE. It imports no
// package of Dispatch, so a package that store imports, such as versions, can read an error too.
package sqlstate

import (
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5/pgconn"
)

// TransactionTimeout is transaction_timeout's SQLSTATE, for which pgerrcode has no name.
const TransactionTimeout = "25P04"

type State struct {
	code string
	err  *pgconn.PgError
}

func Read(err error) State {
	pgErr, ok := errors.AsType[*pgconn.PgError](err)
	if !ok || pgErr == nil {
		return State{}
	}
	return State{code: pgErr.Code, err: pgErr}
}

func Of(code string) State { return State{code: code} }

func (s State) PgError() *pgconn.PgError { return s.err }

func (s State) Is(codes ...string) bool { return s.code != "" && slices.Contains(codes, s.code) }

func (s State) CardinalityViolation() bool {
	return pgerrcode.IsCardinalityViolation(s.code) || strings.HasPrefix(s.code, pgerrcode.CardinalityViolation[:2])
}

func (s State) DataException() bool {
	return pgerrcode.IsDataException(s.code) || strings.HasPrefix(s.code, pgerrcode.DataException[:2])
}

func (s State) IntegrityConstraintViolation() bool {
	return pgerrcode.IsIntegrityConstraintViolation(s.code) || strings.HasPrefix(s.code, pgerrcode.IntegrityConstraintViolation[:2])
}

func (s State) TransactionRollback() bool {
	return pgerrcode.IsTransactionRollback(s.code) || strings.HasPrefix(s.code, pgerrcode.TransactionRollback[:2])
}

func (s State) ProgramLimitExceeded() bool {
	return pgerrcode.IsProgramLimitExceeded(s.code) || strings.HasPrefix(s.code, pgerrcode.ProgramLimitExceeded[:2])
}

func (s State) ObjectNotInPrerequisiteState() bool {
	return pgerrcode.IsObjectNotInPrerequisiteState(s.code) || strings.HasPrefix(s.code, pgerrcode.ObjectNotInPrerequisiteState[:2])
}

func (s State) ConnectionException() bool {
	return pgerrcode.IsConnectionException(s.code) || strings.HasPrefix(s.code, pgerrcode.ConnectionException[:2])
}

func (s State) InsufficientResources() bool {
	return pgerrcode.IsInsufficientResources(s.code) || strings.HasPrefix(s.code, pgerrcode.InsufficientResources[:2])
}

func (s State) OperatorIntervention() bool {
	return pgerrcode.IsOperatorIntervention(s.code) || strings.HasPrefix(s.code, pgerrcode.OperatorIntervention[:2])
}

func (s State) SystemError() bool {
	return pgerrcode.IsSystemError(s.code) || strings.HasPrefix(s.code, pgerrcode.SystemError[:2])
}

func (s State) SyntaxErrorOrAccessRuleViolation() bool {
	return pgerrcode.IsSyntaxErrororAccessRuleViolation(s.code) || strings.HasPrefix(s.code, pgerrcode.SyntaxErrorOrAccessRuleViolation[:2])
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
	if !Read(err).Is(pgerrcode.QueryCanceled) {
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

func InText(text string, codes ...string) bool {
	const codeLen = 5
	for {
		before, after, found := strings.Cut(text, "SQLSTATE ")
		if !found {
			return false
		}
		text = after
		if len(before) != 0 && wordByte(before[len(before)-1]) {
			continue
		}
		if len(after) < codeLen || len(after) > codeLen && wordByte(after[codeLen]) {
			continue
		}
		code := after[:codeLen]
		valid := true
		for i := range codeLen {
			if !codeByte(code[i]) {
				valid = false
				break
			}
		}
		if valid && Of(code).Is(codes...) {
			return true
		}
	}
}

func codeByte(c byte) bool { return '0' <= c && c <= '9' || 'A' <= c && c <= 'Z' }

func wordByte(c byte) bool { return codeByte(c) || 'a' <= c && c <= 'z' || c == '_' }
