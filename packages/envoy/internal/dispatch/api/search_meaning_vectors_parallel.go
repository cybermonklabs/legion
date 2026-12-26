package api

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/poolguard"
)

// A search's meaning arms run as a queue of small statements, one for each slice an arm reads
// (meaningQueue): a walk of one project's graph of one kind, an exact read of one such slice, the
// short read after a walk that handed up fewer rows than its limit, and the read of the rows of no
// project. Once the last of them ends, Go merges each kind's walks by their walk distance, keeps the
// kind's depth D of them, and one candidate statement per kind reads those by key for their full
// distance, adds the exact reads' rows and projects the arm's rows, which the page statement binds
// as jsonb (meaningArmsBoundSQL). One statement over every partition would plan one walk over all
// of them, which the planner leaves for a sort whenever its costs say so, and no limit of one graph
// would hold another project's rows out of it.
//
// The search's own connection, conn 0, and up to meaningQueueHelpers helper connections serve the
// queue, costliest item first, each taking the next item when it is free. Every helper reads conn
// 0's snapshot, which conn 0 exports as its transaction's first statement (beginMeaningSearch), so
// every item, the keyword read and the page read one snapshot: a row read by key in round 2 is the
// row its walk found, and a row whose owner moved project between two snapshots is read once. Conn
// 0 runs its keyword read and count first, holding no partition lock; the helpers take their
// connections once the query's vector exists, and the first of them to open locks every partition
// the search reads, with each of its graphs, and every other relation the items read, then reads the
// reach and builds the queue. An item that a lock wait ends elsewhere runs on that first helper,
// which already holds the lock: an exclusive request queued behind one connection of the search,
// such as a plain REINDEX of a graph, would otherwise hold another connection of the same search
// behind it while the first waits for the search in Go, a cycle Postgres cannot see, which holds
// every later reader of that graph behind it for the search's whole bound. So while a helper holds a
// connection, every item waits at most meaningArmsLockWait for a lock.
//
// A graph built and not yet recorded warm (store.MeaningReachCold) is walked only within its item's
// share of the time left and what is left of the search's cold budget (meaningColdBudget), inside a
// savepoint, so a walk its share ends drops that slice alone, marked graph_cold, and its connection
// goes on. A cold document or comment slice, and a missing graph of those kinds, is left out and
// marked; an issue, ask or message slice whose graph is not built is read exactly, unmarked. A
// filtered search's count pass and its dependent slices' work run the same way, each within its
// own allowance (filteredTimeout): work its allowance ends is discarded, a slice it leaves out is
// marked filter_budget, and its connection goes on.

// meaningQueueHelpers is how many helper connections a search of more than one project opens beside
// its own, and meaningQueueOneProjectHelpers how many a search of one project opens: a meaning slot
// covers every connection of its search (meaningSearchLimit), so at most that many more of the
// pool's connections per slot.
const (
	meaningQueueHelpers           = 4
	meaningQueueOneProjectHelpers = 1
)

// meaningColdBudget is the most time a search spends in all on walks of graphs built and not
// recorded warm: a cold item runs only within the queue's first meaningColdBudget, under the
// smaller of its share and the budget left, and one not started by then is dropped. Without the
// cap, a queue after a restart, every graph cold, would hold its slot about 13.7 s, and 4 slots
// would fill within about 2 s at 2 searches a second.
const meaningColdBudget = time.Second

// meaningShareReserve is the time an item's share of the time left (shareLocked) keeps for the
// search's final work: round 2's merge and keyed rerank, and the page. It keeps the time, and
// promises no final work completes within it.
const meaningShareReserve = time.Second

// The costs the queue orders its items by, highest first, as measured times spread them: a walk of an
// issue or ask graph, of a message graph, and an exact read per 1,000 copies by the reach's
// uncapped estimate. A document or comment item and the read of the rows of no project are
// unmeasured and go first.
const (
	meaningWalkCost         = 10.0
	meaningMessageWalkCost  = 25.0
	meaningExactCostPer1000 = 3.0
)

// meaningArmsAcquireWait is how long a helper waits for its connection before it stays out, and
// the search goes on with fewer connections. pgxpool has no try-acquire, and puddle refuses a
// context already done even where a connection is idle (puddle v2.2.3, pool.go:340-345), so the
// wait must be above zero. On the bed of 2026-12-19, 1,000 acquires from a pool with idle
// connections took 0.008 ms at the median and 0.046 ms at the p95; the slowest, 23.7 ms, was
// pgxpool's ping of a connection idle more than a second, whose round trip is 0.18 ms at the
// median and 0.50 ms at the p95. 5 ms is ten times that p95, and no helper waits longer in the
// pool's line beside other routes' requests.
const meaningArmsAcquireWait = 5 * time.Millisecond

// meaningArmsExportSQL exports the meaning transaction's snapshot for the helpers to import
// (beginMeaningSearch).
const meaningArmsExportSQL = `select pg_export_snapshot()`

const meaningArmsExportFailedLine = "dispatch search: exporting the meaning transaction's snapshot failed, so the search began again and runs its meaning queue on its own connection"

// meaningItemSavepoint is the savepoint conn 0 and the first helper put around each item, and any
// connection around a cold walk or filtered work, so a failed item rolls back to it and the
// connection goes on.
const (
	meaningItemSavepoint = "savepoint meaning_item"
	meaningItemRelease   = "release savepoint meaning_item"
	meaningItemUndo      = "rollback to savepoint meaning_item"
)

// meaningArmsLockWait is the lock_timeout of every connection of a search's meaning queue while a
// helper holds a connection. Every lock an item takes is ACCESS SHARE, which only an exclusive lock
// or a queued request for one keeps waiting; such a request queued behind one connection of the
// search would hold another behind it while the first waits for the search in Go. An ungranted lock
// is granted at once otherwise, so 50 ms loses nothing a search would have won: the item that waits
// out the bound goes to the first helper, which holds every lock an item takes.
const meaningArmsLockWait = 50 * time.Millisecond

// meaningArmsLockTimeout is meaningArmsLockWait as a helper's transaction sets it, and
// meaningArmsLockSetting as conn 0 queues it.
var (
	meaningArmsLockTimeout = "set local lock_timeout = " + strconv.FormatInt(meaningArmsLockWait.Milliseconds(), 10)
	meaningArmsLockSetting = strconv.FormatInt(meaningArmsLockWait.Milliseconds(), 10)
)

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

// meaningArmsUnreadSQL is an item statement's last CTE, which names, typed text, each parameter the
// statement binds and reads nowhere else (unread). PostgreSQL types a parameter where a statement
// names it, and refuses a statement that names one parameter nowhere and a higher one somewhere;
// the item binds those null (meaningQueue.itemArguments). No statement reads the CTE, so the
// planner leaves it out.
func meaningArmsUnreadSQL(unread []int) string {
	names := []string{"true"}
	for _, number := range unread {
		names = append(names, searchParam(number)+"::text")
	}
	return "meaning_arms_unread as (select " + strings.Join(names, ", ") + ")\n"
}

// meaningArmRow is the row every meaning arm's projection answers, by name and type: the column
// shape of the keyword arms (searchKeywordLegs, keyword_arms), which the page reads each arm's
// candidate statement's rows back in.
var meaningArmRow = [...]struct{ name, typeName string }{
	{"kind", "text"}, {"list", "text"}, {"issue_key", "text"}, {"owner_artifact_id", "uuid"}, {"artifact_id", "uuid"},
	{"id", "text"}, {"block_id", "text"}, {"window_id", "text"}, {"covers", "text[]"}, {"issue_title", "text"},
	{"issue_status", "text"}, {"owner_project", "text"}, {"owner_slug", "text"}, {"owner_name", "text"},
	{"updated_at", "timestamptz"}, {"own", "boolean"}, {"r", "double precision"},
}

// meaningArmColumns is meaningArmRow as the column list the page reads each arm's rows back by
// (jsonb_to_recordset), and meaningArmColumnNames its names alone, which a candidate statement
// names a projection's columns by, so each row's jsonb keys are those names.
var meaningArmColumns, meaningArmColumnNames = func() (string, string) {
	columns, names := make([]string, len(meaningArmRow)), make([]string, len(meaningArmRow))
	for index, column := range meaningArmRow {
		names[index] = column.name
		columns[index] = column.name + " " + column.typeName
	}
	return strings.Join(columns, ", "), strings.Join(names, ", ")
}()

// meaningArmOrder is the order a candidate statement writes its arm's rows in: the row's id, which
// each projection holds once (distinct on), as text, which orders a uuid as the uuid orders.
const meaningArmOrder = "a.id"

// meaningArmsBoundSQL is the page statement's CTEs in place of the gate's and the arms of arms: the
// gate (meaningVectorGraphsGate) bound at gate, beside every parameter p places, each typed
// (meaningVectorReachColumns), and each of arms' rows read back from the jsonb bound after it, in
// arms' order, under the arm's own projection's name.
func meaningArmsBoundSQL(p meaningVectorParams, gate int, arms []*meaningVectorArmKind) string {
	columns := append([]string{searchParam(gate) + "::boolean as current"}, meaningVectorReachColumns(p)...)
	bound := "meaning_vector_graphs as materialized (\n  select " + strings.Join(columns, ",\n         ") + "\n),\n"
	for index, arm := range arms {
		bound += arm.name + " as (\n  select * from jsonb_to_recordset(" + searchParam(gate+1+index) + "::jsonb) as a(" + meaningArmColumns + ")\n),\n"
	}
	return bound
}

// beginMeaningSearch opens a search's meaning transaction (beginMeaningRead) and, where helpers may
// serve its meaning queue (beside), exports its snapshot as its first statement: the transaction is
// REPEATABLE READ, so the export takes the snapshot every later statement of it reads; a failed
// export begins the transaction again, which is cheap only before any read; and Postgres refuses an
// export inside a savepoint (SQLSTATE 25001), which a read that fails may leave open. A failed
// export aborts the transaction, so the search begins again and answers no snapshot: conn 0 serves
// its queue alone.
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

// errNoQueryVector is a helper's answer where the embedding ended with neither a vector nor an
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

// meaningArmsScan is the settings a search's meaning transaction and its helpers run under: the
// meaning scan's. The meaning transaction's own adds the BM25 read's plan settings
// (searchParameters.readScan), which readBM25 sets back before conn 0 takes any item.
func (s *server) meaningArmsScan() []string {
	return searchMeaningScan
}

// meaningRole is what a connection of a search's meaning queue is: conn 0, the search's own; the
// first helper, which reads the reach, holds every lock an item takes, runs each item in a savepoint
// and ends last; or another helper, which ends at its first failed item.
type meaningRole int

const (
	meaningConn0 meaningRole = iota
	meaningFirstHelper
	meaningOtherHelper
)

func (role meaningRole) String() string {
	return [...]string{"conn0", "first_helper", "helper"}[role]
}

// meaningItem is one item of a search's meaning queue: what it reads (kind) of which arm's slice,
// whether that slice's graph is cold, its cost, and for a short item the rows its walk handed up,
// for a candidate statement the arguments the merge gave it. A filtered search's pass holds its
// kind's pass, and each item of a dependent slice that slice; a retry or a hand-off of the item to
// another connection carries the same ones.
type meaningItem struct {
	kind     meaningItemKind
	arm      *meaningVectorArmKind
	project  string
	copies   int64
	cold     bool
	cost     float64
	walked   int
	own      []any
	filtered *meaningFilteredSlice
	pass     *meaningFilteredPassState
}

// meaningItemSeen is what a test's hook reads of an item a connection took
// (server.beforeMeaningItem): the connection, 0 for conn 0 and each helper's number in the order it
// opened, its role, the item, for filtered work its path, and for a cold walk or filtered work its
// share of the time left as it stood when the item was taken (shareLocked).
type meaningItemSeen struct {
	conn     int
	role     meaningRole
	kind     meaningItemKind
	graph    string
	project  string
	cold     bool
	filtered meaningFilteredPath
	share    time.Duration
}

// meaningRow is one row an item handed up, read off its jsonb object: the window's copy id, its
// owner at the present, its project, and its walk distance or full distance. raw is the object
// whole, which an item at a cut hands up with the arm's selection and the candidate statement at a
// cut reads back.
type meaningRow struct {
	ID       string  `json:"meaning_id"`
	Owner    string  `json:"meaning_owner"`
	Project  *string `json:"meaning_project"`
	Distance float64 `json:"meaning_distance"`
	project  string
	raw      json.RawMessage
}

// meaningArmRows is what one arm's items handed up: each walked slice's rows by project, the exact
// reads' rows, the rows of no project, the projects read exactly, and the arm's candidate
// statement's answer.
type meaningArmRows struct {
	walks         map[string][]meaningRow
	exact, none   []meaningRow
	exactProjects []string
	answer        string
}

// meaningConn is a connection a queue's item runs on: conn 0's transaction, a helper's pooled
// connection at the present, or its transaction at a cut.
type meaningConn interface {
	queryer
	Exec(ctx context.Context, sql string, arguments ...any) (pgconn.CommandTag, error)
}

// meaningConnState is what a connection serving a queue holds of its own: its role, and on conn 0
// the lock_timeout it read before it lowered it to meaningArmsLockWait.
type meaningConnState struct {
	conn        int
	role        meaningRole
	lowered     bool
	lockTimeout string
}

// meaningItemAnswer is what an item answered: its flag (a walk's gate, a short item's choice of its
// exact rows), its rows, a walk's graph check, whether it was dropped before it ran (a cold walk
// past its budget) or found no allowance left before it ran (filtered work), the bound it ran
// under beside the search's time left as it started, and whether it rolled back to its savepoint.
type meaningItemAnswer struct {
	flag       bool
	rows       string
	held       bool
	dropped    bool
	exhausted  bool
	timeout    time.Duration
	left       time.Duration
	rolledBack bool
}

// meaningQueue is one search's meaning queue (the comment at the top of this file).
type meaningQueue struct {
	s          *server
	parameters searchParameters
	// arms are the arms the queue serves, in meaningVectorArmKinds' order.
	arms []*meaningVectorArmKind
	// window and form are the q the present's items open with (meaningItemSQL); at a cut each arm's
	// items are built for the search (cutItems), and window and form go unread.
	window   searchWindow
	form     searchProjectScope
	cutItems map[*meaningVectorArmKind]*[meaningCandidatesItem + 1]meaningItemStatement
	// readProjects is the projects the reach reads, nil for every project, and noProject whether
	// the arms with a read of the rows of no project make it.
	readProjects []string
	noProject    bool
	onePro       bool
	deadline     time.Time
	clock        clock.Clock
	identity     string
	explain      bool

	cancels []context.CancelFunc
	wait    sync.WaitGroup

	mu        sync.Mutex
	changed   *sync.Cond
	vector    []float32
	arguments []any
	// readerSet is whether a connection has taken the reach read: the first helper to open, or conn
	// 0 where none had when conn 0 joined, after which no helper joins. readerFailed is a first
	// helper that failed before the queue existed: every helper ends, and conn 0 reads the reach.
	// opening is how many helpers have yet to open or stay out; conn 0 waits for them before it
	// takes the reach read, a wait each helper's acquire bounds (meaningArmsAcquireWait), so a
	// search at a cut, whose conn 0 reads no keywords first, still opens its helpers.
	readerSet, readerFailed bool
	reader                  meaningRole
	opening, opened         int
	built, ending, merged   bool
	reachFailed             bool
	shared, firstOwn        []*meaningItem
	conn0Own                []*meaningItem
	running, takers, held   int
	firstHeld               bool
	started                 time.Time
	fatal                   error
	rows                    map[*meaningVectorArmKind]*meaningArmRows
	causes                  []string
	coldDrops               searchColdDrops
	plans                   []SearchPlanItem
	// filteredPasses is each kind's count pass of a filtered search, in the queue's arms' order.
	filteredPasses []*meaningFilteredPassState
	// filteredPlace is whether build took the process's extended-budget place
	// (meaningSlots.tryFilteredPlace), which stop alone gives back.
	filteredPlace bool
}

// meaningQueueArms is the arms a search's meaning queue serves, in meaningVectorArmKinds' order:
// none while DISPATCH_MEANING_VECTOR_ARMS is off (armsOn, Deps.MeaningVectors); of the kinds the
// search ranks, the document and comment arms at the present, and once the meaning_vectors fill is
// done (filled) the issue, ask and message arms too, at the present and at a cut, where no document
// or comment arm exists. An issue, ask or message arm the queue does not serve reads every project
// exactly from embeddings inside the page (the before-fill path).
func meaningQueueArms(parameters searchParameters, armsOn, filled bool) []*meaningVectorArmKind {
	if !armsOn {
		return nil
	}
	var arms []*meaningVectorArmKind
	for _, arm := range meaningVectorArmKinds {
		form := slices.Contains(meaningVectorFormArms, arm)
		if arm.rankedIn(parameters.kinds) && (form && parameters.versions == nil || !form && filled) {
			arms = append(arms, arm)
		}
	}
	return arms
}

// meaningHelperMarks answers the pool marks a search's helpers take their connections on
// (meaningQueueHelpers, or meaningQueueOneProjectHelpers for a search of one project; none where a
// test runs the queue on conn 0 alone, server.meaningArmsInline, or as a test sets), minted from ctx
// before the meaning transaction holds ctx's own: poolguard.ForConcurrentRead refuses a caller
// already holding a connection, as runHedgedMeaningSearch mints its two marks first. A mark that
// cannot be minted is one helper fewer.
func (s *server) meaningHelperMarks(ctx context.Context, parameters searchParameters) []context.Context {
	count := meaningQueueHelpers
	switch {
	case s.meaningArmsInline:
		count = 0
	case s.meaningQueueHelpers != 0:
		count = max(s.meaningQueueHelpers, 0)
	case parameters.project != "":
		count = meaningQueueOneProjectHelpers
	}
	var marks []context.Context
	for range count {
		mark, err := poolguard.ForConcurrentRead(ctx)
		if err != nil {
			break
		}
		marks = append(marks, mark)
	}
	return marks
}

// newMeaningQueue is a queue over arms for a search like parameters, of the present where cutItems
// is nil and at a cut otherwise, whose reach reads readProjects (nil for every project) and the
// rows of no project where noProject, and whose every item runs within deadline, measured on
// parameters' bound clock.
func (s *server) newMeaningQueue(parameters searchParameters, arms []*meaningVectorArmKind, readProjects []string, noProject bool, deadline time.Time, identity string, cutItems map[*meaningVectorArmKind]*[meaningCandidatesItem + 1]meaningItemStatement) *meaningQueue {
	q := &meaningQueue{
		s: s, parameters: parameters, arms: arms, cutItems: cutItems,
		window: searchSince, form: parameters.projectScope(),
		readProjects: readProjects, noProject: noProject,
		onePro: parameters.project != "", deadline: deadline, clock: parameters.boundClock(), identity: identity,
		rows: map[*meaningVectorArmKind]*meaningArmRows{},
	}
	if parameters.until != nil {
		q.window = searchUntil
	}
	q.changed = sync.NewCond(&q.mu)
	return q
}

// startHelpers starts a helper on each of marks, importing snapshot once embedding has answered the
// query's vector. stop ends them.
func (q *meaningQueue) startHelpers(marks []context.Context, snapshot string, embedding *queryEmbedding) {
	q.mu.Lock()
	q.opening = len(marks)
	q.mu.Unlock()
	for _, mark := range marks {
		ctx, cancel := context.WithCancel(mark)
		q.cancels = append(q.cancels, cancel)
		q.wait.Add(1)
		go func() {
			defer q.wait.Done()
			q.helper(ctx, snapshot, embedding)
		}()
	}
}

// stop cancels every helper still running, wakes each one waiting for an item, and waits for each to
// end, so no item of a search outlives it; pgx then closes a cancelled helper's connection, which
// Postgres finds within client_connection_check_interval (searchClientConnectionCheck). Only then,
// with no filtered work of the search left in Go and every helper's connection given back, does it
// give back the extended-budget place where build took it, whatever ended the search.
func (q *meaningQueue) stop() {
	for _, cancel := range q.cancels {
		cancel()
	}
	q.mu.Lock()
	q.fatal = cmp.Or(q.fatal, errMeaningQueueStopped)
	q.changed.Broadcast()
	q.mu.Unlock()
	q.wait.Wait()
	q.mu.Lock()
	held := q.filteredPlace
	q.filteredPlace = false
	q.mu.Unlock()
	if held {
		q.s.meaningSearchSlots().releaseFilteredPlace()
	}
}

// errMeaningQueueStopped ends the items of a queue whose search has ended (meaningQueue.stop).
var errMeaningQueueStopped = errors.New("the search ended before its meaning queue")

// setVector keeps the query's vector and what every item binds before its own parameters
// (searchMeaningQueryArguments), on whichever connection first has it.
func (q *meaningQueue) setVector(ctx context.Context, vector []float32) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.arguments == nil {
		q.vector = vector
		q.arguments = searchMeaningQueryArguments(ctx, q.parameters, vector, q.identity)
	}
}

// helper is one helper connection: once the vector exists it makes one acquire attempt within
// meaningArmsAcquireWait and opens with the snapshot's import, then reads the reach as the first
// helper or waits for the queue, and serves it.
func (q *meaningQueue) helper(ctx context.Context, snapshot string, embedding *queryEmbedding) {
	role, number, conn, release, ok := q.claim(ctx, snapshot, embedding)
	if !ok {
		return
	}
	defer release()
	defer q.leave(role)
	if role == meaningFirstHelper {
		read, err := q.readReach(ctx, conn, meaningFirstHelper)
		if err != nil {
			q.mu.Lock()
			q.ending, q.readerFailed = true, true
			q.changed.Broadcast()
			q.mu.Unlock()
			return
		}
		q.build(read, false)
	} else if !q.awaitBuilt() {
		return
	}
	_ = q.serve(ctx, conn, &meaningConnState{conn: number, role: role})
}

// claim waits for the query's vector, opens the helper's connection (openHelper) and takes its
// role and number: the first helper where no connection has taken the reach read, another helper
// otherwise, and none where conn 0 took it or the queue is ending. However it answers, the helper
// is no longer opening.
func (q *meaningQueue) claim(ctx context.Context, snapshot string, embedding *queryEmbedding) (meaningRole, int, meaningConn, func(), bool) {
	defer func() {
		q.mu.Lock()
		q.opening--
		q.changed.Broadcast()
		q.mu.Unlock()
	}()
	vector, err := embedding.vectorFor(ctx)
	if err != nil {
		return 0, 0, nil, nil, false
	}
	q.setVector(ctx, vector)
	closed := func() bool { return q.ending || q.fatal != nil || (q.readerSet && q.reader == meaningConn0) }
	q.mu.Lock()
	shut := closed()
	q.mu.Unlock()
	if shut {
		return 0, 0, nil, nil, false
	}
	conn, release, err := q.openHelper(ctx, snapshot)
	if err != nil {
		return 0, 0, nil, nil, false
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	if closed() {
		release()
		return 0, 0, nil, nil, false
	}
	q.held++
	q.opened++
	if !q.readerSet {
		q.readerSet, q.reader, q.firstHeld = true, meaningFirstHelper, true
		return meaningFirstHelper, q.opened, conn, release, true
	}
	return meaningOtherHelper, q.opened, conn, release, true
}

// openHelper takes a connection on ctx's mark within meaningArmsAcquireWait and opens on it, in one
// round trip, a REPEATABLE READ, READ ONLY transaction that imports snapshot as its first
// statement, under the meaning scan's settings, what is left of the search's bound and
// meaningArmsLockWait; at a cut through the store's import at a cut (store.Pool.BeginImportAtCut),
// whose every later statement is bound to the cut. release rolls the transaction back and returns
// the connection.
func (q *meaningQueue) openHelper(ctx context.Context, snapshot string) (meaningConn, func(), error) {
	settings := append(searchScanSettings(q.s.meaningArmsScan(), q.timeLeft()), meaningArmsLockTimeout)
	acquiring, stopAcquiring := context.WithTimeout(ctx, cmp.Or(q.s.meaningArmsAcquire, meaningArmsAcquireWait))
	defer stopAcquiring()
	if _, atCut := asof.CutFrom(ctx); atCut {
		tx, err := q.s.deps.Store.Pool.BeginImportAtCut(acquiring, snapshot, settings...)
		if err != nil {
			return nil, nil, err
		}
		return tx, func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }, nil
	}
	conn, err := q.s.deps.Store.Pool.Acquire(acquiring)
	if err != nil {
		return nil, nil, err
	}
	hold := poolguard.Hold(ctx)
	release := func() {
		_, _ = conn.Exec(context.WithoutCancel(ctx), "rollback")
		conn.Release()
		hold()
	}
	open := "begin isolation level repeatable read read only; set transaction snapshot " + store.QuoteLiteral(snapshot) + "; " + strings.Join(settings, "; ")
	if q.s.beforeMeaningArmsOpen != nil {
		open = q.s.beforeMeaningArmsOpen(open)
	}
	if _, err := conn.Exec(ctx, open); err != nil {
		release()
		return nil, nil, err
	}
	return conn, release, nil
}

// leave is a helper ending: it holds no connection any more. A first helper that ends takes its
// locks with it, so every helper ends, and its own items go to conn 0.
func (q *meaningQueue) leave(role meaningRole) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.held--
	if role == meaningFirstHelper {
		q.firstHeld = false
		q.conn0Own = append(q.conn0Own, q.firstOwn...)
		q.firstOwn = nil
		if !q.idle() {
			q.ending = true
		}
	}
	q.changed.Broadcast()
}

// awaitBuilt waits until the first helper has built the queue, and answers false where it failed
// first or the search ended.
func (q *meaningQueue) awaitBuilt() bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	for !q.built && !q.ending && q.fatal == nil {
		q.changed.Wait()
	}
	return q.built && !q.ending && q.fatal == nil
}

// meaningQueueLocks is the first helper's lock batch over projects (nil for every project) and
// relations: meaningVectorLocksSQL, which takes ACCESS SHARE on each partition the search reads and
// each of its indexes, the graphs among them, and one read of no row of each other relation the
// items read, which locks it and its indexes the same way. A test leaves a relation out
// (server.meaningQueueLockLeaves).
func meaningQueueLocks(projects, relations []string) *pgx.Batch {
	batch := &pgx.Batch{}
	batch.Queue(meaningVectorLocksSQL, projects)
	for _, relation := range relations {
		batch.Queue("select 1 from public." + relation + " limit 0")
	}
	return batch
}

// lockRelations is every relation the queue's items read beside meaning_vectors: at a cut, the
// relations the window tests and the shadows they read name too (searchAsOfItemRelations), and in a
// filtered search the search_items its count passes read.
func (q *meaningQueue) lockRelations() []string {
	relations := []string{"embeddings", "graph_nodes"}
	for _, arm := range q.arms {
		relations = append(relations, arm.relations...)
	}
	if q.cutItems != nil {
		relations = append(relations, searchAsOfItemRelations...)
	}
	if q.filteredSearch() {
		relations = append(relations, "search_items")
	}
	slices.Sort(relations)
	relations = slices.Compact(relations)
	return slices.DeleteFunc(relations, func(relation string) bool { return slices.Contains(q.s.meaningQueueLockLeaves, relation) })
}

// readReach is the reach read of the connection that takes it: on the first helper, its lock
// batch, then the reach, outside any savepoint, since a failure ends that helper; on conn 0, the
// lock and the reach inside a savepoint of their own, released where the read answers so the locks
// last to the transaction's end, and rolled back where it fails, which answers the error. The lock
// batch runs under what is left of the search's bound when it starts, set in a statement of its own
// before it: time may have passed since the transaction's opening set its own, and a setting
// queued in the batch would bound none of the batch's waits for its locks, which PostgreSQL takes
// as it parses each statement, before the batch runs its first.
func (q *meaningQueue) readReach(ctx context.Context, conn meaningConn, role meaningRole) ([]meaningSlice, error) {
	if role == meaningConn0 {
		if _, err := conn.Exec(ctx, "savepoint meaning_reach"); err != nil {
			return nil, err
		}
	}
	_, err := conn.Exec(ctx, store.StatementTimeoutSetting(q.timeLeft()))
	if err == nil {
		err = conn.SendBatch(ctx, meaningQueueLocks(q.readProjects, q.lockRelations())).Close()
	}
	if err == nil && role == meaningFirstHelper && q.s.afterMeaningQueueLocks != nil {
		q.s.afterMeaningQueueLocks(ctx)
	}
	var read []meaningSlice
	if err == nil {
		read, err = q.s.readMeaningSlices(ctx, conn, q.arms, q.readProjects)
	}
	if role == meaningConn0 {
		if err == nil {
			_, err = conn.Exec(ctx, "release savepoint meaning_reach")
		} else if undo := meaningUndo(ctx, conn, "meaning_reach"); undo != nil {
			return nil, undo
		}
	}
	return read, err
}

// meaningUndo rolls conn back to the savepoint named savepoint and releases it, in two statements of
// the simple protocol: a failed statement leaves the transaction refusing every statement but a
// rollback until one runs, and a batch, or a list of statements at a cut, which the store refuses,
// would send the release with the rollback, where PostgreSQL refuses it before the rollback runs.
func meaningUndo(ctx context.Context, conn meaningConn, savepoint string) error {
	if _, err := conn.Exec(ctx, "rollback to savepoint "+savepoint); err != nil {
		return err
	}
	_, err := conn.Exec(ctx, "release savepoint "+savepoint)
	return err
}

// build makes the queue from the reach's slices, or with failed none at all, marked reach_failed:
// a walk item for each walked slice, a cold walk for each cold issue, ask or message slice, an exact
// item for each slice read exactly and for each issue, ask or message slice whose graph is missing,
// and a read of the rows of no project for each arm that has one where the search reads them. A
// cold or missing document or comment slice is left out and marked. In a filtered search, each
// document or comment slice not read exactly waits instead for its kind's one count pass, which
// build queues and whose answer queues the slice's item (recordPass), once the search has taken
// the process's extended-budget place, which it tries once for both kinds, without waiting; a
// search refused it runs no pass and gives each such slice a first-search walk
// (queueFirstSearches). The items are ordered by cost, highest first, and the cold budget counts
// from now.
func (q *meaningQueue) build(read []meaningSlice, failed bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.built, q.started, q.reachFailed = true, q.clock.Now(), failed
	if failed {
		q.causes = append(q.causes, searchCauseReachFailed)
	}
	filtered := q.filteredSearch()
	passes := map[*meaningVectorArmKind]*meaningFilteredPassState{}
	for _, slice := range read {
		if filtered && meaningFilteredArm(slice.arm) && slice.reach.State != store.MeaningReachExact {
			pass := passes[slice.arm]
			if pass == nil {
				pass = &meaningFilteredPassState{graph: slice.arm.graph.Key, budget: q.s.meaningFilteredBudgetOf(slice.arm),
					slices: map[string]*meaningFilteredSlice{}}
				passes[slice.arm] = pass
			}
			pass.slices[slice.project] = &meaningFilteredSlice{pass: pass, reach: slice.reach}
			continue
		}
		item := &meaningItem{arm: slice.arm, project: slice.project, copies: slice.reach.Copies}
		switch slice.reach.State {
		case store.MeaningReachExact:
			item.kind = meaningExactItem
		case store.MeaningReachWalked:
			item.kind = meaningWalkItem
		case store.MeaningReachCold:
			if !slice.arm.exactWhenUnwalkable {
				q.causes = append(q.causes, searchCauseGraphCold)
				continue
			}
			item.kind, item.cold = meaningWalkItem, true
		default:
			if !slice.arm.exactWhenUnwalkable || q.s.meaningMissingLeftOut {
				q.causes = append(q.causes, searchCauseGraphMissing)
				continue
			}
			item.kind = meaningExactItem
		}
		q.queue(item)
	}
	if len(passes) > 0 {
		q.filteredPlace = q.s.meaningSearchSlots().tryFilteredPlace()
	}
	for _, arm := range q.arms {
		switch pass := passes[arm]; {
		case pass == nil:
		case q.filteredPlace:
			q.filteredPasses = append(q.filteredPasses, pass)
			q.queue(&meaningItem{kind: meaningPassItem, arm: arm, pass: pass})
		default:
			q.queueFirstSearches(arm, pass)
		}
	}
	if q.noProject && !failed {
		for _, arm := range q.arms {
			if arm.none != nil {
				q.queue(&meaningItem{kind: meaningNoneItem, arm: arm})
			}
		}
	}
	q.changed.Broadcast()
}

// queue puts item on the shared queue at its cost's place, after every item of a cost as high.
func (q *meaningQueue) queue(item *meaningItem) {
	item.cost = q.cost(item)
	at, _ := slices.BinarySearchFunc(q.shared, item.cost, func(queued *meaningItem, cost float64) int {
		if queued.cost >= cost {
			return -1
		}
		return 1
	})
	q.shared = slices.Insert(q.shared, at, item)
}

// cost is what item is expected to take, in milliseconds (meaningWalkCost and the costs beside it).
func (q *meaningQueue) cost(item *meaningItem) float64 {
	switch {
	case item.kind == meaningNoneItem, item.kind == meaningCandidatesItem, !item.arm.exactWhenUnwalkable:
		return math.MaxFloat64
	case item.kind == meaningWalkItem && item.arm.graph.Key == "message":
		return meaningMessageWalkCost
	case item.kind == meaningWalkItem:
		return meaningWalkCost
	}
	return float64(item.copies) / 1000 * meaningExactCostPer1000
}

// join is conn 0's part of the queue, on the search's transaction tx once its count has answered
// and its vector is collected: once every helper has opened or stayed out, where none has taken the
// reach read, it reads it itself and no helper joins after it; it then takes items until none is
// left and every running item has ended, and restores its lock_timeout. It answers the error that
// ends the search, where one did.
func (q *meaningQueue) join(ctx context.Context, tx pgx.Tx, vector []float32) error {
	defer q.recordColdDrops(searchTraceOf(ctx))
	defer q.recordFilteredPasses(searchTraceOf(ctx))
	q.setVector(ctx, vector)
	reads := false
	q.mu.Lock()
	for !q.built && q.fatal == nil {
		if q.opening == 0 && (!q.readerSet || q.readerFailed) {
			q.readerSet, q.reader, q.readerFailed, reads = true, meaningConn0, false, true
			break
		}
		q.changed.Wait()
	}
	fatal := q.fatal
	q.mu.Unlock()
	if fatal != nil {
		return fatal
	}
	if reads {
		read, err := q.readReach(ctx, tx, meaningConn0)
		if err != nil {
			if ctx.Err() != nil || searchStatementEnded(err) {
				return err
			}
			slog.WarnContext(ctx, meaningVectorReadFailedLine, "error", err, "search_key", q.parameters.logKey)
		}
		q.build(read, err != nil)
	}
	state := &meaningConnState{role: meaningConn0}
	err := q.serve(ctx, tx, state)
	if state.lowered && err == nil {
		_, err = tx.Exec(ctx, "select set_config('lock_timeout', $1, true)", state.lockTimeout)
	}
	return err
}

// serve takes items on conn, as state's role takes them (next), until none is left for it, and
// answers the error that ended the search, where one did.
func (q *meaningQueue) serve(ctx context.Context, conn meaningConn, state *meaningConnState) error {
	q.mu.Lock()
	q.takers++
	q.mu.Unlock()
	for {
		item, ok := q.next(state.role)
		if ok {
			answer, err := q.runItem(ctx, conn, state, item)
			ok = !q.settle(ctx, state.role, item, answer, err)
		}
		if !ok {
			q.mu.Lock()
			defer q.mu.Unlock()
			q.takers--
			q.changed.Broadcast()
			return q.fatal
		}
	}
}

// idle reports whether no item waits and none runs.
func (q *meaningQueue) idle() bool {
	return q.running == 0 && len(q.shared) == 0 && len(q.firstOwn) == 0 && len(q.conn0Own) == 0
}

// next answers the next item role takes, waiting while items run whose answers may queue more: the
// first helper takes its own items first, then the shared queue; conn 0 its own, then the first
// helper's where the first helper has ended, then the shared queue, and once every helper is to end,
// nothing until each has; another helper the shared queue alone. Once every item of round 1 has
// ended, the merge queues round 2 (merge). A helper but the first ends once round 2 leaves nothing
// for it; the first helper and conn 0 once nothing is left at all.
func (q *meaningQueue) next(role meaningRole) (*meaningItem, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	for {
		if q.fatal != nil || (role != meaningConn0 && q.ending) {
			return nil, false
		}
		if item := q.pick(role); item != nil {
			q.running++
			return item, true
		}
		if q.idle() {
			if !q.merged {
				q.merge()
				continue
			}
			return nil, false
		}
		if role == meaningOtherHelper && q.merged && len(q.shared) == 0 {
			return nil, false
		}
		q.changed.Wait()
	}
}

// pick takes the item role takes next (next), or nil.
func (q *meaningQueue) pick(role meaningRole) *meaningItem {
	take := func(items *[]*meaningItem) *meaningItem {
		if len(*items) == 0 {
			return nil
		}
		item := (*items)[0]
		*items = (*items)[1:]
		return item
	}
	switch role {
	case meaningFirstHelper:
		if item := take(&q.firstOwn); item != nil {
			return item
		}
		if q.s.meaningFirstHelperOffShared {
			return nil
		}
	case meaningConn0:
		if q.ending && q.held > 0 {
			return nil
		}
		if item := take(&q.conn0Own); item != nil {
			return item
		}
		if !q.firstHeld {
			if item := take(&q.firstOwn); item != nil {
				return item
			}
		}
		if q.s.meaningConn0OffShared && q.held > 0 {
			return nil
		}
	}
	return take(&q.shared)
}

// timeLeft is what is left of the search's bound now.
func (q *meaningQueue) timeLeft() time.Duration {
	return q.deadline.Sub(q.clock.Now())
}

// share is an item's share of the time left now (shareLocked).
func (q *meaningQueue) share() time.Duration {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.shareLocked(q.clock.Now())
}

// shareLocked is the share of the time left at now of an item that starts then: the time left
// less the reserve (meaningShareReserve, or a test's server.meaningShareReserve), divided by
// ⌈items not yet started, this one among them, ÷ connections taking items⌉, at most the time left.
// A cold walk's bound (coldTimeout) and filtered work's allowance (filteredTimeout) are each held
// to it at every start, so no one item spends the time the items queued behind it and the search's
// final work need; a share that is not positive starts nothing.
func (q *meaningQueue) shareLocked(now time.Time) time.Duration {
	left := q.deadline.Sub(now)
	waiting := len(q.shared) + len(q.firstOwn) + len(q.conn0Own) + 1
	takers := max(q.takers, 1)
	reserve := cmp.Or(q.s.meaningShareReserve, meaningShareReserve)
	return min((left-reserve)/time.Duration((waiting+takers-1)/takers), left)
}

// coldTimeout is the bound of a cold walk starting now: the smaller of its share (shareLocked) and
// what is left of the cold budget, or the time left where a test sets that
// (server.meaningColdUnderTimeLeft), and false where nothing is left, so the item is dropped
// without running.
func (q *meaningQueue) coldTimeout() (time.Duration, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	now := q.clock.Now()
	if q.s.meaningColdUnderTimeLeft {
		left := q.deadline.Sub(now)
		return left, left > 0
	}
	timeout := q.shareLocked(now)
	if budget := cmp.Or(q.s.meaningColdBudget, meaningColdBudget); budget > 0 {
		timeout = min(timeout, q.started.Add(budget).Sub(now))
	}
	return timeout, timeout > 0
}

// walkDepth is how many rows a walk of arm's graph hands up: its graph kind's L, or its one-project
// depth in a search of one project; mergeDepth how many of every walk's rows the merge keeps, its
// D or that same depth. walkSearch is the walk's hnsw.ef_search, the walk's depth up to pgvector's
// top of 1,000, past which its iterative scan carries the walk on.
func (q *meaningQueue) walkDepth(arm *meaningVectorArmKind) int {
	kind := q.s.meaningGraphKindOf(arm)
	if q.onePro {
		return kind.OneProjectDepth
	}
	return kind.L
}

func (q *meaningQueue) mergeDepth(arm *meaningVectorArmKind) int {
	kind := q.s.meaningGraphKindOf(arm)
	if q.onePro {
		return kind.OneProjectDepth
	}
	return kind.D
}

func (q *meaningQueue) walkSearch(arm *meaningVectorArmKind) string {
	return strconv.Itoa(min(q.walkDepth(arm), meaningWalkSearchTop))
}

// meaningWalkSearchTop is pgvector's highest hnsw.ef_search.
const meaningWalkSearchTop = 1000

// meaningWalkSearchRestored is the hnsw.ef_search every walk's batch sets back after its walk:
// searchMeaningScan's.
const meaningWalkSearchRestored = "400"

// statement is item's statement: the present's, kept for the process (meaningItemSQL, and
// meaningFilteredSQL for a pass or a code read), or the search's own at a cut.
func (q *meaningQueue) statement(item *meaningItem) meaningItemStatement {
	if item.kind == meaningPassItem || item.kind == meaningCodeItem {
		return meaningFilteredSQL(item.arm, item.kind, q.window, q.form, meaningFiltersOf(q.parameters))
	}
	if q.cutItems != nil {
		return q.cutItems[item.arm][item.kind]
	}
	return meaningItemSQL(item.arm, item.kind, q.window, q.form)
}

// itemArguments is what item's statement binds: every value searchMeaningQueryArguments binds, then
// the item's own, each the statement reads nowhere bound null.
func (q *meaningQueue) itemArguments(statement meaningItemStatement, item *meaningItem) []any {
	q.mu.Lock()
	arguments := slices.Clone(q.arguments)
	vector := q.vector
	q.mu.Unlock()
	switch item.kind {
	case meaningWalkItem:
		arguments = append(arguments, item.project, meaningWalkVector(item.arm.graph, vector), q.walkDepth(item.arm))
	case meaningExactItem:
		arguments = append(arguments, item.project)
	case meaningShortItem:
		arguments = append(arguments, item.project, item.walked)
	case meaningCandidatesItem:
		arguments = append(arguments, item.own...)
	case meaningPassItem:
		arguments = append(arguments, item.pass.projects(), item.pass.budget.passRows,
			max(item.pass.budget.exactWindows, int64(q.walkDepth(item.arm))))
	case meaningCodeItem:
		arguments = append(arguments, item.project, meaningWalkVector(item.arm.graph, vector),
			slices.Sorted(maps.Keys(item.filtered.counted)), q.walkDepth(item.arm))
	}
	for _, unread := range statement.unread {
		if unread <= len(arguments) {
			arguments[unread-1] = nil
		}
	}
	return arguments
}

// runItem runs item on conn as one batch, as state's role runs it: in a savepoint on conn 0 and the
// first helper, and for a cold walk or filtered work anywhere; under the time left, a cold walk
// under its share (coldTimeout) and filtered work under its allowance (filteredTimeout), each
// checked once a test's hook has run, so a cold item past its budget, or filtered work with no
// allowance left, runs nothing; a walk with sorts off, its graph's hnsw.ef_search and a test's
// lowered settings, and a filtered walk at hnsw.max_scan_tuples 1 after them, so no test raises it,
// every one restored after the walk in the same batch, and the graph check for its one slice after
// it. The bound, and on conn 0 while a helper holds a connection the lowering of lock_timeout to
// meaningArmsLockWait (once every helper has ended, the restore of what it read), are set in a
// statement of their own before the batch and outside the savepoint, since PostgreSQL takes a
// statement's locks as it parses it, before the batch runs a setting queued in it (readReach). A
// failed item rolls back to its savepoint where it has one.
func (q *meaningQueue) runItem(ctx context.Context, conn meaningConn, state *meaningConnState, item *meaningItem) (meaningItemAnswer, error) {
	var extra []string
	path := item.filteredPath()
	if hook := q.s.beforeMeaningItem; hook != nil {
		seen := meaningItemSeen{conn: state.conn, role: state.role, kind: item.kind, graph: item.arm.graph.Key, project: item.project, cold: item.cold, filtered: path}
		if item.cold || path != 0 {
			seen.share = q.share()
		}
		extra = hook(ctx, seen)
	}
	answer := meaningItemAnswer{left: q.timeLeft()}
	answer.timeout = answer.left
	switch {
	case item.cold:
		timeout, ok := q.coldTimeout()
		if !ok {
			answer.dropped = true
			return answer, nil
		}
		answer.timeout = timeout
	case path != 0:
		timeout, ok := q.filteredTimeout(item)
		if !ok {
			answer.exhausted = true
			return answer, nil
		}
		answer.timeout = timeout
	}
	statement := q.statement(item)
	if rewrite := q.s.meaningItemRewrite; rewrite != nil {
		statement.sql = rewrite(statement.sql)
	}
	arguments := q.itemArguments(statement, item)
	if err := q.conn0Lock(ctx, conn, state); err != nil {
		return answer, err
	}
	timeout := strconv.FormatInt(store.StatementTimeout(answer.timeout).Milliseconds(), 10)
	if _, err := conn.Exec(ctx, localSettingSQL, "statement_timeout", timeout); err != nil {
		return answer, err
	}
	batch := &pgx.Batch{}
	savepoint := state.role != meaningOtherHelper || item.cold || path != 0
	if savepoint {
		batch.Queue(meaningItemSavepoint)
	}
	var settings []string
	walk := item.kind == meaningWalkItem
	if walk {
		settings = append(settings, "hnsw.ef_search", q.walkSearch(item.arm), "enable_sort", "off")
		for _, setting := range q.s.meaningWalkSettings {
			settings = append(settings, setting.name, setting.value)
		}
		if item.filtered != nil {
			settings = append(settings, "hnsw.max_scan_tuples", strconv.Itoa(item.arm.graph.FilteredScanTuples))
		}
	}
	if item.kind == meaningPassItem {
		settings = append(settings, "enable_bitmapscan", "off", "enable_sort", "off")
	}
	for at := 0; at < len(settings); at += 2 {
		queueLocalSetting(batch, settings[at], settings[at+1])
	}
	for _, sql := range extra {
		batch.Queue(sql)
	}
	var plan []byte
	if q.explain {
		batch.Queue("explain (analyze, format json) "+statement.sql, arguments...)
	}
	batch.Queue(statement.sql, arguments...)
	restores := 0
	if walk {
		if item.filtered != nil {
			queueLocalSetting(batch, "hnsw.max_scan_tuples", meaningScanTuplesRestored)
			restores++
		}
		for at := len(q.s.meaningWalkSettings) - 1; at >= 0; at-- {
			queueLocalSetting(batch, q.s.meaningWalkSettings[at].name, q.s.meaningWalkSettings[at].restore)
			restores++
		}
		queueLocalSetting(batch, "enable_sort", "on")
		queueLocalSetting(batch, "hnsw.ef_search", meaningWalkSearchRestored)
		batch.Queue(meaningGraphCheckSQL[item.arm.graph.Key], item.project)
		restores += 2
	}
	if item.kind == meaningPassItem {
		queueLocalSetting(batch, "enable_sort", "on")
		queueLocalSetting(batch, "enable_bitmapscan", "on")
		restores += 2
	}
	if savepoint {
		batch.Queue(meaningItemRelease)
	}
	if path != 0 && q.s.meaningFilteredSeen != nil {
		q.s.meaningFilteredSeen(meaningFilteredEvent{graph: item.arm.graph.Key, project: item.project, path: path, started: true, allowance: answer.timeout})
	}
	results := conn.SendBatch(ctx, batch)
	err := func() error {
		for range boolCount(savepoint) + len(settings)/2 + len(extra) {
			if _, err := results.Exec(); err != nil {
				return err
			}
		}
		if q.explain {
			if err := results.QueryRow().Scan(&plan); err != nil {
				return err
			}
		}
		if err := results.QueryRow().Scan(&answer.flag, &answer.rows); err != nil {
			return err
		}
		for range restores {
			if _, err := results.Exec(); err != nil {
				return err
			}
		}
		if walk {
			if err := results.QueryRow().Scan(&answer.held); err != nil {
				return err
			}
		}
		if savepoint {
			_, err := results.Exec()
			return err
		}
		return nil
	}()
	err = cmp.Or(err, results.Close())
	if err != nil {
		if savepoint && ctx.Err() == nil {
			answer.rolledBack = meaningUndo(ctx, conn, "meaning_item") == nil
		}
		return answer, err
	}
	if q.explain {
		q.recordPlan(item, statement, arguments, append([]string{"statement_timeout", timeout}, settings...), extra, plan)
	}
	return answer, nil
}

// boolCount is 1 for true and 0 for false.
func boolCount(b bool) int {
	if b {
		return 1
	}
	return 0
}

// conn0Lock lowers conn 0's lock_timeout to meaningArmsLockWait, reading what it was first, while a
// helper holds a connection and it is not lowered yet, and restores what it read once every helper
// has ended.
func (q *meaningQueue) conn0Lock(ctx context.Context, conn meaningConn, state *meaningConnState) error {
	if state.role != meaningConn0 {
		return nil
	}
	q.mu.Lock()
	held := q.held
	q.mu.Unlock()
	switch {
	case held > 0 && !state.lowered:
		if err := conn.QueryRow(ctx, "select current_setting('lock_timeout'), set_config('lock_timeout', $1, true)", meaningArmsLockSetting).
			Scan(&state.lockTimeout, nil); err != nil {
			return err
		}
		state.lowered = true
	case held == 0 && state.lowered:
		if _, err := conn.Exec(ctx, localSettingSQL, "lock_timeout", state.lockTimeout); err != nil {
			return err
		}
		state.lowered = false
	}
	return nil
}

// settle takes item's answer or its error, on the connection whose role is role, and answers
// whether that connection ends:
//   - an answer is recorded (record), a cold item dropped unrun is marked graph_cold, and filtered
//     work that found no allowance left ran out of its time (filteredTimedOut);
//   - a cold walk its share or budget ended before the search's deadline (SQLSTATE 57014 under a
//     timeout shorter than the time left) drops that slice, marked graph_cold, and its connection,
//     rolled back to its savepoint, goes on;
//   - filtered work its own deadline ended the same way ran out of its time (filteredTimedOut), and
//     its connection, rolled back to its savepoint on whichever connection it ran, goes on;
//   - SQLSTATE 57014 otherwise, or the search's end, ends the search;
//   - a lock wait that ran out (55P03) on conn 0 or another helper sends the item to the first
//     helper, which holds every lock an item takes; on the first helper it waited for a relation
//     no connection of the search holds, so every helper ends and conn 0 runs the item and the
//     rest under the lock wait it had before;
//   - any other error on another helper, or one its savepoint cannot undo, ends that connection,
//     and the item goes to conn 0 alone; on the first helper it goes to conn 0 too; on conn 0 it
//     ends the search.
func (q *meaningQueue) settle(ctx context.Context, role meaningRole, item *meaningItem, answer meaningItemAnswer, err error) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	defer q.changed.Broadcast()
	q.running--
	if err == nil {
		switch {
		case answer.dropped:
			q.causes = append(q.causes, searchCauseGraphCold)
			q.coldDrops.add(item.arm.kind, item.project)
			return false
		case answer.exhausted:
			q.filteredTimedOut(item)
			return false
		}
		if recordErr := q.record(item, answer); recordErr != nil {
			q.fatal = recordErr
			return true
		}
		return false
	}
	state := store.ReadSQLState(err)
	usable := role != meaningOtherHelper || answer.rolledBack
	local := state.Is(pgerrcode.QueryCanceled) && answer.timeout < answer.left && answer.rolledBack
	switch {
	case ctx.Err() != nil:
		q.fatal = cmp.Or(q.fatal, err)
		return true
	case local && item.cold:
		q.causes = append(q.causes, searchCauseGraphCold)
		return false
	case local && item.filteredPath() != 0:
		q.filteredTimedOut(item)
		return false
	case state.Is(pgerrcode.QueryCanceled):
		q.fatal = cmp.Or(q.fatal, err)
		return true
	case state.Is(pgerrcode.LockNotAvailable) && role != meaningConn0 && q.s.meaningTimeoutsToConn0:
		q.ending = true
		q.conn0Own = append(q.conn0Own, item)
		return true
	case state.Is(pgerrcode.LockNotAvailable) && role != meaningFirstHelper && q.firstHeld && !q.ending:
		q.firstOwn = append(q.firstOwn, item)
		return !usable
	case role == meaningConn0 && !state.Is(pgerrcode.LockNotAvailable):
		q.fatal = cmp.Or(q.fatal, err)
		return true
	case role == meaningConn0:
		q.ending = true
		q.conn0Own = append(q.conn0Own, item)
		return !usable
	}
	if state.Is(pgerrcode.LockNotAvailable) {
		q.ending = true
	}
	q.conn0Own = append(q.conn0Own, item)
	return !usable || role == meaningOtherHelper
}

// record keeps item's answer under q's lock: a walk's rows by its slice's project, or, where its
// gate or its graph check found the graph moved since the reach read it, an exact item of the slice
// for an arm that reads such a slice exactly and the mark graph_held for one that leaves it out; a
// short item for a walk that handed up fewer rows than its limit, of an arm that tests that; a
// short item's exact rows in place of its walk's where its count found more rows than the walk
// handed up; an exact read's rows; the rows of no project; and a candidate statement's answer. In
// a filtered search it keeps a pass's answer and queues its dependent slices' items (recordPass),
// a code read's rows as its slice's walk rows, ranked by their Hamming distance as a walk's are,
// and a filtered walk's rows with the mark filter_budget where they fall short (markFiltered).
func (q *meaningQueue) record(item *meaningItem, answer meaningItemAnswer) error {
	if item.kind == meaningPassItem {
		return q.recordPass(item, answer)
	}
	var objects []json.RawMessage
	if err := json.Unmarshal([]byte(answer.rows), &objects); err != nil {
		return fmt.Errorf("read the rows of a meaning %s item: %w", meaningItemMarker[item.kind], err)
	}
	rows := q.rows[item.arm]
	if rows == nil {
		rows = &meaningArmRows{walks: map[string][]meaningRow{}}
		q.rows[item.arm] = rows
	}
	if item.kind == meaningCandidatesItem {
		rows.answer = answer.rows
		return nil
	}
	read := make([]meaningRow, len(objects))
	for index, object := range objects {
		if err := json.Unmarshal(object, &read[index]); err != nil {
			return fmt.Errorf("read a row of a meaning %s item: %w", meaningItemMarker[item.kind], err)
		}
		read[index].raw, read[index].project = object, item.project
		if read[index].Project != nil {
			read[index].project = *read[index].Project
		}
	}
	switch item.kind {
	case meaningWalkItem:
		if !answer.flag || !answer.held {
			if !item.arm.exactWhenUnwalkable {
				q.causes = append(q.causes, searchCauseGraphHeld)
				return nil
			}
			q.queue(&meaningItem{kind: meaningExactItem, arm: item.arm, project: item.project, copies: item.copies})
			return nil
		}
		rows.walks[item.project] = read
		if item.filtered != nil && q.markFiltered(item, read) {
			q.causes = append(q.causes, searchCauseFilterBudget)
		}
		if item.arm.exactWhenShort && len(read) < q.walkDepth(item.arm) {
			q.queue(&meaningItem{kind: meaningShortItem, arm: item.arm, project: item.project, copies: item.copies, walked: len(read)})
		}
	case meaningShortItem:
		if answer.flag {
			delete(rows.walks, item.project)
			rows.exact = append(rows.exact, read...)
			rows.exactProjects = append(rows.exactProjects, item.project)
		}
	case meaningExactItem:
		rows.exact = append(rows.exact, read...)
		rows.exactProjects = append(rows.exactProjects, item.project)
	case meaningNoneItem:
		rows.none = read
	case meaningCodeItem:
		rows.walks[item.project] = read
	}
	return nil
}

// meaningRowOrder orders rows by distance, then project, then id, as the merge breaks ties.
func meaningRowOrder(a, b meaningRow) int {
	return cmp.Or(cmp.Compare(a.Distance, b.Distance), cmp.Compare(a.project, b.project), cmp.Compare(a.ID, b.ID))
}

// merge, under q's lock once every item of round 1 has ended, queues each arm's candidate
// statement: of each window the arm's items handed up it keeps one row, an exact read's or the read
// of no project's over a walk's, since those carry the full distance; it keeps the walk rows of
// every slice nearest by their walk distance up to the arm's merge depth, and the exact rows up to
// the arm's candidate limit, since no more of them can reach its answer. An arm whose items handed
// up nothing answers no rows and runs no statement.
func (q *meaningQueue) merge() {
	q.merged = true
	for _, arm := range q.arms {
		rows := q.rows[arm]
		if rows == nil {
			continue
		}
		exact := slices.Clone(rows.exact)
		slices.SortFunc(exact, meaningRowOrder)
		exact = meaningRowsOnce(exact, nil)
		none := meaningRowsOnce(rows.none, exact)
		exact = exact[:min(len(exact), searchWindowCandidates)]
		var walk []meaningRow
		for _, walked := range rows.walks {
			walk = append(walk, walked...)
		}
		slices.SortFunc(walk, meaningRowOrder)
		walk = meaningRowsOnce(walk, slices.Concat(rows.exact, rows.none))
		walk = walk[:min(len(walk), q.mergeDepth(arm))]
		if len(walk)+len(exact)+len(none) == 0 {
			continue
		}
		q.queue(&meaningItem{kind: meaningCandidatesItem, arm: arm, own: q.candidateArguments(arm, walk, exact, none)})
	}
}

// meaningRowsOnce is rows with each window kept once, at its first row, and no window of taken.
func meaningRowsOnce(rows, taken []meaningRow) []meaningRow {
	seen := map[string]bool{}
	for _, row := range taken {
		seen[row.ID] = true
	}
	return slices.DeleteFunc(slices.Clone(rows), func(row meaningRow) bool {
		duplicate := seen[row.ID]
		seen[row.ID] = true
		return duplicate
	})
}

// candidateArguments is what arm's candidate statement binds after searchMeaningQueryArguments'
// own (meaningItemArm.statement): at the present the kept walk rows' projects, ids and owners, the
// projects they come from, the kept exact rows' projects, ids, owners and distances, and for an arm
// with a read of the rows of no project those rows as jsonb; at a cut the kept walk rows' objects
// as jsonb, and every other kept row's.
func (q *meaningQueue) candidateArguments(arm *meaningVectorArmKind, walk, exact, none []meaningRow) []any {
	if q.cutItems != nil {
		return []any{meaningRawRows(walk), meaningRawRows(slices.Concat(exact, none))}
	}
	walkProjects, walkIDs, walkOwners := make([]string, len(walk)), make([]string, len(walk)), make([]string, len(walk))
	for index, row := range walk {
		walkProjects[index], walkIDs[index], walkOwners[index] = row.project, row.ID, row.Owner
	}
	projects := slices.Compact(slices.Sorted(slices.Values(walkProjects)))
	exactProjects, exactIDs, exactOwners := make([]string, len(exact)), make([]string, len(exact)), make([]string, len(exact))
	distances := make([]float64, len(exact))
	for index, row := range exact {
		exactProjects[index], exactIDs[index], exactOwners[index], distances[index] = row.project, row.ID, row.Owner, row.Distance
	}
	arguments := []any{walkProjects, walkIDs, walkOwners, append([]string{}, projects...), exactProjects, exactIDs, exactOwners, distances}
	if arm.none != nil {
		arguments = append(arguments, meaningRawRows(none))
	}
	return arguments
}

// meaningRawRows is rows' objects as one jsonb array.
func meaningRawRows(rows []meaningRow) string {
	raw := make([]json.RawMessage, len(rows))
	for index, row := range rows {
		raw[index] = row.raw
	}
	encoded, _ := json.Marshal(raw)
	return string(encoded)
}

// answers is each of arms' candidate statement's answer, '[]' for an arm the queue does not serve
// or whose items handed up nothing, in arms' order.
func (q *meaningQueue) answers(arms []*meaningVectorArmKind) []any {
	q.mu.Lock()
	defer q.mu.Unlock()
	answers := make([]any, len(arms))
	for index, arm := range arms {
		answers[index] = "[]"
		if rows := q.rows[arm]; rows != nil && rows.answer != "" {
			answers[index] = rows.answer
		}
	}
	return answers
}

// reach is how the queue's arms reached the search's projects, as the page's own-window legs read
// it (meaningVectorReached): each arm's walked slices whose rows its merge read, the slices it read
// exactly, and whether it read the rows of no project. The page's gate is true: each walk checked
// its own graph (meaningGraphCheckSQL).
func (q *meaningQueue) reach() meaningVectorReach {
	q.mu.Lock()
	defer q.mu.Unlock()
	reach := meaningVectorReach{walked: map[int][]string{}, exact: map[int][]string{}, noProject: q.noProject && !q.reachFailed}
	for arm, rows := range q.rows {
		for _, project := range slices.Sorted(maps.Keys(rows.walks)) {
			reach.walked[arm.search] = append(reach.walked[arm.search], project)
		}
		reach.exact[arm.search] = slices.Compact(slices.Sorted(slices.Values(rows.exactProjects)))
	}
	return reach
}

// degraded is the causes the queue marked, in the order it marked them: a slice left out cold,
// missing or held, a reach that could not be read, or a filtered slice its budget left short.
func (q *meaningQueue) degraded() []string {
	q.mu.Lock()
	defer q.mu.Unlock()
	return slices.Clone(q.causes)
}

func (q *meaningQueue) recordColdDrops(trace *searchTrace) {
	if trace == nil {
		return
	}
	q.mu.Lock()
	if q.coldDrops.Count == 0 {
		q.mu.Unlock()
		return
	}
	dropped := searchColdDrops{Count: q.coldDrops.Count, Sample: slices.Clone(q.coldDrops.Sample)}
	q.mu.Unlock()
	trace.steps = append(trace.steps, searchStep{Name: searchStepColdDropped, Dropped: &dropped})
}

// recordFilteredPasses appends to the search's record one filtered_pass step for each kind's pass
// that ended: its graph kind, its time P and its outcome. It runs on the search's own goroutine, as
// the trace requires.
func (q *meaningQueue) recordFilteredPasses(trace *searchTrace) {
	if trace == nil {
		return
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	for _, pass := range q.filteredPasses {
		if pass.outcome != 0 {
			trace.steps = append(trace.steps, searchStep{Name: searchStepFilteredPass, US: pass.preparation.Microseconds(),
				Outcome: pass.outcome.String(), Path: pass.graph})
		}
	}
}

// recordPlan keeps, for ExplainSearch, item's statement, its arguments, the settings its batch set
// before it as name = value, the statements a test queued beside them, and its executed plan.
func (q *meaningQueue) recordPlan(item *meaningItem, statement meaningItemStatement, arguments []any, settings, extra []string, plan []byte) {
	var set []string
	for at := 0; at < len(settings); at += 2 {
		set = append(set, settings[at]+" = "+settings[at+1])
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	q.plans = append(q.plans, SearchPlanItem{
		Kind: meaningItemMarker[item.kind], Graph: item.arm.graph.Key, Project: item.project,
		Settings: append(set, extra...), Statement: statement.sql, Arguments: arguments, Plan: plan,
	})
}

// meaningGraphCheckSQL is, for each graph kind, the read a walk's batch makes after its walk of
// whether its one slice's graph is still the one the snapshot names (meaningGraphCurrentSQL), with
// the project at $1: a graph a rebuild swapped in after the walk planned is found there.
var meaningGraphCheckSQL = func() map[string]string {
	checks := map[string]string{}
	for _, kind := range store.MeaningGraphKinds {
		checks[kind.Key] = meaningGraphCurrentSQL("array[$1::text]", kind.Key)
	}
	return checks
}()
