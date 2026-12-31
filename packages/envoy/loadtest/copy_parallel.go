package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"slices"
	"sync"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	copyWriteWorkers    = 24
	copyWriteShardBytes = 256 << 20
	copyWriteShards     = 1024
)

// copyQuietTables are the tables the multiply writes with their "after" triggers off, but for those
// that count rows for search coverage. Each of the others writes rows the copy writes from its own
// source rows, empties after the multiply, or writes in bulk (copyBulkWrites, rebuild). A call for
// each row takes longer than the row, and its writes of one issue's or document's row make the
// connections that share a table wait for each other.
var copyQuietTables = []string{
	"artifact_deletions", "artifact_versions", "artifacts", "asks", "block_refs", "check_results", "comment_block_refs", "comment_blocks",
	"comment_deliveries", "comment_mentions", "comments", "document_blocks", "document_search", "embeddings", "events", "file_text",
	"graph_nodes", "graph_tuples", "issue_sessions", "legion_observations", "messages", "refs",
}

const copyQuietTriggersSQL = `select c.relname::text as table_name, t.tgname::text as name, t.tgenabled::text as enabled
	from pg_trigger t join pg_class c on c.oid = t.tgrelid join pg_proc p on p.oid = t.tgfoid
	where c.relnamespace = 'public'::regnamespace and not t.tgisinternal and t.tgenabled <> 'D'
	  and (c.relname = any($1::text[]) and t.tgtype & 2 = 0 and p.prosrc not like '%search_coverage_deltas%' or t.tgname = any($2::text[]))`

// copyLeftOnSQL lists the triggers that are on and may not be while replicas are written: those that
// the multiply pauses, and each that runs before an insert into a table whose rule names an order
// boundary ($3), since another schema can compute the boundary under another name.
const copyLeftOnSQL = copyQuietTriggersSQL + `
	union select c.relname::text, t.tgname::text, t.tgenabled::text from pg_trigger t join pg_class c on c.oid = t.tgrelid
	where c.relnamespace = 'public'::regnamespace and not t.tgisinternal and t.tgenabled <> 'D' and t.tgtype & 6 = 6 and c.relname = any($3::text[])`

func copyVectorTriggers() []string {
	var names []string
	for _, vector := range copyTextVectors {
		names = append(names, vector.trigger)
	}
	return names
}

// copyOwedTriggers owe an issue a settle of its check states for each review of its Verification. A
// replica's review is its source's, and check_state_serials holds what the source owes.
var copyOwedTriggers = []string{"check_states_owe_verification_approval"}

var copyReviewPinTriggers = []string{"artifact_reviews_content_sha256_insert"}

// copyWrittenVersionTriggers fill in the version a comment or an ask was written at
// (written_version) where its insert names none, from what its document or its approval request says
// now. A replica's is its source's, and a source that names none does not know it.
var copyWrittenVersionTriggers = []string{"asks_written_version", "comments_written_version"}

// copyBoundaryTriggers names, by table, the trigger that computes an order boundary
// (EventBoundaryCols) before each insert, from the events the copy holds by then, and so would write
// over the boundary a replica takes from its source.
var copyBoundaryTriggers = map[string]string{"workflow_run_launches": "workflow_run_launch_team_lifecycle"}

// namedTriggers are the triggers that the multiply pauses by name. One that computes an order
// boundary is among them only where the multiply maps that boundary: elsewhere its pause would leave
// a replica the source's own number.
func (mp *copyMultiplier) namedTriggers() []string {
	names := slices.Concat(copyVectorTriggers(), copyOwedTriggers, copyReviewPinTriggers, copyStepOrderTriggers, copyUpkeepTriggers, copyWrittenVersionTriggers)
	for _, table := range mp.boundaries {
		names = append(names, copyBoundaryTriggers[table])
	}
	return names
}

var copyStepOrderTriggers = []string{"workflow_step_link_insert", "workflow_step_node_insert"}

// copyUpkeepTriggers mark the inserted rows for the server's search upkeep. That of issues also locks
// each issue's row of search_upkeep_window_slots until its shard commits. The copy empties the marks,
// and the server counts the replicas in its first count (settleNewerTables).
var copyUpkeepTriggers = []string{"search_upkeep_handoffs_insert", "search_upkeep_issues_insert"}

// pauseQuietTriggers commits the triggers' pause, which every connection of the multiply then
// reads, and keeps the mode of each for resumeQuietTriggers.
func (mp *copyMultiplier) pauseQuietTriggers(ctx context.Context) error {
	paused, err := mp.runStep(ctx, copyStepPause, "", 0, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "create table loadtest_copy.paused_triggers (table_name text, name text, enabled text)"); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "insert into loadtest_copy.paused_triggers "+copyQuietTriggersSQL, copyQuietTables, mp.namedTriggers()); err != nil {
			return fmt.Errorf("list the triggers the multiply pauses: %w", err)
		}
		if err := eachPausedTrigger(ctx, tx, copyPausedTable, func(p pausedTrigger) string { return "disable" }); err != nil {
			return err
		}
		left, err := mp.leftOn(ctx, tx, "")
		if err != nil || left == "" {
			return err
		}
		return fmt.Errorf("the multiply does not know how to pause %s, which runs before an insert into a table whose copy rule names an order boundary (EventBoundaryCols), so a replica's boundary would be that trigger's and not its source's: name the boundary's column in the rule and its trigger in copyBoundaryTriggers as this schema does", left)
	})
	if err != nil || paused {
		return err
	}
	return mp.refuseShorterPause(ctx)
}

// refuseShorterPause refuses to go on from a pause that another program made and that left on a
// trigger this one pauses. It does not pause that trigger now, since a replica written meanwhile can
// hold what it wrote. Once the triggers are on again, paused_triggers alone says which were off; the
// copy drops it with its last replica rows written and checked.
func (mp *copyMultiplier) refuseShorterPause(ctx context.Context) error {
	on, err := mp.progress.done(ctx, copyStepResume, "", 0)
	if err != nil {
		return err
	}
	where := ""
	if on {
		var recorded bool
		if err := mp.db.Pool.QueryRow(ctx, "select to_regclass('loadtest_copy.paused_triggers') is not null").Scan(&recorded); err != nil || !recorded {
			return err
		}
		where = " where (table_name, name) not in (select table_name, name from loadtest_copy.paused_triggers)"
	}
	left, err := mp.leftOn(ctx, mp.db.Pool, where)
	if err != nil || left == "" {
		return err
	}
	return fmt.Errorf("the copy's step %s left on %s, which this program pauses while it writes replicas, so a replica can hold what those triggers wrote: copy the dump again from its start", copyStepPause, left)
}

func (mp *copyMultiplier) leftOn(ctx context.Context, q interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, where string) (string, error) {
	var bounded []string
	for table, rule := range copyRules {
		if len(rule.EventBoundaryCols) > 0 {
			bounded = append(bounded, table)
		}
	}
	var left string
	if err := q.QueryRow(ctx, "select coalesce(string_agg(table_name || '.' || name, ', ' order by table_name, name), '') from ("+copyLeftOnSQL+") t"+where,
		copyQuietTables, mp.namedTriggers(), bounded).Scan(&left); err != nil {
		return "", fmt.Errorf("read the triggers that the multiply's pause left on: %w", err)
	}
	return left, nil
}

func (mp *copyMultiplier) resumeQuietTriggers(ctx context.Context) error {
	_, err := mp.runStep(ctx, copyStepResume, "", 0, func(tx pgx.Tx) error {
		return eachPausedTrigger(ctx, tx, copyPausedTable, pausedTrigger.mode)
	})
	return err
}

const copyPausedTable = "loadtest_copy.paused_triggers"

func eachPausedTrigger(ctx context.Context, tx pgx.Tx, from string, mode func(pausedTrigger) string) error {
	rows, err := tx.Query(ctx, "select table_name, name, enabled from "+from+" order by 1, 2")
	if err != nil {
		return err
	}
	paused, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (pausedTrigger, error) {
		var p pausedTrigger
		return p, row.Scan(&p.table, &p.name, &p.enabled)
	})
	if err != nil {
		return err
	}
	for _, p := range paused {
		if err := p.alter(ctx, tx, mode(p)); err != nil {
			return err
		}
	}
	return nil
}

// setKeyTriggers turns each key trigger that the schema holds now off for every session, or on in the
// normal mode. The copy records no mode: a source has each in the normal one (keyTriggersAmiss), and a
// migration between a stop and the next start can add a key trigger or drop one.
//
// It stands in a file outside copyScrubSources, so a change to it leaves each finished copy valid.
func setKeyTriggers(ctx context.Context, db interface {
	Begin(context.Context) (pgx.Tx, error)
}, on bool) error {
	action, set := "disable", "D"
	if on {
		action, set = "enable", "O"
	}
	return pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error {
		if err := eachPausedTrigger(ctx, tx, "("+copyKeyTriggersSQL+") t where enabled <> '"+set+"'", func(pausedTrigger) string { return action }); err != nil {
			return fmt.Errorf("%s the triggers that fill stored keys: %w", action, err)
		}
		return nil
	})
}

// keyTriggersAmiss names each key trigger that is off or in another mode than the normal one, and each such
// trigger that counts the writes of embeddings, which the fill of the stored keys turns off and on.
func keyTriggersAmiss(ctx context.Context, pool *store.Pool) (string, error) {
	var amiss string
	if err := pool.QueryRow(ctx, `select coalesce(string_agg(table_name || '.' || name, ', ' order by table_name, name), '')
		from (select table_name, name, enabled from (`+copyKeyTriggersSQL+`) k union all `+copyWriteCountTriggersSQL+`) t where enabled <> 'O'`).Scan(&amiss); err != nil {
		return "", fmt.Errorf("read the modes of the triggers that fill stored keys: %w", err)
	}
	return amiss, nil
}

// copyShard is the rows of a table's source list in a range of its blocks. The list holds the
// table's keys in the order its rows are stored in, so a shard reads neighbouring rows.
type copyShard struct {
	table      string
	number     int
	from, upto int64
}

func (s copyShard) where(list string) string {
	return fmt.Sprintf("%s.ctid >= '(%d,0)'::tid and %s.ctid < '(%d,0)'::tid", list, s.from, list, s.upto)
}

// cutShards records the shards of a table for one use before any replica is written, since events
// has no list of its own and grows with its replicas. Without blocks a shard's rows take
// copyWriteShardBytes with their indexes.
func (mp *copyMultiplier) cutShards(ctx context.Context, tx pgx.Tx, use, table string, blocks int64) error {
	_, err := tx.Exec(ctx, `insert into loadtest_copy.shards (use, table_name, number, from_block, upto_block)
		select $1, $2, n, n * z.blocks, (n + 1) * z.blocks
		from (select l.pages, case when $4::bigint > 0 then $4::bigint else
				ceil(l.pages::numeric / least($6::bigint, greatest(1, l.bytes / $5::bigint)))::bigint end as blocks
			from (select pg_relation_size($3::regclass) / current_setting('block_size')::bigint as pages,
				(select coalesce(sum(pg_total_relation_size(p.oid)), 0)::bigint from (
					select ('public.' || quote_ident($2))::regclass::oid union select relid from pg_partition_tree(('public.' || quote_ident($2))::regclass)) p (oid)) as bytes) l
			where l.pages > 0) z,
			generate_series(0, (z.pages - 1) / z.blocks) n`, use, table, mp.meta[table].sourceList(), blocks, int64(copyWriteShardBytes), int64(copyWriteShards))
	if err != nil {
		return fmt.Errorf("cut %s into shards: %w", table, err)
	}
	return nil
}

func (mp *copyMultiplier) shards(ctx context.Context, use, table string) ([]copyShard, error) {
	rows, err := mp.db.Pool.Query(ctx, `select number, from_block, upto_block from loadtest_copy.shards where use = $1 and table_name = $2 order by number`, use, table)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (copyShard, error) {
		shard := copyShard{table: table}
		return shard, row.Scan(&shard.number, &shard.from, &shard.upto)
	})
}

func (mp *copyMultiplier) cutReplicas(ctx context.Context, opts copyOptions, tables []string) error {
	_, err := mp.runStep(ctx, copyStepReplicate+" shards", "", 0, func(tx pgx.Tx) error {
		for _, table := range tables {
			if err := mp.cutShards(ctx, tx, copyStepReplicate, table, opts.RowShardBlocks); err != nil {
				return err
			}
		}
		for _, bulk := range copyBulkWrites {
			if err := mp.cutShards(ctx, tx, copyStepBulk+" "+bulk.name, bulk.source, bulk.blocks); err != nil {
				return err
			}
		}
		return nil
	})
	return err
}

func (mp *copyMultiplier) replicate(ctx context.Context, logger *log.Logger, table string, r int) error {
	meta, rule := mp.meta[table], copyRules[table]
	insert := func(rows string) func(tx pgx.Tx) error {
		return func(tx pgx.Tx) error {
			if table == "issue_role_holders" || table == "issue_role_session_holders" {
				if _, err := tx.Exec(ctx, `set local legion.role_holders_by_session = 'on'`); err != nil {
					return err
				}
			}
			statement := meta.replicaInsertSQL(rule, copyTextColumns(meta, rule), mp.deferred[table], copyShiftLiteral(mp.rec.TimeShiftSeconds), rows)
			if _, err := tx.Exec(ctx, statement, r); err != nil {
				return fmt.Errorf("%w\n%s", err, statement)
			}
			return nil
		}
	}
	list := meta.listAlias()
	return mp.writeSharded(ctx, logger, copyStepReplicate, copyStepReplicate, table, table, r, func(ctx context.Context, tx pgx.Tx, shard *copyShard) error {
		if shard == nil {
			return insert("")(tx)
		}
		return insert(shard.where(list))(tx)
	})
}

// copyBulkWrites are the rows a paused trigger would keep and the copy cannot take from its source,
// since they hold a replica's own words. Each reads a replica's rows by the key of a source row.
var copyBulkWrites = []struct {
	name, source string
	blocks       int64
	sql          string
}{
	{name: "document_search", source: "artifacts", blocks: 20, sql: `insert into document_search (artifact_id, number, created_at, search)
		select v.artifact_id, v.number, v.created_at, v.search from loadtest_copy.src_artifacts s cross join lateral (
			select v.artifact_id, v.number, v.created_at, v.search from artifact_versions v
			where v.artifact_id = loadtest_copy.uid(s.id, $1) and v.markdown is not null order by v.number desc limit 1) v
		where %s`},
	{name: "issues.search", source: "issues", blocks: 2, sql: `update issues i set search = issue_search_vector(i.key, i.title, issue_embedding_spec(i.key))
		from loadtest_copy.src_issues s where i.key = loadtest_copy.key(s.key, $1) and %s`},
}

func (mp *copyMultiplier) writeBulk(ctx context.Context, logger *log.Logger, r int) error {
	for _, bulk := range copyBulkWrites {
		if err := mp.writeSharded(ctx, logger, copyStepBulk, copyStepBulk+" "+bulk.name, bulk.name, bulk.source, r, func(ctx context.Context, tx pgx.Tx, shard *copyShard) error {
			where := "true"
			if shard != nil {
				where = shard.where("s")
			}
			statement := fmt.Sprintf(bulk.sql, where)
			if _, err := tx.Exec(ctx, statement, r); err != nil {
				return fmt.Errorf("%w\n%s", err, statement)
			}
			return nil
		}); err != nil {
			return fmt.Errorf("write %s: %w", bulk.name, err)
		}
	}
	return nil
}

// writeSharded writes one replica of a table, a transaction for each shard, over up to
// mp.writeWorkers connections, and records the step once every shard is written.
func (mp *copyMultiplier) writeSharded(ctx context.Context, logger *log.Logger, step, use, name, source string, r int, write func(context.Context, pgx.Tx, *copyShard) error) error {
	if done, err := mp.progress.done(ctx, step, name, r); err != nil || done {
		return err
	}
	shards, err := mp.shards(ctx, use, source)
	if err != nil {
		return err
	}
	began := time.Now()
	last := func(tx pgx.Tx) error { return write(ctx, tx, nil) }
	if len(shards) > 1 {
		if err := inParallel(ctx, mp.writeWorkers, shards, func(ctx context.Context, shard copyShard) error {
			return againAfterDeadlock(func() error {
				_, err := mp.runStep(ctx, step+" shard", fmt.Sprintf("%s#%d", name, shard.number), r, func(tx pgx.Tx) error {
					if _, err := tx.Exec(ctx, "set local work_mem = '256MB'"); err != nil {
						return err
					}
					return write(ctx, tx, &shard)
				})
				return err
			})
		}); err != nil {
			return err
		}
		last = func(pgx.Tx) error { return nil }
	}
	if _, err := mp.runStep(ctx, step, name, r, last); err != nil {
		return err
	}
	if took := time.Since(began); took >= time.Second {
		logger.Printf("%s: %s of replica %d in %s, %d shards", step, name, r, took.Round(time.Millisecond), max(1, len(shards)))
	}
	return mp.stopper.step()
}

const copyDeadlockTries = 10

func againAfterDeadlock(do func() error) error {
	for try := 1; ; try++ {
		err := do()
		var refused *pgconn.PgError
		if try == copyDeadlockTries || !errors.As(err, &refused) || refused.Code != pgerrcode.DeadlockDetected {
			return err
		}
	}
}

// inParallel runs do on each item with that many workers, and stops at the first error.
func inParallel[T any](ctx context.Context, workers int, items []T, do func(context.Context, T) error) error {
	ctx, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	queue := make(chan T)
	var running sync.WaitGroup
	for range min(workers, len(items)) {
		running.Go(func() {
			for item := range queue {
				if err := do(ctx, item); err != nil {
					stop(err)
					return
				}
			}
		})
	}
	for _, item := range items {
		select {
		case queue <- item:
		case <-ctx.Done():
		}
	}
	close(queue)
	running.Wait()
	return context.Cause(ctx)
}

func (meta *copyTableMeta) sourceList() string {
	if meta.Name == "events" {
		return "public.events"
	}
	return copyScratchSchema + "." + quoteIdent("src_"+meta.Name)
}

// listAlias is the name replicaFrom gives the table that sourceList names.
func (meta *copyTableMeta) listAlias() string {
	if meta.Name == "events" || len(meta.PK) == 0 {
		return "t"
	}
	return "s"
}
