package store

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/metrics"
)

// meaningVectorRepeatPassBudget bounds one pass of MarkMeaningVectorRepeats, which the maintenance
// sweep runs once a minute under its lease.
const meaningVectorRepeatPassBudget = 50 * time.Second

// meaningVectorRepeatBatch is how many queued owners one read of meaning_vectors_repeat_queue takes.
const meaningVectorRepeatBatch = 100

// meaningVectorRepeatOwedSQL is each project whose partition has had its first graph build, and so
// whose queued owners the repeat pass takes (meaningVectorPartitionHasGraph).
var meaningVectorRepeatOwedSQL = `select coalesce(array_agg(p.key), '{}') from public.projects p
	where ` + meaningVectorPartitionHasGraph("public.meaning_vectors_partition_name(p.key)")

// meaningVectorRepeatBatchSQL reads up to $3 owners the queue names for a project of $1, or with no
// project, leaving out the queue rows of $2, each with the ids of its queue rows, oldest first.
const meaningVectorRepeatBatchSQL = `select q.project_key, q.kind, q.owner_id, array_agg(q.id order by q.id)
	from public.meaning_vectors_repeat_queue q
	where (q.project_key = any(coalesce($1::text[], '{}')) or q.project_key is null) and q.id <> all(coalesce($2::bigint[], '{}'))
	group by q.project_key, q.kind, q.owner_id
	order by min(q.id) limit $3`

// meaningVectorRepeatBacklogSQL counts the queue rows the repeat pass owes ($1 as in
// meaningVectorRepeatBatchSQL).
const meaningVectorRepeatBacklogSQL = `select count(*) from public.meaning_vectors_repeat_queue
	where project_key = any(coalesce($1::text[], '{}')) or project_key is null`

// queuedRepeatOwner is one owner the repeat queue names, with the ids of its rows.
type queuedRepeatOwner struct {
	project     *string
	kind, owner string
	ids         []int64
}

// MarkMeaningVectorRepeats keeps text_repeat for each owner meaning_vectors_repeat_queue names,
// in a short transaction of its own (meaning_vectors_set_repeats, migration 20261223070001), for up
// to meaningVectorRepeatPassBudget, and answers how many owners it marked. It takes only owners of
// a partition that has had its first graph build, and owners the queue names with no project:
// before a partition's first build, BuildMeaningVectorIndexes sets every mark of the partition and
// deletes those queue rows. An owner a writer holds stays queued for a later pass. The caller holds
// the maintenance sweep's lease. The pass records the backlog it leaves on pool, for the gauge
// RegisterMeaningVectorRepeatMetrics registers.
func MarkMeaningVectorRepeats(ctx context.Context, pool *Pool) (marked int, err error) {
	ctx, cancel := context.WithTimeout(ctx, meaningVectorRepeatPassBudget)
	defer cancel()
	var owed []string
	if err := pool.QueryRow(ctx, meaningVectorRepeatOwedSQL).Scan(&owed); err != nil {
		return 0, fmt.Errorf("read the partitions the repeat pass keeps: %w", err)
	}
	var busy []int64
	for {
		rows, err := pool.Query(ctx, meaningVectorRepeatBatchSQL, owed, busy, meaningVectorRepeatBatch)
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
			if deadline, ok := ctx.Deadline(); ok && time.Until(deadline) < meaningVectorOwnerRepairStatementBound {
				return marked, pool.noteRepeatBacklog(ctx, owed)
			}
			done, err := markOwnerRepeats(ctx, pool, queued)
			if err != nil {
				return marked, err
			}
			if !done {
				busy = append(busy, queued.ids...)
				continue
			}
			marked++
		}
	}
	return marked, pool.noteRepeatBacklog(ctx, owed)
}

// markOwnerRepeats sets queued's marks and deletes its queue rows in one transaction, and answers
// false, having changed nothing, where a writer of the owner holds the owner's key: the writers
// hold it shared, so the pass tries it exclusively, without waiting, as the fill does.
func markOwnerRepeats(ctx context.Context, pool *Pool, queued queuedRepeatOwner) (bool, error) {
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return false, fmt.Errorf("begin the repeat pass of %s %s: %w", queued.kind, queued.owner, err)
	}
	defer tx.Rollback(context.Background())
	if _, err := tx.Exec(ctx, meaningVectorOwnerRepairBounds); err != nil {
		return false, fmt.Errorf("bound the repeat pass of %s %s: %w", queued.kind, queued.owner, err)
	}
	// The key and meaning_vectors_owner name an owner by its window ids' first part, which holds
	// comment/ before a comment's id.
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
			return false, fmt.Errorf("mark the repeats of %s %s: %w", queued.kind, queued.owner, err)
		}
	}
	if _, err := tx.Exec(ctx, `delete from public.meaning_vectors_repeat_queue where id = any($1)`, queued.ids); err != nil {
		return false, fmt.Errorf("delete the queue rows of %s %s: %w", queued.kind, queued.owner, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return false, fmt.Errorf("commit the repeat pass of %s %s: %w", queued.kind, queued.owner, err)
	}
	return true, nil
}

// noteRepeatBacklog records on p the queue rows the repeat pass owes once a pass ends.
func (p *Pool) noteRepeatBacklog(ctx context.Context, owed []string) error {
	var backlog int64
	if err := p.QueryRow(ctx, meaningVectorRepeatBacklogSQL, owed).Scan(&backlog); err != nil {
		return fmt.Errorf("count the repeat queue: %w", err)
	}
	p.repeatBacklog.Store(backlog)
	p.repeatBacklogRead.Store(true)
	return nil
}

// RegisterMeaningVectorRepeatMetrics exposes the queue rows the last repeat pass of this process
// left owed (MarkMeaningVectorRepeats), and no sample before its first: a process that never holds
// the maintenance lease runs no pass.
func (p *Pool) RegisterMeaningVectorRepeatMetrics(registry *metrics.Registry) {
	registry.NewOptionalGaugeFunc("envoy_dispatch_meaning_vector_repeat_queue_rows",
		"Rows of meaning_vectors_repeat_queue the last repeat pass of this process left for a later pass: owners whose document or comment windows may repeat one another in their graph",
		func() (int64, bool) { return p.repeatBacklog.Load(), p.repeatBacklogRead.Load() })
}
