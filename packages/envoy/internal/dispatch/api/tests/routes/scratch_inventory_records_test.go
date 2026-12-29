//go:build testhooks

package routes_test

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/app"
	"github.com/sjawhar/envoy/internal/dispatch/app/scratch/inventoryhandlers"
	"github.com/sjawhar/envoy/internal/dispatch/app/scratch/inventoryops"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// The remarks are comments in the server's own store, since the walks' statement traces, as_of cuts
// and node census all read that store.
var scratchInventory = app.Module{Name: inventoryops.Module, Build: func(deps core.Deps) app.Built {
	records := scratchRecords{deps.Store}
	return app.Built{Operations: inventoryhandlers.Bindings(records, routing.Hooks{Project: records.projectOf})}
}}

// scratchRecords reads its store only at a request, since a module is also built with no store.
type scratchRecords struct{ store *store.Store }

func (records scratchRecords) CountRemarks(ctx context.Context, project string, until *time.Time) (count int, found bool, err error) {
	err = records.store.Pool.QueryRow(ctx, `
		select (
			select count(*) from comments c join issues i on i.key = c.issue_key
			where i.project_key = $1 and ($2::timestamptz is null or c.created_at <= $2::timestamptz)
		), exists (select 1 from projects where key = $1)
	`, project, until).Scan(&count, &found)
	return count, found, err
}

func (records scratchRecords) AddRemark(ctx context.Context, issue, body string, author model.Actor) (id string, found bool, err error) {
	id = uuid.NewString()
	err = pgx.BeginFunc(ctx, records.store.Pool, func(tx pgx.Tx) error {
		var at time.Time
		if err := tx.QueryRow(ctx, `select clock_timestamp(), exists (select 1 from issues where key = $1)`, issue).Scan(&at, &found); err != nil || !found {
			return err
		}
		project, parties, err := graphstore.ScopeOf(ctx, tx, &issue, nil)
		if err != nil {
			return err
		}
		stored, err := core.CommentStored(ctx, tx, id, author, at, graphstore.VisibilityProject, nil, nil, project, parties)
		if err != nil {
			return err
		}
		if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
			graphstore.QueueNodes(b, stored.Written)
			return nil
		}); err != nil {
			return err
		}
		encoded, err := core.EncodeJSON(author)
		if err != nil {
			return err
		}
		nodeKind, nodeAddress := stored.RowNode()
		_, err = tx.Exec(ctx, `
			insert into comments (id, issue_key, author, body, node_kind, node_address, created_at)
			values ($1, $2, $3, $4, $5, $6, $7)
		`, id, issue, encoded, body, nodeKind, nodeAddress, at)
		return err
	})
	return id, found, err
}

func (records scratchRecords) NameProject(ctx context.Context, project, name string) (found bool, err error) {
	named, err := records.store.Pool.Exec(ctx, `update projects set name = $2 where key = $1`, project, name)
	return named.RowsAffected() == 1, err
}

func (records scratchRecords) projectOf(ctx context.Context, r *http.Request) (project string, private bool, err error) {
	owner := `select key, visibility = 'private' from projects where key = $1`
	if strings.Contains(r.URL.Path, "/issues/") {
		owner = `select p.key, p.visibility = 'private' from issues i join projects p on p.key = i.project_key where i.key = $1`
	}
	err = records.store.Pool.QueryRow(ctx, owner, r.PathValue("key")).Scan(&project, &private)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}
	return project, private, err
}
