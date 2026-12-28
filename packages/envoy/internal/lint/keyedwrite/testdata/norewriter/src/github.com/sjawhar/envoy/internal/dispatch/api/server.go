package api

import (
	"context"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type server struct{ pool *store.Pool }

type routeDecl struct {
	Method  string
	Pattern string
	Handler func(*server, http.ResponseWriter, *http.Request)
}

func declareRoute(route routeDecl) routeDecl { return route }

func declareRow() {}

var _ = declareRoute(routeDecl{Method: http.MethodPost, Pattern: "/api/v1/notes", Handler: (*server).postNote})

type queryer interface {
	Query(context.Context, string, ...any) error
}

type noteRead struct{ arguments []any }

func (s *server) postNote(w http.ResponseWriter, r *http.Request) {
	statement, args := notesQuery(noteRead{}, r.Host)
	_ = s.pool.Query(r.Context(), statement, args...)
	queryNotes(r.Context(), s.pool, r.Host)
}

func queryNotes(ctx context.Context, q queryer, owner any) {
	statement, args := notesQuery(noteRead{}, owner)
	_ = q.Query(ctx, statement, args...)
	_ = q.Query(ctx, statement, owner)
	removal, removed := removeNotesQuery(owner)
	_ = q.Query(ctx, removal, removed...)
}

func notesQuery(read noteRead, owner any) (string, []any) {
	statement := "select id from notes"
	if owner != nil {
		statement = "select id from notes where owner = $1"
		read.arguments = append(read.arguments, owner)
	}
	return statement, read.arguments
}

func removeNotesQuery(owner any) (string, []any) {
	return "delete from notes where owner = $1", []any{owner}
}
