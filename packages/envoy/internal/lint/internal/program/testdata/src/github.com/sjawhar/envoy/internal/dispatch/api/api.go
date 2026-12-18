package api // want package:`\Q") internal/dispatch/api (declares 9, imports internal/dispatch/docs internal/dispatch/graphstore internal/dispatch/itemblocks, bodies internal/dispatch/api.commentInput): api.blockBoundError {}; api.server.idle {}; api.server.comment {pool pool.Pool.Exec "update issues set updated_at = now() where key = $1", pool pool.Pool.Exec unread, pool pool.Pool.BeginTx readonly, pool pool.Pool.Begin, pool pool.Pool.SendBatch, rawquery FormValue, rawquery Query, builds successorWriter, projection, runtime delete from table(r), runtime update "comments", storewrite Write, decisioncheck, 0 docs.Rooms arg 2 "select id from rooms", 1 docs.API.ApplyOps -> docs.Service.ApplyOps after 0 field internal/dispatch/api.server.documents arg 0 "spec", 2 api.server.later after 0 1}; api.server.later {0 api.server.later.func@66 go}; api.server.later.func@66 {pool pool.Pool.CopyFrom}; type api.server {comment later}; store internal/dispatch/api.routeDecl.Handler {api.server.comment} | internal/dispatch/docs (declares 2, imports internal/dispatch/store/advisorystore): docs.Service.ApplyOps {pending, pool advisorystore.Take.Exec unread, pool advisorystore.Take.Exec unread, pool pool.Pool.Exec "insert into doc_settlements_pending (id) values ($1)", embed "select 1", 0 advisorystore.LockProjectCopies, 1 advisorystore.Take.Exec after 0, 2 advisorystore.LockProjectCopies after 0 1, 3 advisorystore.Take.Exec after 0 1 2}; docs.Rooms {pool pool.Pool.Query param 2}; type docs.Service {ApplyOps} | internal/dispatch/graphstore (declares 1) | internal/dispatch/itemblocks (declares 1): itemblocks.Check {} | internal/dispatch/store/advisorystore (declares 3, registry "select pg_advisory_xact_lock($1, hashtext($2))" "select pg_try_advisory_xact_lock($1)"): advisorystore.LockProjectCopies {copylock}; advisorystore.Take.Exec {iface advisorystore.Execer.Exec recv 1 registry, 0 advisorystore.Execer.Exec -> nothing arg 1 registry holds 0 as 0}; type advisorystore.Take {Exec}}\E$`

import (
	"context"
	"fmt"
	"net/http"

	"example.com/pool"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
)

type server struct {
	pool      *pool.Pool
	documents docs.API
}

type routeDecl struct {
	Method  string
	Pattern string
	Handler func(*server, http.ResponseWriter, *http.Request)
	Shape   routeShape
}

func declareRoute(route routeDecl) routeDecl { return route }

type apiError struct{}

// blockBoundError is a check a rule names: the summary keeps it, though it does nothing a rule
// reads.
func blockBoundError(err error) *apiError { return nil }

// successorWriter is a writer only a /api/v1 chain builds.
type successorWriter struct{ http.ResponseWriter }

func (w *successorWriter) WriteHeader(code int) {}

// idle serves a route and does nothing a rule reads: the summary keeps it as a handler.
func (s *server) idle(w http.ResponseWriter, r *http.Request) {}

// comment holds one of each effect a rule reads.
func (s *server) comment(w http.ResponseWriter, r *http.Request) {
	if err := blockBoundError(itemblocks.Check("body", r.FormValue("body"))); err != nil {
		return
	}
	_ = r.URL.Query().Get("x")
	ctx := r.Context()
	_ = s.pool.Exec(ctx, "update issues set updated_at = now() where key = $1", "k")
	_ = s.pool.Exec(ctx, statement(r))
	_ = s.pool.BeginTx(ctx, pool.TxOptions{AccessMode: pool.ReadOnly})
	_ = s.pool.Begin(ctx)
	_ = s.pool.SendBatch(ctx, nil)
	_ = docs.Rooms(ctx, s.pool, "select id from rooms")
	_ = s.documents.ApplyOps("spec")
	graphstore.Write(ctx)
	_ = fmt.Sprintf("update %s set seq = 1 where id = $1", "comments")
	_ = "delete from " + table(r) + " where id = $1"
	_ = "delete from comments where id = $1"
	_ = &successorWriter{ResponseWriter: w}
	s.later(ctx)
}

// later runs on its own goroutine what it is handed.
func (s *server) later(ctx context.Context) {
	go func() { _ = s.pool.CopyFrom(ctx, "comments") }()
}

func statement(r *http.Request) string { return r.Header.Get("q") }

func table(r *http.Request) string { return r.Header.Get("t") }

// routeShape is a route's request shape. commentInput, the comment route's request, carries a
// body a person reads, which the summary names among its bodies; idleInput, the idle route's,
// names a body that is no string.
type routeShape struct{ Request any }

type commentInput struct {
	Body string `json:"body"`
}

type idleInput struct {
	Body []string `json:"body"`
}
