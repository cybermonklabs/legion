package docs // want package:`\Q") internal/dispatch/docs (declares 2, copy lock "select pg_advisory_xact_lock($1, hashtext($2))"): docs.Service.ApplyOps {lock, pending, pool pool.Pool.Exec "select pg_advisory_xact_lock($1, hashtext($2))", pool pool.Pool.Exec "insert into doc_settlements_pending (id) values ($1)"}; docs.Rooms {pool pool.Pool.Query param 2, reads example.com/pool.Pool, returns 0 (unread call example.com/pool.Pool.Query error)}; type docs.Service {ApplyOps}}\E$`

import (
	"context"

	"example.com/pool"
)

// projectCopiesLock is the copy lock's statement, which docs' summary carries.
const projectCopiesLock = `select   pg_advisory_xact_lock($1,
	hashtext($2))`

// API is what the server holds the document service by.
type API interface {
	ApplyOps(id string) error
}

// Service implements API.
type Service struct{ pool *pool.Pool }

// ApplyOps takes the copy lock and writes a pending row.
func (s *Service) ApplyOps(id string) error {
	_ = s.pool.Exec(context.Background(), projectCopiesLock, 1, id)
	_ = s.pool.Exec(context.Background(), "insert into doc_settlements_pending (id) values ($1)", id)
	return nil
}

// Rooms runs the statement its caller names, so a call of it names the statement in its
// arguments.
func Rooms(ctx context.Context, p *pool.Pool, query string) error {
	return p.Query(ctx, query)
}
