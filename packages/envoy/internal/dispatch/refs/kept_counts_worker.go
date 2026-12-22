package refs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// KeptCounts is one process's worker of the ask's kept count. Each unit of its work is one
// REPEATABLE READ transaction: the pending rows turned into marks of the asks they reach, then the
// marked asks counted again, then the asks with no count under this build's definition and the
// current storage counted, the newest first. A count is written with the marks of its ask that its
// snapshot holds deleted; a worker whose snapshot is older than another's count of the same ask
// fails on the ask's row (40001), so it never replaces a newer count, and the marks it did not see
// stay for the next unit. After each unit it waits as long as the unit took, so it holds at most
// half of one connection, as the comment lists' warm-up does. It stores nothing while the storage
// identity is empty or the triggers are not this build's, says so once, and then runs a unit only
// at a wake or after keptCountRetry. Every transaction it opens begins with keptCountBegin, so none
// holds a migration's concurrent index build, which waits for every older snapshot, for long: a
// unit its bounds end rolls back, the pending rows and marks it read stay for a later unit, and a
// batch of asks to fill, taken off the list before its unit began, waits for the next read of that
// list. From the first unit a bound ends, each unit counts one ask (countBatchSize), and a recount
// that cannot count its one ask within the bounds leaves it marked and goes on with the marked asks
// after it (recountAfter), so an ask that cannot be counted within the bounds holds back no other.
type KeptCounts struct {
	Pool *store.Pool
	// Clock is the clock its waits run on; nil is clock.Real().
	Clock clock.Clock
	// BeforeCommit, when set, runs inside a unit that counted asks, after it wrote their counts
	// and deleted their marks and before it commits. Production leaves it nil: a test holds a
	// count there to write or read beside it.
	BeforeCommit func(asks []string)

	// manifest is the manifest the worker trusts the triggers under; empty is this build's
	// (keptCountManifest), and only a test sets another.
	manifest  string
	fill      []string
	fillAfter time.Time
	warned    bool
	// unstored is the last unit's: it stored nothing, since the storage was not trusted.
	unstored bool
	// singleCount is set once a count ended at a bound: a unit's asks roll back together, so from
	// then on each unit counts one ask, and an ask that cannot be counted rolls back no other.
	singleCount bool
	// recountAfter is the marked ask whose one-ask recount last ended at a bound; recounts take the
	// marked asks after it until none is left, then start from the first again.
	recountAfter string
}

const (
	// keptCountBatch is the most asks one unit counts.
	keptCountBatch = 10
	// keptCountFillList is the most asks one read of what is left to fill names.
	keptCountFillList = 1000
	// keptCountRoll is how long a count stored under another definition stands before this
	// build counts the ask again: the builds of a roll run at once, and each would otherwise
	// count again every ask the other had just counted.
	keptCountRoll = 10 * time.Minute
	// keptCountRetry is the least wait after a unit that failed for any reason but another
	// transaction's commit, which waits as long as it took where that is longer, and the wait after
	// one that stored nothing because the storage was not trusted.
	keptCountRetry = 5 * time.Second
	// keptCountStatementBound is the statement_timeout of each statement of the worker's
	// transactions, and keptCountTransactionBound their transaction_timeout. A migration's
	// concurrent index build waits for every snapshot older than it, up to its 5-minute
	// lock_timeout, so a unit must end far sooner whatever holds it. A healthy unit takes far less
	// than the bounds: in production each of the worker's two statements of one ask, the reader
	// keys and the count, took at most 34.8 ms, and all 46 of 23 asks 183.8 ms. The statement bound
	// is the lower, so a statement held on a lock in the unit's first second ends with an error of
	// its own, which keeps the connection; past that, the transaction bound ends the unit and
	// closes its connection.
	keptCountStatementBound   = 3500 * time.Millisecond
	keptCountTransactionBound = 4500 * time.Millisecond
)

// keptCountBegin is the begin of each of the worker's transactions: REPEATABLE READ, ended at
// keptCountTransactionBound whatever holds it, a statement or its client stalled between two, each
// statement ended at keptCountStatementBound, and marked as the worker's. Every statement after
// BEGIN is a SET, which takes no snapshot, so the transaction's snapshot, taken by its first
// statement that reads, stands only once every bound is armed: a SELECT of set_config would take
// it at its own parse, before its calls run. It is one message with no arguments, which pgx sends
// as one simple query. transaction_timeout is set to 0 first: PostgreSQL leaves running the timer
// a session default armed at the begin when a positive value replaces it, and arms one anew only
// from 0.
var keptCountBegin = `begin isolation level repeatable read; set local transaction_timeout = 0; ` +
	`set local transaction_timeout = ` + strconv.FormatInt(keptCountTransactionBound.Milliseconds(), 10) + `; ` +
	`set local statement_timeout = ` + strconv.FormatInt(keptCountStatementBound.Milliseconds(), 10) + `; ` +
	`set local dispatch.backlink_counts_worker = on`

// errUnstored is a unit that found the storage identity empty, a marking trigger or a guard
// missing or not in mode A, or the triggers and functions not this build's (keptCountManifest):
// no count it stored could be relied on, and it stores none.
var errUnstored = errors.New("the kept backlink counts' storage identity is empty or its triggers are not this build's")

// trustedStorage is the storage identity q's snapshot reads, or errUnstored where it is empty or
// the triggers and functions are not the ones the worker trusts (keptCountManifest).
func (w *KeptCounts) trustedStorage(ctx context.Context, q store.Queryer) (string, error) {
	var storage, manifest string
	if err := q.QueryRow(ctx, `select `+keptCountStorage+`, (`+keptCountManifestSQL+`)`).Scan(&storage, &manifest); err != nil {
		return "", fmt.Errorf("read the kept backlink counts' storage identity: %w", err)
	}
	trusted := w.manifest
	if trusted == "" {
		trusted = keptCountManifest
	}
	if storage == "" || manifest != trusted {
		return "", errUnstored
	}
	return storage, nil
}

// Run runs the worker until ctx ends: a unit at once, then the next one when the last has waited
// as long as it took, or, after a unit that failed, keptCountRetry where that is longer; once no
// unit has work it waits for wake, which the marking triggers' channel (KeptCountsChannel) signals
// at each writer's commit and after each LISTEN of the process's hub, or for the next read of what
// is left to fill, or, after a unit that stored nothing because the storage was not trusted, for
// keptCountRetry.
func (w *KeptCounts) Run(ctx context.Context, wake <-chan struct{}) {
	clk := w.clock()
	for ctx.Err() == nil {
		started := clk.Now()
		worked, err := w.Pass(ctx)
		if ctx.Err() != nil {
			return
		}
		switch {
		case err != nil:
			slog.Warn("dispatch: a kept backlink count unit failed", "error", err)
			if clk.Sleep(ctx, max(keptCountRetry, clk.Now().Sub(started))) != nil {
				return
			}
			continue
		case worked:
			if clk.Sleep(ctx, clk.Now().Sub(started)) != nil {
				return
			}
			continue
		}
		w.wait(ctx, clk, wake)
	}
}

// wait holds the worker until a wake, the end of ctx, or its timer: keptCountRetry after a unit
// that stored nothing because the storage was not trusted, which reaches no read of what is left
// to fill and so would otherwise find that read due at once and run unit after unit; else the
// next read of what is left to fill.
func (w *KeptCounts) wait(ctx context.Context, clk clock.Clock, wake <-chan struct{}) {
	after, timed := keptCountRetry, w.unstored
	if !timed && !w.fillAfter.IsZero() {
		after, timed = max(w.fillAfter.Sub(clk.Now()), 0), true
	}
	var timeout <-chan time.Time
	if timed {
		timer := clk.NewTimer(after)
		defer timer.Stop()
		timeout = timer.C()
	}
	select {
	case <-ctx.Done():
	case <-wake:
	case <-timeout:
	}
}

// Pass runs one unit: the pending rows if any, else the marked asks if any, else the next asks
// to fill. worked says it did one; a unit another transaction's commit refused worked too, since
// a later one takes the same work.
func (w *KeptCounts) Pass(ctx context.Context) (worked bool, err error) {
	w.unstored = false
	for _, unit := range []func(context.Context) (bool, error){w.expand, w.recount, w.fillNext} {
		worked, err := unit(ctx)
		if err != nil {
			var pgErr *pgconn.PgError
			if errors.As(err, &pgErr) && slices.Contains([]string{"40001", "40P01", "23505"}, pgErr.Code) {
				return true, nil
			}
			if errors.Is(err, errUnstored) {
				if !w.warned {
					w.warned = true
					slog.Warn("dispatch: the kept backlink counts' worker stores no count", "error", err)
				}
				w.unstored = true
				return false, nil
			}
			return false, err
		}
		if worked {
			return true, nil
		}
	}
	return false, nil
}

// clock is Clock, or clock.Real() where that is nil.
func (w *KeptCounts) clock() clock.Clock {
	if w.Clock == nil {
		return clock.Real()
	}
	return w.Clock
}

// begin opens one of the worker's transactions (keptCountBegin), as the worker that may change the
// count's own tables.
func (w *KeptCounts) begin(ctx context.Context) (pgx.Tx, error) {
	return w.Pool.BeginTx(ctx, pgx.TxOptions{BeginQuery: keptCountBegin})
}

// expand turns up to keptCountFillList pending rows into marks of the asks each reaches in the
// unit's snapshot (keptCountExpandSQL), raises the epoch where one is everything, and deletes
// them. One process expands at a time.
func (w *KeptCounts) expand(ctx context.Context) (bool, error) {
	tx, err := w.begin(ctx)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var mine bool
	if err := tx.QueryRow(ctx, `select pg_try_advisory_xact_lock(hashtext('backlink_counts'), 0)`).Scan(&mine); err != nil {
		return false, fmt.Errorf("take the expansion of the pending backlink marks: %w", err)
	}
	if !mine {
		return false, nil
	}
	rows, err := tx.Query(ctx, `select id, kind, key from backlink_pending order by id limit $1`, keptCountFillList)
	if err != nil {
		return false, fmt.Errorf("read the pending backlink marks: %w", err)
	}
	var ids []int64
	var kinds, keys []string
	everything := false
	for rows.Next() {
		var id int64
		var kind, key string
		if err := rows.Scan(&id, &kind, &key); err != nil {
			rows.Close()
			return false, fmt.Errorf("read the pending backlink marks: %w", err)
		}
		ids, kinds, keys = append(ids, id), append(kinds, kind), append(keys, key)
		everything = everything || kind == "everything"
	}
	if err := rows.Err(); err != nil {
		return false, fmt.Errorf("read the pending backlink marks: %w", err)
	}
	if len(ids) == 0 {
		return false, nil
	}
	if err := underCountBound(ctx, tx, nil, keptCountExpandSQL, kinds, keys); err != nil {
		return false, fmt.Errorf("mark the asks the pending backlink marks reach: %w", err)
	}
	if everything {
		if _, err := tx.Exec(ctx, `update backlink_count_epochs set epoch = epoch + 1`); err != nil {
			return false, fmt.Errorf("raise the kept backlink counts' epoch: %w", err)
		}
	}
	if _, err := tx.Exec(ctx, `delete from backlink_pending where id = any($1)`, ids); err != nil {
		return false, fmt.Errorf("delete the pending backlink marks: %w", err)
	}
	if _, err := tx.Exec(ctx, `select pg_notify($1, '')`, KeptCountsChannel); err != nil {
		return false, err
	}
	return true, tx.Commit(ctx)
}

// recount counts again up to countBatchSize marked asks after recountAfter that no other process
// is counting.
func (w *KeptCounts) recount(ctx context.Context) (bool, error) {
	tx, err := w.begin(ctx)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	batch := w.countBatchSize()
	rows, err := tx.Query(ctx, `
		select m.target_id from (
			select distinct target_id from backlink_marks
			where target_kind = 'ask' and target_id > $2 order by target_id limit $1
		) m where pg_try_advisory_xact_lock(hashtext('backlink_counts'), hashtext(m.target_id))`, batch, w.recountAfter)
	if err != nil {
		return false, fmt.Errorf("read the marked asks: %w", err)
	}
	asks, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return false, fmt.Errorf("read the marked asks: %w", err)
	}
	if len(asks) == 0 {
		w.recountAfter = ""
		return false, nil
	}
	err = w.finishCount(ctx, tx, asks)
	if err != nil && batch == 1 && keptCountTimedOut(err) {
		w.recountAfter = asks[0]
	}
	return err == nil, err
}

// fillNext counts up to countBatchSize asks that have no count under this build's definition and
// the current storage, from the list one read of them gave (readFill), the newest first. With none
// left it reads that list again after keptCountRoll.
func (w *KeptCounts) fillNext(ctx context.Context) (bool, error) {
	now := w.clock().Now()
	if len(w.fill) == 0 {
		if now.Before(w.fillAfter) {
			return false, nil
		}
		w.fillAfter = now.Add(keptCountRoll)
		fill, err := w.readFill(ctx)
		if err != nil {
			return false, err
		}
		if w.fill = fill; len(w.fill) == 0 {
			return false, nil
		}
		w.fillAfter = time.Time{}
	}
	batch := w.fill[:min(w.countBatchSize(), len(w.fill))]
	w.fill = w.fill[len(batch):]
	tx, err := w.begin(ctx)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	// Another process can have filled an ask of the batch since the list was read.
	rows, err := tx.Query(ctx, `
		select a from unnest($1::text[]) a
		where not exists (
			select 1 from backlink_counts c
			where c.target_kind = 'ask' and c.target_id = a and c.storage = `+keptCountStorage+`
				and (c.definition = $2 or c.counted_at > now() - $3::interval))
		and pg_try_advisory_xact_lock(hashtext('backlink_counts'), hashtext(a))`, batch, keptAskCountDefinition(), keptCountRoll.String())
	if err != nil {
		return false, fmt.Errorf("take the asks to fill: %w", err)
	}
	asks, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return false, fmt.Errorf("take the asks to fill: %w", err)
	}
	err = w.finishCount(ctx, tx, asks)
	return err == nil, err
}

// countBatchSize is the most asks one unit counts: keptCountBatch, or one once a count ended at a
// bound (singleCount).
func (w *KeptCounts) countBatchSize() int {
	if w.singleCount {
		return 1
	}
	return keptCountBatch
}

// finishCount counts asks in tx and commits it, and sets singleCount where a bound ended either.
func (w *KeptCounts) finishCount(ctx context.Context, tx pgx.Tx, asks []string) (err error) {
	if len(asks) != 0 {
		err = w.count(ctx, tx, asks)
	}
	if err == nil {
		err = tx.Commit(ctx)
	}
	if err != nil && keptCountTimedOut(err) {
		w.singleCount = true
	}
	return err
}

// keptCountTimedOut says whether err is the end of a unit at one of keptCountBegin's bounds: its
// transaction_timeout (25P04) or its statement_timeout (57014, which a cancel by request also
// raises, so its message tells the two apart).
func keptCountTimedOut(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && (pgErr.Code == "25P04" ||
		pgErr.Code == "57014" && strings.Contains(pgErr.Message, "statement timeout"))
}

// readFill reads, in one transaction of the worker's, up to keptCountFillList asks that have no
// count under this build's definition and the storage identity its snapshot reads, the newest
// first.
func (w *KeptCounts) readFill(ctx context.Context) ([]string, error) {
	tx, err := w.begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	storage, err := w.trustedStorage(ctx, tx)
	if err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, `
		select a.id::text from asks a
		where not exists (
			select 1 from backlink_counts c
			where c.target_kind = 'ask' and c.target_id = a.id::text and c.storage = $1
				and (c.definition = $2 or c.counted_at > now() - $3::interval))
		order by a.created_at desc, a.id
		limit $4`, storage, keptAskCountDefinition(), keptCountRoll.String(), keptCountFillList)
	if err != nil {
		return nil, fmt.Errorf("read the asks with no kept backlink count: %w", err)
	}
	fill, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read the asks with no kept backlink count: %w", err)
	}
	return fill, nil
}

// count counts each of asks in tx's snapshot under the storage identity that snapshot reads,
// writes each ask's row, and deletes the marks of those asks the snapshot holds.
func (w *KeptCounts) count(ctx context.Context, tx pgx.Tx, asks []string) error {
	storage, err := w.trustedStorage(ctx, tx)
	if err != nil {
		return err
	}
	statement, _ := backlinkCountSQL("ask", AskBacklinkExclusions, true)
	definition := keptAskCountDefinition()
	for _, ask := range asks {
		count, keys, deltas, err := keptAskParts(ctx, tx, statement, ask)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			insert into backlink_counts (target_kind, target_id, definition, storage, count, keys, deltas, counted_at)
			values ('ask', $1, $2, $3, $4, $5, $6, now())
			on conflict (target_kind, target_id) do update set definition = excluded.definition, storage = excluded.storage,
				count = excluded.count, keys = excluded.keys, deltas = excluded.deltas, counted_at = excluded.counted_at`,
			ask, definition, storage, count, keys, deltas); err != nil {
			return fmt.Errorf("store the kept backlink count of ask %s: %w", ask, err)
		}
	}
	if _, err := tx.Exec(ctx, `delete from backlink_marks where target_kind = 'ask' and target_id = any($1)`, asks); err != nil {
		return fmt.Errorf("delete the backlink marks of the counted asks: %w", err)
	}
	if w.BeforeCommit != nil {
		w.BeforeCommit(asks)
	}
	return nil
}

// keptAskParts is ask's parts in q's snapshot, each by the read's own statement: the count for a
// reader bound as null, and for each reader key keptCountKeysSQL names, that reader's count less
// it where it differs, keys sorted.
func keptAskParts(ctx context.Context, q BatchQueryer, statement, ask string) (count int64, keys []string, deltas []int64, err error) {
	var candidates []string
	if err := underCountBound(ctx, q, func(rows pgx.Rows) error {
		var err error
		candidates, err = pgx.CollectRows(rows, pgx.RowTo[string])
		return err
	}, keptCountKeysSQL, ask, credentialComparedKinds); err != nil {
		return 0, nil, nil, fmt.Errorf("read the reader keys of ask %s: %w", ask, err)
	}
	if count, err = keptAskCountAs(ctx, q, statement, ask, nil); err != nil {
		return 0, nil, nil, err
	}
	keys, deltas = []string{}, []int64{}
	for _, key := range candidates {
		as, err := keptAskCountAs(ctx, q, statement, ask, keptKeyCredential(key))
		if err != nil {
			return 0, nil, nil, err
		}
		if as != count {
			keys, deltas = append(keys, key), append(deltas, as-count)
		}
	}
	return count, keys, deltas, nil
}

// keptKeyCredential is the credential a reader key is counted as: an author key ('a' and the
// author) as a credential that proved that author and names no credential an interaction's
// comparison matches, and a credential key ('c' and the four fields) as that credential, which
// proves no author.
func keptKeyCredential(key string) []byte {
	if rest, ok := strings.CutPrefix(key, "a"); ok {
		return []byte(`{"author":` + rest + `}`)
	}
	return []byte(strings.TrimPrefix(key, "c"))
}

// keptAskCountAs is ask's count by statement for a reader bound as credential, the live count's
// statement (underCountBound).
func keptAskCountAs(ctx context.Context, q BatchQueryer, statement, ask string, credential []byte) (int64, error) {
	var bound any
	if credential != nil {
		bound = credential
	}
	var count int64
	if err := underCountBound(ctx, q, func(rows pgx.Rows) error {
		var err error
		count, err = pgx.CollectExactlyOneRow(rows, pgx.RowTo[int64])
		return err
	}, `select coalesce(sum(n), 0) from (`+statement+`) counted (id, n)`, ask, nodeKinds, bound, AskBacklinkExclusions); err != nil {
		return 0, fmt.Errorf("count the backlinks of ask %s: %w", ask, err)
	}
	return count, nil
}

// underCountBound sends sql with args on q under the live count's bound
// (backlinkCountStatementTimeout), set before it and given back after it in its one round trip, so
// the unit's other statements keep the bound they have, and hands its rows to read where read is
// not nil. The worker sends every statement that reads what the live count reads this way: an
// ask's count, its reader keys, which read every row that links to the ask or a part of it, and the
// expansion of the pending rows, which reads the links of each.
func underCountBound(ctx context.Context, q BatchQueryer, read func(pgx.Rows) error, sql string, args ...any) error {
	batch := &pgx.Batch{}
	restore := store.QueueStatementTimeout(batch, backlinkCountStatementTimeout)
	queued := batch.Queue(sql, args...)
	if read != nil {
		queued.Query(read)
	}
	restore()
	return q.SendBatch(ctx, batch).Close()
}

// keptCountKeysSQL is the reader keys whose count of ask $1 can differ from the first part, the
// kinds whose predicate compares the whole credential bound as $2: the key (graphstore.AuthorKeySQL,
// or graphstore.CredentialKeySQL for those kinds) of each node reserved for its author that a row
// of an arm names as its source, at the ask or at a part of it, whatever else the arm asks of the
// row. Each arm gates a row on its one source's visibility, so the count of a reader is the first
// part plus what that reader's author key adds and what its credential key adds.
//
// Every arm reads its table by an index on the target, and each source is looked up in graph_nodes
// by its key, so one ask's read costs its links, not the tables' size, and stays within the unit's
// bounds. The graph_tuples arm says to_kind <> 'value', always true of a target, since that proves
// the predicate of graph_tuples_as_of_in, the one index on the target whose predicate the arm can
// prove: the planner proves no partial index's predicate from the targets' kinds, and without it
// scans the whole table. Its test of from_kind is in byte order, written on the literal, so that no
// index keys it, as currentRelationsFrom's is: under statistics that read block tuples as rare a
// plan could otherwise key graph_tuples_as_of_out on the kind and read every block tuple. The
// lateral lookup's offset 0 keeps the sources the outer side: a planner that estimates few nodes
// reserved for their author would otherwise read the sources once for each such node.
var keptCountKeysSQL = func() string {
	sources := []string{
		`select case r.from_kind when 'lens_block' then 'block' else r.from_kind end,
			case r.from_kind when 'artifact' then (select a.ref_key from artifacts a where a.id::text = r.from_id) else r.from_id end
			from targets t join refs r on r.to_kind = t.to_kind and r.to_id = t.to_id`,
		`select 'block', b.from_node from targets t join block_refs b on b.to_kind = t.to_kind and b.to_id = t.to_id`,
		`select 'block', g.from_id from targets t join graph_tuples g on g.to_kind = t.to_kind and g.to_id = t.to_id
			and g.from_kind = 'block' collate "C" and g.to_kind <> 'value'`,
	}
	for _, kind := range itemKinds {
		tables, _ := kind.tables()
		sources = append(sources, `select '`+kind.BlockKind()+`', r.from_node from targets t join `+tables.refs+` r on r.to_kind = t.to_kind and r.to_id = t.to_id`)
	}
	return `
		with targets (to_kind, to_id) as (
			select 'ask', $1::text
			union all
			select 'ask_block', p.node_id from ask_blocks p where p.ask_id::text = $1::text
		), sources (kind, id) as (
			` + strings.Join(sources, "\n\t\t\tunion all\n\t\t\t") + `
		)
		select distinct keyed.key from sources s
		cross join lateral (
			select case when n.kind = any($2) then 'c' || (` + graphstore.CredentialKeySQL("n.made_by") + `)::text
				else 'a' || (` + graphstore.AuthorKeySQL("n.made_by") + `)::text end as key
			from graph_nodes n
			where n.kind = s.kind and n.id = s.id and n.visibility = '` + graphstore.VisibilityAuthor + `'
			offset 0
		) keyed
		where keyed.key is not null
		order by 1`
}()

// keptPendingReach is the common table expressions that name, as pending_reached (ask), each ask
// the pending rows taken selects (kind, key) reach in the snapshot of the statement they are part
// of: a graph node by every link whose source it is, a block row of an item by its links, a
// document block by its tuples, by each tuple whose target it is and by each block_refs row whose
// target it is and whose types block_ref_listed reads, an artifact by its links, and a link to a
// part by the part's ask. The worker marks what they name (keptCountExpandSQL), and a read takes
// an ask they name for marked (keptAskCountStatement), so the two reach the same asks. With no
// pending row taken, the joins run under a one-time filter that is false, so a read of exact stored
// counts reads no row of the counted tables whatever join the planner picks: a join can read its
// other side before it finds the taken side empty.
func keptPendingReach(taken string) string {
	linked := []string{
		`select r.to_kind, r.to_id from pending_node n join refs r on r.from_kind = n.kind and r.from_id = n.id`,
		`select r.to_kind, r.to_id from pending_node n join refs r on n.kind = 'block' and r.from_kind = 'lens_block' and r.from_id = n.id`,
		`select r.to_kind, r.to_id from pending_node n join artifacts a on n.kind = 'artifact' and a.ref_key = n.id
			join refs r on r.from_kind = 'artifact' and r.from_id = a.id::text`,
		`select b.to_kind, b.to_id from pending_node n join block_refs b on n.kind = 'block' and b.from_node = n.id`,
		`select g.to_kind, g.to_id from pending_node n join graph_tuples g on n.kind = 'block' and g.from_kind = 'block' and g.from_id = n.id`,
		`select 'ask_block', t.key from pending_taken t where t.kind = 'ask_block_target'`,
		`select g.to_kind, g.to_id from pending_taken t join graph_tuples g on t.kind = 'document_block' and g.from_kind = 'block' and g.from_id = t.key`,
		`select g.to_kind, g.to_id from pending_taken t join graph_tuples g on t.kind = 'document_block'
			and g.to_kind in ('ask', 'ask_block') and g.to_id = t.key`,
		`select b.to_kind, b.to_id from pending_taken t join block_refs b on t.kind = 'document_block'
			and b.to_kind in ('ask', 'ask_block') and b.to_id = t.key and b.to_types is not null`,
		`select r.to_kind, r.to_id from pending_taken t join refs r on t.kind = 'artifact' and r.from_kind = 'artifact' and r.from_id = t.key`,
	}
	for _, kind := range itemKinds {
		tables, _ := kind.tables()
		block := kind.BlockKind()
		linked = append(linked,
			`select r.to_kind, r.to_id from pending_node n join `+tables.refs+` r on n.kind = '`+block+`' and r.from_node = n.id`,
			`select r.to_kind, r.to_id from pending_item i join `+tables.refs+` r on i.kind = '`+block+`_row'
				and r.`+tables.item+` = i.item::uuid and r.block_id = i.block`,
		)
	}
	return `pending_taken (kind, key) as (
			` + taken + `
		), pending_node (kind, id) as (
			select split_part(t.key, ':', 1), substr(t.key, strpos(t.key, ':') + 1) from pending_taken t where t.kind = 'graph_node'
		), pending_item (kind, item, block) as (
			select t.kind, split_part(t.key, '/', 1), substr(t.key, strpos(t.key, '/') + 1) from pending_taken t where t.kind like '%_block_row'
		), pending_linked (to_kind, to_id) as (
			` + strings.Join(linked, "\n\t\t\tunion all\n\t\t\t") + `
		), pending_reached (ask) as materialized (
			select distinct named.ask from (
				select case when l.to_kind = 'ask' then l.to_id else backlink_ask_of_part(l.to_id) end as ask
				from pending_linked l where l.to_kind in ('ask', 'ask_block')
				union all
				select p.ask_id::text from pending_linked l join ask_blocks p on p.node_id = l.to_id where l.to_kind = 'ask_block'
			) named
			where named.ask is not null and exists (select 1 from pending_taken)
		)`
}

// keptCountExpandSQL marks each ask the pending rows ($1 kinds, $2 keys) reach in the snapshot it
// runs in, after their writes committed (keptPendingReach).
var keptCountExpandSQL = `
		with ` + keptPendingReach(`select * from unnest($1::text[], $2::text[])`) + `
		insert into backlink_marks (target_kind, target_id)
		select 'ask', r.ask from pending_reached r`
