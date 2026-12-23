package store

import (
	"context"
	"fmt"
	"strconv"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// DocumentSearchRebuildStep is what one StepDocumentSearchRebuild did.
type DocumentSearchRebuildStep struct {
	// Rebuilt is the documents a rebuild batch wrote.
	Rebuilt int
	// Started is the step that refused the cutover and began the rebuild; Indexed the one that built
	// the rebuilt table's indexes; Swapped the one that swapped it in as document_search; Waiting one
	// that found a transaction older than the rebuild's start open, or more owed than the swap's
	// catch-up writes; Done the rebuild done, or nothing to rebuild before the cutover.
	Started, Indexed, Swapped, Waiting, Done bool
}

// documentSearchRebuildRow locks the cutover row without waiting and reads where the rebuild stands.
const documentSearchRebuildRow = `
	select cut_at is not null, cut_refused_at is not null, rebuild_started_at is not null,
		coalesce(pg_snapshot_xmin(pg_current_snapshot()) > rebuild_xid, false), rebuild_cursor,
		rebuild_filled_at is not null
	from search_chunk_cutover where family = 'document' for no key update nowait`

// documentSearchRebuildCatalog reads, once the cutover row is held, whether the rebuilt table's two
// indexes are built and valid (null where none stands), and whether a swap left the old table to
// drop.
const documentSearchRebuildCatalog = `
	select (select indisvalid from pg_index where indexrelid = to_regclass('document_search_rebuild_vector')),
		(select indisvalid from pg_index where indexrelid = to_regclass('document_search_rebuild_created_at')),
		to_regclass('document_search_retired') is not null`

// documentSearchRebuildStart refuses the cutover, so no process sets it again, and begins the
// rebuild: from its commit the version trigger writes each version into document_search_rebuild
// too. rebuild_xid is the transaction it runs in, which the rebuild's batches wait past.
const documentSearchRebuildStart = `
	update search_chunk_cutover set cut_refused_at = coalesce(cut_refused_at, now()), rebuild_started_at = now(),
		rebuild_xid = pg_current_xact_id(), rebuild_cursor = null, rebuild_filled_at = null
	where family = 'document'`

// documentSearchRebuildTable is document_search's shape with no index but its key, so a row the
// rebuild writes pays its heap and TOAST pages alone.
const documentSearchRebuildTable = `
	create table if not exists document_search_rebuild (
		artifact_id uuid primary key,
		number integer not null,
		created_at timestamptz not null,
		search tsvector not null)`

// documentSearchRebuildCandidates reads the next documents with markdown past the rebuild's cursor,
// in the key order of artifact_versions_artifact_id_number_key, with the stored bytes of each one's
// newest version's vector.
const documentSearchRebuildCandidates = `
	select a.artifact_id::text, n.bytes
	from (select distinct v.artifact_id from artifact_versions v
		where v.artifact_id > coalesce($1::uuid, '00000000-0000-0000-0000-000000000000'::uuid) and v.markdown is not null
		order by v.artifact_id limit $2) a
	cross join lateral (select pg_column_size(n.search)::bigint as bytes from artifact_versions n
		where n.artifact_id = a.artifact_id and n.markdown is not null order by n.number desc limit 1) n
	order by a.artifact_id`

// documentSearchRebuildWrite writes each document of $1 its newest version with markdown into
// document_search_rebuild, unless the row already names a higher one, as the version trigger
// writes document_search.
const documentSearchRebuildWrite = `
	insert into document_search_rebuild (artifact_id, number, created_at, search)
	select n.artifact_id, n.number, n.created_at, n.search
	from unnest($1::uuid[]) a(id)
	cross join lateral (select v.artifact_id, v.number, v.created_at, v.search from artifact_versions v
		where v.artifact_id = a.id and v.markdown is not null order by v.number desc limit 1) n
	on conflict (artifact_id) do update set number = excluded.number, created_at = excluded.created_at, search = excluded.search
		where excluded.number >= document_search_rebuild.number`

// documentSearchRebuildCatchUp reads each owed document whose rebuilt row is behind the highest
// version it is owed, with the stored bytes of that version's vector: a version whose insert read
// the cutover row before the rebuild began.
const documentSearchRebuildCatchUp = `
	select v.artifact_id::text, pg_column_size(v.search)::bigint
	from (select id, max(number) as number from search_chunk_owed where kind = 'document' group by id) o
	join artifact_versions v on v.artifact_id = o.id::uuid and v.number = o.number
	left join document_search_rebuild r on r.artifact_id = v.artifact_id
	where r.number is null or r.number < o.number`

// documentSearchRebuildDependents reads what names document_search by its oid, which the swap makes
// name the rebuilt table: each trigger of document_search, with the statement that drops it from
// the table moved aside, and each view that reads document_search (document_search_current), each
// with the statement that creates it again.
const documentSearchRebuildDependents = `
	select format('drop trigger %I on document_search_retired', t.tgname), pg_get_triggerdef(t.oid)
	from pg_trigger t where t.tgrelid = 'document_search'::regclass and not t.tgisinternal
	union all
	select null, format('create or replace view %s as %s', v.oid::regclass, pg_get_viewdef(v.oid))
	from pg_class v where v.relkind = 'v' and exists (
		select from pg_depend d join pg_rewrite r on r.oid = d.objid
		where r.ev_class = v.oid and d.refobjid = 'document_search'::regclass)`

// documentSearchRebuildRenames moves document_search and its indexes aside and the rebuilt table and
// its indexes into their names.
var documentSearchRebuildRenames = []string{
	`alter table document_search rename to document_search_retired`,
	`alter index document_search_pkey rename to document_search_retired_pkey`,
	`alter index document_search_vector rename to document_search_retired_vector`,
	`alter index if exists document_search_created_at rename to document_search_retired_created_at`,
	`alter table document_search_rebuild rename to document_search`,
	`alter index document_search_rebuild_pkey rename to document_search_pkey`,
	`alter index document_search_rebuild_vector rename to document_search_vector`,
	`alter index document_search_rebuild_created_at rename to document_search_created_at`,
}

// documentSearchRebuildEnd clears the cutover and ends the rebuild: from its commit the version
// trigger writes document_search again. The cutover stays refused.
const documentSearchRebuildEnd = `
	update search_chunk_cutover set cut_at = null, rebuild_started_at = null, rebuild_xid = null,
		rebuild_cursor = null, rebuild_filled_at = null
	where family = 'document'`

// documentSearchRebuildIndexLock is the session lock one rebuild holds while it builds the rebuilt
// table's indexes, so a second run drops no index the first is building.
const documentSearchRebuildIndexLock = `hashtextextended('document_search_rebuild_index', 0)`

// StepDocumentSearchRebuild makes one step of the rebuild that envoy-dispatch document-search-rebuild
// runs before a rollback to a build that reads document_search alone. Before the cutover it refuses
// the cutover and is done: every save wrote document_search. After it, it rebuilds document_search
// online in a table of its own, document_search_rebuild, with no index but its key while it is
// filled: the first step creates it, refuses the cutover and begins the rebuild, from when the
// version trigger writes it at each version; rebuild batches then wait for every transaction older
// than that step to end and write each document's newest version above the cutover row's rebuild
// cursor, whole documents within documentSearchFillBytes, one over it alone; a step outside any
// transaction builds its GIN and its created_at index (create index concurrently, under a session lock no
// second run takes); and the swap, one transaction, writes the rows of the owed documents whose
// rebuilt row is behind (where their bytes are within documentSearchFillBytes; else it answers
// Waiting for the builds to drain them), moves document_search and its indexes aside, renames the
// rebuilt table and its indexes into their names, creates document_search's triggers on it again,
// clears each project's term snapshot so the next term pass counts it in full, queues each owed
// document for its search table row, and clears the cutover. The last step drops the old table.
// Each transaction is bounded as the passes' are (1 ms lock_timeout, 5 s transaction_timeout), so a
// rebuild that dies leaves its committed steps and resumes where they end, and the swap, which takes
// document_search's lock whole, never waits for a reader: a held lock answers ErrSearchChunksBusy,
// for the caller to try again.
func (s *Store) StepDocumentSearchRebuild(ctx context.Context) (DocumentSearchRebuildStep, error) {
	var step DocumentSearchRebuildStep
	var index, invalidVector, invalidCreatedAt bool
	err := pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		step, index, invalidVector, invalidCreatedAt = DocumentSearchRebuildStep{}, false, false, false
		if _, err := tx.Exec(ctx, issueSpecSearchBounds); err != nil {
			return err
		}
		var cut, refused, started, past, filled bool
		var cursor *string
		if err := tx.QueryRow(ctx, documentSearchRebuildRow).Scan(&cut, &refused, &started, &past, &cursor, &filled); err != nil {
			return err
		}
		var vector, createdAt *bool
		var retired bool
		if err := tx.QueryRow(ctx, documentSearchRebuildCatalog).Scan(&vector, &createdAt, &retired); err != nil {
			return err
		}
		switch {
		case !started && retired:
			_, err := tx.Exec(ctx, `drop table document_search_retired`)
			return err
		case !started && !cut:
			step.Done = true
			if refused {
				return nil
			}
			_, err := tx.Exec(ctx, `update search_chunk_cutover set cut_refused_at = now() where family = 'document'`)
			return err
		case !started:
			step.Started = true
			if _, err := tx.Exec(ctx, documentSearchRebuildTable); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, documentSearchRebuildStart)
			return err
		case !past:
			step.Waiting = true
			return nil
		case !filled:
			n, err := documentSearchRebuildBatch(ctx, tx, cursor)
			step.Rebuilt = n
			return err
		case vector == nil || !*vector || createdAt == nil || !*createdAt:
			index = true
			invalidVector, invalidCreatedAt = vector != nil && !*vector, createdAt != nil && !*createdAt
			return nil
		default:
			swapped, err := documentSearchRebuildSwap(ctx, tx)
			step.Swapped, step.Waiting = swapped, !swapped
			return err
		}
	})
	if err == nil && index {
		err = s.indexDocumentSearchRebuild(ctx, invalidVector, invalidCreatedAt)
		step.Indexed = err == nil
	}
	if IsLockNotAvailable(err) {
		return DocumentSearchRebuildStep{}, fmt.Errorf("%w: %w", ErrSearchChunksBusy, err)
	}
	if err != nil {
		return DocumentSearchRebuildStep{}, fmt.Errorf("step the document search rebuild: %w", err)
	}
	return step, nil
}

// documentSearchRebuildBatch is one rebuild batch in tx, which holds the cutover row: the next
// documents past cursor whose newest versions' stored bytes stay within documentSearchFillBytes, the
// first whatever its size, written and the cursor moved past the last, or the fill's end where none
// is left. It answers the documents it wrote.
func documentSearchRebuildBatch(ctx context.Context, tx pgx.Tx, cursor *string) (int, error) {
	rows, err := tx.Query(ctx, documentSearchRebuildCandidates, cursor, documentSearchCandidates)
	if err != nil {
		return 0, err
	}
	ids, costs, err := documentSearchCosts(rows)
	if err != nil {
		return 0, err
	}
	if len(ids) == 0 {
		_, err := tx.Exec(ctx, `update search_chunk_cutover set rebuild_filled_at = now() where family = 'document'`)
		return 0, err
	}
	ids = ids[:issueSpecSearchBudgetPrefix(costs, documentSearchFillBytes)]
	tag, err := tx.Exec(ctx, documentSearchRebuildWrite, ids)
	if err != nil {
		return 0, err
	}
	_, err = tx.Exec(ctx, `update search_chunk_cutover set rebuild_cursor = $1 where family = 'document'`, ids[len(ids)-1])
	return int(tag.RowsAffected()), err
}

// documentSearchCosts collects rows of a document id and a cost.
func documentSearchCosts(rows pgx.Rows) ([]string, []int64, error) {
	var ids []string
	var costs []int64
	var id string
	var cost int64
	_, err := pgx.ForEachRow(rows, []any{&id, &cost}, func() error {
		ids, costs = append(ids, id), append(costs, cost)
		return nil
	})
	return ids, costs, err
}

// documentSearchRebuildSwap is the rebuild's swap in tx, which holds the cutover row
// (StepDocumentSearchRebuild). It answers false, having changed nothing, where the owed documents
// whose rebuilt row is behind hold more stored bytes than documentSearchFillBytes: the rebuilt
// table's GIN takes their lexemes inside the swap. A batch waits past every version insert that
// began before the rebuild, so none is behind once the fill is done, and every later one wrote its
// row through the version trigger.
func documentSearchRebuildSwap(ctx context.Context, tx pgx.Tx) (bool, error) {
	rows, err := tx.Query(ctx, documentSearchRebuildCatchUp)
	if err != nil {
		return false, err
	}
	ids, costs, err := documentSearchCosts(rows)
	if err != nil {
		return false, err
	}
	var bytes int64
	for _, c := range costs {
		bytes += c
	}
	if bytes > documentSearchFillBytes {
		return false, nil
	}
	if len(ids) > 0 {
		if _, err := tx.Exec(ctx, documentSearchRebuildWrite, ids); err != nil {
			return false, err
		}
	}
	rows, err = tx.Query(ctx, documentSearchRebuildDependents)
	if err != nil {
		return false, err
	}
	type dependent struct {
		drop   *string
		create string
	}
	dependents, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (dependent, error) {
		var d dependent
		return d, row.Scan(&d.drop, &d.create)
	})
	if err != nil {
		return false, err
	}
	for _, statement := range documentSearchRebuildRenames {
		if _, err := tx.Exec(ctx, statement); err != nil {
			return false, err
		}
	}
	for _, d := range dependents {
		if d.drop != nil {
			if _, err := tx.Exec(ctx, *d.drop); err != nil {
				return false, err
			}
		}
		if _, err := tx.Exec(ctx, d.create); err != nil {
			return false, err
		}
	}
	for _, statement := range []string{
		`update search_term_totals set snapshot = null where snapshot is not null`,
		`insert into search_items_queue (kind, item_id) select distinct 'document', id from search_chunk_owed where kind = 'document'`,
		documentSearchRebuildEnd,
	} {
		if _, err := tx.Exec(ctx, statement); err != nil {
			return false, err
		}
	}
	return true, nil
}

// indexDocumentSearchRebuild builds document_search_rebuild's GIN as document_search_vector's
// (fastupdate off) and its created_at index as document_search_created_at, without blocking a write
// of the table, first dropping an invalid one a build that died left, under a session lock that
// keeps a second rebuild from dropping an index this one builds. Another rebuild holding the lock
// answers ErrSearchChunksBusy. The builds and the drops run under withoutTransactionWatch, as the
// search index build's do: a concurrent index build is outside the transactions the log covers, runs
// as long as the table takes to read, and bounds each of its lock waits instead, here at
// pgmigrate.IndexBuildLockTimeout. The setting stays with the session, so the connection is closed
// and dropped from the pool rather than given back.
func (s *Store) indexDocumentSearchRebuild(ctx context.Context, invalidVector, invalidCreatedAt bool) error {
	conn, err := s.Pool.Acquire(ctx)
	if err != nil {
		return err
	}
	defer closeAndDrop(ctx, conn, s.lockTimeout())
	var locked bool
	if err := conn.QueryRow(ctx, `select pg_try_advisory_lock(`+documentSearchRebuildIndexLock+`)`).Scan(&locked); err != nil {
		return err
	}
	if !locked {
		return ErrSearchChunksBusy
	}
	defer func() {
		_, _ = conn.Exec(context.WithoutCancel(ctx), `select pg_advisory_unlock(`+documentSearchRebuildIndexLock+`)`)
	}()
	building := withoutTransactionWatch(ctx)
	if _, err := conn.Exec(building, `select set_config('lock_timeout', $1, false)`,
		strconv.FormatInt(pgmigrate.IndexBuildLockTimeout.Milliseconds(), 10)); err != nil {
		return err
	}
	if invalidVector {
		if _, err := conn.Exec(building, `drop index concurrently if exists document_search_rebuild_vector`); err != nil {
			return err
		}
	}
	if _, err := conn.Exec(building, `create index concurrently if not exists document_search_rebuild_vector on document_search_rebuild using gin (search) with (fastupdate = off)`); err != nil {
		return err
	}
	if invalidCreatedAt {
		if _, err := conn.Exec(building, `drop index concurrently if exists document_search_rebuild_created_at`); err != nil {
			return err
		}
	}
	_, err = conn.Exec(building, `create index concurrently if not exists document_search_rebuild_created_at on document_search_rebuild (created_at)`)
	return err
}
