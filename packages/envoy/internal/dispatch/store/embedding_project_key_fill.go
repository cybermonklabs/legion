package store

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/poolguard"
)

// ErrEmbeddingProjectKeyProgressGone is the row 20261109120100 creates for the fill to record
// its place in not being there to read: the row absent from the table, or the table absent from
// the database. Every read of that row below answers it wrapped around Postgres's own error, so
// the caller that has to tell this apart from a failure it should try again - the loop that
// keeps taking the lease until the labelling is over (api.RunEmbeddingProjectKeyFill) - reads
// one sentinel rather than a SQLSTATE of its own.
//
// The two are one condition and not two because the fill wants the same thing of both: nothing
// in this release deletes either, so a database missing one is a database somebody repaired by
// hand, one restored from a dump taken before 20261109120100, or one somebody is moving, and in
// every one of them the pass has no cursor to start from and no done to record. Waiting brings
// neither back.
var ErrEmbeddingProjectKeyProgressGone = errors.New("the embeddings project_key fill has no progress row to read")

// EmbeddingProjectKeyBatch is how many embeddings rows one transaction of
// FillEmbeddingProjectKeys labels, and this is the one passage that says what a label costs and
// how fast the pass goes; everything else about the fill points here.
//
// What it costs is not the row. embeddings.embedding is stored external (pg_attribute.attstorage
// = 'e'), so the vector stays in TOAST and no TOAST row is rewritten: a label writes one new heap
// tuple of about 253 bytes. What it costs is the vector index the row is in. Relabelling 20,000
// rows of the load-test deployment grew embeddings_cosine from 133,328 KiB to 231,136 KiB -
// 4.9 KiB a labelled row with embeddings_kind_project also present, 6.6 KiB without it - and an
// HNSW index only grows, so vacuum gives none of it back. Extrapolated to that deployment's
// 1,109,536 embedded rows (an extrapolation, not a measurement: the 20,000-row figure is what was
// measured) a whole pass asks for about 5.2 GiB of free disk and keeps it until someone rebuilds
// the index, which is what a deployment has to have free before it takes this release.
//
// How fast it goes, in the two shapes the round measured. Labelled in place, as this pass does,
// each row pays its own HNSW maintenance: 120,000 rows in 12 m 50 s and 19,650 in 86 s, which is
// 156 to 228 rows a second, so a deployment of 1,109,536 rows is one to two hours. Relabelled
// whole, with the index work taken once at the end rather than row by row, the same 1,109,536
// rows took 31 m 41 s - 584 rows a second, of which about 31 m is the HNSW work alone. The two
// figures are the same work paid in two shapes, and the pass plans by the first: nothing here
// goes faster than 228 rows a second (INFRA-988,
// 20261109120100_embeddings_project_key_backfill.up.sql).
//
// 200 rows is about a second at those rates, which is the longest a live write of a row this
// batch has already taken - the enqueue of a window whose text just changed - waits for the
// batch's commit. Smaller batches would buy that writer little and cost one more commit, one
// more `for update` of the cursor and one more descent of embeddings_pkey each. A label of a row
// holding a vector of a meaning vector kind also copies it into its owner's partition, an HNSW
// insert once that partition's graph exists, so a batch can run far longer than that: one that
// passes its statement bound (embeddingProjectKeyFillBounds) rolls back, and the pass sends the
// next with half as many rows, never fewer than one (fillEmbeddingProjectKeys).
const EmbeddingProjectKeyBatch = 200

// embeddingProjectKeyProgressEvery is how often a running fill says where it has got to. The pass
// is one to two hours on a deployment of a million vectors, at 156 to 228 rows a second
// (EmbeddingProjectKeyBatch's measurements), so a line every half minute is 120 to 240 lines for
// the whole of it: enough for a reader of a rolling deploy to see the row count climbing within
// one scroll of the log, and far short of the one line per batch - 5,500 of them - that logging
// each second of work would be.
//
// It is a variable only so a test can see a progress line without labelling a deployment's worth
// of rows, as duty's jitterN is a variable only so a test can fix the draw
// (internal/dispatch/duty/ticker.go:22).
var embeddingProjectKeyProgressEvery = 30 * time.Second

// fillEmbeddingProjectKeysCursorQuery reads the cursor the next batch starts from. It is a
// statement of its own so that the batch below can be planned against the values it answers,
// bound as parameters, which is what lets the planner read them as the constants they are.
//
// The cursor is read `for update`, which is what makes two processes filling at once take
// different batches rather than the same one: the lock is held to the batch's commit, so the
// second waits for the first and then reads the cursor it moved. The pass also runs under the
// lease embeddings-project-key-fill (api.RunEmbeddingProjectKeyFill), which keeps a second
// process out of the fill altogether; this lock is what still holds where a lease has expired
// under a process that stalled rather than stopped, and it costs one read of a one-row table
// per batch.
//
// Why the cursor is not a CTE of the batch any longer. It was `with progress as (select kind,
// id from embeddings_project_key_backfill for update)`, joined to embeddings in the batch's
// own CTE, and the planner made that join a nested loop whose inner side is the cursor:
// measured on the load-test deployment's own database, 1,104,667 embedded rows,
// `EXPLAIN (ANALYZE, BUFFERS)` of the batch as the fill issues it read
//
//	->  CTE Scan on progress p (actual time=316.918..316.918 rows=1.00 loops=400)
//	->  Index Scan using embeddings_pkey on embeddings e (actual time=0.028..1.794 rows=400.00 loops=1)
//	Rows Removed by Join Filter: 200
//	Execution Time: 126769.773 ms
//
// - 127 s for one batch of 200 rows, which is about eight days for the table, and the whole of
// it is the cursor re-read once per candidate row. A cursor the planner cannot see is also a
// cursor it cannot push into the index: the scan answered 400 rows for a batch of 200 and a
// join filter threw half of them away, where a bound pair is an index condition and the scan
// answers exactly the batch. The shape passed its tests and a warm reading of it because on a
// small warm database the same statement is fast - the fill labelled 2,200 rows in 30 s there -
// so the test that holds this shape in place is a plan test, not a timing one
// (TestTheEmbeddingProjectKeyBatchReadsOneBoundedIndexScan).
const fillEmbeddingProjectKeysCursorQuery = `select kind, id from embeddings_project_key_backfill for update`

// fillEmbeddingProjectKeysBatchQuery is one batch: it takes the next EmbeddingProjectKeyBatch
// rows by keyset from the cursor, labels each one whose project_key is still null from the
// owner the row belongs to, moves the cursor to the last row it took, and answers the rows it
// labelled and whether the pass is finished. $1 and $2 are the cursor
// fillEmbeddingProjectKeysCursorQuery answered, $3 the batch size.
//
// `batch` is the keyset: the next rows above the cursor in (kind, id) order, which is
// embeddings' own primary key, so the scan starts where the last batch stopped instead of
// counting past it as an `offset` would. It takes the rows of every kind, the issue's whole-text
// rows among the four window kinds, because every arm of meaning search now reads the column
// (api/search.go).
//
// No index is added for this read, and in particular no partial
// `embeddings (kind, id) where project_key is null`. The keyset is the table's own primary
// key, so a batch is one descent of embeddings_pkey and exactly $3 entries of it wherever the
// cursor stands - the plan test reads 200 entries at the start of the table and 200 from the
// middle of it. What a partial index buys a backfill is the labelled rows a late batch walks
// past, and a keyset leaves none to walk past: every row the pass reads it leaves behind it.
// The rows it reads and does not write are the ones stored since 20261109120000, which the
// write functions labelled themselves, and those are spread over the whole key range rather
// than banked above the cursor. Against nothing it would cost a second index built over
// 1,104,667 rows under the ACCESS EXCLUSIVE lock of a migration (20261109120000's header), an
// entry to maintain on every row written for as long as it existed, and an index that shrinks
// to empty as the pass it serves finishes.
//
// `labelled` writes only where project_key is still null, so a row written since 20261109120000
// - which the write functions label themselves - is read and left alone rather than rewritten,
// and a second run of the pass over the same keys writes nothing. The value is
// embeddings_owner_project_key's, the one definition of the project a row belongs to
// (20261109120000), and `batch` computes it: once per row of the batch, in the target list of
// the scan that reads the row anyway, rather than once in the update's own filter and again in
// its `set`, which is what naming a plpgsql function twice would cost.
//
// It also writes only where that value is a project. A row whose owner is gone resolves to
// null and would be written null over null: a new heap tuple of about 253 bytes and an entry
// in every index the row is in, the vector index among them, which only grows
// (EmbeddingProjectKeyBatch holds what that costs). It gains nothing, since the row comes out
// as unlabelled as it went in: measured over the sixteen unlabellable rows this round read,
// eleven of them moved tuple for a null written over null (INFRA-988). Such a row stays null
// for ever: nothing can label it, no join would have returned it to a scoped search either,
// and the block index deletes such a window when it next sees its owner. The cursor still
// walks past it like any other row, because the cursor comes from `batch`, which takes every
// row whatever its owner.
//
// So the count is of the rows that gained a project, `count(project_key)` over what the write
// returned: the nine owner shapes that resolve to no project - an item whose row is gone, an id
// in no shape a uuid cast takes, a retired whole-text row, each kind of orphan - are walked
// past and not written, and counting them told a reader of the finish line that 16 rows had
// been labelled where 5 had (INFRA-988).
//
// The cursor comes from `batch` and never from `labelled`'s `returning`: a row already labelled
// returns nothing, so a cursor taken from the write would stall on the first such row. `done`
// is set when the batch took no further row, which is the pass finished; the cursor then stays
// where it is.
//
// A label of a row of the five meaning vector kinds runs the sync, which takes the row's meaning
// vector owner key in shared mode, and the meaning vector fill or an owner repair may hold it
// exclusively. So `tried` tries each such key without waiting (MeaningVectorOwnerTry), `labelled`
// writes only the rows whose key it holds, and the cursor stops before the first row it was
// refused (`refused`), which the next batch reads again; the statement answers that row's owner.
// A row another transaction holds ends the batch at the transaction's 1 ms lock_timeout
// (fillEmbeddingProjectKeysBatch).
//
// `batch` is read once and kept. Two references to a CTE already mean `as materialized`, which
// is written out here because the defect this statement replaced was a side the planner read
// again for every candidate row, and an edit that left this CTE with one reference would
// quietly inline it into the two statements that read it - and inlined, the owner lookup in its
// target list would be made once per reference rather than once.
var fillEmbeddingProjectKeysBatchQuery = `
	with batch as materialized (
		select e.kind, e.id,
		       case when e.project_key is null then embeddings_owner_project_key(e.kind, e.id) end as owner_project_key
		  from embeddings e
		 where (e.kind, e.id) > ($1::text, $2::text)
		 order by e.kind, e.id
		 limit $3
	), tried as materialized (
		select b.kind, b.id, b.owner_project_key,
		       b.kind not in ` + MeaningVectorKindList + ` or ` + MeaningVectorOwnerTry("b.kind", "b.id") + ` as taken
		  from batch b
		 where b.owner_project_key is not null
	), refused as (
		select t.kind, t.id from tried t where not t.taken order by t.kind, t.id limit 1
	), last as (
		select b.kind, b.id from batch b
		 where not exists (select 1 from refused) or (b.kind, b.id) < (select r.kind, r.id from refused r)
		 order by b.kind desc, b.id desc limit 1
	), labelled as (
		update embeddings e
		   set project_key = t.owner_project_key
		  from tried t
		 where e.kind = t.kind and e.id = t.id and e.project_key is null and t.taken
		returning e.project_key
	), moved as (
		update embeddings_project_key_backfill
		   set kind = coalesce((select kind from last), embeddings_project_key_backfill.kind),
		       id = coalesce((select id from last), embeddings_project_key_backfill.id),
		       done = not exists (select 1 from batch)
		returning done
	)
	select (select count(project_key) from labelled), (select done from moved),
	       coalesce((select r.kind || '/' || split_part(r.id, '#', 1) from refused r), ''),
	       exists (select 1 from last)`

// EmbeddingProjectKeyFillDone answers whether the pass has recorded itself finished, which is
// the one column of the cursor row a reader outside the pass needs: the process that keeps
// trying for the lease until the labelling is over reads it between tries
// (api.RunEmbeddingProjectKeyFill), and reads it rather than calling the fill again, which would
// write the fill's own "nothing to do" line every interval for the life of the process.
//
// It costs one row of a one-row table by its only key and takes no lock: a pass running in
// another process holds that row `for update` only for the length of a batch, and a reader that
// sees the value a batch is about to change tries again at its own interval.
func (s *Store) EmbeddingProjectKeyFillDone(ctx context.Context) (bool, error) {
	var done bool
	if err := s.Pool.QueryRow(ctx, "select done from embeddings_project_key_backfill").Scan(&done); err != nil {
		return false, fmt.Errorf("read whether the embeddings project_key fill is finished: %w",
			progressRowGone(ErrEmbeddingProjectKeyProgressGone, err))
	}
	return done, nil
}

// FillEmbeddingProjectKeys labels the embeddings rows stored before 20261109120000 added
// project_key, and answers how many of them gained a project. The boot starts it in the
// background under a lease (api.RunEmbeddingProjectKeyFill): the pass is one to two hours on a
// deployment of a million vectors (EmbeddingProjectKeyBatch), and until it has recorded itself
// done an unlabelled row is invisible to the column's own predicate - which is worse than the
// release before this one, since that release found the row through the owner each meaning arm
// joins. So a project-scoped meaning search is answered by that older, joined predicate until
// this pass records itself done (api/search.go, meaningProjectScope), the server serves while
// the pass runs, and every batch moves rows onto the predicate the column exists for.
//
// A pass already finished costs one row: the progress row 20261109120100 creates says so, and
// this reads nothing else. Otherwise it loops, each iteration one short transaction that takes
// the next batch by keyset, labels it and commits, so no row it writes stays uncommitted for
// longer than its own batch and an enqueue that meets one of its keys waits for that batch
// alone. 20261109120100's header holds the measurement that says why.
//
// What it logs, which is the whole of what a reader of a rolling deploy sees of an hour-long
// pass: one line that it began and the cursor it begins from, one every
// embeddingProjectKeyProgressEvery while it runs, with the rows and batches so far, and one that
// it finished, with the rows, the batches and how long it took. A pass with nothing to do says so
// in the one line that costs it, and the lines are distinct sentences rather than one sentence in
// two tenses, so a reader of a stopped deployment's log can tell a fill still running from a fill
// that finished.
func (s *Store) FillEmbeddingProjectKeys(ctx context.Context) (int64, error) {
	return s.fillEmbeddingProjectKeys(ctx, EmbeddingProjectKeyBatch)
}

// fillEmbeddingProjectKeys is FillEmbeddingProjectKeys, starting from batches of size rows.
func (s *Store) fillEmbeddingProjectKeys(ctx context.Context, size int) (int64, error) {
	var fromKind, fromID string
	var done bool
	if err := s.Pool.QueryRow(ctx, "select kind, id, done from embeddings_project_key_backfill").
		Scan(&fromKind, &fromID, &done); err != nil {
		return 0, fmt.Errorf("read the embeddings project_key fill's progress: %w",
			progressRowGone(ErrEmbeddingProjectKeyProgressGone, err))
	}
	if done {
		slog.Info("dispatch: the embeddings project_key fill has nothing to do: every row stored before this release carries its project")
		return 0, nil
	}
	// The cursor the pass starts from, which is the empty pair on a database no pass has reached
	// yet and the last row of the last committed batch on one a killed process left part-labelled:
	// the reader of the second boot's log sees it resume rather than start again.
	started := time.Now()
	slog.Info("dispatch: the embeddings project_key fill began",
		"from_kind", fromKind, "from_id", fromID, "batch", size)
	var labelled, batches int64
	said := started
	for {
		rows, finished, stalled, err := s.fillEmbeddingProjectKeysBatch(ctx, size)
		switch {
		case errors.Is(err, errEmbeddingProjectKeyBatchPassedBound) && size > 1:
			size = max(size/2, 1)
			slog.Info(embeddingProjectKeyHalvedLine, "batch", size, "code", ReadSQLState(err).Code(), "error", err)
			continue
		case errors.Is(err, errEmbeddingProjectKeyBatchPassedBound):
			// One row is the floor: a batch of none reads no row, which records the pass finished.
			slog.Info(embeddingProjectKeyFloorLine, "code", ReadSQLState(err).Code(), "error", err)
			stalled = true
		case err != nil:
			return labelled, err
		}
		labelled += rows
		batches++
		if stalled {
			pause := time.NewTimer(embeddingProjectKeyStalledPause)
			select {
			case <-ctx.Done():
				pause.Stop()
				return labelled, ctx.Err()
			case <-pause.C:
			}
			continue
		}
		if finished {
			slog.Info("dispatch: the embeddings project_key fill finished",
				"rows", labelled, "batches", batches, "duration", time.Since(started))
			return labelled, nil
		}
		// Timed from the last line rather than counted in batches, so the rate of the lines holds
		// whatever the database's own rate of rows is: a batch is about a second on the deployment
		// the measurements come from, and a tenth of that on an empty test database.
		if now := time.Now(); now.Sub(said) >= embeddingProjectKeyProgressEvery {
			said = now
			slog.Info("dispatch: the embeddings project_key fill is labelling",
				"rows", labelled, "batches", batches, "elapsed", now.Sub(started))
		}
	}
}

// embeddingProjectKeyStalledPause is how long the fill waits, holding nothing, after a batch whose
// first row it could not label: a key the meaning vector fill or an owner repair held, or a row a
// writer held. Their statements end within 3.5 s (MeaningVectorsFillStatementBound) and 5 s, so
// the pass tries a few times across one of them rather than at once and again.
const embeddingProjectKeyStalledPause = time.Second

// embeddingProjectKeyFillBounds bounds a batch's transaction: a lock_timeout of 1 ms, so each lock
// it takes is a try; the statement_timeout on each statement, $1 milliseconds
// (embeddingProjectKeyFillStatementBound), which the label's copies into partition graphs can run
// past (EmbeddingProjectKeyBatch); a transaction_timeout of $2 milliseconds
// (embeddingProjectKeyFillTransactionBound), which ends the whole transaction's work on the
// server, set to 0 first because PostgreSQL leaves running the timer a session default armed at
// the begin when a positive value replaces it, and arms one anew only from 0; and an
// idle_in_transaction_session_timeout of $3 (embeddingProjectKeyFillIdleBound), which ends it
// sooner where the client stops between its two statements. No timeout ends a commit whose flush
// the storage holds.
const embeddingProjectKeyFillBounds = `select set_config('lock_timeout', '1ms', true), set_config('statement_timeout', $1, true),
	set_config('transaction_timeout', '0', true), set_config('transaction_timeout', $2, true),
	set_config('idle_in_transaction_session_timeout', $3, true)`

// The whole-transaction bounds of a project-key fill batch (embeddingProjectKeyFillBounds): 4.5 s,
// under the 5 s every transaction of Dispatch keeps, past the 3.5 s of the batch's statement and
// the one-row read of the cursor before it; and 500 ms of a client stopped between the two.
const (
	embeddingProjectKeyFillTransactionBound = 4500 * time.Millisecond
	embeddingProjectKeyFillIdleBound        = 500 * time.Millisecond
)

// embeddingProjectKeyFillStatementBound is the statement_timeout of each statement of a batch:
// the meaning vector fill's, MeaningVectorsFillStatementBound. It is a variable only so a test can
// lift it past the transaction bound, which a batch's statement then outlasts; such a test is not
// parallel.
var embeddingProjectKeyFillStatementBound = MeaningVectorsFillStatementBound

// errEmbeddingProjectKeyBatchPassedBound marks a batch PostgreSQL ended at one of its bounds
// (embeddingProjectKeyFillBounds): statement_timeout (SQLSTATE 57014), transaction_timeout (25P04)
// or idle_in_transaction_session_timeout (25P03). It rolled back, and fillEmbeddingProjectKeys
// sends a smaller one.
var errEmbeddingProjectKeyBatchPassedBound = errors.New("an embeddings project_key fill batch passed its bound and rolled back")

// The lines fillEmbeddingProjectKeys writes for a batch that passed its bound, each with the
// SQLSTATE that ended it (code): the halving of the next batch, or, at one row, the pause before
// it tries that row again.
const (
	embeddingProjectKeyHalvedLine = "dispatch: the embeddings project_key fill batch passed its bound; halving the batch"
	embeddingProjectKeyFloorLine  = "dispatch: the embeddings project_key fill batch of one row passed its bound; trying it again"
)

// fillEmbeddingProjectKeysBatch runs one batch of at most size rows in a transaction of its own,
// under embeddingProjectKeyFillBounds, and commits it, answering the rows it labelled, whether the
// batch took no further row, which is the pass finished, and whether it stalled: its cursor did
// not move, because a try of its first row was refused (fillEmbeddingProjectKeysBatchQuery) or a
// row or a lock was held past the transaction's 1 ms lock_timeout, which rolls the batch back.
// Each refusal is logged (MeaningVectorOwnerBusy). A batch PostgreSQL ended at one of its bounds,
// at its commit too, answers errEmbeddingProjectKeyBatchPassedBound.
//
// Two statements, one transaction: the cursor is read and locked first and the batch is then
// planned against its values. Both properties the one statement had are the transaction's and
// not the statement's - the row lock is held to the commit, and the batch and the cursor it
// moves commit together or not at all - so splitting it costs a round trip to a one-row table
// and buys the plan fillEmbeddingProjectKeysCursorQuery's comment measures.
func (s *Store) fillEmbeddingProjectKeysBatch(ctx context.Context, size int) (labelled int64, finished, stalled bool, err error) {
	// A batch is a transaction like any other, so it is marked like any other: nothing it runs
	// may take a second pooled connection while it is open.
	ctx = poolguard.WithTransactionTracking(ctx)
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return 0, false, false, fmt.Errorf("begin an embeddings project_key fill batch: %w", err)
	}
	defer tx.Rollback(ctx)
	busy := func(err error) (int64, bool, bool, error) {
		slog.Info(MeaningVectorOwnerBusy, "site", "project-key-fill", "owner", "", "error", err)
		return 0, false, true, nil
	}
	passedBound := func(err error) bool {
		var pgErr *pgconn.PgError
		return ctx.Err() == nil && errors.As(err, &pgErr) && slices.Contains([]string{"57014", "25P04", "25P03"}, pgErr.Code)
	}
	millis := func(d time.Duration) string { return strconv.FormatInt(StatementTimeout(d).Milliseconds(), 10) }
	if _, err := tx.Exec(ctx, embeddingProjectKeyFillBounds, millis(embeddingProjectKeyFillStatementBound),
		millis(embeddingProjectKeyFillTransactionBound), millis(embeddingProjectKeyFillIdleBound)); err != nil {
		return 0, false, false, fmt.Errorf("bound an embeddings project_key fill batch: %w", err)
	}
	var fromKind, fromID string
	if err := tx.QueryRow(ctx, fillEmbeddingProjectKeysCursorQuery).Scan(&fromKind, &fromID); err != nil {
		switch {
		case IsLockNotAvailable(err):
			return busy(err)
		case passedBound(err):
			return 0, false, false, fmt.Errorf("%w: %w", errEmbeddingProjectKeyBatchPassedBound, err)
		}
		return 0, false, false, fmt.Errorf("take the embeddings project_key fill's cursor: %w",
			progressRowGone(ErrEmbeddingProjectKeyProgressGone, err))
	}
	var refused string
	var advanced bool
	if err := tx.QueryRow(ctx, fillEmbeddingProjectKeysBatchQuery, fromKind, fromID, size).
		Scan(&labelled, &finished, &refused, &advanced); err != nil {
		switch {
		case IsLockNotAvailable(err):
			return busy(err)
		case passedBound(err):
			return 0, false, false, fmt.Errorf("%w: %w", errEmbeddingProjectKeyBatchPassedBound, err)
		}
		return 0, false, false, fmt.Errorf("label a batch of embeddings rows with their project: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		if passedBound(err) {
			return 0, false, false, fmt.Errorf("%w: commit: %w", errEmbeddingProjectKeyBatchPassedBound, err)
		}
		return 0, false, false, fmt.Errorf("commit an embeddings project_key fill batch: %w", err)
	}
	if refused != "" {
		slog.Info(MeaningVectorOwnerBusy, "site", "project-key-fill", "owner", refused)
	}
	return labelled, finished, refused != "" && !advanced, nil
}
