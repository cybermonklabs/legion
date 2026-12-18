package docs // want package:`\Q") internal/dispatch/docs (declares 2, imports internal/dispatch/store/advisorystore): docs.Service.ApplyOps {pending, pool advisorystore.Take.Exec unread, pool advisorystore.Take.Exec unread, pool pool.Pool.Exec "insert into doc_settlements_pending (id) values ($1)", embed "select 1", 0 advisorystore.LockProjectCopies, 1 advisorystore.Take.Exec after 0, 2 advisorystore.LockProjectCopies after 0 1, 3 advisorystore.Take.Exec after 0 1 2}; docs.Rooms {pool pool.Pool.Query param 2}; type docs.Service {ApplyOps} | internal/dispatch/store/advisorystore (declares 3, registry "select pg_advisory_xact_lock($1, hashtext($2))" "select pg_try_advisory_xact_lock($1)"): advisorystore.LockProjectCopies {copylock}; advisorystore.Take.Exec {iface advisorystore.Execer.Exec recv 1 registry, 0 advisorystore.Execer.Exec -> nothing arg 1 registry holds 0 as 0}; type advisorystore.Take {Exec}}\E$`

import (
	"context"

	"example.com/pool"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
)

// API is what the server holds the document service by.
type API interface {
	ApplyOps(id string) error
}

// Service implements API.
type Service struct{ pool *pool.Pool }

// ApplyOps takes the copy lock through its take, sends a statement of its own that embeds a take,
// and writes a pending row.
func (s *Service) ApplyOps(id string) error {
	_ = advisorystore.LockProjectCopies(id).Exec(context.Background(), s.pool)
	_ = advisorystore.LockProjectCopies(id).Embed("select 1").Exec(context.Background(), s.pool)
	_ = s.pool.Exec(context.Background(), "insert into doc_settlements_pending (id) values ($1)", id)
	return nil
}

// Rooms runs the statement its caller names, so a call of it names the statement in its
// arguments.
func Rooms(ctx context.Context, p *pool.Pool, query string) error {
	return p.Query(ctx, query)
}
