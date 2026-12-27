// Package specsourcestore stores the repositories whose approved specs a project holds.
package specsourcestore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/specsource"
)

// ErrNotFound is Delete's answer for a repository that is no spec source of the project.
var ErrNotFound = errors.New("no such spec source")

// Queryer reads outside a transaction.
type Queryer interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// Store reads through pool, and appends each write's event in the transaction of the write.
type Store struct {
	pool        func() (Queryer, error)
	begin       func(context.Context) (pgx.Tx, error)
	appendEvent func(context.Context, pgx.Tx, model.Event) (model.Event, error)
}

// New is a Store on the caller's pool, transactions and event log.
func New(
	pool func() (Queryer, error),
	begin func(context.Context) (pgx.Tx, error),
	appendEvent func(context.Context, pgx.Tx, model.Event) (model.Event, error),
) *Store {
	return &Store{pool: pool, begin: begin, appendEvent: appendEvent}
}

const specSourceColumns = `project_key, repo, branch, enabled, created_by, created_at, updated_at`

type specSourceRow struct {
	project, repo, branch string
	enabled               bool
	createdBy             []byte
	createdAt, updatedAt  time.Time
}

func scanSpecSource(row pgx.Row) (specsource.SpecSource, error) {
	var stored specSourceRow
	if err := row.Scan(&stored.project, &stored.repo, &stored.branch, &stored.enabled, &stored.createdBy, &stored.createdAt, &stored.updatedAt); err != nil {
		return specsource.SpecSource{}, err
	}
	source := specsource.SpecSource{
		Project: stored.project, Repo: stored.repo, Branch: stored.branch, Enabled: stored.enabled,
		CreatedAt: stored.createdAt, UpdatedAt: stored.updatedAt,
	}
	if err := json.Unmarshal(stored.createdBy, &source.CreatedBy); err != nil {
		return specsource.SpecSource{}, fmt.Errorf("decode the writer of a spec source: %w", err)
	}
	return source, nil
}

type eventSource struct {
	Project   string      `json:"project"`
	Repo      string      `json:"repo"`
	Branch    string      `json:"branch"`
	Enabled   bool        `json:"enabled"`
	CreatedBy model.Actor `json:"created_by"`
	CreatedAt time.Time   `json:"created_at"`
	UpdatedAt time.Time   `json:"updated_at"`
}

// RequireProject answers pgx.ErrNoRows for a project that does not exist.
func (s *Store) RequireProject(ctx context.Context, key string) error {
	pool, err := s.pool()
	if err != nil {
		return err
	}
	return requireProject(ctx, pool, key)
}

func requireProject(ctx context.Context, pool Queryer, key string) error {
	return pool.QueryRow(ctx, "select key from projects where key = $1", key).Scan(new(string))
}

// List is the project's spec sources by repository, and pgx.ErrNoRows for a project that does not
// exist.
func (s *Store) List(ctx context.Context, key string) ([]specsource.SpecSource, error) {
	pool, err := s.pool()
	if err != nil {
		return nil, err
	}
	rows, err := pool.Query(ctx, `select `+specSourceColumns+` from spec_sources where project_key = $1 order by repo`, key)
	if err != nil {
		return nil, err
	}
	sources, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (specsource.SpecSource, error) { return scanSpecSource(row) })
	if err != nil {
		return nil, err
	}
	if len(sources) == 0 {
		if err := requireProject(ctx, pool, key); err != nil {
			return nil, err
		}
	}
	return sources, nil
}

// Put names repo a spec source of the project on branch, or moves it to branch where it is one. The
// caller publishes the event it answers.
func (s *Store) Put(ctx context.Context, key, repo, branch string, actor model.Actor) (specsource.SpecSource, model.Event, error) {
	actorJSON, err := json.Marshal(actor)
	if err != nil {
		return specsource.SpecSource{}, model.Event{}, fmt.Errorf("encode JSON: %w", err)
	}
	return s.write(ctx, key, actor, false, func(tx pgx.Tx) pgx.Row {
		return tx.QueryRow(ctx, `
		insert into spec_sources (project_key, repo, branch, enabled, created_by)
		values ($1, $2, $3, true, $4)
		on conflict (project_key, repo) do update set branch = excluded.branch, enabled = true, updated_at = now()
		returning `+specSourceColumns, key, repo, branch, actorJSON)
	})
}

// Delete takes repo out of the project's spec sources. The caller publishes the event it answers.
func (s *Store) Delete(ctx context.Context, key, repo string, actor model.Actor) (model.Event, error) {
	_, event, err := s.write(ctx, key, actor, true, func(tx pgx.Tx) pgx.Row {
		return tx.QueryRow(ctx, `
		delete from spec_sources where project_key = $1 and repo = $2
		returning `+specSourceColumns, key, repo)
	})
	return event, err
}

func (s *Store) write(ctx context.Context, key string, actor model.Actor, deleted bool, change func(pgx.Tx) pgx.Row) (specsource.SpecSource, model.Event, error) {
	tx, err := s.begin(ctx)
	if err != nil {
		return specsource.SpecSource{}, model.Event{}, err
	}
	defer tx.Rollback(ctx)
	source, err := scanSpecSource(change(tx))
	if errors.Is(err, pgx.ErrNoRows) {
		return specsource.SpecSource{}, model.Event{}, ErrNotFound
	}
	if err != nil {
		return specsource.SpecSource{}, model.Event{}, err
	}
	event, err := s.appendEvent(ctx, tx, model.Event{
		ProjectKey: &key, Type: "settings.spec_source.updated", Actor: actor,
		Payload: map[string]any{"source": eventSource(source), "deleted": deleted},
	})
	if err != nil {
		return specsource.SpecSource{}, model.Event{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return specsource.SpecSource{}, model.Event{}, err
	}
	return source, event, nil
}
