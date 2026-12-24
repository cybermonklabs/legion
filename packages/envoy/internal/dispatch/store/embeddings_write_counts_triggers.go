package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

const EmbeddingsWriteCountsTriggersLockTimeout = 500 * time.Millisecond

var ErrEmbeddingsWriteCountsTriggersHeld = errors.New("another session holds a lock on embeddings that the write counts' triggers wait for (an autovacuum, a manual VACUUM or an index build), so this attempt installs none")

type writeCountsTrigger struct{ name, create string }

var writeCountsTriggerSet = []writeCountsTrigger{
	{"embeddings_write_counts_insert", `create trigger embeddings_write_counts_insert after insert on public.embeddings
  referencing new table as n
  for each statement execute function public.embeddings_write_counts_append()`},
	{"embeddings_write_counts_update", `create trigger embeddings_write_counts_update after update on public.embeddings
  referencing old table as o new table as n
  for each statement execute function public.embeddings_write_counts_append()`},
	{"embeddings_write_counts_delete", `create trigger embeddings_write_counts_delete after delete on public.embeddings
  referencing old table as o
  for each statement execute function public.embeddings_write_counts_append()`},
}

func writeCountsTriggerNames() []string {
	names := make([]string, 0, len(writeCountsTriggerSet))
	for _, trigger := range writeCountsTriggerSet {
		names = append(names, trigger.name)
	}
	return names
}

const readWriteCountsTriggers = `select coalesce(array_agg(t.tgname::text order by t.tgname), '{}'),
	       coalesce(array_agg(coalesce(pg_catalog.obj_description(t.oid, 'pg_trigger'), '') order by t.tgname), '{}')
	from pg_catalog.pg_trigger t
	where t.tgrelid = 'public.embeddings'::regclass and t.tgname = any($1::text[])`

type queryer interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

func writeCountsTriggers(ctx context.Context, q queryer) ([]string, time.Time, error) {
	var present, comments []string
	if err := q.QueryRow(ctx, readWriteCountsTriggers, writeCountsTriggerNames()).Scan(&present, &comments); err != nil {
		return nil, time.Time{}, fmt.Errorf("read the write counts' triggers: %w", err)
	}
	if len(comments) != len(writeCountsTriggerSet) || slices.ContainsFunc(comments, func(c string) bool { return c != comments[0] }) {
		return present, time.Time{}, nil
	}
	start, err := time.Parse(time.RFC3339Nano, comments[0])
	if err != nil {
		return present, time.Time{}, nil
	}
	return present, start.UTC(), nil
}

func complete(present []string, start time.Time) bool {
	return len(present) == len(writeCountsTriggerSet) && !start.IsZero()
}

func EmbeddingsWriteCountsTriggersInstalled(ctx context.Context, pool *Pool) (coverageStart time.Time, installed bool, err error) {
	present, start, err := writeCountsTriggers(ctx, pool)
	if err != nil || !complete(present, start) {
		return time.Time{}, false, err
	}
	return start, true, nil
}

func InstallEmbeddingsWriteCountsTriggers(ctx context.Context, pool *Pool) (coverageStart time.Time, created bool, err error) {
	if present, start, err := writeCountsTriggers(ctx, pool); err != nil || complete(present, start) {
		return start, false, err
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		return time.Time{}, false, fmt.Errorf("begin the install of the write counts' triggers: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, fmt.Sprintf(`set local lock_timeout = '%dms'`, EmbeddingsWriteCountsTriggersLockTimeout.Milliseconds())); err != nil {
		return time.Time{}, false, fmt.Errorf("bound the install's lock waits: %w", err)
	}
	if _, err := tx.Exec(ctx, `lock table public.embeddings in share row exclusive mode`); err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "55P03" {
			return time.Time{}, false, ErrEmbeddingsWriteCountsTriggersHeld
		}
		return time.Time{}, false, fmt.Errorf("lock embeddings for the write counts' triggers: %w", err)
	}
	present, start, err := writeCountsTriggers(ctx, tx)
	if err != nil || complete(present, start) {
		return start, false, err
	}
	var at time.Time
	if err := tx.QueryRow(ctx, `select clock_timestamp()`).Scan(&at); err != nil {
		return time.Time{}, false, fmt.Errorf("read the install's time: %w", err)
	}
	at = at.UTC()
	for _, trigger := range writeCountsTriggerSet {
		if slices.Contains(present, trigger.name) {
			continue
		}
		if _, err := tx.Exec(ctx, trigger.create); err != nil {
			return time.Time{}, false, fmt.Errorf("create the write counts' trigger %s: %w", trigger.name, err)
		}
	}
	for _, trigger := range writeCountsTriggerSet {
		if _, err := tx.Exec(ctx, fmt.Sprintf(`comment on trigger %s on public.embeddings is '%s'`, trigger.name, at.Format(time.RFC3339Nano))); err != nil {
			return time.Time{}, false, fmt.Errorf("record the coverage start on %s: %w", trigger.name, err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return time.Time{}, false, fmt.Errorf("commit the write counts' triggers: %w", err)
	}
	return at, true, nil
}
