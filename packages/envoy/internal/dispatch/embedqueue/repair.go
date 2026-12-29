package embedqueue

import (
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/upkeep"
)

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

var pickIssuesToRepair = `select 'issue', i.key, s.hash from issues i ` + repairIssueText + repairIssueInputs + `
	and ('issue', i.key) > ($3::text, $4::text) order by i.key limit $2`

var satisfyIssueRepair = `with settled as (
	delete from embedding_queue waiting using embeddings e, issues i ` + repairIssueText + `
		where i.key = any($2) and (waiting.kind,waiting.id) = ('issue',i.key)
		  and (e.kind,e.id,e.embedded_hash) = (waiting.kind,waiting.id,s.hash)
		  and waiting.content_hash is distinct from s.hash
		  and not exists (select from search_upkeep_marks m
		    where m.source = any($1) and m.source = 'issue_text' and m.key = i.key)
		returning i.key, i.project_key, s.body, s.hash
), restored as (
	update embeddings e set text_snapshot = settled.body, content_hash = settled.hash, covers = null,
		project_key = settled.project_key, pending_since = now()
		from settled where e.kind = 'issue' and e.id = settled.key
		  and (e.text_snapshot, e.content_hash, e.covers) is distinct from (settled.body, settled.hash, null::text[])
)
select from settled`

var enqueueIssueRepair = `insert into embedding_queue as waiting (kind, id, text_snapshot, content_hash, project_key)
		select 'issue', i.key, s.body, s.hash, i.project_key
		from (select * from issues where key = any($2)) i ` + repairIssueText + repairIssueInputs + `
		on conflict (kind,id) do update set text_snapshot = excluded.text_snapshot,
			content_hash = excluded.content_hash, project_key = excluded.project_key,
			attempt_count = 0, confirmed_failures = 0, next_attempt_at = now(),
			dead = false, dead_model = null, pending_since = now()
		where waiting.content_hash is distinct from excluded.content_hash`

func coverIssues(ctx context.Context, deps Deps) (int64, bool, error) {
	return coverMutation(ctx, deps, "repair issues", pickIssuesToRepair, []any{upkeep.OwnSources, coverageStatementRows},
		func(tx pgx.Tx, kinds, ids, _ []string) (int64, error) {
			if err := lockVectorRows(ctx, tx, kinds, ids); err != nil {
				return 0, err
			}
			if err := lockQueueItemRows(ctx, tx, kinds, ids); err != nil {
				return 0, err
			}
			settled, err := tx.Exec(ctx, satisfyIssueRepair, upkeep.OwnSources, ids)
			if err != nil {
				return 0, err
			}
			enqueued, err := tx.Exec(ctx, enqueueIssueRepair, upkeep.OwnSources, ids)
			return settled.RowsAffected() + enqueued.RowsAffected(), err
		})
}

const lockQueueItems = `select from embedding_queue q
	join unnest($1::text[], $2::text[]) v(kind, id) using (kind, id)
	order by q.kind, q.id for update of q`

func lockQueueItemRows(ctx context.Context, tx pgx.Tx, kinds, ids []string) error {
	return store.ExecLockWait(ctx, tx, lockQueueItems, kinds, ids)
}

const canClearForeign = `(e.kind <> 'issue'
	or exists (select from embedding_queue q where (q.kind,q.id) = (e.kind,e.id))
	or not exists (select from search_upkeep_marks m
		where m.source = any($4) and m.source = 'issue_text' and m.key = e.id))`

func coverForeignVectors(ctx context.Context, deps Deps) (int64, error) {
	identity := deps.Embedder.Identity()
	const pick = `select e.kind, e.id, e.content_hash from embeddings e
		where e.kind = any($1) and e.embedding is not null and e.model is distinct from $2
		  and ` + canClearForeign + ` and (e.kind, e.id) > ($5::text, $6::text) order by e.kind,e.id limit $3`
	dropped, _, err := coverMutation(ctx, deps, "clear foreign vectors", pick, []any{coverageKinds, identity, coverageStatementRows, upkeep.OwnSources},
		func(tx pgx.Tx, kinds, ids, hashes []string) (int64, error) {
			if err := lockVectorRows(ctx, tx, kinds, ids); err != nil {
				return 0, err
			}
			if err := lockQueueItemRows(ctx, tx, kinds, ids); err != nil {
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
			_, err = tx.Exec(ctx, `insert into embedding_queue (kind, id, text_snapshot, content_hash, covers, project_key)
				select e.kind, e.id, e.text_snapshot, e.content_hash, e.covers, e.project_key
				from embeddings e join unnest($1::text[], $2::text[]) v(kind, id) using (kind,id)
				on conflict (kind,id) do nothing`, kinds, ids)
			return int64(len(ids)), err
		})
	return dropped, err
}

func coverForeignDead(ctx context.Context, deps Deps) (int64, error) {
	identity := deps.Embedder.Identity()
	const pick = `select kind, id, content_hash from embedding_queue
		where kind = any($1) and dead and dead_model is distinct from $2
		  and (kind, id) > ($4::text, $5::text) order by kind,id limit $3`
	readmitted, _, err := coverMutation(ctx, deps, "readmit foreign dead rows", pick, []any{coverageKinds, identity, coverageStatementRows},
		func(tx pgx.Tx, kinds, ids, hashes []string) (int64, error) {
			if err := lockQueuedRows(ctx, tx, kinds, ids, hashes); err != nil {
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
	return readmitted, err
}

func coverDeadBlank(ctx context.Context, deps Deps) (int64, bool, error) {
	pick := `select kind, id, content_hash from embedding_queue where kind = any($1) and dead and ` +
		nothingToEmbed("text_snapshot") + ` and (kind, id) > ($3::text, $4::text) order by kind,id limit $2`
	var total int64
	var skipped bool
	var after pendingRow
	for {
		rows, err := coverageItems(ctx, deps.Store.Pool, pick, coverageKinds, coverageStatementRows, after.kind, after.id)
		if err != nil {
			return total, skipped, err
		}
		n, held, err := storeQueued(ctx, deps, rows, nil, true)
		if err != nil {
			return total, skipped, err
		}
		total += int64(n)
		skipped = skipped || held != 0
		if len(rows) < coverageStatementRows {
			return total, skipped, nil
		}
		after = rows[len(rows)-1]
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
	mutate func(tx pgx.Tx, kinds, ids, hashes []string) (int64, error)) (int64, bool, error) {
	var total int64
	var skipped bool
	var after pendingRow
	for {
		var selected, took int
		var changed int64
		err := deps.writeHeld(ctx, func(tx pgx.Tx) error {
			selected, took, changed = 0, 0, 0
			rows, err := coverageItems(ctx, tx, pick, append(slices.Clip(args), after.kind, after.id)...)
			if err != nil || len(rows) == 0 {
				return err
			}
			selected, after = len(rows), rows[len(rows)-1]
			kept, err := lockItems(ctx, tx, rows)
			if err != nil {
				return err
			}
			if took = len(kept); took == 0 {
				return nil
			}
			kinds, ids, hashes := itemKeys(keepOnly(rows, kept))
			changed, err = mutate(tx, kinds, ids, hashes)
			return err
		})
		if err != nil {
			return total, skipped, fmt.Errorf("coverage pass: %s: %w", step, err)
		}
		if changed != 0 {
			total += changed
			deps.signalEnqueued()
		}
		skipped = skipped || took < selected
		if selected < coverageStatementRows {
			return total, skipped, nil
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

func recordSources(ctx context.Context, database *store.Store) (int64, error) {
	var recorded int64
	for {
		rows, err := recordSourcesPage(ctx, database)
		if err != nil || rows == 0 {
			return recorded, err
		}
		recorded += rows
	}
}

func recordSourcesPage(ctx context.Context, database *store.Store) (rows int64, err error) {
	err = pgx.BeginTxFunc(ctx, database.Pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		kept, err := upkeep.HoldKeptTriggers(ctx, tx)
		if err != nil || !kept {
			return err
		}
		tag, err := tx.Exec(ctx, recordIssueSources, coverageStatementRows)
		rows = tag.RowsAffected()
		return err
	})
	return rows, err
}
