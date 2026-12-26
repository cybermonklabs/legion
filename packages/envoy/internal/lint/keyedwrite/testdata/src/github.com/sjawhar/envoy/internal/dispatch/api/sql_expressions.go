package api

import (
	"context"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type readTables struct {
	relation string
	column   string
}

func tablesForRead(alternate bool) readTables {
	if alternate {
		return readTables{relation: "notes", column: "id"}
	}
	return readTables{relation: "issues", column: "key"}
}

func tableRead(tables readTables) (string, []any, bool) {
	return "select " + tables.column + " from " + tables.relation, nil, true
}

func fixedRead(alternate bool) (string, error) {
	if alternate {
		return "select id from notes", nil
	}
	return "select key from issues", nil
}

func (s *server) closedBranchRead(ctx context.Context, alternate bool) {
	var statement, id string
	if alternate {
		statement, id = "select id from notes where id = $1", "n1"
	} else {
		statement, id = "select key from issues where key = $1", "i1"
	}
	_ = s.pool.QueryRow(ctx, statement, id)
}

func (s *server) closedTupleRead(ctx context.Context, alternate bool) {
	statement, err := fixedRead(alternate)
	if err != nil {
		return
	}
	_ = s.pool.Query(ctx, statement)
}

func (s *server) closedCapturedRead(ctx context.Context, alternate bool) {
	statement, err := fixedRead(alternate)
	if err != nil {
		return
	}
	_ = store.AsOwnerIn(ctx, s.pool, "read", func(q store.Queryer) error {
		return q.Query(ctx, statement)
	})
}

func (s *server) closedBranchWrite(ctx context.Context, alternate bool) {
	statement := "select id from notes"
	if alternate {
		statement = "with changed as (delete from notes returning id) select id from changed"
	}
	_ = s.pool.Query(ctx, statement)
}

func (s *server) closedFunctionWrite(ctx context.Context) {
	statement := "select embeddings_enqueue($1, $2, $3)"
	_ = s.pool.Query(ctx, statement)
}

func (s *server) unknownBranchSQL(ctx context.Context, r *http.Request) {
	statement := "select id from notes"
	if r.Header.Get("alternate") != "" {
		statement = r.Header.Get("sql")
	}
	_ = s.pool.Query(ctx, statement)
}

func (s *server) unknownConcatenatedSQL(ctx context.Context, r *http.Request) {
	statement := "select " + r.Header.Get("sql")
	_ = s.pool.Query(ctx, statement)
}

func (s *server) addressedSQL(ctx context.Context) {
	statement := "select id from notes"
	changeStatement(&statement)
	_ = s.pool.Query(ctx, statement)
}

func changeStatement(statement *string) {
	*statement = "delete from notes"
}

func (s *server) shadowedSQL(ctx context.Context, r *http.Request) {
	statement := "select id from notes"
	{
		statement := r.Header.Get("sql")
		_ = s.pool.Query(ctx, statement)
	}
	_ = s.pool.Query(ctx, statement)
}

func (s *server) expressionControls(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	s.closedBranchRead(ctx, true)
	s.closedTupleRead(ctx, true)
	s.closedCapturedRead(ctx, true)
	s.closedBranchWrite(ctx, true)
	s.closedFunctionWrite(ctx)
	s.unknownBranchSQL(ctx, r)
	s.unknownConcatenatedSQL(ctx, r)
	s.addressedSQL(ctx)
	s.shadowedSQL(ctx, r)
	s.unknownTableRead(ctx, true)
}

func (s *server) unknownTableRead(ctx context.Context, alternate bool) {
	statement, args, _ := tableRead(tablesForRead(alternate))
	_ = store.AsOwnerIn(ctx, s.pool, "read", func(q store.Queryer) error {
		return q.Query(ctx, statement, args...)
	})
}

var _ = declareRoute(routeDecl{Method: http.MethodPost, Pattern: "/api/v1/expression-controls", Handler: (*server).expressionControls})

func alternateSQL(alternate bool) (int, string, error) {
	if alternate {
		return 1, "delete from notes", nil
	}
	return 0, "select id from notes", nil
}

func identitySQL(statement string) string {
	return statement
}

func (s *server) tupleWriteControls(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	_, statement, err := alternateSQL(true)
	if err == nil {
		_ = s.pool.Query(ctx, statement)
	}
	closed := identitySQL("select id from notes")
	_ = s.pool.Query(ctx, closed)
	unknown := identitySQL(r.Header.Get("sql"))
	_ = s.pool.Query(ctx, unknown)
}

var _ = declareRoute(routeDecl{Method: http.MethodPost, Pattern: "/api/v1/tuple-write-controls", Handler: (*server).tupleWriteControls})
