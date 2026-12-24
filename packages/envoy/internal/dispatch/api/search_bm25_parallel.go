package api

import (
	"context"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/sync/errgroup"
	"golang.org/x/sync/semaphore"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/poolguard"
)

// The wide bm25 read scans the index over every kind once per kind, one scan after another inside
// one statement. The scans only hit shared buffers, so they are CPU-bound and can run at once: this
// file splits the wide read into one statement per kind (searchWideKindParts) and runs the parts on
// extra pooled connections that import the search transaction's exported snapshot, then merges and
// orders their rows with one statement on the search's own connection (searchKindMergeSQL). The
// split runs only when the read takes the wide path and the extra connections are free; otherwise
// the search runs today's single statement (readBM25Planned). pg_textsearch 1.5.1 takes a bm25
// index's statistics (document count, average length) once per statement, not from the snapshot,
// so each part scores with the statistics of its own start: under concurrent writes two items of
// different kinds with the same text can score apart and swap the order the single statement gives
// them. At production's write rate that reordered such a tie in about 1 search in 400
// (TestSplitKindScansOrderUnderConcurrentWrites, a measurement run by hand).

// searchBM25Plan is how a search's bm25 read runs, decided right after its transaction begins
// (planBM25): the query's reading, the path and whether it was read (chosen; searchBM25Path's zero
// value is searchBM25Wide, and searchBM25PathFor answers that zero beside its error, so a read that
// failed before choosing has to be told from one that chose the wide path), and, where the path is
// wide and the read splits, the reserved connections (split) and the snapshot they import. started
// is when the plan began, a moment of parameters.boundClock(), which the read's bound counts from
// on either path; took is how long the plan took, which the bm25 step counts as its own
// (searchTrace.startBM25After). err is the plan's failure, which the read answers in its place.
type searchBM25Plan struct {
	engine   searchEngine
	path     searchBM25Path
	chosen   bool
	split    *searchKindRead
	snapshot string
	started  time.Time
	took     time.Duration
	err      error
}

// name is the path's name as a search's record gives it (searchStep.Path): "" where the read failed
// before it chose one (TestAReadThatFailedBeforeItsPathRecordsNoPath).
func (plan searchBM25Plan) name() string {
	if !plan.chosen {
		return ""
	}
	return plan.path.String()
}

// planBM25 decides a search's bm25 read. A search calls it first in its transaction, before any
// savepoint: pg_export_snapshot refuses inside a subtransaction (SQLSTATE 25001), so the plan runs
// before the fill-progress read opens its savepoint (embeddingProjectKeysFilled). It reads the
// query's reading where the caller has not, then the path (searchBM25PathFor). Only where the path
// is wide and kinds was minted (prepareSearchKindRead) does it reserve the extra slots and
// connections (searchKindRead.acquire) and export the snapshot, so a search that reads narrow holds
// no extra connection and exports nothing (TestANarrowSearchReservesNoKindScan). The reservation
// waits at most searchKindScanAcquireWait for each connection while the search holds its own: the
// slots are taken without waiting and each acquire gives up, so it cannot deadlock. Where it cannot
// reserve, the read runs the one statement. An export that fails has aborted the transaction, so
// the plan answers it as the read's failure.
func planBM25(ctx context.Context, tx pgx.Tx, parameters searchParameters, kinds *searchKindRead, pool *store.Pool) searchBM25Plan {
	began := time.Now()
	plan := searchBM25Plan{started: parameters.boundClock().Now()}
	plan.err = plan.decide(ctx, tx, parameters, kinds, pool)
	plan.took = time.Since(began)
	return plan
}

func (plan *searchBM25Plan) decide(ctx context.Context, tx pgx.Tx, parameters searchParameters, kinds *searchKindRead, pool *store.Pool) error {
	if parameters.engine != nil {
		plan.engine = *parameters.engine
	} else {
		engine, err := readSearchEngine(ctx, tx, parameters.text)
		if err != nil {
			return err
		}
		plan.engine = engine
	}
	path, err := searchBM25PathFor(ctx, tx, parameters, plan.engine)
	if err != nil {
		return err
	}
	plan.path, plan.chosen = path, true
	if kinds == nil || path != searchBM25Wide {
		return nil
	}
	if acquired, err := kinds.acquire(pool); err != nil || !acquired {
		return err
	}
	if err := tx.QueryRow(ctx, "select pg_export_snapshot()").Scan(&plan.snapshot); err != nil {
		kinds.release()
		return err
	}
	plan.split = kinds
	return nil
}

// searchKindPart is one statement of the split read: a kind's body-and-ranked-title list, or the
// search's own connection's local part (the few-title scan, the projected status comments and the
// newest list). names is whether it binds the optional name query (searchBM25ReadArguments).
type searchKindPart struct {
	sql   string
	names bool
}

// searchKindParts is a wide read split by kind: kinds[0] runs on the search's own connection beside
// local, and kinds[1:] each on an extra connection.
type searchKindParts struct {
	kinds []searchKindPart
	local searchKindPart
}

type searchKindPartsKey struct {
	projects searchProjectScope
	window   searchWindow
	kinds    searchKinds
	missing  store.SearchIndexSet
}

var searchKindPartsCache sync.Map

// searchWideKindParts is the split of a wide read for parameters, built once per (scope, window,
// kinds, missing) and kept for the process, as searchStatements keeps the one statement.
func searchWideKindParts(parameters searchParameters) searchKindParts {
	window := searchSince
	if parameters.until != nil {
		window = searchUntil
	}
	key := searchKindPartsKey{parameters.projectScope(), window, parameters.kinds.candidateKinds(), parameters.missingIndexes}
	if cached, ok := searchKindPartsCache.Load(key); ok {
		return cached.(searchKindParts)
	}
	parts := buildSearchWideKindParts(key)
	cached, _ := searchKindPartsCache.LoadOrStore(key, parts)
	return cached.(searchKindParts)
}

// buildSearchWideKindParts makes one list statement per kind and a local statement (the few-title
// scan, the projected status comments and the newest list) from the scans searchBM25ReadScans
// chooses, the same scans searchBM25ReadSQL joins into the one wide statement, so the union of the
// parts' rows equals it; grouping is per (kind, id), so splitting by kind moves no row
// (TestSearchParallelReadAnswersTheSingleStatementRows, the oracle suite). Each statement whose
// list scores from the term statistics carries the probe as its own WITH. A read whose scans need
// the WITH of the condition's rows (searchBM25ConditionFirst) has no parts and runs as one
// statement: the wide path over the index over every kind reads no condition first
// (searchBM25ReadsKindIndex), so this holds only if that ever changes.
func buildSearchWideKindParts(key searchKindPartsKey) searchKindParts {
	s := searchBM25ReadScans(key.projects, key.window, key.kinds, key.missing, searchBM25Wide, searchBM25ProductionDepths)
	var parts searchKindParts
	if len(s.conditions) > 0 {
		return parts
	}
	with := ""
	if s.probe != "" {
		with = "with " + s.probe + "\n"
	}
	for _, scans := range s.perKind {
		parts.kinds = append(parts.kinds, searchKindPart{with + searchBM25ListSQL(scans, s.titles, s.nameQuery, s.scored, key.missing), s.titles})
	}
	var local []string
	if s.fewTitles != "" {
		local = append(local, searchBM25ListSQL([]string{s.fewTitles}, s.titles, s.nameQuery, s.scored, key.missing))
		parts.local.names = true
	}
	if s.projected != "" {
		local = append(local, s.projected)
	}
	if s.newest != "" {
		local = append(local, s.newest)
	}
	parts.local.sql = strings.Join(local, "\nunion all\n")
	if parts.local.names {
		parts.local.sql = with + parts.local.sql
	}
	return parts
}

// searchKindScanConnections caps how many extra connections all searches hold for their kind scans
// at once: 16 = meaningSearchLimit (4) x 4 extra per search; the search's own connection runs one
// part. These come from the shared 64-connection pool (store.sharedPoolSize), under a hold mark each
// (poolguard.ForConcurrentRead), as #9339's meaning arms and the hedged read take theirs, so they
// add nothing to store.ConnectionsPerProcess or #6859's connection budget. The pool also serves the
// meaning slots, the hedged second connection and #9339's arms at the same time.
const searchKindScanConnections = 16

var searchKindScanSlots = semaphore.NewWeighted(searchKindScanConnections)

// searchKindScanAcquireWait is how long a search waits for each extra connection before it falls
// back to the one statement. pgxpool has no try-acquire and puddle refuses a context already done,
// so the wait must be above zero (#9339's comment measures why 5 ms covers a warm pool's p95).
const searchKindScanAcquireWait = 5 * time.Millisecond

// searchKindRead holds a wide read's parts, the pool marks its extra scans take their connections
// on, and, once the plan reserves them (planBM25), those connections. ctx is the errgroup's, which
// cancels every part when one fails.
type searchKindRead struct {
	group       *errgroup.Group
	ctx         context.Context
	marks       []context.Context
	parts       searchKindParts
	connections []searchKindConnection
}

// prepareSearchKindRead mints, before the search's transaction takes ctx's own pool mark, the marks
// its extra kind scans would take their connections on: poolguard.ForConcurrentRead refuses a
// caller already holding a connection, as #9339's meaning arms and the hedged search mint theirs
// first. A mark is a context value, so minting reserves nothing: no slot and no connection
// (planBM25 reserves them where the path turns out wide). It answers nil, and the search reads one
// statement, where the read cannot split whatever its path: at a past time, narrowed by a filter or
// a condition, while the index over every kind is missing, over fewer than two kinds, or where the
// server runs its reads inline (searchKindScansInline).
func (s *server) prepareSearchKindRead(ctx context.Context, parameters searchParameters) *searchKindRead {
	if s.searchKindScansInline || parameters.versions != nil || parameters.filtered() || parameters.missingIndexes.Has(searchBM25Index) || (parameters.engine != nil && parameters.engine.conditions != "") {
		return nil
	}
	parts := searchWideKindParts(parameters)
	if len(parts.kinds) < 2 {
		return nil
	}
	group, groupCtx := errgroup.WithContext(ctx)
	read := &searchKindRead{group: group, ctx: groupCtx, parts: parts}
	for range len(parts.kinds) - 1 {
		mark, err := poolguard.ForConcurrentRead(groupCtx)
		if err != nil {
			_ = group.Wait() // nothing ran; Wait ends groupCtx
			return nil
		}
		read.marks = append(read.marks, mark)
	}
	return read
}

// release gives back the connections and slots the plan reserved, where the read did not run them.
func (r *searchKindRead) release() {
	if len(r.connections) == 0 {
		return
	}
	for _, connection := range r.connections {
		connection.close()
	}
	searchKindScanSlots.Release(int64(len(r.connections)))
	r.connections = nil
}

// close gives back what the read still holds and waits for every part it started.
func (r *searchKindRead) close() {
	if r == nil {
		return
	}
	r.release()
	_ = r.group.Wait()
}

type searchKindConnection struct {
	conn    *pgxpool.Conn
	release func()
}

func (c searchKindConnection) close() {
	defer c.release()
	c.conn.Release()
}

// acquire takes all the read's extra slots at once (never partially) and a connection for each from
// pool, each within searchKindScanAcquireWait, into r.connections. It answers false where the cap
// is full or a connection is not free in time, so the caller runs the one statement. It runs while
// the search holds its own connection (planBM25), and cannot deadlock: the slots are taken without
// waiting, and each acquire gives up after searchKindScanAcquireWait.
func (r *searchKindRead) acquire(pool *store.Pool) (acquired bool, err error) {
	extra := int64(len(r.marks))
	if !searchKindScanSlots.TryAcquire(extra) {
		return false, nil
	}
	r.connections = make([]searchKindConnection, 0, len(r.marks))
	defer func() {
		if !acquired {
			connections := r.connections
			r.connections = nil
			defer searchKindScanSlots.Release(extra)
			for _, connection := range connections {
				connection.close()
			}
		}
	}()
	for _, mark := range r.marks {
		conn, err := func() (*pgxpool.Conn, error) {
			acquiring, cancel := context.WithTimeout(mark, searchKindScanAcquireWait)
			defer cancel()
			return pool.Acquire(acquiring)
		}()
		if err != nil {
			return false, r.ctx.Err()
		}
		r.connections = append(r.connections, searchKindConnection{conn, poolguard.Hold(mark)})
	}
	return true, nil
}

type searchKindRows struct {
	lists, kinds, ids []string
	written           []time.Time
	first, second     []pgtype.Float8
}

func (r *searchKindRows) add(rows searchKindRows) {
	r.lists = append(r.lists, rows.lists...)
	r.kinds = append(r.kinds, rows.kinds...)
	r.ids = append(r.ids, rows.ids...)
	r.written = append(r.written, rows.written...)
	r.first = append(r.first, rows.first...)
	r.second = append(r.second, rows.second...)
}

type searchKindQueryer interface {
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
	Query(context.Context, string, ...any) (pgx.Rows, error)
}

func readSearchKindPart(ctx context.Context, conn searchKindQueryer, part searchKindPart, parameters searchParameters, engine searchEngine, deadline time.Time) (searchKindRows, error) {
	var answer searchKindRows
	if part.sql == "" {
		return answer, nil
	}
	if _, err := conn.Exec(ctx, store.StatementTimeoutSetting(deadline.Sub(parameters.boundClock().Now()))); err != nil {
		return answer, err
	}
	rows, err := conn.Query(ctx, part.sql, searchBM25ReadArguments(parameters, engine, part.names)...)
	if err != nil {
		return answer, err
	}
	defer rows.Close()
	for rows.Next() {
		var list, kind, id string
		var written time.Time
		var first, second pgtype.Float8
		if err := rows.Scan(&list, &kind, &id, &written, &first, &second); err != nil {
			return searchKindRows{}, err
		}
		answer.lists = append(answer.lists, list)
		answer.kinds = append(answer.kinds, kind)
		answer.ids = append(answer.ids, id)
		answer.written = append(answer.written, written)
		answer.first = append(answer.first, first)
		answer.second = append(answer.second, second)
	}
	return answer, rows.Err()
}

// searchKindMergeSQL answers the parts' rows ordered exactly as the one statement orders rows of
// the same scores (searchBM25ReadSQL's final order by). It groups per (list, kind, id) to fold a
// kind's part and the few-title part, and for a title row takes the keyword row's score as its tie
// key, as the one statement's grouping scores a (kind, id) once whichever lists hold it. Postgres's
// text collation and float/NULL order decide the places the page's reciprocal-rank fusion reads, so
// the sort is in SQL, not Go.
const searchKindMergeSQL = `with parts as (
 select * from unnest($1::text[], $2::text[], $3::text[], $4::timestamptz[], $5::float8[], $6::float8[])
   as p(list, kind, id, written_at, first, second)
), grouped as (
 select list, kind, id, max(written_at) as written_at, min(first) as first, min(second) as second
   from parts group by list, kind, id
), merged as (
 select g.list, g.kind, g.id, g.written_at, g.first,
        case when g.list = 'title' then coalesce(b.first, g.second) else g.second end as second
   from grouped g left join grouped b on b.list = 'keyword' and b.kind = g.kind and b.id = g.id
)
select list, kind, id, written_at from merged
 ` + searchBM25ReadOrder

// run runs each extra part on a connection the plan reserved, which opens a REPEATABLE READ READ
// ONLY transaction importing snapshot (its first statement, as SET TRANSACTION SNAPSHOT must be),
// then the read's plan settings and the remaining bound; kinds[0] and the local part run on the
// search's own connection. One errgroup joins them, so the first error (a statement timeout)
// cancels the rest; run waits for every part before it returns, and each connection rolls back and
// is released. A scan's panic cancels and joins its siblings before run raises it again on the
// caller's goroutine, where the request's recovery reaches it. The merge runs on the search's own
// connection under ctx, the search's context (searchKindMergeSQL).
func (r *searchKindRead) run(ctx context.Context, tx pgx.Tx, snapshot string, parameters searchParameters, engine searchEngine, deadline time.Time) (searchBM25Read, error) {
	connections := r.connections
	r.connections = nil
	defer searchKindScanSlots.Release(int64(len(connections)))
	// searchClientConnectionCheck goes on each extra connection too, so a scan whose client has
	// gone ends within the second as the search's own connection's does, rather than holding a
	// backend and its CPU to the statement timeout (search.go's searchKeywordScan).
	open := "begin isolation level repeatable read read only; set transaction snapshot " + store.QuoteLiteral(snapshot) +
		"; " + searchBM25ReadPlanSettings + "; " + searchClientConnectionCheck +
		"; " + store.StatementTimeoutSetting(deadline.Sub(parameters.boundClock().Now()))
	answers := make([]struct {
		rows     searchKindRows
		panicked any
	}, len(r.parts.kinds)+1)
	for i, connection := range connections {
		mark, part := r.marks[i], r.parts.kinds[i+1]
		r.group.Go(func() (err error) {
			defer func() {
				if value := recover(); value != nil {
					answers[i+1].panicked, err = value, context.Canceled
				}
			}()
			defer connection.close()
			defer func() { _, _ = connection.conn.Exec(context.WithoutCancel(mark), "rollback") }()
			if _, err := connection.conn.Exec(mark, open); err != nil {
				return err
			}
			answers[i+1].rows, err = readSearchKindPart(mark, connection.conn, part, parameters, engine, deadline)
			return err
		})
	}
	r.group.Go(func() (err error) {
		defer func() {
			if value := recover(); value != nil {
				answers[0].panicked, err = value, context.Canceled
			}
		}()
		answers[0].rows, err = readSearchKindPart(r.ctx, tx, r.parts.kinds[0], parameters, engine, deadline)
		if err != nil {
			return err
		}
		answers[len(r.parts.kinds)].rows, err = readSearchKindPart(r.ctx, tx, r.parts.local, parameters, engine, deadline)
		return err
	})
	err := r.group.Wait()
	for _, answer := range answers {
		if answer.panicked != nil {
			panic(answer.panicked)
		}
	}
	if err != nil {
		return searchBM25Read{}, err
	}
	total := 0
	for _, answer := range answers {
		total += len(answer.rows.ids)
	}
	merged := searchKindRows{
		lists: make([]string, 0, total), kinds: make([]string, 0, total), ids: make([]string, 0, total),
		written: make([]time.Time, 0, total), first: make([]pgtype.Float8, 0, total), second: make([]pgtype.Float8, 0, total),
	}
	for _, answer := range answers {
		merged.add(answer.rows)
	}
	if _, err := tx.Exec(ctx, store.StatementTimeoutSetting(deadline.Sub(parameters.boundClock().Now()))); err != nil {
		return searchBM25Read{}, err
	}
	rows, err := tx.Query(ctx, searchKindMergeSQL, merged.lists, merged.kinds, merged.ids, merged.written, merged.first, merged.second)
	if err != nil {
		return searchBM25Read{}, err
	}
	return scanBM25Read(rows, engine)
}
