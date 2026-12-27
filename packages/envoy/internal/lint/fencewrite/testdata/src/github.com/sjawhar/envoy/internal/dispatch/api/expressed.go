package api

import (
	"context"
	"net/http"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
)

// postExpressed hands contexts through method expressions, whose first argument is the receiver,
// not the callee's first parameter.
func (s *server) postExpressed(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	commit((*server).begin(s, context.Background()))
	commit((*server).begin(s, ctx))
	commit(s.pool.Begin((*docs.Service).Derive(s.docs, context.Background())))
	commit(s.pool.Begin((*docs.Service).Derive(s.docs, ctx)))
}

// begin begins a transaction of the shared pool on ctx.
func (s *server) begin(ctx context.Context) (pgx.Tx, error) {
	return s.pool.Begin(ctx)
}

func (replay keyedReplay) recovered() keyedReplay {
	return func(w http.ResponseWriter, r *http.Request, stored []byte) { replay(w, r, stored) }
}

func (s *server) expressedReplay() keyedReplay {
	return func(w http.ResponseWriter, r *http.Request, stored []byte) {
		_ = s.pool.Exec(r.Context(), "update expressed set replayed = true")
	}
}

func (s *server) postExpressedReplay(w http.ResponseWriter, r *http.Request) {}

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/expressed-replay", Caller: callerRule{Kind: callerSignedIn}, Handler: s.postExpressedReplay, Scope: scopeProject, Versions: onlyV2,
		Replay: keyedReplay.recovered(s.expressedReplay())}
})
