package api

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/poolguard"
)

// A search of the present whose vector arms reach a project runs them beside its keyword read,
// on a second connection that reads the meaning transaction's own snapshot (runMeaningSearch).
// One meaning statement holds the arms after the keyword read, so the arms' time adds to the
// whole search: 347 ms for INFRA and 527 ms over every project at the median. Cut in two, the
// arms' statement runs on the second connection while the first runs the keyword read and count,
// and the page statement then reads the arms' rows back. On a production-shaped bed of 2026-12-19
// (1/6 of INFRA at its kind mix) the two forms answered the same rows in every one of 178 pairs,
// and the arms came off the critical path in 84% of searches, wherever the keyword read
// (median 2.1 s there, 2.2 s on production) outlasted them.
//
// The search's transaction exports its snapshot as its first statement, right after BEGIN and its
// settings (beginMeaningSearch). The transaction is REPEATABLE READ (presentSearchTx), so the
// export takes the snapshot every later statement of it reads: the reach read
// (meaningVectorReachIn), the fill flag's (embeddingProjectKeysFilled), the keyword read and the
// count. It comes first because a failed export begins the transaction again, which is cheap only
// before any read, and because a reach read that fails rolls back to its savepoint and leaves it
// open, where an export would be refused (SQLSTATE 25001). The arms start after the reach and the
// fill flag are read, which choose the statement, and run beside the keyword read and the count.
// The arms' connection imports that snapshot (SET TRANSACTION SNAPSHOT), so a hide committed
// between the export and the arms' start changes neither half: both read the snapshot the keyword
// read and the page read.
//
// The arms bind the query's vector, which the search's embedding answers on a goroutine of its own
// beside the keyword read (startQueryEmbedding). The arms' goroutine takes its connection and opens
// its transaction first, then waits for the vector (queryEmbedding.vectorFor), so the embedder's
// time, the keyword read's and the arms' all overlap. A search whose embedding fails answers by its
// keyword statement, marked embedder_unavailable, and reads nothing of the arms, which it stops.
//
// The arms' connection is taken on a pool mark of its own, minted before the meaning transaction
// takes the request's (meaningArmsMark): poolguard.ForConcurrentRead refuses a caller already
// holding a connection, as runHedgedMeaningSearch mints its two marks first. A search holds the
// second connection from its acquire to the end of the arms' statement, at most one for each
// meaning slot (meaningSearchLimit), so at most that many more of the pool's connections at once.
//
// Where the second connection cannot be had within meaningArmsAcquireWait, or the arms fail, a
// queued lock among those failures (meaningArmsLockWait), the search runs its one meaning
// statement on its first connection after the keyword read, the arms inline, exactly as it did
// before this form: not marked, and with the same rows. Where the export fails, the failed
// statement has aborted the transaction, so the search begins again and runs that one statement.
// The arms' statement runs under what is left of the search's bound, the bound their keyword read
// shares; where Postgres ends it there, the search ends at that bound too and its keyword fallback
// answers, as for the one statement (meaningArms.page), rather than spend a second bound running
// the same arms in the one statement. A search that ends while its arms run, an error, its bound
// or its client gone, cancels them and waits for them to end (meaningArms.stop): their answer has
// no reader, and pgx closes their connection, which Postgres finds within
// client_connection_check_interval (searchClientConnectionCheck).

// meaningArmsAcquireWait is how long a search waits for the connection its vector arms run on
// before it runs them inline instead. pgxpool has no try-acquire, and puddle refuses a context
// already done even where a connection is idle (puddle v2.2.3, pool.go:340-345), so the wait must
// be above zero. On the bed of 2026-12-19, 1,000 acquires from a pool with idle connections took
// 0.008 ms at the median and 0.046 ms at the p95; the slowest, 23.7 ms, was pgxpool's ping of a
// connection idle more than a second, whose round trip is 0.18 ms at the median and 0.50 ms at the
// p95. 5 ms is ten times that p95. The wait runs in the arms' goroutine, beside the keyword read
// (median 2.2 s on production), so the search waits for it only where it outlasts that read, and a
// connection puddle is still opening when the wait ends joins the pool for the next search.
const meaningArmsAcquireWait = 5 * time.Millisecond

// meaningArmsExportSQL exports the meaning transaction's snapshot for the arms' connection to
// import (beginMeaningSearch).
const meaningArmsExportSQL = `select pg_export_snapshot()`

const (
	meaningArmsExportFailedLine = "dispatch search: exporting the meaning transaction's snapshot failed, so the search began again and runs its vector arms in its one meaning statement"
	meaningArmsFailedLine       = "dispatch search: the vector arms beside the keyword read failed, so the search runs them in its one meaning statement"
)

// searchMeaningSplit is one vector form of a set's meaning statements cut in two at its vector
// forms' arms (splitMeaningVectorStatement), for a search whose arms run beside its keyword read.
//   - arms is the statement's opener, its walks' gate (meaningVectorGraphs) and the vector forms'
//     arms (searchMeaningVectorFormArms), answering one row: the gate (meaningVectorGraphsGate) and
//     each of those arms' projected rows as one jsonb array, in meaningVectorFormArms' order, '[]'
//     for an arm the set does not rank. It binds the vector form's parameters in their places:
//     those its text does not read (unread) bound null and named in a CTE of their own, so
//     PostgreSQL types each.
//   - page is the vector form with its gate and those arms' CTEs replaced by the gate and each
//     arm's rows bound as three more parameters after the form's own (meaningArmsBoundSQL), so the
//     page reads the arms' answer as the one statement reads its arms. The arms every statement
//     holds (searchMeaningVectorArms) follow those CTEs and walk under the bound gate.
//
// vectors is the form's first vector parameter (searchBM25Params.vectors).
type searchMeaningSplit struct {
	arms, page string
	vectors    int
	unread     []int
}

// splitMeaningVectorStatement cuts the vector form opener + graphs + ownArms + vectorArms + page,
// whose arms bind what they reach at p and whose vector forms' arms rank kinds' kinds, into its
// arms' statement and its page statement (searchMeaningSplit).
func splitMeaningVectorStatement(opener, graphs, ownArms, vectorArms, page string, p meaningVectorParams, kinds searchKinds) searchMeaningSplit {
	head := opener + graphs + vectorArms
	unread := searchParamsUnread(head, p.noProject())
	return searchMeaningSplit{
		arms:    head + meaningArmsUnreadSQL(unread) + meaningArmsAnswerSQL(kinds),
		page:    opener + meaningArmsBoundSQL(p, p.noProject()+1) + ownArms + page,
		vectors: p.first,
		unread:  unread,
	}
}

// armsArguments is what the arms' statement binds, from own, the vector form's arguments before
// its keyword read's answer (searchMeaningQueryArguments), and reach: own in their places, null in
// the places of the keyword read's answer, which the arms neither read nor have yet, and of every
// other parameter they do not read, and reach's arguments after them, where the vector form binds
// them.
func (split searchMeaningSplit) armsArguments(own []any, reach meaningVectorReach) []any {
	arguments := make([]any, split.vectors-1, split.vectors-1+len(reach.arguments()))
	copy(arguments, own)
	for _, unread := range split.unread {
		arguments[unread-1] = nil
	}
	return append(arguments, reach.arguments()...)
}

// searchParamsUnread is each parameter from $1 to $last that text names nowhere, in order.
func searchParamsUnread(text string, last int) []int {
	named := make([]bool, last+1)
	for at := 0; at < len(text); at++ {
		if text[at] != '$' {
			continue
		}
		end, number := at+1, 0
		for end < len(text) && '0' <= text[end] && text[end] <= '9' {
			number = number*10 + int(text[end]-'0')
			end++
		}
		if end > at+1 && number <= last {
			named[number] = true
		}
		at = end - 1
	}
	var unread []int
	for number := 1; number <= last; number++ {
		if !named[number] {
			unread = append(unread, number)
		}
	}
	return unread
}

// meaningArmsUnreadSQL is the arms' statement's last CTE, which names, typed text, each parameter
// the statement binds and reads nowhere else (unread). PostgreSQL types a parameter where a
// statement names it, and refuses a statement that names one parameter nowhere and a higher one
// somewhere; the arms bind those null (searchMeaningSplit.armsArguments). No statement reads the
// CTE, so the planner leaves it out.
func meaningArmsUnreadSQL(unread []int) string {
	names := []string{"true"}
	for _, number := range unread {
		names = append(names, searchParam(number)+"::text")
	}
	return "meaning_arms_unread as (select " + strings.Join(names, ", ") + ")\n"
}

// meaningArmRow is the row every meaning arm's projection answers, by name and type: the column
// shape of the keyword arms (searchKeywordLegs, keyword_arms), which the page reads the vector
// arms' rows back in.
var meaningArmRow = [...]struct{ name, typeName string }{
	{"kind", "text"}, {"list", "text"}, {"issue_key", "text"}, {"owner_artifact_id", "uuid"}, {"artifact_id", "uuid"},
	{"id", "text"}, {"block_id", "text"}, {"window_id", "text"}, {"covers", "text[]"}, {"issue_title", "text"},
	{"issue_status", "text"}, {"owner_project", "text"}, {"owner_slug", "text"}, {"owner_name", "text"},
	{"updated_at", "timestamptz"}, {"own", "boolean"}, {"r", "double precision"},
}

// meaningArmColumns is meaningArmRow as the column list the page reads each arm's rows back by
// (jsonb_to_recordset), and meaningArmColumnNames its names alone, which the arms' statement
// names a projection's columns by, so each row's jsonb keys are those names.
var meaningArmColumns, meaningArmColumnNames = func() (string, string) {
	columns, names := make([]string, len(meaningArmRow)), make([]string, len(meaningArmRow))
	for index, column := range meaningArmRow {
		names[index] = column.name
		columns[index] = column.name + " " + column.typeName
	}
	return strings.Join(columns, ", "), strings.Join(names, ", ")
}()

// meaningArmOrder is the order the arms' statement writes each arm's rows in: the row's id, which
// each projection holds once (distinct on), as text, which orders a uuid as the uuid orders.
const meaningArmOrder = "a.id"

// meaningArmsAnswerSQL is the arms' statement's answer for a set ranking kinds' kinds: the gate,
// and each vector form's arm's projected rows (meaningArmColumns) as one jsonb array in
// meaningArmOrder, '[]' for an arm the set does not rank, each in meaningVectorFormArms' order.
func meaningArmsAnswerSQL(kinds searchKinds) string {
	answer := "select (select current from meaning_vector_graphs)"
	for _, arm := range meaningVectorFormArms {
		if !arm.rankedIn(kinds) {
			answer += ",\n       '[]'"
			continue
		}
		answer += ",\n       (select coalesce(jsonb_agg(to_jsonb(a) order by " + meaningArmOrder + "), '[]')::text from " + arm.name + " a(" + meaningArmColumnNames + "))"
	}
	return answer
}

// meaningArmsBoundSQL is the page statement's CTEs in place of the gate's and the vector forms'
// arms': the gate (meaningVectorGraphsGate) bound at gate, beside every parameter p places, each
// typed (meaningVectorReachColumns), and each of those arms' rows read back from the jsonb bound
// after it, in meaningVectorFormArms' order, under the arm's own CTE name.
func meaningArmsBoundSQL(p meaningVectorParams, gate int) string {
	columns := append([]string{searchParam(gate) + "::boolean as current"}, meaningVectorReachColumns(p)...)
	bound := "meaning_vector_graphs as materialized (\n  select " + strings.Join(columns, ",\n         ") + "\n),\n"
	for index, arm := range meaningVectorFormArms {
		bound += arm.name + " as (\n  select * from jsonb_to_recordset(" + searchParam(gate+1+index) + "::jsonb) as a(" + meaningArmColumns + ")\n),\n"
	}
	return bound
}

// meaningArmsMark answers the pool mark a search's vector arms take their connection on, minted
// from ctx before the meaning transaction holds ctx's own (poolguard.ForConcurrentRead), and whether
// the search may run its arms beside its keyword read: the server runs the arms
// (meaningVectorsMayRun) and the mark could be minted. A search that may not runs them inline.
func (s *server) meaningArmsMark(ctx context.Context, parameters searchParameters) (context.Context, bool) {
	if s.meaningArmsInline || !s.meaningVectorsMayRun(parameters) {
		return nil, false
	}
	mark, err := poolguard.ForConcurrentRead(ctx)
	return mark, err == nil
}

// beginMeaningSearch opens a search's meaning transaction (beginMeaningRead) and, where its vector
// arms may run beside its keyword read (beside), exports its snapshot as its first statement (the
// comment at the top of this file says why first).
// A failed export aborts the transaction, so the search begins again and answers no snapshot: it
// runs its arms inline.
func (s *server) beginMeaningSearch(ctx context.Context, parameters searchParameters, bound time.Duration, beside bool) (pgx.Tx, string, error) {
	tx, err := s.beginMeaningRead(ctx, parameters, bound)
	if err != nil || !beside {
		return tx, "", err
	}
	var snapshot string
	if err = tx.QueryRow(ctx, cmp.Or(s.meaningArmsExport, meaningArmsExportSQL)).Scan(&snapshot); err == nil {
		return tx, snapshot, nil
	}
	_ = tx.Rollback(context.WithoutCancel(ctx))
	if ctx.Err() == nil {
		slog.WarnContext(ctx, meaningArmsExportFailedLine, "error", err, "search_key", parameters.logKey)
	}
	tx, err = s.beginMeaningRead(ctx, parameters, bound)
	return tx, "", err
}

// meaningArms is a search's vector arms running on a connection of their own (runMeaningArms).
type meaningArms struct {
	cancel   context.CancelFunc
	done     chan meaningArmsAnswer
	answered bool
	// keep is server.keepMeaningArms, as the arms started.
	keep bool
}

// meaningArmsAnswer is what the arms answered: the gate and each arm's rows as the arms' statement
// writes them (meaningArmsAnswerSQL), whether a connection was had for them, and their error.
type meaningArmsAnswer struct {
	gate bool
	rows []string
	held bool
	err  error
}

// newMeaningArmsAnswer is an answer ready for the arms' statement's one row (scanTargets).
func newMeaningArmsAnswer() meaningArmsAnswer {
	return meaningArmsAnswer{rows: make([]string, len(meaningVectorFormArms))}
}

// scanTargets is where the arms' statement's one row is scanned to: the gate, then each arm's
// rows in meaningVectorFormArms' order.
func (a *meaningArmsAnswer) scanTargets() []any {
	targets := []any{&a.gate}
	for index := range a.rows {
		targets = append(targets, &a.rows[index])
	}
	return targets
}

// pageArguments is what the page statement binds after the vector form's own arguments, from the
// gate on (meaningArmsBoundSQL): the gate, then each arm's rows.
func (a meaningArmsAnswer) pageArguments() []any {
	arguments := []any{a.gate}
	for _, rows := range a.rows {
		arguments = append(arguments, rows)
	}
	return arguments
}

// startMeaningArms starts the arms' statement (runMeaningArms) on a connection taken on mark,
// importing snapshot, bound to the arguments arguments builds from the query's vector once
// embedding answers it, and answers the arms, which the caller waits for (wait) and stops (stop).
func (s *server) startMeaningArms(mark context.Context, snapshot, statement string, embedding *queryEmbedding, arguments func(vector []float32) []any, projects []string, deadline time.Time) *meaningArms {
	ctx, cancel := context.WithCancel(mark)
	arms := &meaningArms{cancel: cancel, done: make(chan meaningArmsAnswer, 1), keep: s.keepMeaningArms}
	go func() {
		arms.done <- s.runMeaningArms(ctx, snapshot, statement, embedding, arguments, projects, deadline)
	}()
	return arms
}

// errNoQueryVector is the arms' answer where the embedding ended with neither a vector nor an
// error: its goroutine recovered a panic of the embedder, which the search's own goroutine raises
// again where it collects the embedding (queryEmbedding.collect).
var errNoQueryVector = errors.New("the query embedding answered no vector")

// vectorFor waits, on a goroutine other than the search's, until embedding answers or ctx ends,
// and answers the query's vector or why it has none. It writes nothing on the search's trace,
// which the search's own goroutine alone writes (queryEmbedding.collect, finish): it reads the
// fields the embedding's goroutine wrote before it closed done. A vector made before the search
// (readyEmbedding) answers at once.
func (e *queryEmbedding) vectorFor(ctx context.Context) ([]float32, error) {
	if e.done != nil {
		select {
		case <-e.done:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	switch {
	case e.err != nil:
		return nil, e.err
	case e.vector == nil:
		return nil, errNoQueryVector
	}
	return e.vector, nil
}

// wait answers the arms' answer, or ctx's error where ctx ends first.
func (a *meaningArms) wait(ctx context.Context) (meaningArmsAnswer, error) {
	select {
	case answer := <-a.done:
		a.answered = true
		return answer, nil
	case <-ctx.Done():
		return meaningArmsAnswer{}, ctx.Err()
	}
}

// stop cancels arms that have not answered and waits for them to end, so no arms' statement of a
// search outlives it; a second call returns at once. A test's control keeps them running
// (server.keepMeaningArms).
func (a *meaningArms) stop() {
	if a.keep && !a.answered {
		return
	}
	a.cancel()
	if !a.answered {
		<-a.done
		a.answered = true
	}
}

// page waits for the arms and answers the statement the search runs after its keyword read and
// what that statement binds, given statement and arguments, the vector form whole and its own:
//   - the arms answered: the page statement over their rows (split.page, pageArguments);
//   - Postgres ended the arms' statement at the search's bound (searchStatementEnded) while the
//     request stands: the error that ends the search at that bound (searchEndedAt), so its
//     keyword fallback answers, marked meaning_timeout, as for the one statement, rather than the
//     one statement spending a second bound on the same arms;
//   - the request ended while the arms answered with an error (ctx.Err() set): statement and
//     arguments, unlogged, since the arms failed for the request's end and the one statement
//     fails with it at once;
//   - the arms failed otherwise, or had no connection: statement and arguments, the one statement,
//     as before the arms ran beside the keyword read.
//
// It answers ctx's error where ctx ends before the arms answer.
func (a *meaningArms) page(ctx context.Context, split searchMeaningSplit, statement string, arguments []any, bound time.Duration, logKey string) (string, []any, error) {
	answer, err := a.wait(ctx)
	switch {
	case err != nil:
		return "", nil, err
	case answer.err == nil:
		return split.page, append(arguments, answer.pageArguments()...), nil
	case ctx.Err() != nil:
	case searchStatementEnded(answer.err):
		return "", nil, searchEndedAt(answer.err, bound)
	case answer.held:
		slog.WarnContext(ctx, meaningArmsFailedLine, "error", answer.err, "search_key", logKey)
	}
	return statement, arguments, nil
}

// meaningArmsScan is the settings a search's meaning transaction and its arms' transaction run
// under: the meaning scan's, and a test's forced walk's (beginMeaningRead). The meaning
// transaction's own adds the BM25 read's plan settings (searchParameters.readScan), which readBM25
// sets back before its statement plans.
func (s *server) meaningArmsScan() []string {
	if s.forceMeaningVectorWalk {
		return append(slices.Clip(searchMeaningScan), forcedWalkSettings...)
	}
	return searchMeaningScan
}

// meaningArmsLockWait is the lock_timeout of the arms' transaction. Every lock the arms take is
// ACCESS SHARE, on a partition of meaning_vectors (meaningVectorLocksSQL) and on each relation
// their statement reads, which only an exclusive lock or a queued request for one keeps waiting.
// Such a request already waits for the search's meaning transaction, which took the same locks
// first (the reach read and the keyword read) and waits, in Go, for the arms: a wait cycle
// Postgres cannot see, which held the request, every reader queued behind it and the search for
// the arms' whole bound (4.146 s against 157 ms with the arms inline, at a bound of 4 s). An
// ungranted lock is granted at once otherwise, so 50 ms loses nothing a search would have won: a
// queued arms lock fails with SQLSTATE 55P03, and the search runs the one statement on its own
// connection, which holds the locks.
const meaningArmsLockWait = 50 * time.Millisecond

// meaningArmsLockTimeout is meaningArmsLockWait as the arms' transaction sets it.
var meaningArmsLockTimeout = "set local lock_timeout = " + strconv.FormatInt(meaningArmsLockWait.Milliseconds(), 10)

// runMeaningArms takes a connection on ctx's mark within meaningArmsAcquireWait, opens on it, in
// one round trip, a REPEATABLE READ, READ ONLY transaction that imports snapshot, under the arms'
// settings (meaningArmsScan), what is left of the search's bound at deadline and the arms' lock
// wait (meaningArmsLockWait), and locks the partitions of projects as the reach read locks them
// (meaningVectorLocksSQL). It then waits for the query's vector (queryEmbedding.vectorFor), which
// the embedding answers beside the search's keyword read, bounds what follows to what is left of
// the search's bound then, so Postgres ends the arms' statement at that bound (57014), and runs it
// bound to what arguments builds from the vector. It answers held false where no connection was
// had, and rolls the transaction back and returns the connection before it answers.
func (s *server) runMeaningArms(ctx context.Context, snapshot, statement string, embedding *queryEmbedding, arguments func(vector []float32) []any, projects []string, deadline time.Time) meaningArmsAnswer {
	acquiring, stopAcquiring := context.WithTimeout(ctx, cmp.Or(s.meaningArmsAcquire, meaningArmsAcquireWait))
	conn, err := s.deps.Store.Pool.Acquire(acquiring)
	stopAcquiring()
	if err != nil {
		return meaningArmsAnswer{err: err}
	}
	release := poolguard.Hold(ctx)
	defer func() {
		conn.Release()
		release()
	}()
	answer := newMeaningArmsAnswer()
	answer.held = true
	// SET TRANSACTION SNAPSHOT must be the transaction's first statement.
	open := "begin isolation level repeatable read read only; set transaction snapshot " + store.QuoteLiteral(snapshot) + "; " +
		strings.Join(append(searchScanSettings(s.meaningArmsScan(), time.Until(deadline)), meaningArmsLockTimeout), "; ")
	if s.beforeMeaningArmsOpen != nil {
		open = s.beforeMeaningArmsOpen(open)
	}
	defer func() { _, _ = conn.Exec(context.WithoutCancel(ctx), "rollback") }()
	if _, answer.err = conn.Exec(ctx, open); answer.err != nil {
		return answer
	}
	if _, answer.err = conn.Exec(ctx, meaningVectorLocksSQL, projects); answer.err != nil {
		return answer
	}
	vector, err := embedding.vectorFor(ctx)
	if err != nil {
		answer.err = err
		return answer
	}
	if _, answer.err = conn.Exec(ctx, store.StatementTimeoutSetting(time.Until(deadline))); answer.err != nil {
		return answer
	}
	answer.err = conn.QueryRow(ctx, statement, arguments(vector)...).Scan(answer.scanTargets()...)
	return answer
}
