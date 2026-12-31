package store

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
)

// ErrSearchVectorsFillHeld is an attempt that changed nothing and can run again: a writer holds the
// key of a row of its batch, or another session holds embeddings.
var ErrSearchVectorsFillHeld = errors.New("the fill of the search vectors gave way to a writer or to a lock on embeddings")

const searchVectorsLockTimeout = 500 * time.Millisecond

const searchVectorsFillBatch = 200

const searchVectorsKinds = `('issue', 'ask_part', 'message_block')`

var searchVectorsTriggers = [...]struct{ name, when string }{
	{"search_vectors_insert", `after insert on public.embeddings for each row
  when (new.kind in ` + searchVectorsKinds + ` and new.embedding is not null)`},
	{"search_vectors_update", `after update on public.embeddings for each row
  when ((old.kind in ` + searchVectorsKinds + ` or new.kind in ` + searchVectorsKinds + `)
    and (old.embedding is not null or new.embedding is not null)
    and ((old.kind, old.id, old.model, old.embedded_at, old.project_key, old.covers)
           is distinct from (new.kind, new.id, new.model, new.embedded_at, new.project_key, new.covers)
      or pg_column_toast_chunk_id(old.embedding) is distinct from pg_column_toast_chunk_id(new.embedding)
      or (new.embedding is not null and pg_column_toast_chunk_id(new.embedding) is null)))`},
	{"search_vectors_delete", `after delete on public.embeddings for each row
  when (old.kind in ` + searchVectorsKinds + ` and old.embedding is not null)`},
	{"search_vectors_truncate", `after truncate on public.embeddings for each statement`},
}

func searchVectorsDefinitions() (names, definitions []string) {
	for _, trigger := range searchVectorsTriggers {
		names = append(names, trigger.name)
		definitions = append(definitions, fmt.Sprintf("definition %x", sha256.Sum256([]byte(trigger.when)))[:27])
	}
	return names, definitions
}

const searchVectorsTriggersCurrent = `coalesce(public.search_vectors_triggers() is not null and (
	select array_agg(pg_catalog.obj_description(t.oid, 'pg_trigger') order by array_position($1::text[], t.tgname::text))
	from pg_catalog.pg_trigger t
	where t.tgrelid = 'public.embeddings'::regclass and t.tgname = any($1::text[])) = $2::text[], false)`

func installSearchVectorsTriggers(ctx context.Context, pool *Pool) error {
	names, definitions := searchVectorsDefinitions()
	const current = `select ` + searchVectorsTriggersCurrent
	var stand bool
	if err := pool.QueryRow(ctx, current, names, definitions).Scan(&stand); err != nil || stand {
		return err
	}
	return pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, fmt.Sprintf(`set local lock_timeout = '%dms'`, searchVectorsLockTimeout.Milliseconds())); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `lock table public.embeddings in share row exclusive mode`); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, current, names, definitions).Scan(&stand); err != nil || stand {
			return err
		}
		for at, trigger := range searchVectorsTriggers {
			for _, statement := range []string{
				`drop trigger if exists ` + trigger.name + ` on public.embeddings`,
				`create trigger ` + trigger.name + ` ` + trigger.when + ` execute function public.search_vectors_follow()`,
				`alter table public.embeddings enable always trigger ` + trigger.name,
				`comment on trigger ` + trigger.name + ` on public.embeddings is '` + definitions[at] + `'`,
			} {
				if _, err := tx.Exec(ctx, statement); err != nil {
					return fmt.Errorf("%s: %w", trigger.name, err)
				}
			}
		}
		return nil
	})
}

// StartSearchVectorsFill makes the fill of search_vectors ready to run, and answers whether there is
// anything to fill: there is not where the copy is whole or switched off. It installs the triggers
// where one is missing, switched off or of another build's definition. Where the fill reached its
// place under other triggers or functions than those that now stand, it starts from the first row.
// Otherwise it goes on from its place. It logs each start from the first row once, because from then
// until the fill ends, a search at a past time compares the full vectors and is slower.
func StartSearchVectorsFill(ctx context.Context, pool *Pool) (bool, error) {
	names, definitions := searchVectorsDefinitions()
	var settled bool
	if err := pool.QueryRow(ctx, `select f.paused or public.search_vectors_ready() and `+searchVectorsTriggersCurrent+`
		from public.search_vectors_fill f where f.singleton`, names, definitions).Scan(&settled); err != nil || settled {
		return false, err
	}
	if err := installSearchVectorsTriggers(ctx, pool); err != nil {
		return false, searchVectorsFillError("install the search vectors' triggers", err)
	}
	var wasReady bool
	err := pool.QueryRow(ctx, `update public.search_vectors_fill f set kind = '', id = '', ready = false, triggers = public.search_vectors_triggers()
		from public.search_vectors_fill before
		where f.singleton and before.singleton and f.triggers is distinct from public.search_vectors_triggers()
		returning before.ready`).Scan(&wasReady)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
	case err != nil:
		return false, fmt.Errorf("start the search vectors' fill: %w", err)
	default:
		level := slog.LevelInfo
		if wasReady {
			level = slog.LevelWarn
		}
		slog.Log(ctx, level, "dispatch: the rounded copy of the search vectors is not ready: until its fill ends, a search at a past time compares the full vectors", "was_ready", wasReady)
	}
	return true, nil
}

// SearchVectorsFillBatch is what one batch of the fill did: how many copies it wrote or removed,
// how much the database wrote to its log meanwhile, and whether the fill has passed its last row.
type SearchVectorsFillBatch struct {
	Written  int64
	WALBytes int64
	Done     bool
}

// FillSearchVectorsBatch makes the next rows of search_vectors equal to embeddings.
func FillSearchVectorsBatch(ctx context.Context, pool *Pool) (SearchVectorsFillBatch, error) {
	var batch SearchVectorsFillBatch
	var start string
	if err := pool.QueryRow(ctx, `select pg_current_wal_insert_lsn()::text`).Scan(&start); err != nil {
		return batch, fmt.Errorf("read the log's place before a batch of the search vectors: %w", err)
	}
	if err := pool.QueryRow(ctx, `select written, done from public.search_vectors_fill_batch($1)`, searchVectorsFillBatch).Scan(&batch.Written, &batch.Done); err != nil {
		return batch, searchVectorsFillError("fill the search vectors", err)
	}
	if err := pool.QueryRow(ctx, `select pg_wal_lsn_diff(pg_current_wal_insert_lsn(), $1::pg_lsn)::bigint`, start).Scan(&batch.WALBytes); err != nil {
		return batch, fmt.Errorf("read the log's place after a batch of the search vectors: %w", err)
	}
	return batch, nil
}

func searchVectorsFillError(doing string, err error) error {
	if ReadSQLState(err).Is(pgerrcode.LockNotAvailable) {
		return fmt.Errorf("%w: %w", ErrSearchVectorsFillHeld, err)
	}
	return fmt.Errorf("%s: %w", doing, err)
}
