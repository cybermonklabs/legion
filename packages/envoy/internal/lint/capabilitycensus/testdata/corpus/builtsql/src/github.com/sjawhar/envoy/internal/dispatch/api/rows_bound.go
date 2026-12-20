package api

import (
	"context"
	"net/http"
)

// A builder's parameters are bound at the call being followed: its other call sites, and any use
// of it as a func value, feed nothing into the statement. Only the stopped function's own
// parameters are followed to every call site of the stopped function.

// limitOf builds a limit clause from the count it is given.
// corpus+: builtsql/admitted-built-builder-stored-as-func-value
// corpus+: builtsql/built-stop-builder-argument-edited
func limitOf(count string) string { return "limit " + count }

// limitBuilders holds limitOf as a func value, which no statement is built through.
var limitBuilders = map[string]func(string) string{"limit": limitOf}

// corpus: builtsql/admitted-built-builder-stored-as-func-value
func readLimitOne(ctx context.Context) (int, error) {
	var x int
	err := rowPool.QueryRow(ctx, oneRowSelect+limitOf("1")).Scan(&x)
	return x, err
}

func (s *server) handleLimitOne(w http.ResponseWriter, r *http.Request) {
	x, err := readLimitOne(r.Context())
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, x)
}

func (s *server) judgeLimitOne(input string) (*ruleAtCall, error) { return nil, nil }

// The same builder, whose argument this edit changed from the 1 its stop pinned to 0.
// corpus: builtsql/built-stop-builder-argument-edited
func readLimitArgument(ctx context.Context) (int, error) {
	var x int
	err := rowPool.QueryRow(ctx, oneRowSelect+limitOf("0")).Scan(&x)
	return x, err
}

func (s *server) handleLimitArgument(w http.ResponseWriter, r *http.Request) {
	x, err := readLimitArgument(r.Context())
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, x)
}

func (s *server) judgeLimitArgument(input string) (*ruleAtCall, error) { return nil, nil }

// whereOf builds a filter clause from the condition it is given.
func whereOf(condition string) string { return " where " + condition }

// The builder takes the stopped function's own parameter, so the follow goes to the stopped
// function's callers, which hand it constants.
// corpus: builtsql/admitted-built-builder-takes-stopped-parameter
func readCountWhere(ctx context.Context, condition string) (int, error) {
	var count int
	err := rowPool.QueryRow(ctx, "select count(*) from rows"+whereOf(condition)).Scan(&count)
	return count, err
}

// corpus+: builtsql/admitted-built-builder-takes-stopped-parameter
func (s *server) handleCountWhere(w http.ResponseWriter, r *http.Request) {
	condition := "true"
	if r.Header.Get("Open") != "" {
		condition = "state = 'open'"
	}
	count, err := readCountWhere(r.Context(), condition)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, count)
}

func (s *server) judgeCountWhere(input string) (*ruleAtCall, error) { return nil, nil }

// The same, where a caller hands the stopped function's parameter a request value.
// corpus: builtsql/built-stop-builder-takes-request-parameter
func readCountWhereOf(ctx context.Context, condition string) (int, error) {
	var count int
	err := rowPool.QueryRow(ctx, "select count(*) from rows"+whereOf(condition)).Scan(&count)
	return count, err
}

// corpus+: builtsql/built-stop-builder-takes-request-parameter
func (s *server) handleCountWhereOf(w http.ResponseWriter, r *http.Request) {
	count, err := readCountWhereOf(r.Context(), r.Header.Get("Condition"))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, count)
}

func (s *server) judgeCountWhereOf(input string) (*ruleAtCall, error) { return nil, nil }
