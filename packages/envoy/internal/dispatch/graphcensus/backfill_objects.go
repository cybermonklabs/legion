package graphcensus

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

// askBackfillLoggerKey keys the askBackfillLog a context carries (WithAskBackfillLogger).
//
// kept for one release: decisions-step
type askBackfillLoggerKey struct{}

// askObjectPassKey keys the name of the object pass a context runs, backfillObjectNodes or
// WriteOwedObjectNodes, which each ask line it logs carries as object_pass.
//
// kept for one release: decisions-step
type askObjectPassKey struct{}

// askBackfillLog is the logger the ask batch lines go to and the start of the decisions tick
// they belong to, zero off a tick (WithAskBackfillLogger).
//
// kept for one release: decisions-step
type askBackfillLog struct {
	logger      *slog.Logger
	tickStarted time.Time
}

// WithAskBackfillLogger sends the ask batch read and committed-write evidence to logger.
// A nonzero tickStarted identifies the caller's decisions tick. Batches are logged as they
// finish, not retained across the pass. Nil resolves the default logger at each line.
//
// kept for one release: decisions-step
func WithAskBackfillLogger(ctx context.Context, logger *slog.Logger, tickStarted time.Time) context.Context {
	return context.WithValue(ctx, askBackfillLoggerKey{}, askBackfillLog{logger: logger, tickStarted: tickStarted})
}

// askDecisionsTick reports whether ctx names a decisions tick: a nonzero tickStarted given to
// WithAskBackfillLogger. The object pass logs its ask reads, and runs the statement that reads an
// ask batch's transaction, only on such a tick, so the block-index tick's pass, which runs the
// same loop for good and names no tick, pays for neither.
//
// kept for one release: decisions-step
func askDecisionsTick(ctx context.Context) bool {
	trace, _ := ctx.Value(askBackfillLoggerKey{}).(askBackfillLog)
	return !trace.tickStarted.IsZero()
}

// askBackfillLogger is the logger of ctx's ask lines (WithAskBackfillLogger), with the tick they
// belong to and the object pass that runs them where ctx names either.
//
// kept for one release: decisions-step
func askBackfillLogger(ctx context.Context) *slog.Logger {
	trace, _ := ctx.Value(askBackfillLoggerKey{}).(askBackfillLog)
	logger := trace.logger
	if logger == nil {
		logger = slog.Default()
	}
	if !trace.tickStarted.IsZero() {
		logger = logger.With("tick_started", trace.tickStarted)
	}
	if pass, _ := ctx.Value(askObjectPassKey{}).(string); pass != "" {
		logger = logger.With("object_pass", pass)
	}
	return logger
}

// logAskBatchRead records this read alone, including an empty or failed read, before any write.
// IDs are bounded by backfillBatch; neither rows nor document content survive the batch.
//
// kept for one release: decisions-step
func logAskBatchRead[T any](ctx context.Context, pass string, at time.Time, after string, rows []T, id func(T) string, err error) {
	var ids strings.Builder
	ids.Grow(len(rows) * (len(zeroUUID) + 1))
	for index, row := range rows {
		if index > 0 {
			ids.WriteByte(',')
		}
		ids.WriteString(id(row))
	}
	askBackfillLogger(ctx).InfoContext(ctx, "dispatch: ask backfill read a batch",
		"pass", pass, "read_at", at, "read_done", time.Now(), "after", after,
		"ask_ids", ids.String(), "rows", len(rows), "succeeded", err == nil, "error", err)
}

// askBatchTransaction reads the identity SQL witnesses of this transaction can also record:
// its backend, which costs no statement, and its transaction ID, which costs one. Its writes
// have already assigned the transaction an ID.
//
// kept for one release: decisions-step
func askBatchTransaction(ctx context.Context, tx pgx.Tx) (pid uint32, xid string, err error) {
	if err := tx.QueryRow(ctx, `select pg_current_xact_id()::text`).Scan(&xid); err != nil {
		return 0, "", fmt.Errorf("read the ask batch's transaction identity: %w", err)
	}
	return tx.Conn().PgConn().PID(), xid, nil
}

// logAskBatchWrite is called only after commit. Backend and transaction together join this
// source path to a committed SQL witness, even when independent loops share a pool. An empty
// xid - an object pass batch off a decisions tick, which reads no transaction ID - leaves
// transaction_id out, and the line joins its witness by backend and commit time alone.
//
// kept for one release: decisions-step
func logAskBatchWrite(ctx context.Context, writer string, ids []string, pid uint32, xid string) {
	line := []any{"writer", writer, "ask_ids", strings.Join(ids, ","), "backend_pid", pid}
	if xid != "" {
		line = append(line, "transaction_id", xid)
	}
	askBackfillLogger(ctx).InfoContext(ctx, "dispatch: ask backfill committed a batch",
		append(line, "committed_at", time.Now())...)
}

// ObjectsBackfill is what one run of BackfillObjects did: what its pass did of each kind (Kinds),
// and every row the pass left because the store holds the row's node in another project (Moved,
// nil where there is none), as ObjectPass answers them.
//
// kept for one release: decisions-step
type ObjectsBackfill struct {
	Kinds []KindBackfill
	Moved error
}

// BackfillObjects is the boot step's first phase (docs' decision step): the object nodes of every
// issue, document, ask and message written before their writers wrote one (backfillObjectNodes), in
// committed batches of backfillBatch. A row the pass leaves because the store holds its node in
// another project (graphstore.ErrProjectMoved) is one no run cures, so the run answers every such
// row in Moved and no error. Any other error stops it where it stands, and every batch committed
// before it stays.
//
// kept for one release: decisions-step
func BackfillObjects(ctx context.Context, database *store.Store) (ObjectsBackfill, error) {
	kinds, err := backfillObjectNodes(ctx, database)
	if onlyProjectMoved(err) {
		return ObjectsBackfill{Kinds: kinds, Moved: err}, nil
	}
	return ObjectsBackfill{Kinds: kinds}, err
}

// ObjectsOwed reports whether BackfillObjects has anything to do: a row of an object kind that
// names no node and that its pass can write (writableRowLeft). A row the pass leaves - one whose
// node the store holds in another project, or one naming a party the store refuses (writableRows) -
// is owed nothing, since no run cures it: owed, it would have the decisions step run the backfill
// again at every boot and on every tick, and the project census names it until a person reads it.
// Each read stops at its first batch that holds an owed row, so a store that owes one costs
// little, but a store that owes nothing is read to the end: an anti-join of issues, artifacts, asks
// and messages to graph_nodes. The decisions step reads it only where another build can have
// written such a row (docs' decision step, probe).
//
// kept for one release: decisions-step
func ObjectsOwed(ctx context.Context, database *store.Store) (bool, error) {
	for _, kind := range objectKinds {
		if owed, err := writableRowLeft(ctx, database, kind, kind.start); err != nil || owed {
			return owed, err
		}
	}
	return false, nil
}
