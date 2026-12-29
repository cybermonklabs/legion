package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
)

// ErrSearchVectorsFillHeld is an attempt that changed nothing and can run again: a writer holds the
// key of a row of its batch, or another session holds embeddings.
var ErrSearchVectorsFillHeld = errors.New("the fill of the search vectors gave way to a writer or to a lock on embeddings")

// searchVectorsLockTimeout bounds the wait for the lock that creating a trigger needs. The writes
// of embeddings queue behind that wait.
const searchVectorsLockTimeout = 500 * time.Millisecond

const searchVectorsFillBatch = 200

const searchVectorsKinds = `('issue', 'ask_part', 'message_block')`

// A write of the queue's own columns ends at the update trigger's condition, before any key is
// taken. pg_column_toast_chunk_id says whether the vector is the stored one without reading it, and
// is null for a vector that the statement itself brings.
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

func (s *Store) installSearchVectorsTriggers(ctx context.Context) error {
	const standing = `select public.search_vectors_triggers() is not null`
	var stand bool
	if err := s.Pool.QueryRow(ctx, standing).Scan(&stand); err != nil || stand {
		return err
	}
	return pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, fmt.Sprintf(`set local lock_timeout = '%dms'`, searchVectorsLockTimeout.Milliseconds())); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `lock table public.embeddings in share row exclusive mode`); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, standing).Scan(&stand); err != nil || stand {
			return err
		}
		for _, trigger := range searchVectorsTriggers {
			for _, statement := range []string{
				`drop trigger if exists ` + trigger.name + ` on public.embeddings`,
				`create trigger ` + trigger.name + ` ` + trigger.when + ` execute function public.search_vectors_follow()`,
				`alter table public.embeddings enable always trigger ` + trigger.name,
			} {
				if _, err := tx.Exec(ctx, statement); err != nil {
					return fmt.Errorf("%s: %w", trigger.name, err)
				}
			}
		}
		return nil
	})
}

// StartSearchVectorsFill makes the fill ready to run: it installs the triggers and, where the
// fill's place was reached under other triggers than those that now stand, starts it from the first
// row. A fill that a stop of the server cut off goes on from its place. It answers whether the copy
// is switched off, and then it does nothing.
func (s *Store) StartSearchVectorsFill(ctx context.Context) (paused bool, err error) {
	if err := s.Pool.QueryRow(ctx, `select paused from public.search_vectors_fill where singleton`).Scan(&paused); err != nil || paused {
		return paused, err
	}
	if err := s.installSearchVectorsTriggers(ctx); err != nil {
		return false, searchVectorsFillError("install the search vectors' triggers", err)
	}
	if _, err := s.Pool.Exec(ctx, `update public.search_vectors_fill set kind = '', id = '', ready = false, triggers = public.search_vectors_triggers()
		where singleton and triggers is distinct from public.search_vectors_triggers()`); err != nil {
		return false, fmt.Errorf("start the search vectors' fill: %w", err)
	}
	return false, nil
}

// SearchVectorsFillBatch is what one batch of the fill did: how many copies it wrote or removed,
// how much the database wrote to its log meanwhile, and whether the fill has passed its last row.
type SearchVectorsFillBatch struct {
	Written  int64
	WALBytes int64
	Done     bool
}

// FillSearchVectorsBatch makes the next rows of search_vectors equal to embeddings.
func (s *Store) FillSearchVectorsBatch(ctx context.Context) (SearchVectorsFillBatch, error) {
	var batch SearchVectorsFillBatch
	var start string
	if err := s.Pool.QueryRow(ctx, `select pg_current_wal_insert_lsn()::text`).Scan(&start); err != nil {
		return batch, fmt.Errorf("read the log's place before a batch of the search vectors: %w", err)
	}
	if err := s.Pool.QueryRow(ctx, `select written, done from public.search_vectors_fill_batch($1)`, searchVectorsFillBatch).Scan(&batch.Written, &batch.Done); err != nil {
		return batch, searchVectorsFillError("fill the search vectors", err)
	}
	if err := s.Pool.QueryRow(ctx, `select pg_wal_lsn_diff(pg_current_wal_insert_lsn(), $1::pg_lsn)::bigint`, start).Scan(&batch.WALBytes); err != nil {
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
