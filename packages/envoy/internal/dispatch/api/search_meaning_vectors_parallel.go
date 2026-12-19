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
// The search's transaction exports its snapshot right after BEGIN and its settings, before any
// other statement (beginMeaningSearch): the fill flag's read (embeddingProjectKeysFilled) ends with
// pgx's nested Rollback, which rolls back to its savepoint and keeps it, so every statement after
// it runs inside a subtransaction, and pg_export_snapshot refuses there (SQLSTATE 25001). Exported
// first, the export runs at the transaction's top level whether or not the savepoint is released.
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
// Where the second connection cannot be had within meaningArmsAcquireWait, or the arms fail, the
// search runs its one meaning statement on its first connection after the keyword read, the arms
// inline, exactly as it did before this form: not marked, and with the same rows. Where the export
// fails, the failed statement has aborted the transaction, so the search begins again and runs that
// one statement. A search that ends while its arms run, an error, its bound or its client gone,
// cancels them and waits for them to end (meaningArms.stop): their answer has no reader, and pgx
// closes their connection, which Postgres finds within client_connection_check_interval
// (searchClientConnectionCheck). The arms' statement runs under what is left of the search's
// bound, the bound their keyword read shares.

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
// arms (splitMeaningVectorStatement), for a search whose arms run beside its keyword read.
//   - arms is the statement's opener and its vector arms (meaningVectorGraphs and
//     searchMeaningVectorArms), answering one row: the gate (meaningVectorGraphsGate) and each
//     arm's projected rows as one jsonb array, in meaningVectorArmKinds' order, '[]' for an arm the
//     set does not rank. It binds the vector form's parameters in their places: those its text
//     does not read (unread) bound null and named in a CTE of their own, so PostgreSQL types each.
//   - page is the vector form with its arms' CTEs replaced by the gate and each arm's rows bound as
//     three more parameters after the form's own (meaningArmsBoundSQL), so the page reads the arms'
//     answer as the one statement reads its arms.
//
// vectors is the form's first vector parameter (searchBM25Params.vectors).
type searchMeaningSplit struct {
	arms, page string
	vectors    int
	unread     []int
}

// splitMeaningVectorStatement cuts the vector form opener + ownArms + vectorArms + page, whose
// vector arms bind what they reach at p and rank kinds' kinds, into its arms' statement and its
// page statement (searchMeaningSplit).
func splitMeaningVectorStatement(opener, ownArms, vectorArms, page string, p meaningVectorParams, kinds searchKinds) searchMeaningSplit {
	head := opener + vectorArms
	unread := searchParamsUnread(head, p.noProject())
	return searchMeaningSplit{
		arms:    head + meaningArmsUnreadSQL(unread) + meaningArmsAnswerSQL(kinds),
		page:    opener + ownArms + meaningArmsBoundSQL(p, p.noProject()+1) + page,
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

// meaningArmColumns is the row every meaning arm's projection answers (searchKeywordLegs' column
// shape: kind, list, issue_key, owner_artifact_id, artifact_id, id, block_id, window_id, covers,
// issue_title, issue_status, owner_project, owner_slug, owner_name, updated_at, own, r), as the
// page reads the vector arms' rows back, each column named by its place; meaningArmColumnNames is
// those names alone, as the arms' statement names them.
var meaningArmColumns, meaningArmColumnNames = func() (string, string) {
	types := []string{"text", "text", "text", "uuid", "uuid", "text", "text", "text", "text[]", "text", "text", "text", "text", "text", "timestamptz", "boolean", "double precision"}
	columns, names := make([]string, len(types)), make([]string, len(types))
	for index, typeName := range types {
		names[index] = "c" + strconv.Itoa(index+1)
		columns[index] = names[index] + " " + typeName
	}
	return strings.Join(columns, ", "), strings.Join(names, ", ")
}()

// meaningArmOrder is the order the arms' statement writes each arm's rows in: the row's id, which
// each projection holds once (distinct on), as text, which orders a uuid as the uuid orders.
const meaningArmOrder = "a.c6"

// meaningArmsAnswerSQL is the arms' statement's answer for a set ranking kinds' kinds: the gate,
// and each arm's projected rows (meaningArmColumns) as one jsonb array in meaningArmOrder, '[]' for
// an arm the set does not rank, each in meaningVectorArmKinds' order.
func meaningArmsAnswerSQL(kinds searchKinds) string {
	answer := "select (select current from meaning_vector_graphs)"
	for _, arm := range meaningVectorArmKinds {
		if kinds&(1<<arm.search) != 0 {
			answer += ",\n       '[]'"
			continue
		}
		answer += ",\n       (select coalesce(jsonb_agg(to_jsonb(a) order by " + meaningArmOrder + "), '[]')::text from " + arm.name + " a(" + meaningArmColumnNames + "))"
	}
	return answer
}

// meaningArmsBoundSQL is the page statement's CTEs in place of the vector arms': the gate
// (meaningVectorGraphsGate) bound at gate, which also names every parameter p places so each has a
// type, and each arm's rows read back from the jsonb bound after it, in meaningVectorArmKinds'
// order, under the arm's own CTE name.
func meaningArmsBoundSQL(p meaningVectorParams, gate int) string {
	columns := []string{searchParam(gate) + "::boolean as current"}
	for _, arm := range meaningVectorArmKinds {
		columns = append(columns, searchParam(p.walked(arm))+"::text[] as "+arm.name+"_walked", searchParam(p.exact(arm))+"::text[] as "+arm.name+"_exact")
	}
	columns = append(columns, searchParam(p.noProject())+"::boolean as no_project")
	bound := "meaning_vector_graphs as materialized (\n  select " + strings.Join(columns, ",\n         ") + "\n),\n"
	for index, arm := range meaningVectorArmKinds {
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
// arms may run beside its keyword read (beside), exports its snapshot as its first statement, before
// the fill flag's savepoint makes the rest a subtransaction (the comment at the top of this file).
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
// search outlives it. A test's control keeps them running (server.keepMeaningArms).
func (a *meaningArms) stop() {
	if a.keep && !a.answered {
		return
	}
	a.cancel()
	if !a.answered {
		<-a.done
	}
}

// meaningArmsScan is the settings the arms' transaction runs under: the meaning scan's, and a
// test's forced walk's (beginMeaningRead). The meaning transaction's own adds the BM25 read's plan
// settings, which readBM25 sets back before its statement plans.
func (s *server) meaningArmsScan() []string {
	if s.forceMeaningVectorWalk {
		return append(slices.Clip(searchMeaningScan), forcedWalkSettings...)
	}
	return searchMeaningScan
}

// runMeaningArms takes a connection on ctx's mark within meaningArmsAcquireWait, opens on it, in
// one round trip, a REPEATABLE READ, READ ONLY transaction that imports snapshot, under the arms'
// settings (meaningArmsScan) and what is left of the search's bound at deadline, and locks the
// partitions of projects as the reach read locks them (meaningVectorLocksSQL). It then waits for
// the query's vector (queryEmbedding.vectorFor), which the embedding answers beside the search's
// keyword read, and runs the arms' statement bound to what arguments builds from it, under the
// search's deadline. It answers held false where no connection was had, and rolls the transaction
// back and returns the connection before it answers.
func (s *server) runMeaningArms(ctx context.Context, snapshot, statement string, embedding *queryEmbedding, arguments func(vector []float32) []any, projects []string, deadline time.Time) meaningArmsAnswer {
	acquiring, stopAcquiring := context.WithTimeout(ctx, meaningArmsAcquireWait)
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
	answer := meaningArmsAnswer{held: true, rows: make([]string, len(meaningVectorArmKinds))}
	// SET TRANSACTION SNAPSHOT must be the transaction's first statement.
	open := "begin isolation level repeatable read read only; set transaction snapshot " + store.QuoteLiteral(snapshot) + "; " +
		strings.Join(searchScanSettings(s.meaningArmsScan(), time.Until(deadline)), "; ")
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
	bounded, stopBounded := context.WithDeadline(ctx, deadline)
	defer stopBounded()
	scanned := []any{&answer.gate}
	for index := range answer.rows {
		scanned = append(scanned, &answer.rows[index])
	}
	answer.err = conn.QueryRow(bounded, statement, arguments(vector)...).Scan(scanned...)
	return answer
}
