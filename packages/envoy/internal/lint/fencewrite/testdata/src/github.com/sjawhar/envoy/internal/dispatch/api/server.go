package api

import (
	"context"
	"net/http"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/going"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type serverDeliveryState struct {
	detached duty.Work
}

type server struct {
	pool     *store.Pool
	other    *pgxpool.Pool
	docs     *docs.Service
	answerer going.Answerer
	mentions *mentionSender
	lifetime context.Context
	serverDeliveryState
}

// routeLayers wraps a route's handler in its layers: the fence's check, fenceDaemonWrites, the
// layers inside it, two handed on rather than stored, one inside the other, and one outside it.
func (s *server) routeLayers(route routeRow) http.HandlerFunc {
	handler := s.withinSeenDocument(s.reportsContextEnd(s.routeOwnHandler(route)))
	handler = s.nameWriteRecipients(handler)
	handler = s.keyedWrites(handler)
	handler = s.passReads(route, handler)
	handler = s.fenceDaemonWrites(handler)
	handler = s.outerGate(handler)
	return handler
}

func (s *server) withinSeenDocument(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) { next(w, r) }
}

func (s *server) nameWriteRecipients(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		next(w, r)
		_ = s.pool.Exec(r.Context(), "insert into write_recipients (id) values ($1)")
	}
}

func (s *server) keyedWrites(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		_ = s.claimRequestKey(r.Context())
		next(w, r)
		s.writeComment(r.Context())
	}
}

// claimRequestKey is the keyed layer's claim, which fencewrite.Allowed names.
func (s *server) claimRequestKey(ctx context.Context) error {
	return s.pool.Exec(ctx, "insert into request_keys (id) values ($1)")
}

func (s *server) fenceDaemonWrites(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) { next(w, r) }
}

// outerGate runs outside the fence's check, so the walk does not reach it.
func (s *server) outerGate(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		_ = s.pool.Exec(r.Context(), "update gates set passed = true")
		next(w, r)
	}
}

// optionalActor resolves the caller, which fencewrite.Stops names.
func (s *server) optionalActor(ctx context.Context) string {
	_ = s.pool.Exec(ctx, "update tokens set used_at = now()")
	return "actor"
}

// versionAtTheCut reads at a cut, which fencewrite.Stops names.
func (s *server) versionAtTheCut(ctx context.Context) {
	_ = s.pool.SendBatch(ctx, nil)
}

// writeComment writes in a transaction on its context.
func (s *server) writeComment(ctx context.Context) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return
	}
	_ = tx.Exec(ctx, "insert into comments (id) values ($1)")
	_ = tx.Commit(ctx)
}

func (s *server) routeOwnHandler(route routeRow) http.HandlerFunc {
	return s.timesHandler(route.Handler)
}

func (s *server) timesHandler(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		next(w, r)
		_ = s.pool.Exec(r.Context(), "update handler_times set seen = true")
	}
}

func (s *server) reportsContextEnd(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		next(w, r)
		_ = s.pool.Exec(r.Context(), "update context_ends set seen = true")
	}
}

// passReads, a layer inside the fence's check, hands a read back the handler it is handed, which
// holds every layer routeLayers stores in its variable, outerGate among them: the walk takes only
// the literal it makes.
func (s *server) passReads(route routeRow, next http.HandlerFunc) http.HandlerFunc {
	if route.Method == http.MethodGet {
		return next
	}
	return func(w http.ResponseWriter, r *http.Request) { next(w, r) }
}
