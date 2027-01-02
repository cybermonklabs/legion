package store

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
	"github.com/sjawhar/envoy/poolguard"
)

// SearchItemsWritersMost is the most writers of search items that the worker of one process runs.
const SearchItemsWritersMost = 8

// SearchItemsBatchBytes is how many bytes of text, as the source tables store it, one batch of one of
// several writers takes. One writer writes as much in about half a second. A batch takes at least one
// item, however long its text.
const SearchItemsBatchBytes = 400_000

// SearchItemsWriter is one of several writers of search items of a process's worker
// (NewSearchItemsWriters). Only one goroutine may use it.
//
// The writers share the search items lock, which everyone else takes alone: a worker with one writer,
// the fill of the BM25 counts, the walk of the word counts, a recount, a search that drains the queue
// itself, and the pass of the word counts where it finds a count wrong. Under it each writer locks
// every item before it reads the item's text and holds that lock until its commit, and so does each
// writer of another process, so a text read earlier never lands over one read later. It tries for an
// item's lock and never waits for it: an item that another writer holds stays in the queue.
//
// Two writers so write no row in common: each row that a batch writes or deletes belongs to one item,
// and its changes of the word counts are new rows of search_word_changes.
//
// The writers choose their items one after the other, each from what the others left, and write them at
// the same time. The worker's lease covers all of them: a batch runs where its own transaction took the
// lease, or where the transaction of another writer of the process holds it.
type SearchItemsWriter struct {
	store *Store
	group *searchItemsWriters
	woken chan struct{}

	rows, oldest, files int
	filesFirst          bool
}

type searchItemsWriters struct {
	writers []*SearchItemsWriter
	// choosing holds the turn to choose, which oldestNext belongs to.
	choosing   chan struct{}
	oldestNext bool
	retry      duty.Backoff

	mu     sync.Mutex
	leases int
	held   map[SearchItemKey]bool
	ended  map[SearchItemKey]*endedSearchItem
}

type endedSearchItem struct {
	retry duty.Backoff
	until time.Time
}

// NewSearchItemsWriters makes the writers of search items of this process, as many as
// s.SearchItemsWriters says and SearchItemsWritersMost at most. It answers none where that is one or
// less: one writer is the Store itself (TryDrainSearchItemsQueue). retry is how long an item that a
// limit of the server ended alone waits for its next try, by its own failures.
func (s *Store) NewSearchItemsWriters(retry duty.Backoff) []*SearchItemsWriter {
	if s.SearchItemsWriters <= 1 {
		return nil
	}
	group := &searchItemsWriters{
		choosing: make(chan struct{}, 1), retry: retry,
		held: map[SearchItemKey]bool{}, ended: map[SearchItemKey]*endedSearchItem{},
	}
	for range min(s.SearchItemsWriters, SearchItemsWritersMost) {
		group.writers = append(group.writers, &SearchItemsWriter{
			store: s, group: group, woken: make(chan struct{}, 1), rows: 1, oldest: SearchItemsQueueBatch, files: 1,
		})
	}
	return group.writers
}

// SearchItemsQueued is Store.SearchItemsQueued. An empty queue also ends the wait of each item that a
// limit of the server ended alone, since another process wrote it.
func (w *SearchItemsWriter) SearchItemsQueued(ctx context.Context) (bool, error) {
	queued, err := w.store.SearchItemsQueued(ctx)
	if err == nil && !queued {
		w.files = 1
		w.group.forgetEnded()
	}
	return queued, err
}

// Rests answers whether this writer starts nothing now: it is not the process's first, and no batch of
// the process holds the worker's lease. So a process that is refused the lease asks for it on one
// connection.
func (w *SearchItemsWriter) Rests() bool {
	return w.group.writers[0] != w && !w.group.leased()
}

// Woken is signalled when rows wait that another writer of the process left, and by Wake. The process's
// first writer is also signalled at the end of each batch of another one: that writer starts nothing
// more once it holds no lease (Rests), whatever its batch left in the queue.
func (w *SearchItemsWriter) Woken() <-chan struct{} { return w.woken }

func (w *SearchItemsWriter) signal() {
	select {
	case w.woken <- struct{}{}:
	default:
	}
}

// Wake tells the process's other writers that rows joined the queue, where one of its writers holds the
// worker's lease.
func (w *SearchItemsWriter) Wake() {
	if w.group.leased() {
		w.group.wakeOthers(w)
	}
}

// RetryAt is when the next of the items that a limit of the server ended alone may be tried again, and
// the zero time where none waits.
func (w *SearchItemsWriter) RetryAt() (at time.Time) {
	g := w.group
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, item := range g.ended {
		if at.IsZero() || item.until.Before(at) {
			at = item.until
		}
	}
	return at
}

func (g *searchItemsWriters) leased() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.leases > 0
}

func (g *searchItemsWriters) lease(own bool) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if own {
		g.leases++
	}
	return g.leases > 0
}

func (g *searchItemsWriters) wakeOthers(than *SearchItemsWriter) {
	for _, writer := range g.writers {
		if writer != than {
			writer.signal()
		}
	}
}

func (g *searchItemsWriters) beside(now time.Time) (items []SearchItemKey) {
	g.mu.Lock()
	defer g.mu.Unlock()
	for item := range g.held {
		items = append(items, item)
	}
	for item, ended := range g.ended {
		if now.Before(ended.until) {
			items = append(items, item)
		}
	}
	return items
}

func (g *searchItemsWriters) hold(items []SearchItemKey) {
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, item := range items {
		g.held[item] = true
	}
}

func (g *searchItemsWriters) release(own bool, items []SearchItemKey) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if own {
		g.leases--
	}
	for _, item := range items {
		delete(g.held, item)
	}
}

func (g *searchItemsWriters) written(items []SearchItemKey) {
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, item := range items {
		delete(g.ended, item)
	}
}

func (g *searchItemsWriters) forgetEnded() {
	g.mu.Lock()
	defer g.mu.Unlock()
	clear(g.ended)
}

func (g *searchItemsWriters) endedAlone(item SearchItemKey, now time.Time) (wait time.Duration) {
	g.mu.Lock()
	defer g.mu.Unlock()
	ended := g.ended[item]
	if ended == nil {
		ended = &endedSearchItem{retry: g.retry}
		g.ended[item] = ended
	}
	wait = ended.retry.Next()
	ended.until = now.Add(wait)
	return wait
}

const searchItemEndedAloneLine = "dispatch: a limit of the database server ended the write of one search item; the item waits for its next try, and the worker goes on with the others"

// TryDrainSearchItemsQueue runs one batch of this writer and answers as Store.TryDrainSearchItemsQueue
// does. Its size follows the time of this writer's last batches by the same rule, and a limit of the
// server that ends a batch of several items halves it too. It differs in two ways.
//
// A batch of other rows than text files ends at SearchItemsBatchBytes too, each item with all its rows.
// Where more waits than one batch holds, the writers' batches take turns: one of the shortest texts,
// then one that begins with the item that waits longest. So a comment waits for no long document that
// came before it, and a long document waits for no endless stream of comments.
//
// An item that a limit of the server ends alone goes to the queue's end, and no writer of the process
// takes it until its wait is over (RetryAt), a later write of it included. The batch logs that and
// answers more and no error, so the writer goes on with the other items.
//
// Where only items wait that writers of another process hold, the batch answers held false, as where
// that process holds the lease: nothing tells this one that the other ended without writing them.
func (w *SearchItemsWriter) TryDrainSearchItemsQueue(ctx context.Context, form versions.Form) (taken int, more, held bool, err error) {
	batch, held, took, err := w.drainBatch(ctx, form)
	if !held || err != nil && (len(batch.items) == 0 || !endedByAServerLimit(ctx, err)) {
		if len(batch.items) > 0 {
			w.filesFirst, w.files = !batch.ofFiles, 1
		}
		return 0, false, held, err
	}
	if len(batch.items) == 0 {
		w.files = 1
		return 0, false, !batch.refused, nil
	}
	next := nextSearchItemsQueueBatch(batch.asked, batch.counted(), took)
	if err != nil {
		next = max(min(next, batch.counted()/2), 1)
	}
	w.filesFirst, w.files = !batch.ofFiles && (batch.filesWait || err != nil), 1
	switch {
	case !batch.ofFiles && batch.ofOldest:
		w.oldest = next
	case !batch.ofFiles:
		w.rows = next
	case batch.more():
		w.files = next
	}
	switch {
	case batch.wait > 0:
		slog.Error(searchItemEndedAloneLine, "kind", batch.items[0].Kind, "id", batch.items[0].ID, "held", took, "wait", batch.wait, "error", err)
		return 0, true, true, nil
	case err != nil:
		slog.Warn(searchItemsBatchEndedLine, "rows", len(batch.ids), "files", batch.ofFiles, "held", took, "next", next, "error", err)
		return 0, true, true, nil
	}
	w.group.written(batch.items)
	return len(batch.ids), batch.more(), true, nil
}

func (w *SearchItemsWriter) drainBatch(ctx context.Context, form versions.Form) (batch chosenSearchItems, held bool, took time.Duration, err error) {
	s, g := w.store, w.group
	ctx = poolguard.WithTransactionTracking(ctx)
	select {
	case g.choosing <- struct{}{}:
	case <-ctx.Done():
		return batch, false, 0, fmt.Errorf("wait for this process's other writers of search items to choose: %w", ctx.Err())
	}
	chose := sync.OnceFunc(func() { <-g.choosing })
	own := false
	defer func() {
		chose()
		g.release(own, batch.items)
		if first := g.writers[0]; first != w && (len(batch.items) > 0 || batch.refused) {
			first.signal()
		}
	}()
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return batch, false, 0, fmt.Errorf("begin a batch of the search items queue: %w", err)
	}
	defer tx.Rollback(ctx)
	idle := cmp.Or(s.SearchItemsWorkerIdle, SearchItemsWorkerIdleTimeout)
	if _, err := tx.Exec(ctx, searchItemsWorkerIdleQuery, strconv.FormatInt(idle.Milliseconds(), 10)); err != nil {
		return batch, false, 0, fmt.Errorf("set the search items worker batch's idle timeout: %w", err)
	}
	if own, err = duty.TryTransactionLease(ctx, tx, searchItemsWorkerLease); err != nil || !g.lease(own) {
		return batch, false, 0, err
	}
	if err := shareSearchItems(ctx, tx); err != nil {
		return batch, true, 0, err
	}
	locked := s.clk().Now()
	defer func() { took = s.clk().Now().Sub(locked) }()
	fileText := s.FileSearch != FileSearchOff
	if batch, err = w.choose(ctx, tx, form, fileText); err != nil || len(batch.items) == 0 {
		return batch, true, 0, err
	}
	chose()
	savepoint, err := tx.Begin(ctx)
	if err != nil {
		return batch, true, 0, fmt.Errorf("set the savepoint of a batch of the search items queue: %w", err)
	}
	failed := writeChosenSearchItems(ctx, savepoint, form, fileText, batch)
	switch {
	case failed == nil:
		if err := savepoint.Commit(ctx); err != nil {
			return batch, true, 0, fmt.Errorf("release the savepoint of a batch of the search items queue: %w", err)
		}
	case len(batch.items) == 1 && endedByAServerLimit(ctx, failed):
		if err := leaveEndedSearchItem(ctx, tx, savepoint, batch.items[0], batch.ofFiles); err != nil {
			return batch, true, 0, err
		}
		batch.wait = g.endedAlone(batch.items[0], s.clk().Now())
	default:
		return batch, true, 0, failed
	}
	if err := tx.Commit(ctx); err != nil {
		return batch, true, 0, fmt.Errorf("commit a batch of the search items queue: %w", err)
	}
	return batch, true, 0, failed
}

func writeChosenSearchItems(ctx context.Context, tx pgx.Tx, form versions.Form, fileText bool, batch chosenSearchItems) error {
	if _, err := tx.Exec(ctx, `delete from search_items_queue where id = any($1::bigint[])`, batch.ids); err != nil {
		return fmt.Errorf("take %d rows of the search items queue: %w", len(batch.ids), err)
	}
	return writeSearchItemsOf(ctx, tx, form, fileText, batch.items)
}

const shareSearchItemsQuery = `select pg_advisory_xact_lock_shared(hashtext('dispatch-search-items'), 0)`

func shareSearchItems(ctx context.Context, tx pgx.Tx) error {
	if err := ExecLockWait(ctx, tx, shareSearchItemsQuery); err != nil {
		return fmt.Errorf("share the search items lock: %w", err)
	}
	return nil
}

type chosenSearchItems struct {
	items []SearchItemKey
	ids   []int64
	asked int
	wait  time.Duration

	ofFiles, filesWait, othersWait bool
	crowd, ofOldest                bool
	refused                        bool
}

func (c chosenSearchItems) counted() int {
	if c.ofFiles {
		return len(c.items)
	}
	return len(c.ids)
}

func (c chosenSearchItems) more() bool {
	return c.counted() >= c.asked || c.refused || !c.ofFiles && (c.othersWait || c.filesWait)
}

func (w *SearchItemsWriter) choose(ctx context.Context, tx pgx.Tx, form versions.Form, fileText bool) (chosen chosenSearchItems, err error) {
	g := w.group
	beside := g.beside(w.store.clk().Now())
	oldest := 0
	if g.oldestNext {
		oldest = w.oldest
	}
	refused := false
	for {
		chosen = chosenSearchItems{}
		rows, err := tx.Query(ctx, chosenSearchItemsQueryOf(form, fileText), searchItemNames(beside), w.rows, w.files, w.filesFirst, SearchItemsBatchBytes, oldest)
		if err != nil {
			return chosenSearchItems{}, fmt.Errorf("choose from the search items queue: %w", err)
		}
		ids := map[SearchItemKey][]int64{}
		var item SearchItemKey
		var queued []int64
		if _, err := pgx.ForEachRow(rows, []any{&item.Kind, &item.ID, &queued, &chosen.ofFiles, &chosen.filesWait, &chosen.othersWait, &chosen.crowd}, func() error {
			ids[item] = slices.Clone(queued)
			return nil
		}); err != nil {
			return chosenSearchItems{}, fmt.Errorf("choose from the search items queue: %w", err)
		}
		if len(ids) == 0 {
			return chosenSearchItems{refused: refused}, nil
		}
		if chosen.items, err = lockEachSearchItem(ctx, tx, ids); err != nil {
			return chosenSearchItems{}, err
		}
		refused = refused || len(chosen.items) < len(ids)
		if len(chosen.items) > 0 {
			for _, item := range chosen.items {
				chosen.ids = append(chosen.ids, ids[item]...)
			}
			break
		}
		// Another process's writers hold all of them, so the batch chooses again beside those.
		for item := range ids {
			beside = append(beside, item)
		}
	}
	chosen.refused, chosen.ofOldest = refused, chosen.crowd && oldest > 0
	switch {
	case chosen.ofFiles:
		chosen.asked = w.files
	case chosen.ofOldest:
		chosen.asked = oldest
	default:
		chosen.asked = w.rows
	}
	if !chosen.ofFiles {
		g.oldestNext = chosen.crowd && oldest == 0
	}
	g.hold(chosen.items)
	if chosen.othersWait || chosen.filesWait {
		g.wakeOthers(w)
	}
	return chosen, nil
}

func searchItemNames(items []SearchItemKey) []string {
	names := make([]string, 0, len(items))
	for _, item := range items {
		names = append(names, item.Kind+" "+item.ID)
	}
	return names
}

func lockEachSearchItem(ctx context.Context, tx pgx.Tx, items map[SearchItemKey][]int64) ([]SearchItemKey, error) {
	names := searchItemNames(slices.Collect(maps.Keys(items)))
	lock := advisorystore.TrySearchItems()
	try, _ := lock.Fragment()
	rows, err := lock.Embed(`select item from unnest($1::text[]) as chosen (item) where `+try, names).Query(ctx, tx)
	if err != nil {
		return nil, fmt.Errorf("lock %d search items: %w", len(names), err)
	}
	held, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (item SearchItemKey, err error) {
		var name string
		err = row.Scan(&name)
		item.Kind, item.ID, _ = strings.Cut(name, " ")
		return item, err
	})
	if err != nil {
		return nil, fmt.Errorf("lock %d search items: %w", len(names), err)
	}
	return held, nil
}

const searchItemsWaitingRead = 2 * SearchItemsQueueBatch

func searchItemBytes(form versions.Form) string {
	return `case i.kind
	    when 'document' then (select ` + form.DocumentSizeOf("v") + `
	                            from document_search d
	                            join artifact_versions v on v.artifact_id = d.artifact_id and v.number = d.number
	                           where d.artifact_id = i.item_id::uuid)
	    when 'issue' then (select octet_length(v.markdown)
	                         from artifacts a
	                         join artifact_versions v on v.artifact_id = a.id
	                        where a.issue_key = i.item_id and a.is_primary
	                        order by v.number desc limit 1)
	    when 'comment' then (select octet_length(c.body) from comments c where c.id = i.item_id::uuid)
	    when 'ask' then (select octet_length(k.question) + coalesce(pg_column_size(k.options), 0) + coalesce(pg_column_size(k.answer), 0)
	                       from asks k where k.id = i.item_id::uuid)
	    when 'message' then (select octet_length(m.body) from messages m where m.id = i.item_id::uuid)
	    end`
}

// It reads the lengths of the first searchItemsWaitingRead rows that name no text file and reads no
// text of a document. $1 names the items that stay where they are, as though the queue did not hold
// them. crowd is whether the rows it read hold more text than one batch.
func chosenSearchItemsQuery(form versions.Form, isATextFile string) string {
	const isNotBeside = `q.kind || ' ' || q.item_id <> all ($1::text[])`
	return `
	with others as materialized (
	  select q.id, q.kind, q.item_id from search_items_queue q
	   where not $4 and ` + isNotBeside + ` and not ` + isATextFile + `
	   order by q.id limit ` + strconv.Itoa(searchItemsWaitingRead) + `),
	files as materialized (
	  select q.item_id, array_agg(q.id) as ids from search_items_queue q
	   where not exists (select from others) and ` + isNotBeside + ` and ` + isATextFile + `
	   group by q.item_id order by min(q.id) limit $3),
	others_after_files as materialized (
	  select q.id, q.kind, q.item_id from search_items_queue q
	   where $4 and not exists (select from files) and ` + isNotBeside + ` and not ` + isATextFile + `
	   order by q.id limit ` + strconv.Itoa(searchItemsWaitingRead) + `),
	items as materialized (
	  select i.*, coalesce(` + searchItemBytes(form) + `, 0)::bigint as bytes
	    from (select kind, item_id, min(id) as oldest, array_agg(id) as ids, count(*) as rows
	            from (select * from others union all select * from others_after_files) waiting
	           group by kind, item_id) i),
	crowd as materialized (
	  select waits, case when waits and $6::bigint > 0 then $6::bigint else $2::bigint end as most, waits and $6::bigint = 0 as by_length
	    from (select coalesce(sum(bytes), 0) > $5::bigint as waits from items) waiting),
	placed as (
	  select i.kind, i.item_id, i.ids, i.rows, row_number() over turn as place,
	         sum(i.rows) over turn as rows_to_here, sum(i.bytes) over turn as bytes_to_here, crowd.most
	    from items i cross join crowd
	  window turn as (order by case when crowd.by_length then i.bytes else 0 end, i.oldest
	                  rows between unbounded preceding and current row)),
	chosen as materialized (
	  select kind, item_id, ids, rows from placed
	   where place = 1 or rows_to_here <= most and bytes_to_here <= $5::bigint)
	select taken.kind, taken.item_id, taken.ids,
	       exists (select from files),
	       coalesce((select sum(rows) from chosen), 0) < (select most from crowd)
	       and exists (select from search_items_queue q where ` + isNotBeside + ` and ` + isATextFile + `),
	       (select count(*) from items) > (select count(*) from chosen),
	       (select waits from crowd)
	  from (select kind, item_id, ids from chosen union all select 'document', item_id, ids from files) taken`
}

var (
	chosenSearchItemsOfHead             = chosenSearchItemsQuery(versions.HeadForm, searchItemsQueueRowIsATextFile)
	chosenSearchItemsOfHeadWithoutFiles = chosenSearchItemsQuery(versions.HeadForm, "false")
	chosenSearchItemsOfBase             = chosenSearchItemsQuery(versions.BaseForm, searchItemsQueueRowIsATextFile)
	chosenSearchItemsOfBaseWithoutFiles = chosenSearchItemsQuery(versions.BaseForm, "false")
)

func chosenSearchItemsQueryOf(form versions.Form, fileText bool) string {
	switch head := form.HasTextForm(); {
	case head && fileText:
		return chosenSearchItemsOfHead
	case head:
		return chosenSearchItemsOfHeadWithoutFiles
	case fileText:
		return chosenSearchItemsOfBase
	}
	return chosenSearchItemsOfBaseWithoutFiles
}
