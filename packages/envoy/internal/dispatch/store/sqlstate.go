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

func ReadCancellation(ctx context.Context, err error) Cancellation {
	if !ReadSQLState(err).Is(pgerrcode.QueryCanceled) {
		return NotCanceled
	}
	if ctx.Err() != nil {
		return CallerLeft
	}
	return TimedOut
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
