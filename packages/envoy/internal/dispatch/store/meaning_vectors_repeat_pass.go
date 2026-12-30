package store

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/metrics"
)

const meaningVectorRepeatPassBudget = 50 * time.Second

const meaningVectorRepeatBatch = 100

const meaningVectorRepeatStatementBound = 5 * time.Second

var meaningVectorRepeatBounds = `set local lock_timeout = '100ms'; ` + StatementTimeoutSetting(meaningVectorRepeatStatementBound)

var meaningVectorRepeatOwedSQL = `select coalesce(array_agg(o.key) filter (where not o.waits), '{}'),
		coalesce(array_agg(o.key) filter (where o.waits and exists (select from public.meaning_vectors_fill f where f.singleton and f.done)), '{}')
	from (select p.key, not (` + meaningVectorPartitionHasGraph("public.meaning_vectors_partition_name(p.key)") + ` or ` + HiddenProjectSQL + `) as waits
		from public.projects p where not (` + meaningVectorsMove + `)) o`

const meaningVectorRepeatBatchSQL = `select q.project_key, q.kind, q.owner_id, array_agg(q.id order by q.id)
	from public.meaning_vectors_repeat_queue q
	where (q.project_key = any(coalesce($1::text[], '{}') || $4::text[]) or q.project_key is null) and q.id <> all(coalesce($2::bigint[], '{}'))
	group by q.project_key, q.kind, q.owner_id
	order by coalesce(q.project_key = any($4::text[]), false), min(q.id) limit $3`

const meaningVectorRepeatBacklogSQL = `select count(*) from public.meaning_vectors_repeat_queue`

const meaningVectorRepeatFailedLine = "dispatch: marking a meaning vector owner's repeated windows failed; the pass goes on with the owners after it, and this one stays queued for a later pass"

type queuedRepeatOwner struct {
	project     *string
	kind, owner string
	ids         []int64
}

// MarkMeaningVectorRepeats keeps text_repeat for each owner meaning_vectors_repeat_queue names,
// in a short transaction of its own (meaning_vectors_set_repeats, migration 20261223070001), for up
// to meaningVectorRepeatPassBudget, and answers how many owners it marked. It takes owners of a
// partition that has had its first graph build, owners of a hidden project (HiddenProjectSQL),
// which has no graph, and owners the queue names with no project. Behind all of these, and only once
// the fill is done, it takes the owners of a public project with no graph: that project's next graph
// build sets all its marks (BuildMeaningVectorIndexes), but it can be hours away, and until then an
// exact read leaves out a window whose mark is out of date. An owner of a project whose vectors
// move, one a writer or that build holds, and one whose marking fails, stays queued for a later pass
// while this one goes on. The caller holds the maintenance sweep's lease.
// The pass records on pool how many rows still wait, for the gauge
// RegisterMeaningVectorRepeatMetrics registers.
func MarkMeaningVectorRepeats(ctx context.Context, pool *Pool) (marked int, err error) {
	ctx, cancel := context.WithTimeout(ctx, meaningVectorRepeatPassBudget)
	defer cancel()
	var owed, last []string
	if err := pool.QueryRow(ctx, meaningVectorRepeatOwedSQL).Scan(&owed, &last); err != nil {
		return 0, fmt.Errorf("read the partitions the repeat pass keeps: %w", err)
	}
	var skipped []int64
	for {
		rows, err := pool.Query(ctx, meaningVectorRepeatBatchSQL, owed, skipped, meaningVectorRepeatBatch, last)
		if err != nil {
			return marked, fmt.Errorf("read the repeat queue: %w", err)
		}
		batch, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (queuedRepeatOwner, error) {
			var q queuedRepeatOwner
			err := row.Scan(&q.project, &q.kind, &q.owner, &q.ids)
			return q, err
		})
		if err != nil {
			return marked, fmt.Errorf("read the repeat queue: %w", err)
		}
		if len(batch) == 0 {
			break
		}
		for _, queued := range batch {
			if deadline, ok := ctx.Deadline(); ok && time.Until(deadline) < meaningVectorRepeatStatementBound {
				return marked, pool.noteRepeatBacklog(ctx)
			}
			done, err := markOwnerRepeats(ctx, pool, queued)
			if err != nil {
				return marked, err
			}
			if !done {
				skipped = append(skipped, queued.ids...)
				continue
			}
			marked++
		}
	}
	return marked, pool.noteRepeatBacklog(ctx)
}

func markOwnerRepeats(ctx context.Context, pool *Pool, queued queuedRepeatOwner) (bool, error) {
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return false, fmt.Errorf("begin the repeat pass of %s %s: %w", queued.kind, queued.owner, err)
	}
	defer tx.Rollback(context.Background())
	if _, err := tx.Exec(ctx, meaningVectorRepeatBounds); err != nil {
		return false, fmt.Errorf("bound the repeat pass of %s %s: %w", queued.kind, queued.owner, err)
	}
	keyed := queued.owner
	if queued.kind == "comment_block" {
		keyed = "comment/" + queued.owner
	}
	var held bool
	if err := tx.QueryRow(ctx, `select pg_try_advisory_xact_lock(hashtextextended('meaning_vectors:' || $1 || '/' || $2, 0))`,
		queued.kind, keyed).Scan(&held); err != nil {
		return false, fmt.Errorf("try the key of %s %s: %w", queued.kind, queued.owner, err)
	}
	if !held {
		return false, nil
	}
	project := queued.project
	if project == nil {
		if err := tx.QueryRow(ctx, `select (select o.project_key from public.meaning_vectors_owner($1, $2) o limit 1)`,
			queued.kind, keyed+"#").Scan(&project); err != nil {
			return false, fmt.Errorf("read the project of %s %s: %w", queued.kind, queued.owner, err)
		}
	}
	if project != nil {
		if _, err := tx.Exec(ctx, `select public.meaning_vectors_set_repeats($1, $2, null, null)`, *project, queued.owner); err != nil {
			if ctx.Err() != nil {
				return false, fmt.Errorf("mark the repeats of %s %s: %w", queued.kind, queued.owner, err)
			}
			if !ReadSQLState(err).Is(pgerrcode.LockNotAvailable) {
				slog.Warn(meaningVectorRepeatFailedLine, "project", *project, "kind", queued.kind, "owner", queued.owner, "error", err)
			}
			return false, nil
		}
		var moves bool
		if err := tx.QueryRow(ctx, `select exists (select from public.projects p where p.key = $1 and `+meaningVectorsMove+`)`, *project).Scan(&moves); err != nil {
			return false, fmt.Errorf("read whether the vectors of %s %s move: %w", queued.kind, queued.owner, err)
		}
		if moves {
			return false, nil
		}
	}
	if _, err := tx.Exec(ctx, `delete from public.meaning_vectors_repeat_queue where id = any($1)`, queued.ids); err != nil {
		if ReadSQLState(err).Is(pgerrcode.LockNotAvailable) {
			return false, nil
		}
		return false, fmt.Errorf("delete the queue rows of %s %s: %w", queued.kind, queued.owner, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return false, fmt.Errorf("commit the repeat pass of %s %s: %w", queued.kind, queued.owner, err)
	}
	return true, nil
}

func (p *Pool) noteRepeatBacklog(ctx context.Context) error {
	var backlog int64
	if err := p.QueryRow(ctx, meaningVectorRepeatBacklogSQL).Scan(&backlog); err != nil {
		return fmt.Errorf("count the repeat queue: %w", err)
	}
	p.repeatBacklog.Store(backlog)
	p.repeatBacklogRead.Store(true)
	return nil
}

// RegisterMeaningVectorRepeatMetrics exposes the queue rows that waited after the last repeat pass
// of this process (MarkMeaningVectorRepeats), those of a project with no graph yet among them, and
// no sample before its first pass: a process that never holds the maintenance lease runs none.
func (p *Pool) RegisterMeaningVectorRepeatMetrics(registry *metrics.Registry) {
	registry.NewOptionalGaugeFunc("envoy_dispatch_meaning_vector_repeat_queue_rows",
		"Rows of meaning_vectors_repeat_queue that waited after the last repeat pass of this process, those of a project whose first graph is not built yet among them: owners whose document or comment windows may repeat one another",
		func() (int64, bool) { return p.repeatBacklog.Load(), p.repeatBacklogRead.Load() })
}
