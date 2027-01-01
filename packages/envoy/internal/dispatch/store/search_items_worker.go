package store

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
	"github.com/sjawhar/envoy/poolguard"
)

func searchItemKeyColumns(items []SearchItemKey) (kinds, ids []string) {
	for _, item := range items {
		kinds, ids = append(kinds, item.Kind), append(ids, item.ID)
	}
	return kinds, ids
}

const searchItemsQueueRowIsNotBeside = `not exists (
	    select from unnest($1::text[], $2::text[]) as beside (kind, id)
	     where beside.kind = q.kind and beside.id = q.item_id)`

const searchItemsQueuedQuery = `
	select count(*), coalesce(bit_xor(hashint8extended(q.id, 0)), 0) from search_items_queue q
	 where ` + searchItemsQueueRowIsNotBeside

// SearchItemsQueue is what one read of the search items queue found: how many rows it holds and a
// digest of their ids, both 0 where it holds none. A row takes its id before its write commits, so it
// can join the queue below the newest row while a drain takes another. Then the newest id, the number
// of rows and even the sum of their ids can stay as they were, and IDs changes.
type SearchItemsQueue struct{ Rows, IDs int64 }

// SearchItemsQueued reads the search items queue without the rows of the items in beside. It takes no
// lock. The worker reads it before each batch and sends none where it holds no row, so this read is
// where the worker learns that no file waits any more: it ends the size that the files before it
// reached, and the next batch of files starts at one.
func (s *Store) SearchItemsQueued(ctx context.Context, beside ...SearchItemKey) (SearchItemsQueue, error) {
	return s.onlySearchItemsWriter().SearchItemsQueued(ctx, beside...)
}

// SearchItemsQueued is Store.SearchItemsQueued for this writer, whose batches of files it starts anew.
func (w *SearchItemsWriter) SearchItemsQueued(ctx context.Context, beside ...SearchItemKey) (queue SearchItemsQueue, err error) {
	kinds, ids := searchItemKeyColumns(beside)
	if err := w.store.Pool.QueryRow(ctx, searchItemsQueuedQuery, kinds, ids).Scan(&queue.Rows, &queue.IDs); err != nil {
		return SearchItemsQueue{}, fmt.Errorf("read the search items queue beside %d items: %w", len(beside), err)
	}
	if queue.Rows == 0 {
		w.searchItemsQueueFiles.Store(1)
	}
	return queue, nil
}

// SearchItemEndedAloneError is the failure of a worker's batch that a limit of the server ended and
// whose rows all name one item. It names the item, whose rows the batch moved to the queue's end.
type SearchItemEndedAloneError struct {
	Item SearchItemKey
	err  error
}

func (e *SearchItemEndedAloneError) Error() string {
	return fmt.Sprintf("write the search item of %s %s alone, which now waits at the queue's end: %v", e.Item.Kind, e.Item.ID, e.err)
}

func (e *SearchItemEndedAloneError) Unwrap() error { return e.err }

// DocumentItemsQueued answers whether search_items_queue still holds a document item of any of
// ids: whether the search items worker has yet to write it. api's file text extractor reads it
// before each batch of its backlog lane, for the text file its last batch wrote, so the lane of one
// process waits for its own last item, whatever the other writes in the queue.
func (s *Store) DocumentItemsQueued(ctx context.Context, ids []string) (bool, error) {
	var queued bool
	if err := s.Pool.QueryRow(ctx,
		`select exists (select 1 from search_items_queue where kind = 'document' and item_id = any($1))`, ids).Scan(&queued); err != nil {
		return false, fmt.Errorf("read whether the search items queue holds the backlog's last items: %w", err)
	}
	return queued, nil
}

// SearchItemsQueueBatch is the most queue rows one batch of the drain takes, or the most text files. An
// item goes with all its rows, so a batch of one item can take more. A
// batch asks for fewer where the last ones were slow, so a loop over batches goes on by
// SearchItemsBatch's More.
const SearchItemsQueueBatch = 500

// SearchItemsQueueBatchTarget is how long a batch of the worker may hold the search items lock
// before the next one takes fewer rows (NextTimedBatch). It is the two seconds in which an item's
// row is to follow a person's commit at p95 (BM25CountsFillBatchTarget): a batch that holds the
// lock longer makes every row behind it late. It is a fifteenth of RoleStatementTimeout, so that
// limit ends the next batch only where its rows are many times larger than the last one's.
const SearchItemsQueueBatchTarget = 2 * time.Second

const searchItemsQueueRowIsATextFile = `case when q.kind = 'document'
	    then coalesce((select f.state = 'text' from file_text f where f.artifact_id = q.item_id::uuid), false)
	    else false end`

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

func chosenSearchItemsQuery(form versions.Form, isATextFile string) string {
	return `
	with others as materialized (
	  select q.id, q.kind, q.item_id from search_items_queue q
	   where not $5 and ` + searchItemsQueueRowIsNotBeside + ` and not ` + isATextFile + `
	   order by q.id limit ` + strconv.Itoa(searchItemsWaitingRead) + `),
	files as materialized (
	  select q.item_id, array_agg(q.id) as ids from search_items_queue q
	   where not exists (select from others) and ` + searchItemsQueueRowIsNotBeside + ` and ` + isATextFile + `
	   group by q.item_id order by min(q.id) limit $4),
	others_after_files as materialized (
	  select q.id, q.kind, q.item_id from search_items_queue q
	   where $5 and not exists (select from files) and ` + searchItemsQueueRowIsNotBeside + ` and not ` + isATextFile + `
	   order by q.id limit ` + strconv.Itoa(searchItemsWaitingRead) + `),
	items as materialized (
	  select i.*, coalesce(` + searchItemBytes(form) + `, 0)::bigint as bytes
	    from (select kind, item_id, min(id) as oldest, array_agg(id) as ids, count(*) as rows
	            from (select * from others union all select * from others_after_files) waiting
	           group by kind, item_id) i),
	crowd as materialized (
	  select waits, case when waits and $7::bigint > 0 then $7::bigint else $3::bigint end as most, waits and $7::bigint = 0 as by_length
	    from (select coalesce(sum(bytes), 0) > $6::bigint as waits from items) waiting),
	placed as (
	  select i.kind, i.item_id, i.ids, i.rows, row_number() over turn as place,
	         sum(i.rows) over turn as rows_to_here, sum(i.bytes) over turn as bytes_to_here, crowd.most
	    from items i cross join crowd
	  window turn as (order by case when crowd.by_length then i.bytes else 0 end, i.oldest
	                  rows between unbounded preceding and current row)),
	chosen as materialized (
	  select kind, item_id, ids, rows from placed
	   where place = 1 or rows_to_here <= most and bytes_to_here <= $6::bigint),
	said as materialized (
	  select exists (select from files) as of_files,
	         coalesce((select sum(rows) from chosen), 0) < (select most from crowd)
	         and exists (select from search_items_queue q
	                      where ` + searchItemsQueueRowIsNotBeside + ` and ` + isATextFile + `) as files_wait,
	         (select count(*) from items) > (select count(*) from chosen) as others_wait,
	         (select waits from crowd) as crowded)`
}

const deleteChosenSearchItems = `
	delete from search_items_queue
	 where id = any(array(select unnest(ids) from chosen union all select unnest(ids) from files))
	returning kind, item_id, (select of_files from said), (select files_wait from said),
	          (select others_wait from said), (select crowded from said)`

const readChosenSearchItems = `
	select taken.kind, taken.item_id, said.of_files, said.files_wait, said.others_wait, said.crowded, taken.ids
	  from (select kind, item_id, ids from chosen union all select 'document', item_id, ids from files) taken
	 cross join said`

type searchItemsChoice struct{ take, read string }

func newSearchItemsChoice(form versions.Form, isATextFile string) searchItemsChoice {
	chosen := chosenSearchItemsQuery(form, isATextFile)
	return searchItemsChoice{take: chosen + deleteChosenSearchItems, read: chosen + readChosenSearchItems}
}

var (
	searchItemsChoiceOfHead = newSearchItemsChoice(versions.HeadForm, searchItemsQueueRowIsATextFile)
	searchItemsChoiceOfBase = newSearchItemsChoice(versions.BaseForm, searchItemsQueueRowIsATextFile)

	searchItemsChoiceOfHeadWithoutFiles = newSearchItemsChoice(versions.HeadForm, "false")
	searchItemsChoiceOfBaseWithoutFiles = newSearchItemsChoice(versions.BaseForm, "false")
)

func searchItemsChoiceOf(form versions.Form, fileText bool) searchItemsChoice {
	switch head := form.HasTextForm(); {
	case head && fileText:
		return searchItemsChoiceOfHead
	case head:
		return searchItemsChoiceOfHeadWithoutFiles
	case fileText:
		return searchItemsChoiceOfBase
	}
	return searchItemsChoiceOfBaseWithoutFiles
}

const takeSearchItemQuery = `
	delete from search_items_queue q
	 where q.kind = $1 and q.item_id = $2
	returning q.kind, q.item_id, ` + searchItemsQueueRowIsATextFile + `, false, false, false`

const readSearchItemQuery = `
	select q.kind, q.item_id, bool_or(` + searchItemsQueueRowIsATextFile + `), false, false, false, array_agg(q.id)
	  from search_items_queue q
	 where q.kind = $1 and q.item_id = $2
	 group by q.kind, q.item_id`

const deleteSearchItemsQueueRowsQuery = `
	delete from search_items_queue where id = any($1::bigint[])
	returning kind, item_id, $2::boolean, $3::boolean, $4::boolean, $5::boolean`

const deleteSearchItemsQuery = `
	delete from search_items s
	 using unnest($1::text[], $2::text[]) as gone (kind, id)
	 where s.kind = gone.kind and s.id = gone.id`

const moveSearchItemToQueueEndQuery = `update search_items_queue set id = default where kind = $1 and item_id = $2`

// An item names the version that it was built from by its time alone, written_at, and two versions of a
// file can carry one time: created_at is when the upload's transaction began, before it waited for the
// owner lock. So the item goes where any version but the latest carries its time. An older version's
// item always does, since a version's row stays as long as its file and keeps its time. An item of the
// latest version stays, as after a rename whose batch the time limit ended, unless an older version
// shares its time; then it is written again with the queued retry.
const deleteObsoleteFileItemQuery = `
	delete from search_items
	 where kind = 'document' and id = (
	       select s.id from search_items s join file_text f on f.artifact_id = $1::text::uuid
	        where s.kind = 'document' and s.id = $1::text
	          and exists (select from artifact_versions v
	                       where v.artifact_id = f.artifact_id and v.number <> f.number and v.created_at = s.written_at)
	          for update of s skip locked)`

const searchItemsBatchEndedLine = "dispatch: a search items worker batch ran into a limit of the database server; the worker goes on with fewer rows"

// DrainSearchItemsQueue drains the queue in batches, each a transaction of its own, until none leaves
// rows behind (SearchItemsBatch's More), and answers how many rows it took in all. Its batches are
// sized as the worker's are, and share their sizes and turns (TryDrainSearchItemsQueue). It waits for
// the search items lock whoever holds it, and tries for no lease, as its caller must: a search where
// no worker runs drains the queue before it reads (api's DrainSearchItemsBeforeSearch), and has to
// see the queue empty whoever else drains it.
func (s *Store) DrainSearchItemsQueue(ctx context.Context, form versions.Form) (int, error) {
	drained := 0
	for {
		taken, more, _, err := s.onlySearchItemsWriter().drainSizedBatch(ctx, form, false, nil)
		drained += taken
		if err != nil || !more {
			return drained, err
		}
	}
}

const searchItemsWorkerLease = "search-items-worker"

// SearchItemsWorkerIdleTimeout is how long a worker batch's session may sit idle inside its
// transaction, between two of its statements, before Postgres ends the session
// (TryDrainSearchItemsQueue), in place of IdleTransactionTimeout. A process that freezes there
// (stopped, starved, or cut off without its socket closing) keeps the worker's lease and the search
// items lock until then, and every process's worker is refused or waits. It covers only those idle
// gaps: a backend that sends a read to a frozen client, or waits on a lock, is not idle, so a batch
// that waits behind another writer of search_items is not ended. It is far above the longest gap a
// batch leaves, the time the client takes to name the items a batch read and to build its write,
// which api's TestTwoSearchWorkersLockWaitsUnderLoad logs.
const SearchItemsWorkerIdleTimeout = 30 * time.Second

const searchItemsWorkerIdleQuery = `select set_config('idle_in_transaction_session_timeout', $1, true)`

// TryDrainSearchItemsQueue runs one batch of the search items worker (search.RunSearchItemsWorker) in a
// transaction of its own. It answers how many queue rows it took, whether the worker goes on at once
// with another batch (more), and whether it held the worker's lease, search-items-worker
// (duty.TryTransactionLease). Where another process's worker batch holds that lease it answers held
// false at once, having taken no row, changed no size and waited on nothing: that batch drains the
// queue's head for every process, and a second worker that waited on the search items lock for it
// would hold a pooled connection, its backend and the waiting statement's snapshot, only to drain what
// it left.
//
// The batch asks for the size that the time of the last one leaves (NextTimedBatch,
// SearchItemsQueueBatchTarget), from one row in a new Store and at most SearchItemsQueueBatch. The
// Store keeps the size between calls, for every caller in the process. A batch that came back short
// inside the target leaves the size as it was, since its time says nothing of a full one's. The time
// starts once the batch holds the search items lock, so no wait for it counts. more is
// SearchItemsBatch's More.
//
// A batch of other rows than files ends at SearchItemsBatchBytes too. It reads the lengths of the first
// rows that wait, and where those items hold more than one batch does, batches take turns: one of the
// shortest texts, then one that begins with the item that waits longest, in a size of its own. So a
// short text waits for no long one that came before it, and a long one waits for one batch of short
// ones at most. Where less waits, the batch takes the rows in the queue's order.
//
// A batch of text files counts files where another counts rows, by the same rule and in a size of its
// own: the time of one says nothing of the other's. It starts at one file each time a batch of files
// does not follow another that left files, and after the queue was empty (SearchItemsQueued), since
// many long files can come at once after many short ones, and a size those had reached would hold up
// every write behind the batch. Files have the next turn after a batch of other rows that took fewer
// than it asked for and left files, and after one that failed. So a row that can never be written
// keeps no file waiting, files wait while other rows fill every batch, and another row waits behind
// one batch of files at most.
//
// Two limits of the server end a batch: the statement_timeout, and one that PostgreSQL answers with an
// error of class 54, as its text parser does where a text passes its stack. A batch of the rows of
// several items that a limit ended wrote nothing, and the same rows would end the same batch again, so
// the next asks for at most half of them: it answers no row, more, and no error. Where the rows of the
// ended batch all name one item, however many they are, it moves every queue row of the item to the
// queue's end before it lets the lease and the search items lock go, so no other process takes them
// first and the rows behind them are next. The batch of a file also deletes an item that an older
// version left, so a search does not find the file by words it no longer holds while its latest version
// cannot be written. It passes over an item that another transaction holds, which then stays until the
// file's next batch. The batch then fails with a SearchItemEndedAloneError, which names the item. The
// move notifies no channel. Any other failure leaves the queue and the size of the other rows as they
// were, and the turn goes to files after a batch of other rows, and to other rows after a batch of
// files.
//
// The batch leaves the rows of the items in beside where they are, and takes, counts and gives the turn
// to the others as though the queue did not hold them.
//
// Holding the lease, the batch takes the search items lock as every writer of an item's text does
// (DrainSearchItemsQueueIn), so it waits behind a transaction that takes that lock without it, and
// no row read earlier lands over one read later. The lease is taken before the lock, nothing takes
// them in the other order and a try never waits, so the two cannot deadlock.
//
// The transaction sets its idle timeout (SearchItemsWorkerIdleTimeout, or s.SearchItemsWorkerIdle
// where a test sets one) before it tries for the lease, so no moment of it holds the lease without
// the timeout.
func (s *Store) TryDrainSearchItemsQueue(ctx context.Context, form versions.Form, beside ...SearchItemKey) (taken int, more, held bool, err error) {
	return s.onlySearchItemsWriter().TryDrainSearchItemsQueue(ctx, form, beside...)
}

// RetrySearchItem runs one batch of the search items worker that takes every queue row of item and no
// other item's, a text file's as another's, so a limit of the server that ends it once it holds a row
// ends the item alone (SearchItemEndedAloneError). One that ends it before that is a failure like any
// other. It answers whether it held the worker's lease as TryDrainSearchItemsQueue does, and it leaves
// the sizes of that one's batches as they were. After a text file it gives the other rows the turn, as
// a batch of files does.
func (s *Store) RetrySearchItem(ctx context.Context, form versions.Form, item SearchItemKey) (held bool, err error) {
	return s.onlySearchItemsWriter().RetrySearchItem(ctx, form, item)
}

// TryDrainSearchItemsQueue is Store.TryDrainSearchItemsQueue for this writer.
func (w *SearchItemsWriter) TryDrainSearchItemsQueue(ctx context.Context, form versions.Form, beside ...SearchItemKey) (taken int, more, held bool, err error) {
	return w.drainSizedBatch(ctx, form, true, beside)
}

// RetrySearchItem is Store.RetrySearchItem for this writer.
func (w *SearchItemsWriter) RetrySearchItem(ctx context.Context, form versions.Form, item SearchItemKey) (held bool, err error) {
	batch, held, _, err := w.drainBatch(ctx, form, SearchItemsAsk{only: item}, true)
	if batch.files > 0 {
		w.searchItemsQueueFilesFirst.Store(false)
	}
	return held, err
}

func (w *SearchItemsWriter) drainSizedBatch(ctx context.Context, form versions.Form, worker bool, beside []SearchItemKey) (taken int, more, held bool, err error) {
	ask := SearchItemsAsk{
		Rows:       max(int(w.searchItemsQueueRows.Load()), 1),
		Files:      max(int(w.searchItemsQueueFiles.Load()), 1),
		FilesFirst: w.searchItemsQueueFilesFirst.Load(),
		Beside:     beside,
	}
	batch, held, took, err := w.drainBatch(ctx, form, ask, worker)
	if !held || err != nil && (batch.Taken == 0 || !endedByAServerLimit(ctx, err)) {
		if batch.Taken > 0 {
			w.searchItemsQueueFilesFirst.Store(batch.files == 0)
			w.searchItemsQueueFiles.Store(1)
		}
		return 0, false, held, err
	}
	size, asked := &w.searchItemsQueueRows, ask.Rows
	switch {
	case batch.files > 0:
		size, asked = &w.searchItemsQueueFiles, ask.Files
	case batch.ofOldest:
		size, asked = &w.searchItemsQueueOldest, batch.asked
	}
	next := nextSearchItemsQueueBatch(asked, batch.counted(), took)
	if err != nil {
		next = max(min(next, batch.counted()/2), 1)
	}
	w.searchItemsQueueFilesFirst.Store(batch.files == 0 && (batch.filesWait || err != nil))
	w.searchItemsQueueFiles.Store(1)
	if batch.files == 0 || batch.More {
		size.Store(int64(next))
	}
	var alone *SearchItemEndedAloneError
	switch {
	case errors.As(err, &alone):
		return 0, false, true, err
	case err != nil:
		slog.Warn(searchItemsBatchEndedLine, "rows", batch.Taken, "files", batch.files, "held", took, "next", next, "error", err)
		return 0, true, true, nil
	}
	return batch.Taken, batch.More, true, nil
}

func endedByAServerLimit(ctx context.Context, err error) bool {
	return ReadCancellation(ctx, err) == TimedOut || ReadSQLState(err).ProgramLimitExceeded()
}

func nextSearchItemsQueueBatch(asked, taken int, held time.Duration) int {
	if taken < asked && held <= SearchItemsQueueBatchTarget {
		return asked
	}
	return NextTimedBatch(taken, SearchItemsQueueBatch, held, SearchItemsQueueBatchTarget, false)
}

func (w *SearchItemsWriter) drainBatch(ctx context.Context, form versions.Form, ask SearchItemsAsk, worker bool) (batch SearchItemsBatch, held bool, took time.Duration, err error) {
	s := w.store
	ctx = poolguard.WithTransactionTracking(ctx)
	turn, err := w.takeTurn(ctx)
	if err != nil {
		return SearchItemsBatch{}, false, 0, err
	}
	defer turn.end()
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return SearchItemsBatch{}, false, 0, fmt.Errorf("begin a batch of the search items queue: %w", err)
	}
	defer tx.Rollback(ctx)
	if worker {
		idle := cmp.Or(s.SearchItemsWorkerIdle, SearchItemsWorkerIdleTimeout)
		if _, err := tx.Exec(ctx, searchItemsWorkerIdleQuery, strconv.FormatInt(idle.Milliseconds(), 10)); err != nil {
			return SearchItemsBatch{}, false, 0, fmt.Errorf("set the search items worker batch's idle timeout: %w", err)
		}
		leased, err := duty.TryTransactionLease(ctx, tx, searchItemsWorkerLease)
		if err != nil || !turn.leased(leased) {
			return SearchItemsBatch{}, false, 0, err
		}
	}
	if err := w.lockSearchItems(ctx, tx); err != nil {
		return SearchItemsBatch{}, true, 0, err
	}
	locked := s.clk().Now()
	defer func() { took = s.clk().Now().Sub(locked) }()
	fileText := s.FileSearch != FileSearchOff
	if w.oldestNext.Load() {
		ask.oldest = cmp.Or(int(w.searchItemsQueueOldest.Load()), SearchItemsQueueBatch)
	}
	claimed, err := turn.claim(ctx, tx, form, fileText, ask)
	if err != nil {
		return SearchItemsBatch{}, true, 0, err
	}
	savepoint, err := tx.Begin(ctx)
	if err != nil {
		return SearchItemsBatch{}, true, 0, fmt.Errorf("set the savepoint of a batch of the search items queue: %w", err)
	}
	batch, failed := drainSearchItemsIn(ctx, savepoint, form, fileText, ask, claimed)
	if claimed == nil {
		w.passTurn(ask, batch.Taken, batch.searchItemsSaid)
	}
	switch {
	case failed == nil:
		if err := savepoint.Commit(ctx); err != nil {
			return SearchItemsBatch{}, true, 0, fmt.Errorf("release the savepoint of a batch of the search items queue: %w", err)
		}
	case batch.items == 1 && endedByAServerLimit(ctx, failed):
		err := savepoint.Rollback(ctx)
		if err == nil {
			_, err = tx.Exec(ctx, moveSearchItemToQueueEndQuery, batch.first.Kind, batch.first.ID)
		}
		if err != nil {
			return SearchItemsBatch{}, true, 0, fmt.Errorf("move %s %s, whose search item a limit ended alone, to the queue's end: %w", batch.first.Kind, batch.first.ID, err)
		}
		if batch.files > 0 {
			if err := w.deleteObsoleteFileItem(ctx, tx, batch.first); err != nil {
				return SearchItemsBatch{}, true, 0, err
			}
		}
		failed = &SearchItemEndedAloneError{Item: batch.first, err: failed}
		turn.list(batch.first)
	default:
		return batch, true, 0, failed
	}
	if err := tx.Commit(ctx); err != nil {
		return SearchItemsBatch{}, true, 0, fmt.Errorf("commit a batch of the search items queue: %w", err)
	}
	return batch, true, 0, failed
}

// SearchItemsAsk is what one batch of the search items worker may take: at most Rows queue rows that
// name no text file or, where it takes text files, at most Files of them. FilesFirst gives text files
// the turn, where the queue holds any. The batch leaves the rows of the items in Beside where they are,
// as though the queue did not hold them.
type SearchItemsAsk struct {
	Rows, Files int
	FilesFirst  bool
	Beside      []SearchItemKey
	only        SearchItemKey
	oldest      int
}

func (a SearchItemsAsk) arguments() []any {
	kinds, ids := searchItemKeyColumns(a.Beside)
	return []any{kinds, ids, a.Rows, a.Files, a.FilesFirst, SearchItemsBatchBytes, a.oldest}
}

type searchItemsSaid struct{ ofFiles, filesWait, othersWait, crowded bool }

// SearchItemsBatch is what one batch of the search items worker took, a batch that failed included.
//
// Taken is how many queue rows it took. More is whether rows may still wait: the batch took all that
// it asked for, or it left other items behind. So a caller that wants the queue empty runs batches
// until More is false, and compares Taken with no number.
type SearchItemsBatch struct {
	Taken    int
	More     bool
	items    int
	files    int
	first    SearchItemKey
	asked    int
	ofOldest bool
	searchItemsSaid
}

func (b SearchItemsBatch) counted() int {
	if b.files > 0 {
		return b.files
	}
	return b.Taken
}

// DrainSearchItemsQueueIn runs one batch of the search items worker in tx, a transaction of the
// caller's that the caller commits: the batch holds the search items lock until tx ends, and the queue
// rows it takes go only with tx's commit. It tries for no worker's lease, so a caller other than the
// worker, as cmd/dispatch-seed is, waits for the search items lock whoever holds it.
//
// The batch takes rows that name no text file, wherever in the queue they stand: at most ask.Rows of
// them and SearchItemsBatchBytes of text, each item with all its rows, and always one item. It takes the
// oldest first or, where more waits than one batch holds, the shortest. Where none waits it takes text files, the oldest first and at most ask.Files, each with every
// queue row that names it, so it is written once. ask.FilesFirst turns that order round. A batch never
// takes both: a file's text is up to 1 MiB (filetext.TextLimit), whose item takes a second or so to
// write, and a person's comment does not wait for it in one statement.
//
// It finds the rows to take once and deletes them by their ids, whatever the statistics say: the
// queue is almost empty most of the time, and with a plan from then PostgreSQL can read a joined list
// of ids again for each row of a backlog.
//
// fileText says whether the batch reads file_text. It is false for a store with FileSearchOff, and on
// a schema without that table (migration 20261224024523), which a tool on an older schema
// (dispatch-seed) reads from the catalogue: form came before it, so form cannot say. Without it a
// row that names a file counts as one of an item that is gone: the batch takes the row and deletes
// the item that the file has.
func DrainSearchItemsQueueIn(ctx context.Context, tx pgx.Tx, form versions.Form, fileText bool, ask SearchItemsAsk) (batch SearchItemsBatch, err error) {
	if err := lockSearchItems(ctx, tx); err != nil {
		return batch, err
	}
	return drainSearchItemsIn(ctx, tx, form, fileText, ask, nil)
}

func drainSearchItemsIn(ctx context.Context, tx pgx.Tx, form versions.Form, fileText bool, ask SearchItemsAsk, claimed *searchItemsClaim) (batch SearchItemsBatch, err error) {
	query, asked := searchItemsChoiceOf(form, fileText).take, ask.arguments()
	if (ask.only != SearchItemKey{}) {
		query, asked = takeSearchItemQuery, []any{ask.only.Kind, ask.only.ID}
	}
	if claimed != nil {
		query, asked = claimed.takeQuery()
	} else {
		waits := false
		if err := tx.QueryRow(ctx, `select exists (select from search_items_queue)`).Scan(&waits); err != nil {
			return batch, fmt.Errorf("read whether the search items queue holds a row: %w", err)
		}
		if !waits {
			return batch, nil
		}
	}
	queued, err := tx.Query(ctx, query, asked...)
	if err != nil {
		return batch, fmt.Errorf("take the search items queue: %w", err)
	}
	taken := map[string][]string{}
	seen := map[SearchItemKey]bool{}
	var said searchItemsSaid
	var applied []SearchItemKey
	for queued.Next() {
		var key SearchItemKey
		if err := queued.Scan(&key.Kind, &key.ID, &said.ofFiles, &said.filesWait, &said.othersWait, &said.crowded); err != nil {
			queued.Close()
			return batch, fmt.Errorf("read a search items queue row: %w", err)
		}
		if batch.Taken == 0 {
			batch.first = key
		}
		batch.Taken++
		if seen[key] {
			continue
		}
		batch.items++
		seen[key] = true
		taken[key.Kind] = append(taken[key.Kind], key.ID)
		applied = append(applied, key)
	}
	queued.Close()
	if err := queued.Err(); err != nil {
		return batch, fmt.Errorf("take the search items queue: %w", err)
	}
	if batch.Taken == 0 {
		batch.More = claimed != nil && len(claimed.items) > 0
		return batch, nil
	}
	batch.asked, batch.searchItemsSaid = ask.Rows, said
	if said.ofFiles {
		batch.files = batch.items
		batch.More = batch.files == ask.Files
	} else {
		if batch.ofOldest = said.crowded && ask.oldest > 0; batch.ofOldest {
			batch.asked = ask.oldest
		}
		batch.More = batch.Taken >= batch.asked || said.othersWait || said.filesWait
	}
	readAt := time.Now()
	var items []searchItem
	for _, source := range searchItemSourcesOf(form) {
		ids := taken[source.kind]
		if len(ids) == 0 || source.fileText && !fileText {
			continue
		}
		read, err := readSearchItems(ctx, tx, source, ids)
		if err != nil {
			return batch, err
		}
		items = append(items, read...)
	}
	for _, item := range items {
		delete(seen, SearchItemKey{item.kind, item.id})
	}
	goneKinds, goneIDs := searchItemKeyColumns(slices.Collect(maps.Keys(seen)))
	if claimed != nil {
		err = upsertSearchItemsBeside(ctx, tx, items, goneKinds, goneIDs)
	} else {
		_, err = upsertSearchItems(ctx, tx, items)
	}
	if err != nil {
		return batch, err
	}
	if len(goneIDs) > 0 {
		if _, err := tx.Exec(ctx, deleteSearchItemsQuery, goneKinds, goneIDs); err != nil {
			return batch, fmt.Errorf("delete %d search items that are gone: %w", len(goneIDs), err)
		}
	}
	custom := pgxConnOf(tx).PgConn().CustomData()
	pending, _ := custom[takenSearchItemsKey].([]takenSearchItems)
	custom[takenSearchItemsKey] = append(pending, takenSearchItems{items: applied, readAt: readAt})
	return batch, nil
}
