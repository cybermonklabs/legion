package embedqueue

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/upkeep"
)

// A pending issue text mark belongs to upkeep: it must record each owed enqueue, not just the
// latest text. Repair only items for which no outstanding mark can do that work.
const repairIssueInputs = `
	left join embedding_queue q on q.kind = 'issue' and q.id = i.key
	left join embeddings e on e.kind = 'issue' and e.id = i.key
	where not exists (select from search_upkeep_marks m
		where m.source = any($1) and m.source = 'issue_text' and m.key = i.key)
	  and case when q.id is not null then q.content_hash is distinct from s.hash
	       when e.embedded_hash = s.hash then false
	       when e.id is not null then true
	       else s.body ~ ` + somethingToEmbedPattern + ` end`

var repairIssueText = `cross join lateral (
	select body, ` + contentHash("body") + ` as hash
	from (select ` + issueText + ` as body) x
) s`

var pickIssuesToRepair = `select 'issue', i.key, s.hash from issues i ` + repairIssueText + repairIssueInputs + ` order by i.key limit $2`

var satisfyIssueRepair = `delete from embedding_queue waiting using embeddings e, issues i ` + repairIssueText + `
		where i.key = any($2) and (waiting.kind,waiting.id) = ('issue',i.key)
		  and (e.kind,e.id,e.embedded_hash) = (waiting.kind,waiting.id,s.hash)
		  and waiting.content_hash is distinct from s.hash
		  and not exists (select from search_upkeep_marks m
		    where m.source = any($1) and m.source = 'issue_text' and m.key = i.key)`

var enqueueIssueRepair = `insert into embedding_queue as waiting (kind, id, text_snapshot, content_hash, project_key)
		select 'issue', i.key, s.body, s.hash, i.project_key
		from (select * from issues where key = any($2)) i ` + repairIssueText + repairIssueInputs + `
		on conflict (kind,id) do update set text_snapshot = excluded.text_snapshot,
			content_hash = excluded.content_hash, project_key = excluded.project_key,
			attempt_count = 0, confirmed_failures = 0, next_attempt_at = now(),
			dead = false, dead_model = null, pending_since = now()
		where waiting.content_hash is distinct from excluded.content_hash`

func coverIssues(ctx context.Context, deps Deps) (int64, error) {
	return coverMutation(ctx, deps, "repair issues", pickIssuesToRepair, []any{upkeep.OwnSources, coverageStatementRows},
		func(tx pgx.Tx, kinds, ids, _ []string) (int64, error) {
			if err := store.ExecLockWait(ctx, tx, lockQueueItems, kinds, ids); err != nil {
				return 0, err
			}
			deleted, err := tx.Exec(ctx, satisfyIssueRepair, upkeep.OwnSources, ids)
			if err != nil {
				return 0, err
			}
			enqueued, err := tx.Exec(ctx, enqueueIssueRepair, upkeep.OwnSources, ids)
			return deleted.RowsAffected() + enqueued.RowsAffected(), err
		})
}

// lockQueueItems takes the queue rows of a take by item, a wait that lifts only the session's
// default statement_timeout (store.ExecLockWait), as lockQueueRows does.
const lockQueueItems = `select from embedding_queue q
	join unnest($1::text[], $2::text[]) v(kind, id) using (kind, id)
	order by q.kind, q.id for update of q`

// If the kept triggers already wrote a new issue hash, its mark must reach the
// queue before this pass can clear the old vector. Otherwise the clear would
// enqueue the current text ahead of the worker and hide an owed write from it.
const canClearForeign = `(e.kind <> 'issue'
	or exists (select from embedding_queue q where (q.kind,q.id) = (e.kind,e.id))
	or not exists (select from search_upkeep_marks m
		where m.source = any($4) and m.source = 'issue_text' and m.key = e.id))`

func coverForeignVectors(ctx context.Context, deps Deps) (int64, error) {
	identity := deps.Embedder.Identity()
	const pick = `select e.kind, e.id, e.content_hash from embeddings e
		where e.kind = any($1) and e.embedding is not null and e.model is distinct from $2
		  and ` + canClearForeign + ` order by e.kind,e.id limit $3`
	return coverMutation(ctx, deps, "clear foreign vectors", pick, []any{coverageKinds, identity, coverageStatementRows, upkeep.OwnSources},
		func(tx pgx.Tx, kinds, ids, hashes []string) (int64, error) {
			if err := store.ExecLockWait(ctx, tx, lockVectors, kinds, ids); err != nil {
				return 0, err
			}
			if err := store.ExecLockWait(ctx, tx, lockQueueItems, kinds, ids); err != nil {
				return 0, err
			}
			cleared, err := tx.Query(ctx, `update embeddings e
				set embedding = null, model = null, embedded_hash = null, embedded_at = null
				from unnest($1::text[], $2::text[], $3::text[]) v(kind, id, content_hash)
				where (e.kind,e.id,e.content_hash) = (v.kind,v.id,v.content_hash)
				  and e.embedding is not null and e.model is distinct from $5 and `+canClearForeign+`
				  returning e.kind, e.id`, kinds, ids, hashes, upkeep.OwnSources, identity)
			if err != nil {
				return 0, err
			}
			kinds, ids = kinds[:0], ids[:0]
			for cleared.Next() {
				var kind, id string
				if err := cleared.Scan(&kind, &id); err != nil {
					cleared.Close()
					return 0, err
				}
				kinds, ids = append(kinds, kind), append(ids, id)
			}
			if err := cleared.Err(); err != nil || len(ids) == 0 {
				return 0, err
			}
			// A newer queued text takes precedence and keeps its existing retry state and age.
			_, err = tx.Exec(ctx, `insert into embedding_queue (kind, id, text_snapshot, content_hash, covers, project_key)
				select e.kind, e.id, e.text_snapshot, e.content_hash, e.covers, e.project_key
				from embeddings e join unnest($1::text[], $2::text[]) v(kind, id) using (kind,id)
				on conflict (kind,id) do nothing`, kinds, ids)
			return int64(len(ids)), err
		})
}

func coverForeignDead(ctx context.Context, deps Deps) (int64, error) {
	identity := deps.Embedder.Identity()
	const pick = `select kind, id, content_hash from embedding_queue
		where kind = any($1) and dead and dead_model is distinct from $2 order by kind,id limit $3`
	return coverMutation(ctx, deps, "readmit foreign dead rows", pick, []any{coverageKinds, identity, coverageStatementRows},
		func(tx pgx.Tx, kinds, ids, hashes []string) (int64, error) {
			if err := store.ExecLockWait(ctx, tx, lockQueueRows, kinds, ids, hashes); err != nil {
				return 0, err
			}
			tag, err := tx.Exec(ctx, `update embedding_queue q
				set dead = false, dead_model = null, confirmed_failures = 0, attempt_count = 0,
				    next_attempt_at = now(), pending_since = now()
				from unnest($1::text[], $2::text[], $3::text[]) v(kind, id, content_hash)
				where (q.kind,q.id,q.content_hash) = (v.kind,v.id,v.content_hash) and q.dead and q.dead_model is distinct from $4`,
				kinds, ids, hashes, identity)
			return tag.RowsAffected(), err
		})
}

func coverDeadBlank(ctx context.Context, deps Deps) (int64, error) {
	pick := `select kind, id, content_hash from embedding_queue where kind = any($1) and dead and ` +
		nothingToEmbed("text_snapshot") + ` order by kind,id limit $2`
	var total int64
	for {
		rows, err := coverageItems(ctx, deps.Store.Pool, pick, coverageKinds, coverageStatementRows)
		if err != nil {
			return total, err
		}
		n, err := storeQueued(ctx, deps, rows, nil, true)
		if err != nil {
			return total, err
		}
		total += int64(n)
		if n == 0 || len(rows) < coverageStatementRows {
			return total, nil
		}
	}
}

func coverageItems(ctx context.Context, db store.Queryer, query string, args ...any) ([]pendingRow, error) {
	result, err := db.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(result, func(row pgx.CollectableRow) (pendingRow, error) {
		var item pendingRow
		err := row.Scan(&item.kind, &item.id, &item.contentHash)
		return item, err
	})
}

func coverMutation(ctx context.Context, deps Deps, step, pick string, args []any,
	mutate func(tx pgx.Tx, kinds, ids, hashes []string) (int64, error)) (int64, error) {
	var total int64
	for {
		var selected int
		var changed int64
		err := deps.writeHeld(ctx, func(tx pgx.Tx) error {
			rows, err := coverageItems(ctx, tx, pick, args...)
			selected = len(rows)
			if err != nil || selected == 0 {
				return err
			}
			if err := lockItems(ctx, tx, rows); err != nil {
				return err
			}
			kinds, ids, hashes := itemKeys(rows)
			changed, err = mutate(tx, kinds, ids, hashes)
			return err
		})
		if err != nil {
			return total, fmt.Errorf("coverage pass: %s: %w", step, err)
		}
		if changed != 0 {
			total += changed
			deps.signalEnqueued()
		}
		if selected < coverageStatementRows || changed == 0 {
			return total, nil
		}
	}
}

func recordKeptSources(ctx context.Context, deps Deps) (int64, error) {
	gate, err := upkeep.ReadGate(ctx, deps.Store.Pool)
	if err != nil || !gate.On || !gate.KeptTriggers {
		return 0, err
	}
	return recordSources(ctx, deps.Store)
}

// The source cache serves only the release before's refresh and recount. It writes no vector
// or queue row, and a cache entry describes all inputs it read, so a concurrent edit invalidates it.
func recordSources(ctx context.Context, database *store.Store) (int64, error) {
	var recorded int64
	for {
		tag, err := database.Pool.Exec(ctx, recordIssueSources, coverageStatementRows)
		if err != nil || tag.RowsAffected() == 0 {
			return recorded, err
		}
		recorded += tag.RowsAffected()
	}
}
