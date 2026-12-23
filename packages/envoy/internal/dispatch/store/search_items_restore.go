package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/poolguard"
)

// The restore is the rollback of this release's empty-search form to a build that reads every
// row's vector from the row through search_items_search (envoy-dispatch search-items-restore).
// This release writes a document's row, and an item's row over SearchItemsRowLexemeBound, with an
// empty search (writeSearchItems), and its readers match them from their search chunks; the build
// before reads those rows' vectors from the rows alone. The restore runs while this release
// serves, in place, with no table swap, and its record is the item family's cutover row:
// rebuild_started_at once it begins, rebuild_cursor where its batches stand, rebuild_filled_at
// once it is done.
//
// It begins only once this release's readers read search_items_search no longer
// (SearchItemsSmallForm), so its drop changes none of their answers. From its start no process of
// this release builds search_items_search (BuildSearchIndexes, SearchIndexesReady). It drops the
// index concurrently, under SearchIndexLockKey, so a row it writes whole after that enters no GIN
// but the small items' partial one, and only for an item within the bound, which a write over the
// bound and a document's never reach. Then it writes each row that holds an empty search whole
// from its item's source, in batches, each a transaction of its own that holds the search items
// key, as every writer of search_items does, its row reads bounded by itemSearchFillBytes, its
// writes by SearchItemsBatchBytes of text and SearchItemsGINEntryBudget entries, the first row
// whatever it costs; builds search_items_search again concurrently, under SearchIndexLockKey, so
// a booting earlier build waits for it; and records itself done. This release writes the empty
// form throughout: a write it makes during or after the restore leaves the row empty, as its
// owed rows show, and the final drain (StepSearchItemsFinalDrain) queues each such row for the
// earlier build's worker, once no process of this release is left.

// SearchItemsRestoreStep is what one StepSearchItemsRestore did.
type SearchItemsRestoreStep struct {
	// Restored is the rows a batch wrote with their whole vectors.
	Restored int
	// Started is the step that recorded the restore begun, Dropped the one that dropped
	// search_items_search, Indexed the one that built it again, and Done the restore recorded done,
	// the last step there is.
	Started, Dropped, Indexed, Done bool
}

// ErrSearchItemsRestoreRefused is what StepSearchItemsRestore answers before the restore begins,
// having changed nothing, while this release's readers read search_items_search: the small items'
// partial GIN is not valid or the item fill is not done (SearchItemsSmallForm). The boot's
// background build builds the one and its loops run the other.
var ErrSearchItemsRestoreRefused = errors.New("the restore of search_items begins only once the small items' partial GIN is valid and the item fill is done, so this release's readers read search_items_search no longer")

// searchItemsRestoreKinds are the kinds of search_items a restore walks, in the order of its
// primary key.
var searchItemsRestoreKinds = []string{"ask", "comment", "document", "issue", "message"}

// searchItemsRestoreWalked is the cursor of a restore whose batches have walked every kind.
const searchItemsRestoreWalked = ""

// searchItemsRestoring is whether a restore is begun and its batches have not walked every kind:
// while they walk, no build of this release builds search_items_search (buildSearchIndexes,
// SearchIndexesReady), which the restore drops so that its writes enter no GIN of every row; after
// it, the restore's own build and any other build it under SearchIndexLockKey, one at a time.
const searchItemsRestoring = `coalesce((select c.rebuild_started_at is not null and c.rebuild_filled_at is null
    and c.rebuild_cursor is distinct from '` + searchItemsRestoreWalked + `'
    from search_chunk_cutover c where c.family = 'item'), false)`

// searchItemsRestoreRow locks the item family's cutover row without waiting and reads where the
// restore stands, and whether search_items_search stands (null where it does not) and is valid,
// ready and live.
const searchItemsRestoreRow = `
	select c.rebuild_started_at is not null, c.rebuild_cursor, c.rebuild_filled_at is not null,
	       (select ` + searchIndexReadable + ` from pg_index i join pg_class x on x.oid = i.indexrelid
	         where i.indrelid = to_regclass('search_items') and x.relname = '` + searchItemsSearchIndex + `')
	  from search_chunk_cutover c where c.family = 'item' for no key update nowait`

// searchItemsRestoreCandidates reads the next $3 rows of kind $1 past the id $2, with the stored
// bytes of each one's vector, which pg_column_size reads from the row without its TOAST, and the
// bytes of its text, as the search items worker sizes an item (searchItemSizes).
const searchItemsRestoreCandidates = `
	select s.id, pg_column_size(s.search)::bigint, coalesce(octet_length(s.text), 0)::bigint from search_items s
	where s.kind = $1 and s.id > $2 order by s.id limit $3`

// searchItemsRestoreEmptied reads, of the rows of kind $1 among $2, those whose search is empty,
// in key order.
const searchItemsRestoreEmptied = `
	select s.id from search_items s
	where s.kind = $1 and s.id = any($2::text[]) and length(s.search) = 0 order by s.id`

// searchItemsRestoreDocumentVectors reads the vector the build before writes into each document's
// row of $1: its version's, as the vector a row is read by reads it (search_items_chunked_vector),
// which this release's source leaves out.
const searchItemsRestoreDocumentVectors = `
	select u.id, v.search::text, length(v.search)
	from unnest($1::text[]) u (id)
	cross join lateral (select search_items_chunked_vector('document', u.id) as search offset 0) v`

// StepSearchItemsRestore makes one step of the restore (the package's comment on it says what and
// why), each a transaction of its own that holds the search items key, as every writer of
// search_items does, and locks the item family's cutover row without waiting, bounded as the
// passes are (1 ms lock_timeout, 5 s transaction_timeout); the drop and the build run outside it,
// under SearchIndexLockKey. Before the restore begins it refuses (ErrSearchItemsRestoreRefused) or
// records it begun. Then a step drops search_items_search where it stands, moves the cursor to the
// first kind once it does not, writes a batch, builds search_items_search again once the batches
// have walked every kind, and records the restore done, a one-row write. A step that met a held
// lock answers ErrSearchChunksBusy, and another session's index build ErrSearchIndexBuildHeld, for
// the caller to try again; a restore that stops leaves its committed steps and resumes where they
// end.
func (s *Store) StepSearchItemsRestore(ctx context.Context) (SearchItemsRestoreStep, error) {
	var step SearchItemsRestoreStep
	var drop, build bool
	txCtx := poolguard.WithTransactionTracking(ctx)
	tx, err := s.Pool.BeginHolding(txCtx, pgx.TxOptions{}, HoldKeys(searchItemsKey))
	if err != nil {
		return step, fmt.Errorf("take the search items lock and begin a restore step: %w", err)
	}
	defer tx.Rollback(txCtx)
	err = func() error {
		ctx := txCtx
		if _, err := tx.Exec(ctx, issueSpecSearchBounds); err != nil {
			return err
		}
		var started, done bool
		var cursor *string
		var index *bool
		if err := tx.QueryRow(ctx, searchItemsRestoreRow).Scan(&started, &cursor, &done, &index); err != nil {
			return err
		}
		switch {
		case done:
			step.Done = true
			return nil
		case !started:
			var small bool
			if err := tx.QueryRow(ctx, `select `+SearchItemsSmallForm).Scan(&small); err != nil {
				return err
			}
			if !small {
				return ErrSearchItemsRestoreRefused
			}
			step.Started = true
			_, err := tx.Exec(ctx, `update search_chunk_cutover set rebuild_started_at = now(), rebuild_cursor = null,
				rebuild_filled_at = null where family = 'item'`)
			return err
		case cursor == nil && index != nil:
			drop = true
			return nil
		case cursor == nil:
			_, err := tx.Exec(ctx, `update search_chunk_cutover set rebuild_cursor = $1 where family = 'item'`, searchItemsRestoreKinds[0]+" ")
			return err
		case *cursor != searchItemsRestoreWalked:
			n, err := searchItemsRestoreBatch(ctx, tx, *cursor)
			step.Restored = n
			return err
		case index == nil || !*index:
			build = true
			return nil
		default:
			step.Done = true
			_, err := tx.Exec(ctx, `update search_chunk_cutover set rebuild_filled_at = now() where family = 'item'`)
			return err
		}
	}()
	if err == nil {
		err = tx.Commit(txCtx)
	}
	if err == nil && drop {
		err = s.dropSearchItemsSearch(ctx)
		step.Dropped = err == nil
	}
	if err == nil && build {
		at := slices.IndexFunc(searchIndexes, func(index SearchIndex) bool { return index.Name == searchItemsSearchIndex })
		_, err = s.buildSearchIndexes(ctx, searchIndexes[at:at+1])
		step.Indexed = err == nil
	}
	switch {
	case err == nil:
		return step, nil
	case errors.Is(err, ErrSearchItemsRestoreRefused), errors.Is(err, ErrSearchIndexBuildHeld):
		return SearchItemsRestoreStep{}, err
	case IsLockNotAvailable(err):
		return SearchItemsRestoreStep{}, fmt.Errorf("%w: %w", ErrSearchChunksBusy, err)
	}
	return SearchItemsRestoreStep{}, fmt.Errorf("step the search items restore: %w", err)
}

// searchItemsRestoreBatch is one restore batch in tx, which holds the search items key and the
// item family's cutover row, from cursor: of the rows walkSearchItemsRestore reads it reads from
// the kind's source each whose search is empty (searchItemsRestoreRead), writes them whole, in key
// order, while their text stays within SearchItemsBatchBytes and their GIN entries within
// SearchItemsGINEntryBudget, the first whatever it costs, and moves the cursor past the last row it
// wrote or passed (searchItemsRestoreNext). It answers the rows it wrote.
func searchItemsRestoreBatch(ctx context.Context, tx pgx.Tx, cursor string) (int, error) {
	kind, after, at, err := searchItemsRestoreAt(cursor)
	if err != nil {
		return 0, err
	}
	walk, err := walkSearchItemsRestore(ctx, tx, kind, after)
	if err != nil {
		return 0, err
	}
	var emptied []string
	if len(walk.ids) > 0 {
		rows, err := tx.Query(ctx, searchItemsRestoreEmptied, kind, walk.ids)
		if err != nil {
			return 0, err
		}
		if emptied, err = pgx.CollectRows(rows, pgx.RowTo[string]); err != nil {
			return 0, err
		}
	}
	items, err := searchItemsRestoreRead(ctx, tx, kind, emptied)
	if err != nil {
		return 0, err
	}
	gins, err := readSearchItemGINs(ctx, tx)
	if err != nil {
		return 0, err
	}
	written := withinGINEntries(items, gins.wholeEntries)
	var text int64
	for i, item := range items[:written] {
		text += walk.bytes[item.id]
		if i > 0 && text > SearchItemsBatchBytes {
			written = i
			break
		}
	}
	more, passed := walk.more, walk.passed()
	if written < len(items) {
		more, passed = true, emptied[slices.Index(emptied, items[written].id)-1]
	}
	if _, err := upsertSearchItems(ctx, tx, items[:written], func(item searchItem) string { return item.vector }); err != nil {
		return 0, err
	}
	_, err = tx.Exec(ctx, `update search_chunk_cutover set rebuild_cursor = $1 where family = 'item'`, searchItemsRestoreNext(at, passed, more))
	return written, err
}

// searchItemsRestoreAt reads cursor, the kind a restore batch or a final drain step walks and the
// last id it passed joined by a space, into the kind, the id and the kind's place in
// searchItemsRestoreKinds.
func searchItemsRestoreAt(cursor string) (kind, after string, at int, err error) {
	kind, after, _ = strings.Cut(cursor, " ")
	if at = slices.Index(searchItemsRestoreKinds, kind); at < 0 {
		return "", "", 0, fmt.Errorf("the search items restore's cursor names kind %q, which it does not walk", kind)
	}
	return kind, after, at, nil
}

// searchItemsRestoreNext is the cursor past passed, the last row of the kind at at of
// searchItemsRestoreKinds that a step wrote or passed: that row where more of the kind is left,
// else the next kind's start, or searchItemsRestoreWalked after the last kind.
func searchItemsRestoreNext(at int, passed string, more bool) string {
	switch {
	case more:
		return searchItemsRestoreKinds[at] + " " + passed
	case at+1 < len(searchItemsRestoreKinds):
		return searchItemsRestoreKinds[at+1] + " "
	}
	return searchItemsRestoreWalked
}

// searchItemsRestoreRows is the rows a restore batch or a final drain step reads of one kind
// (walkSearchItemsRestore), in key order, with the bytes of each one's text, and whether rows of
// the kind are left past them.
type searchItemsRestoreRows struct {
	ids   []string
	bytes map[string]int64
	more  bool
}

// passed is the last of rows, "" where there is none.
func (rows searchItemsRestoreRows) passed() string {
	if len(rows.ids) == 0 {
		return ""
	}
	return rows.ids[len(rows.ids)-1]
}

// walkSearchItemsRestore reads the next rows of kind past the id after, at most
// itemSearchFillRows and their stored vectors within itemSearchFillBytes, the first whatever its
// size, since a test of a row's search reads its vector: 256 pages of 8 KB for 2 MiB, under 0.2 s
// charged at 0.687 ms a read, as the item fill reads them.
func walkSearchItemsRestore(ctx context.Context, tx pgx.Tx, kind, after string) (searchItemsRestoreRows, error) {
	rows, err := tx.Query(ctx, searchItemsRestoreCandidates, kind, after, itemSearchFillRows)
	if err != nil {
		return searchItemsRestoreRows{}, err
	}
	type candidate struct {
		id                 string
		vectorBytes, bytes int64
	}
	read, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (candidate, error) {
		var c candidate
		return c, row.Scan(&c.id, &c.vectorBytes, &c.bytes)
	})
	if err != nil {
		return searchItemsRestoreRows{}, err
	}
	walk := searchItemsRestoreRows{bytes: map[string]int64{}, more: len(read) == itemSearchFillRows}
	var vectorBytes int64
	for _, c := range read {
		if len(walk.ids) > 0 && vectorBytes+c.vectorBytes > itemSearchFillBytes {
			walk.more = true
			break
		}
		walk.ids, walk.bytes[c.id] = append(walk.ids, c.id), c.bytes
		vectorBytes += c.vectorBytes
	}
	return walk, nil
}

// searchItemsRestoreRead reads the items of kind among ids, which are in key order, from the kind's
// source, as the search items worker reads them, each with its whole vector, in that order; an id
// no source row answers, an item gone whose row the worker deletes, is left out.
func searchItemsRestoreRead(ctx context.Context, tx pgx.Tx, kind string, ids []string) ([]searchItem, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	source, _, err := searchItemSourceOf(kind)
	if err != nil {
		return nil, err
	}
	read, err := readSearchItems(ctx, tx, source, source.byIDsQuery, ids)
	if err != nil {
		return nil, err
	}
	byID := make(map[string]searchItem, len(read))
	for _, item := range read {
		byID[item.id] = item
	}
	if kind == "document" {
		rows, err := tx.Query(ctx, searchItemsRestoreDocumentVectors, ids)
		if err != nil {
			return nil, err
		}
		var id, vector string
		var lexemes int
		if _, err := pgx.ForEachRow(rows, []any{&id, &vector, &lexemes}, func() error {
			if item, ok := byID[id]; ok {
				item.vector, item.lexemes = vector, lexemes
				byID[id] = item
			}
			return nil
		}); err != nil {
			return nil, fmt.Errorf("read the documents' vectors: %w", err)
		}
	}
	items := make([]searchItem, 0, len(byID))
	for _, id := range ids {
		if item, ok := byID[id]; ok {
			items = append(items, item)
		}
	}
	return items, nil
}

// dropSearchItemsSearch drops search_items_search concurrently, on a connection of the shared pool
// that holds SearchIndexLockKey, as the search index build holds it (acquireIndexBuildSession), so
// no build of the index runs beside the drop; another session holding the key answers
// ErrSearchIndexBuildHeld. The drop goes through the migration runner's concurrent drop
// (pgmigrate.Locking.ExecIndexDrop), as an index retirement's does, which bounds each of its lock
// waits by pgmigrate.IndexBuildLockTimeout.
func (s *Store) dropSearchItemsSearch(ctx context.Context) (err error) {
	pooled, err := s.acquireIndexBuildSession(ctx, SearchIndexLockKey, ErrSearchIndexBuildHeld)
	if err != nil {
		return err
	}
	defer func() {
		err = s.finishIndexBuildSession(ctx, pooled, SearchIndexLockKey, searchIndexKeyName, err)
	}()
	locking := s.locking
	locking.WatchConn = s.searchIndexWatchConn
	drop := pgmigrate.IndexDrop{Name: "search items restore " + searchItemsSearchIndex, Schema: "public", Index: searchItemsSearchIndex}
	if err := locking.ExecIndexDrop(ctx, pooled.Conn(), drop, nil); err != nil {
		return fmt.Errorf("drop %s: %w", searchItemsSearchIndex, err)
	}
	return nil
}

// ClearSearchItemsRestore clears the restore's record, the roll-forward after a restore
// (envoy-dispatch search-items-restore -roll-forward): the next rollback's restore runs from its
// start again, and this release's background build builds search_items_search where it is missing.
// It is one write of the item family's cutover row, bounded as the passes are; a row another step
// holds answers ErrSearchChunksBusy.
func (s *Store) ClearSearchItemsRestore(ctx context.Context) error {
	err := pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, issueSpecSearchBounds); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `update search_chunk_cutover set rebuild_started_at = null, rebuild_cursor = null,
			rebuild_filled_at = null where family = 'item'`)
		return err
	})
	if IsLockNotAvailable(err) {
		return fmt.Errorf("%w: %w", ErrSearchChunksBusy, err)
	}
	if err != nil {
		return fmt.Errorf("clear the search items restore's record: %w", err)
	}
	return nil
}

// SearchItemsFinalDrainStep is what one StepSearchItemsFinalDrain did.
type SearchItemsFinalDrainStep struct {
	// Queued is the rows the step queued for the earlier build's worker.
	Queued int
	// Cursor is where the next step starts.
	Cursor string
	// Done is every kind walked, the last step there is.
	Done bool
}

// ErrSearchItemsFinalDrainRefused is what StepSearchItemsFinalDrain answers, having queued
// nothing, while the restore is not done or a process of this release serves, whose writes leave a
// row empty again.
var ErrSearchItemsFinalDrainRefused = errors.New("the final drain of search_items runs only once the restore is done and no process of this release serves")

// searchItemsFinalDrainQueue queues each row of kind $1 among $2 whose search is empty for the
// search items worker.
const searchItemsFinalDrainQueue = `
	insert into search_items_queue (kind, item_id)
	select s.kind, s.id from search_items s
	where s.kind = $1 and s.id = any($2::text[]) and length(s.search) = 0`

// StepSearchItemsFinalDrain makes one step of the final drain from cursor ("" at its start, then
// the step before's Cursor), run once the earlier build serves and no process of this release is
// left: a row this release wrote during or after the restore holds an empty search, and the earlier
// build's GIN readers miss it until its worker writes it whole. A step is a transaction of its own,
// bounded as the passes are, that writes no vector: it refuses (ErrSearchItemsFinalDrainRefused)
// while the restore is not done or serving, the read of this release's processes' registrations,
// says one serves; else, of the rows walkSearchItemsRestore reads, it queues each whose search is
// empty in search_items_queue, which the earlier build's worker drains.
func (s *Store) StepSearchItemsFinalDrain(ctx context.Context, cursor string, serving func(context.Context, Queryer) (bool, error)) (SearchItemsFinalDrainStep, error) {
	if cursor == "" {
		cursor = searchItemsRestoreKinds[0] + " "
	}
	var step SearchItemsFinalDrainStep
	err := pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		step = SearchItemsFinalDrainStep{}
		if _, err := tx.Exec(ctx, issueSpecSearchBounds); err != nil {
			return err
		}
		var done bool
		if err := tx.QueryRow(ctx, `select rebuild_filled_at is not null from search_chunk_cutover where family = 'item'`).Scan(&done); err != nil {
			return err
		}
		live, err := serving(ctx, tx)
		if err != nil {
			return err
		}
		if !done || live {
			return ErrSearchItemsFinalDrainRefused
		}
		kind, after, at, err := searchItemsRestoreAt(cursor)
		if err != nil {
			return err
		}
		walk, err := walkSearchItemsRestore(ctx, tx, kind, after)
		if err != nil {
			return err
		}
		if len(walk.ids) > 0 {
			tag, err := tx.Exec(ctx, searchItemsFinalDrainQueue, kind, walk.ids)
			if err != nil {
				return err
			}
			step.Queued = int(tag.RowsAffected())
		}
		step.Cursor = searchItemsRestoreNext(at, walk.passed(), walk.more)
		step.Done = step.Cursor == searchItemsRestoreWalked
		return nil
	})
	if errors.Is(err, ErrSearchItemsFinalDrainRefused) {
		return SearchItemsFinalDrainStep{}, err
	}
	if err != nil {
		return SearchItemsFinalDrainStep{}, fmt.Errorf("step the search items final drain: %w", err)
	}
	return step, nil
}
