package api

import (
	"context"
	"net/http"
	"reflect"

	"github.com/jackc/pgx/v5"
)

type unkeyedSavedPair struct{ first, second any }

type boxedSavedValue struct{ value any }

func (s *server) postSavedEscapes(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var tx pgx.Tx
	var savepoint nestedSavepoint
	exec := s.pool.Exec
	_ = exec(ctx, "select id from saved_escapes")
	begin := s.pool.Begin
	commit(begin(ctx))
	slice := []any{
		exec,
		tx.Exec,
		savepoint.Begin,
		unrelatedSavedBegin,
	}
	slice = append(slice,
		s.pool.CopyFrom,
		tx.Exec,
	)
	slice[0] = s.pool.SendBatch
	_ = map[string]any{
		"begin":     begin,
		"unrelated": unrelatedSavedExec,
		"savepoint": savepoint.Begin,
	}
	handlers := map[string]any{}
	handlers["exec"] = s.pool.Exec
	handlers["tx"] = tx.Exec
	_ = unkeyedSavedPair{
		s.pool.Begin,
		unrelatedSavedExec,
	}
	_ = unkeyedSavedPair{
		savepoint.Begin,
		tx.Exec,
	}
	_ = boxedSavedValue{value: s.pool.CopyFrom}
	boxed := boxedSavedValue{}
	boxed.value = s.pool.SendBatch
	boxed.value = tx.Exec
	var target func(context.Context, string, ...any) error
	pointer := &target
	*pointer = s.pool.Exec
	*pointer = unrelatedSavedExec
	channel := make(chan any, 4)
	channel <- s.pool.Begin
	channel <- savepoint.Begin
	channel <- exec
	reflect.ValueOf(begin)
	reflect.ValueOf(exec)
	reflect.ValueOf(s.pool.CopyFrom)
	reflect.ValueOf(s.pool.SendBatch)
	reflect.ValueOf(tx.Exec)
	reflect.ValueOf(savepoint.Begin)
	reflect.ValueOf(unrelatedSavedBegin)
	savedForwardEscape(s.pool.Exec)
	savedForwardEscape(tx.Exec)
}

func savedForwardEscape(value any) {
	reflect.ValueOf(value)
}

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/saved-escapes", Handler: s.postSavedEscapes, Scope: scopeProject, Versions: onlyV2}
})
