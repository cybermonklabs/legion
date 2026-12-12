// Package storesmove moves the priority store and the workflow store into the graph store
// (dispatch://INFRA-1098's R32, the spec's Design part "How the two stores move"). A priority was a
// node of priority_nodes with its facts in priority_tuples, and a run of a step and the plan it ran
// from were nodes of workflow_nodes with their facts in workflow_tuples. This build's
// prioritystore and workflowstore write and read graph_nodes and graph_tuples alone, so the boot
// moves every row of the four tables there, after the migrations and before the process listens
// (Move, which cmd/dispatch's main runs), so /livez and /healthz answer only once it ends.
//
// The boot copies rows in bounded batches, not in a migration's single transaction. Migration
// 20261212100000_stores_moved creates its empty record, stores_moved_seqs, and the supertag nodes
// priority, step and plan, with their declared attributes.
//
// It runs in five steps, each on the move's own connection (store.Connect), which carries the
// writer mark every connection of this build carries (store.StoresMovedWriterSetting):
//
//   - One runner. It takes the session advisory lock stores-moved and holds it until the move
//     ends, so a second process that boots meanwhile waits for it, and then finds the four names
//     as views and moves nothing.
//   - The copy (copy.go). Batches of at most DefaultBatch tuples, each one transaction, in each
//     table's own seq order: each batch writes its tuples through graphstore under new seqs, the
//     node rows they name as projections alone, and the record of their old seqs. Each batch's
//     transaction begins on that connection (store.BeginOn) and is a graph transaction of the
//     move's own writer (moverWriter), which its write opens with every node it writes and every
//     from-end it appends from, and its commit seals. A batch that waits on a lock longer than
//     half a second, a head another transaction holds among them, rolls back whole and runs again,
//     and after BatchAttempts attempts the boot fails naming the head and the backend that holds it.
//   - The swap (swap.go). One transaction under the old tables' locks copies what the record lacks,
//     runs the census before the drop (census.go), and, where it reads no difference, drops the
//     record and the four tables, and creates four views of the same names and columns and the two
//     triggers that complete what the release before writes through them
//     (graphstore.StoresMovedTriggers). Its catch-up is one graph transaction for the whole attempt,
//     which opens, once the locks are held, with every node and from-end the catch-up writes,
//     read under them, and which its commit seals. An attempt that waits on a lock longer than half
//     a second gives up and the boot tries it again, for up to SwapWindow.
//   - The census before the drop: both directions, counted and digested, for each store apart, under
//     the swap's locks. On a difference the swap rolls back before any drop, and Move answers a
//     *DifferenceError naming the store and the first row that differs.
//   - The analyze. After the swap commits, this runner's connection runs `analyze graph_tuples`,
//     which fills the extended statistics graph_tuples_kinds
//     (20261212100002_graph_tuples_kinds_statistics) that the planner estimates the `advances`
//     tuples by. They hold nothing until an analyze, and leaving it to autovacuum would leave this
//     build's and the release before's `advances` reads on a 1-row estimate after the move. A
//     failure ends the boot with an error.
package storesmove

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/prioritystore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// oldStore is one of the two stores the move takes into the graph store: the name its record
// (stores_moved_seqs.store) keeps a tuple's old seq under, its two tables, and the kinds of the
// nodes its node table holds.
type oldStore struct {
	name          string
	nodes, tuples string
	kinds         []string
}

var (
	priorityStore = oldStore{name: "priority", nodes: "priority_nodes", tuples: "priority_tuples",
		kinds: []string{prioritystore.KindPriority}}
	workflowStore = oldStore{name: "workflow", nodes: "workflow_nodes", tuples: "workflow_tuples",
		kinds: []string{workflowstore.KindStep, workflowstore.KindPlan}}
	// oldStores is both, in the order the move copies them.
	oldStores = []oldStore{priorityStore, workflowStore}
)

// lockName is the session advisory lock one runner of the move holds,
// pg_advisory_lock(hashtext(lockName)), for the whole move.
const lockName = "stores-moved"

// applicationName is how the move's connection appears in pg_stat_activity.
const applicationName = "envoy-dispatch stores move"

// moverWriter is the writer of every graph transaction the move writes (store.ServiceGraphWriter):
// the service of the move itself, which its graph_transactions rows name, while each moved tuple
// keeps the who it was written with.
var moverWriter = store.ServiceGraphWriter("stores-moved")

// DefaultBatch is how many tuples one batch of the copy moves: the batch of
// graphcensus.backfillBatch, so a batch holds its row locks about as long as one request does.
const DefaultBatch = 200

// The bounds of the swap and of each batch of the copy. Each attempt of either waits at most
// swapLockTimeout for each lock, below the default deadlock_timeout of one second, so an attempt
// gives up before a deadlock check fails the other transaction; it then pauses SwapPause, holding
// nothing, as the migration runner pauses between its attempts, and tries again. The swap does so
// for up to SwapWindow, SwapAttempts attempts in all. The previous release continues serving during
// the roll; a request or an administrative session may hold a lock the swap or a batch needs. A
// timed-out attempt rolls back before the pause.
//
// The boot gives the move no deadline of its own (cmd/dispatch's openDatabase calls Move on the
// boot's context), so SwapWindow is the move's one budget, and BatchAttempts keeps the attempts of
// one batch inside it: a batch whose every attempt gives up waits swapLockTimeout and pauses
// SwapPause between two, BatchAttempts × (swapLockTimeout + SwapPause) at most, which is
// SwapAttempts × (500 ms + 2 s) = 120 × 2.5 s = 300 s = SwapWindow.
const (
	swapLockTimeout = 500 * time.Millisecond
	SwapPause       = pgmigrate.LockTimeoutRetryPause
	SwapWindow      = 5 * time.Minute
	SwapAttempts    = int(SwapWindow / (swapLockTimeout + SwapPause))
	BatchAttempts   = SwapAttempts
)

// Options are the move's test settings, each zero in a deployment (cmd/dispatch's
// DISPATCH_TEST_STORES_MOVE_* settings, read only under DISPATCH_TEST_HOOKS=1).
type Options struct {
	// Batch is how many tuples one batch copies; 0 is DefaultBatch.
	Batch int
	// StopAfter ends the move with ErrStopped right after the commit of that many batches; 0 runs
	// the move to its end.
	StopAfter int
	// SwapAttempts is how many attempts the swap makes; 0 is SwapAttempts.
	SwapAttempts int
	// HoldFile, where set, is a file the move waits for once it holds stores-moved: it moves
	// nothing until the file exists, so a test can read a second process wait on the lock.
	HoldFile string
}

// ErrStopped is the move a test setting stopped after its batches (Options.StopAfter): the
// batches it copied stand, with their record, and a later boot resumes from that record.
var ErrStopped = errors.New("the stores' move stopped after the batches its test setting allows")

// Result is what one boot's move did.
type Result struct {
	// Moved is false where the four names were views already, or gone, and the boot moved
	// nothing.
	Moved bool
	// Copied and Batches count the tuples the copy moved and its batches, and SwapCopied the
	// tuples the swap moved under its locks.
	Copied, Batches, SwapCopied int
	// BatchGiveUps counts the attempts of the copy's batches that gave up waiting for a lock and
	// ran again.
	BatchGiveUps int
	// SwapAttempts counts the swap's attempts, the one that swapped included.
	SwapAttempts int
	// Census is the census before the drop the swap took, nil where nothing moved.
	Census *Census
}

// Move moves the priority store and the workflow store into the graph store, or nothing where the
// database's four names are views already or gone, on a connection of its own to the database
// databaseURL names. It answers ErrStopped where Options.StopAfter stopped it, and a
// *DifferenceError where the census before the drop read a difference, with the four tables and
// the record standing as they were; every error it answers ends the boot. Where this runner's swap
// committed, it ends with `analyze graph_tuples`, so the extended statistics graph_tuples_kinds
// hold what the planner estimates the `advances` tuples by before the process listens.
func Move(ctx context.Context, databaseURL string, options Options) (*Result, error) {
	conn, err := store.Connect(ctx, databaseURL, applicationName)
	if err != nil {
		return nil, fmt.Errorf("the stores' move: %w", err)
	}
	// The session's end releases stores-moved, on every path.
	defer closeBounded(ctx, conn)
	if err := takeLock(ctx, conn); err != nil {
		return nil, err
	}
	if options.HoldFile != "" {
		if err := waitForFile(ctx, options.HoldFile); err != nil {
			return nil, err
		}
	}
	relkind, err := priorityNodesKind(ctx, conn)
	if err != nil {
		return nil, err
	}
	if relkind != tableKind {
		slog.Info("dispatch: the priority store and the workflow store are in the graph store already; the boot moves nothing",
			"priority_nodes", relkindWords(relkind))
		return &Result{}, nil
	}
	mover := newMover(options)
	started := time.Now()
	slog.Info("dispatch: the move of the priority store and the workflow store into the graph store begins", "batch", mover.batch)
	result := &Result{Moved: true}
	result.Copied, result.Batches, result.BatchGiveUps, err = mover.copy(ctx, conn)
	if err != nil {
		return nil, err
	}
	if err := mover.swapWithRetries(ctx, conn, result); err != nil {
		return nil, err
	}
	if result.Census == nil {
		// Another runner's swap stood by the time this one held the old tables, which
		// stores-moved rules out but for a runner that took no such lock.
		slog.Info("dispatch: the priority store and the workflow store were moved by another runner during this move")
		return result, nil
	}
	for _, line := range result.Census.Lines() {
		slog.Info("dispatch: the census before the drop: " + line)
	}
	// The extended statistics object graph_tuples_kinds (20261212100002_graph_tuples_kinds_statistics)
	// holds nothing until an analyze runs over graph_tuples, and leaving it to autovacuum leaves
	// this build's and the release before's `advances` reads on a 1-row estimate after the move.
	analyzeStarted := time.Now()
	if _, err := conn.Exec(ctx, `analyze graph_tuples`); err != nil {
		return nil, fmt.Errorf("the stores' move: analyze graph_tuples: %w", err)
	}
	slog.Info("dispatch: the stores' move analyzed graph_tuples", "took", time.Since(analyzeStarted).String())
	slog.Info("dispatch: the move of the priority store and the workflow store into the graph store ended",
		"copied", result.Copied, "batches", result.Batches, "batch_give_ups", result.BatchGiveUps, "swap_copied", result.SwapCopied,
		"swap_attempts", result.SwapAttempts, "took", time.Since(started).String())
	return result, nil
}

// takeLock takes stores-moved on conn, session-level, waiting for it with no bound where another
// process holds it: that process is moving the stores, and once it ends this one finds them moved.
// It says so in the log before it waits, since a silent unbounded wait tells an operator nothing.
// The wait is pg_advisory_lock's own, so pg_locks shows it.
func takeLock(ctx context.Context, conn *pgx.Conn) error {
	var granted bool
	if err := conn.QueryRow(ctx, `select pg_try_advisory_lock(hashtext($1))`, lockName).Scan(&granted); err != nil {
		return fmt.Errorf("the stores' move: take the advisory lock %s: %w", lockName, err)
	}
	if granted {
		return nil
	}
	slog.Info("dispatch: another process holds the advisory lock " + lockName + "; the boot waits for it")
	started := time.Now()
	if _, err := conn.Exec(ctx, `select pg_advisory_lock(hashtext($1))`, lockName); err != nil {
		return fmt.Errorf("the stores' move: wait for the advisory lock %s: %w", lockName, err)
	}
	slog.Info("dispatch: the advisory lock "+lockName+" was granted after a wait", "waited", time.Since(started).String())
	return nil
}

// waitForFile waits until a file stands at path, for a test that holds the move (Options.HoldFile).
func waitForFile(ctx context.Context, path string) error {
	slog.Info("dispatch: the stores' move holds "+lockName+" until its hold file exists", "path", path)
	for {
		if _, err := os.Stat(path); err == nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// The relkinds priorityNodesKind answers: a table, which the move moves, a view, which a move
// made, and none, where no relation of the name stands, as after the drop step of the release
// after.
const (
	tableKind = "r"
	viewKind  = "v"
	noneKind  = ""
)

// priorityNodesKind reads the pg_class kind of the relation the name priority_nodes resolves to,
// or noneKind where none does. The move reads it under stores-moved before it copies, and the swap
// reads it again under its locks.
func priorityNodesKind(ctx context.Context, q queryer) (string, error) {
	var relkind string
	err := q.QueryRow(ctx, `select c.relkind::text from pg_class c where c.oid = to_regclass('priority_nodes')`).Scan(&relkind)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return noneKind, nil
	case err != nil:
		return "", fmt.Errorf("the stores' move: read what priority_nodes is: %w", err)
	}
	return relkind, nil
}

// relkindWords says what a relkind of priorityNodesKind is, for the log.
func relkindWords(relkind string) string {
	switch relkind {
	case viewKind:
		return "a view"
	case noneKind:
		return "gone"
	}
	return "relkind " + relkind
}

// closeBounded closes conn on a context its caller's cancellation does not end, bounded as the
// migration runner bounds its own closes.
func closeBounded(ctx context.Context, conn *pgx.Conn) {
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), pgmigrate.LockTimeout)
	defer cancel()
	_ = conn.Close(cleanup)
}
