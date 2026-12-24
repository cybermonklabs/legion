package api

import (
	"context"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type server struct{}

type queryer interface {
	Exec(context.Context, string) error
}

func (*server) settings(w http.ResponseWriter, r *http.Request) {
	tx := store.Begin(r.Context())
	_ = tx.Commit(r.Context())
}

func (*server) publishController(w http.ResponseWriter, r *http.Request) {
	tx := store.Begin(r.Context())
	_ = storeProjectController(r.Context(), tx)
	_ = tx.Commit(r.Context())
}

func storeProjectController(ctx context.Context, q queryer) error {
	return q.Exec(ctx, `insert into project_controllers (project_key, session) values ('project', 'replacement') on conflict (project_key) do update set session = excluded.session`)
}

func readController(ctx context.Context, q queryer) error {
	return q.Exec(ctx, `select session from project_controllers where project_key = 'project' for share`)
}

func refreshSettings(ctx context.Context, tx pgx.Tx) error {
	return tx.Exec(ctx, `update project_settings set enabled = true where project_key = 'project'`)
}

func (s *server) withEarlierCommit(r *http.Request) *http.Request {
	return r.WithContext(store.WithBeforeRequestWriteCommit(r.Context(), refreshSettings))
}

func alternateRows() []authorityRule { return nil }

func recheckController(ctx context.Context, tx pgx.Tx) error {
	return readController(ctx, tx)
}
