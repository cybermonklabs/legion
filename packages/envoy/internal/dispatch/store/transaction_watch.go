package store

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"io"
	"log/slog"
	"maps"
	"net"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/multitracer"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgproto3"

	"github.com/sjawhar/envoy/internal/dispatch/longtx"
)

// transactionWatch finds the transactions of a server store's connections that may pass
// longtx.After and has the observer (transactionObserver) settle each from Postgres's own view.
//
// It follows each connection's protocol after decryption: BuildFrontend wraps the frontend's
// reader and writer, never the connection, so pgconn keeps its *tls.Conn and SCRAM channel
// binding. A candidate opens when the client writes a message that can start a transaction while
// none is open, and it closes when the server's ReadyForQuery says no transaction is open and no
// Sync or Query is still unanswered. The client's span is never a record: it bounds a
// transaction's length from above (the transaction starts after the client's write and ends
// before the client reads the answer), so a candidate that closes within longtx.After is known
// short and writes nothing. A candidate still open just before After asks the observer, which
// names each transaction by its backend session and virtual transaction id and writes a record
// only where Postgres's view proves one open past After. A read that finds the backend idle
// bounds a transaction it tracked by the backend's state_change (endTracked). Evidence that
// settles neither side writes a coverage record (longtx.CoverageMessage).
//
// One state, one reusable timer and a fixed array of program counters belong to each connection,
// in its CustomData, so a short statement allocates nothing: the opening stack is symbolized only
// when a record is written. A call on a context withoutTransactionWatch has marked opens an exempt
// candidate, which the observer never reads: the migration runner's, and the search index build's
// call that sends its concurrent statements; so does the HNSW freeze's VACUUM (hnswFreezeVacuum).
// The shared pool's configuration holds the tracer, so each configuration copied from it, the
// separate pools', the observer's, the process registry's and the HNSW freeze's among them, keeps
// it.
//
// While the span threshold is set (WithTransactionSpansAfter), every candidate, an exempt one and
// the observer's own among them, also writes span records (transaction_spans.go): its span's open
// record once a timer of its own finds the span at the threshold, and its end record when the span
// ends, with the round trips its connection made meanwhile on the wire (wireConn). Each connection
// then reads its backend's start as it connects (identify), a candidate like any other.
type transactionWatch struct {
	// log is where records go; nil is slog.Default at each write, so a later SetDefault takes
	// effect. A test passes a logger of its own.
	log *slog.Logger
	// frontend, afterConnect and dial are the configuration's own frontend builder, pgconn
	// AfterConnect and dialer, which the watch's wrap. A connection's configuration holds the
	// watch's wrappers of them, bound to that connection's state, so a connection dialed from a
	// copy of it (pgx.Conn.Config, as the migration runner's lock watch dials) is wrapped from these
	// instead.
	frontend     pgconn.BuildFrontendFunc
	afterConnect pgconn.AfterConnectFunc
	dial         pgconn.DialFunc
	observer     *transactionObserver
	// process is this watch's random id, on every record it writes.
	process string
	// unresolved counts the candidates open and not exempt, which the stop record names.
	unresolved atomic.Int64
	// incomplete is each candidate whose latest observation failed or left it unsettled
	// (setIncomplete), by its name on the lifecycle records.
	incomplete candidateNames
	// evidenceAfter is the evidence threshold (WithTransactionEvidenceAfter): the age at which a
	// transaction gets its evidence record (evidenceRead), zero for none and no evidence look.
	evidenceAfter time.Duration
	// spansAfter is the span threshold (WithTransactionSpansAfter): the length at which a
	// candidate's span writes its records, zero for none. spanRoundTrips is the span round-trip
	// threshold (WithTransactionSpansRoundTripsAfter): the round trips at which a span that ended
	// under spansAfter writes its end record alone, zero for none. spans is each span that wrote its
	// open record and no end record, by its id, and spanSeq numbers the spans that write records.
	spansAfter     time.Duration
	spanRoundTrips int64
	spans          candidateNames
	spanSeq        atomic.Uint64
}

// newTransactionWatch is a watch writing to log (nil: slog.Default at each write) whose observer
// writes lifecycle records each coverage, none where coverage is zero.
func newTransactionWatch(log *slog.Logger, coverage time.Duration) *transactionWatch {
	var id [8]byte
	_, _ = rand.Read(id[:])
	watch := &transactionWatch{log: log, process: hex.EncodeToString(id[:])}
	watch.observer = newTransactionObserver(watch, coverage)
	return watch
}

// candidateNames is a set of candidates, each by a name: the incomplete ones
// (transactionWatch.incomplete), or the spans open (transactionWatch.spans). A candidate's mu is
// taken before mu here, never after.
type candidateNames struct {
	mu    sync.Mutex
	names map[*watchedConn]string
}

// Load is how many candidates the set holds.
func (s *candidateNames) Load() int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return int64(len(s.names))
}

func (s *candidateNames) name(c *watchedConn, name string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.names == nil {
		s.names = map[*watchedConn]string{}
	}
	s.names[c] = name
}

func (s *candidateNames) drop(c *watchedConn) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.names, c)
}

// named is how many candidates the set holds, and their names in order, "; " between two.
func (s *candidateNames) named() (int64, string) {
	s.mu.Lock()
	names := slices.Sorted(maps.Values(s.names))
	s.mu.Unlock()
	return int64(len(names)), strings.Join(names, "; ")
}

// install puts the watch on config's tracer, beside what config already traces. While the span
// threshold is set it also wraps config's OnPgError, so an error answer after which pgconn closes
// the connection, a FATAL one, ends the candidate's span as it is read (watchedConn.failed),
// whatever sent the statement it answers: pgx's own statements among them, such as pgxpool's ping
// of a connection it hands out, which no traced call's end reports.
func (w *transactionWatch) install(config *pgx.ConnConfig) {
	w.frontend, w.afterConnect, w.dial = config.BuildFrontend, config.AfterConnect, config.DialFunc
	if config.Tracer == nil {
		config.Tracer = w
	} else {
		config.Tracer = multitracer.New(config.Tracer, w)
	}
	if w.spansAfter > 0 {
		onPgError := config.OnPgError
		config.OnPgError = func(pg *pgconn.PgConn, pgErr *pgconn.PgError) bool {
			if onPgError == nil || onPgError(pg, pgErr) {
				return true
			}
			if state, _ := pg.CustomData()[transactionWatchKey].(*watchedConn); state != nil {
				state.failed(pgErr)
			}
			return false
		}
	}
}

type connectingWatchKey struct{}

// TraceConnectStart wraps the frontend of the configuration pgx owns for this connection
// (pgx.connect takes ownership of it before calling here), allocating the connection's state once.
// On the observer's own connection, and on every connection while the span threshold is set, it
// also chains identify after the configuration's pgconn AfterConnect, so the connection reads its
// backend's start before the pool hands it out. While the span threshold is set it also wraps the
// connection's dialer, so the connection counts its round trips on the wire (wireConn).
func (w *transactionWatch) TraceConnectStart(ctx context.Context, data pgx.TraceConnectStartData) context.Context {
	// pgx writes a batch of QueryExecModeExec past the frontend (pgconn.ExecBatch), so the watch
	// never sees every message of a connection that defaults to it.
	state := &watchedConn{watch: w, own: data.ConnConfig.RuntimeParams["application_name"] == observerApplicationName,
		whole: data.ConnConfig.DefaultQueryExecMode != pgx.QueryExecModeExec}
	data.ConnConfig.BuildFrontend = func(r io.Reader, out io.Writer) *pgproto3.Frontend {
		return w.frontend(&protocolReader{Reader: r, conn: state}, &protocolWriter{Writer: out, conn: state, headerFilled: 1})
	}
	if state.own || w.spansAfter > 0 {
		next := w.afterConnect
		data.ConnConfig.AfterConnect = func(ctx context.Context, pg *pgconn.PgConn) error {
			if next != nil {
				if err := next(ctx, pg); err != nil {
					return err
				}
			}
			return state.identify(ctx, pg)
		}
	}
	if w.spansAfter > 0 {
		// The dialed connection is wrapped under its TLS, so pgconn keeps its *tls.Conn and SCRAM
		// channel binding. A dial once the connection is connected is a cancel request's own
		// connection, whose round trips are not this connection's.
		dial := w.dial
		data.ConnConfig.DialFunc = func(ctx context.Context, network, addr string) (net.Conn, error) {
			conn, err := dial(ctx, network, addr)
			if err != nil || state.connected.Load() {
				return conn, err
			}
			return &wireConn{Conn: conn, trips: &state.trips}, nil
		}
	}
	return context.WithValue(ctx, connectingWatchKey{}, state)
}

// TraceConnectEnd records the connected backend's pid and starts watching its protocol, where
// identify has not already, as it does while the span threshold is set. Writes and reads before
// that (the startup, authentication and the connection's own validation) open no candidate.
func (w *transactionWatch) TraceConnectEnd(ctx context.Context, data pgx.TraceConnectEndData) {
	if data.Err != nil || data.Conn == nil {
		return
	}
	state := ctx.Value(connectingWatchKey{}).(*watchedConn)
	pg := data.Conn.PgConn()
	if !state.connected.Load() {
		state.connect(pg)
	}
	pg.CustomData()[transactionWatchKey] = state
}

type unwatchedKey struct{}

// withoutTransactionWatch marks ctx so that a candidate a call on it, or on a context derived from
// it, opens is exempt: no read of the observer and no record of the transaction log, only its span
// records while the span threshold is set, each marked exempt. It marks the work the transaction
// log leaves out, which may run past longtx.After and bounds its own lock waits rather than its
// whole run.
//   - The migration runner's (Store.migrateSet), its lock watch's included: each migration bounds
//     its own statements and lock waits.
//   - A concurrent index build, outside the transactions the log covers as autovacuum and the
//     migration runner are: the search index build's and the meaning-vector index build's call
//     that sends its CREATE INDEX CONCURRENTLY and the DROP INDEX CONCURRENTLY of its leftover
//     (buildOutlivingContext), its lock watch's readings included, issue-search-widen's build
//     of issues.search_whole's GIN (indexSearchWhole) and document-search-rebuild's builds of
//     document_search_rebuild's indexes (indexDocumentSearchRebuild). It bounds each lock wait by
//     pgmigrate.IndexBuildLockTimeout and runs for minutes at production's volume.
//
// traced reads the mark at each call, so a later call on an unmarked context, on the same
// connection, is watched again, as the rest of each index build is. It exempts one call more,
// with no mark: the HNSW freeze's VACUUM (hnswFreezeVacuum).
func withoutTransactionWatch(ctx context.Context) context.Context {
	return context.WithValue(ctx, unwatchedKey{}, true)
}

// HNSWFreezeApplicationName is the application_name of the HNSW freeze's connection
// (internal/dispatch/hnswfreeze), which the freeze takes from here, and HNSWFreezeVacuum the start
// of the statement it sends for each heap, before the heap's quoted name, which the freeze spells
// itself: a freeze changed to send another statement is watched (hnswFreezeVacuum).
const (
	HNSWFreezeApplicationName = "dispatch-hnsw-freeze"
	HNSWFreezeVacuum          = "VACUUM (FREEZE, INDEX_CLEANUP OFF, VERBOSE) "
)

// hnswFreezeStatement is HNSWFreezeVacuum of one heap, named schema and table, each quoted as
// pgx.Identifier.Sanitize quotes it, and nothing after it.
var hnswFreezeStatement = regexp.MustCompile(`^` + regexp.QuoteMeta(HNSWFreezeVacuum) + `"(?:[^"\x00]|"")+"\."(?:[^"\x00]|"")+"$`)

// hnswFreezeVacuum is whether a call of sql on a connection named application is the HNSW freeze's
// VACUUM, which the transaction log leaves out as it leaves out autovacuum, a non-goal of the 5 s
// rule: a heap-only freeze of one heap, outside any transaction block, that takes SHARE UPDATE
// EXCLUSIVE, which no read or write waits on. It is that only for a backend that names itself the
// freeze's and that statement alone: any other statement of the freeze's connection, and that
// statement on any other connection, stays watched.
func hnswFreezeVacuum(application, sql string) bool {
	return application == HNSWFreezeApplicationName && hnswFreezeStatement.MatchString(sql)
}

// The display tree retention's DROP of a detached partition table and its DETACH ... CONCURRENTLY or
// FINALIZE of a partition, as dropDetachedTextTreeTableOnce and detachTextTreePartitionOn spell
// them, each with nothing after it.
var (
	textTreeDropStatement   = regexp.MustCompile(`^drop table "public"\."text_trees_(?:legacy|v[0-9]+)"$`)
	textTreeDetachStatement = regexp.MustCompile(`^alter table public\.text_trees detach partition "public"\."text_trees_(?:legacy|v[0-9]+)" (?:concurrently|finalize)$`)
)

type detachedDropKey struct{}

// withDetachedTextTreeDrop marks ctx for the retention's DROP of a table that pg_inherits showed
// detached while the retention held TextTreePartitionLockKey, which every attach of a partition
// takes, so the table is still detached when the DROP runs (dropDetachedTextTreeTable).
func withDetachedTextTreeDrop(ctx context.Context) context.Context {
	return context.WithValue(ctx, detachedDropKey{}, true)
}

// textTreeRetentionMaintenance is whether a call of sql on ctx, on a connection named application,
// is the display tree retention's maintenance, which the transaction log leaves out as it leaves
// out a concurrent index build, and which the retention logs itself with its length: its DROP of a
// detached partition table, alone in its implicit transaction under a lock_timeout of 1 ms, whose
// commit unlinks the table's files, on a context the retention marked once pg_inherits showed the
// table detached (withDetachedTextTreeDrop); or its DETACH ... CONCURRENTLY or FINALIZE, each lock
// wait of which ends at withDetachTimeouts' lock timeout. Each is that only on a backend named
// TextTreeRetentionApplicationName and only as that statement alone: a transaction any other
// statement of that connection opens, a DROP of any other table, and the same statement on another
// connection stay watched. The DROP takes no lock beyond the table's own while text_trees has no
// foreign key (TestTextTreesHoldNoForeignKey).
func textTreeRetentionMaintenance(ctx context.Context, application, sql string) bool {
	if application != TextTreeRetentionApplicationName {
		return false
	}
	return textTreeDetachStatement.MatchString(sql) || (ctx.Value(detachedDropKey{}) != nil && textTreeDropStatement.MatchString(sql))
}

const transactionWatchKey = "dispatch.store.transactionWatch"

// traced records, before a traced call of sql writes anything, whether the call is exempt, as its
// context carries withoutTransactionWatch's mark or it is the HNSW freeze's VACUUM or the display
// tree retention's maintenance (textTreeRetentionMaintenance), the
// connection's application_name, which a candidate the call opens takes, and when the call began:
// work it starts before its first write, such as a copy's rows, belongs to the candidate too. A
// batch or a copy passes no sql.
func (w *transactionWatch) traced(ctx context.Context, conn *pgx.Conn, sql string) {
	pg := conn.PgConn()
	state, _ := pg.CustomData()[transactionWatchKey].(*watchedConn)
	if state == nil {
		return
	}
	state.application = pg.ParameterStatus("application_name")
	state.exempt.Store(ctx.Value(unwatchedKey{}) != nil || hnswFreezeVacuum(state.application, sql) ||
		textTreeRetentionMaintenance(ctx, state.application, sql))
	state.calledAt = time.Now()
}

// untraced is a traced call's end, on ctx with err. The call's exemption ends here, and not with a
// candidate: a call with arguments that pgx prepares first opens two, its prepare's and its
// statement's, and both are the call's. A call that leaves its connection closed ends the
// candidate's span there (lost), and retires the observer's own connection (watchedConn.retire):
// pgx sends nothing on it again, and a FATAL answer closes it with no Terminate for terminating to
// see.
func (w *transactionWatch) untraced(ctx context.Context, conn *pgx.Conn, err error) {
	state, _ := conn.PgConn().CustomData()[transactionWatchKey].(*watchedConn)
	if state == nil {
		return
	}
	state.calledAt = time.Time{}
	state.exempt.Store(false)
	if (state.own || w.spansAfter > 0) && conn.IsClosed() {
		state.lost(ctx, err)
		if state.own {
			state.retire()
		}
	}
}

func (w *transactionWatch) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	w.traced(ctx, conn, data.SQL)
	return ctx
}

func (w *transactionWatch) TraceQueryEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryEndData) {
	w.untraced(ctx, conn, data.Err)
}

func (w *transactionWatch) TraceBatchStart(ctx context.Context, conn *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
	w.traced(ctx, conn, "")
	return ctx
}

func (w *transactionWatch) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (w *transactionWatch) TraceBatchEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchEndData) {
	w.untraced(ctx, conn, data.Err)
}

func (w *transactionWatch) TraceCopyFromStart(ctx context.Context, conn *pgx.Conn, _ pgx.TraceCopyFromStartData) context.Context {
	w.traced(ctx, conn, "")
	return ctx
}

func (w *transactionWatch) TraceCopyFromEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceCopyFromEndData) {
	w.untraced(ctx, conn, data.Err)
}

func (w *transactionWatch) logger() *slog.Logger {
	if w.log != nil {
		return w.log
	}
	return slog.Default()
}

// The timing of a candidate's observations.
const (
	// firstLook is how long after a candidate opens the observer first reads its backend: early
	// enough that a read finding the transaction gone proves it ended within longtx.After.
	firstLook = longtx.After - 500*time.Millisecond
	// beforeLook is how long after a transaction's earliest start (tracked.startLo) the observer
	// reads it once more while it is not proven long and that moment is still ahead: a read that
	// finds it gone then still proves it short, which no read past longtx.After can. It is a
	// deadline, never evidence: a read answered late is judged by its own times.
	beforeLook = longtx.After - 50*time.Millisecond
	// unconfirmedLook is the longest between two reads of a transaction not yet proven long, and
	// confirmedLook of one proven long, so an end the client cannot see is bounded closely: a
	// server sends no answer of a message or a pipeline before its last, so the client sees no end
	// inside one.
	unconfirmedLook = time.Second
	confirmedLook   = 500 * time.Millisecond
	// thresholdMargin is how far past the moment a transaction's proven age would reach
	// longtx.After the read that may first prove it long is due, and markMargin the same for each
	// later mark, so the read's own time is past the mark.
	thresholdMargin = time.Millisecond
	markMargin      = 20 * time.Millisecond
	// retryLook is how soon a failed read is tried again, and unsettledLook how soon a read that
	// found a backend's transaction changing.
	retryLook     = 250 * time.Millisecond
	unsettledLook = 50 * time.Millisecond
	// closeLook is how soon a closed connection's backend is read again while it is still
	// there, for its first closeLooks reads.
	closeLook  = 20 * time.Millisecond
	closeLooks = 25
	// unsettledReads is how many reads in a row that find a backend's transaction changing write
	// a coverage record.
	unsettledReads = 3
	// syncRoom is how many groups of messages no ReadyForQuery has answered yet a connection keeps
	// the start of (watchedConn.syncs).
	syncRoom = 8
)

// evidenceBefore is how long before the evidence threshold (transactionWatch.evidenceAfter) a
// transaction's evidence look before it is due, as beforeLook is before longtx.After.
const evidenceBefore = longtx.After - beforeLook

// The command tags whose CommandComplete the reader tells apart.
const (
	tagCommit   = 1
	tagRollback = 2
)

// pathDepth is how many frames a candidate keeps of the stack that opened it, and pathFrames how
// many of those outside the plumbing a record names.
const (
	pathFrames = 4
	pathDepth  = 32
)

// watchedConn is one connection's state. The writer and the reader run on the connection's
// caller (pgconn serializes them), the timer and the observer on goroutines of their own: what
// those share is under mu, and the protocol counts the writer and reader keep are atomic.
type watchedConn struct {
	watch *transactionWatch
	pid   uint32
	// own is whether this is the observer's own connection, whose open read it never asks itself
	// to observe: only once pgx has closed the connection (retire) does a read on a replacement
	// connection settle it.
	own       bool
	connected atomic.Bool
	// pending counts the Sync, Query and FunctionCall messages written that no ReadyForQuery has
	// answered yet.
	pending atomic.Int32
	// trips counts the connection's round trips on the wire while the span threshold is set
	// (wireConn): each first read after a write. A span's round trips are its end's count less its
	// start's (candidate.tripsAt).
	trips atomic.Int64
	// active is whether a candidate is open, so the writer opens one without the lock.
	active atomic.Bool
	// multi is whether a Query of more than one statement is unanswered: its transactions after
	// the first carry the xact_start of the message, which then bounds their start from below only.
	multi atomic.Bool
	// exempt is whether the traced call in progress is exempt (traced), until the call ends
	// (untraced): every candidate the call opens takes it, and none opened after it does.
	exempt atomic.Bool
	// errored, lastTag and lastReady are what the reader saw since the last boundary: an
	// ErrorResponse, the last COMMIT or ROLLBACK, and the last ReadyForQuery's status. quiet is
	// whether nothing but a ReadyForQuery has come since a COMMIT's answer, so no statement ran
	// after it.
	errored   atomic.Bool
	lastTag   atomic.Uint32
	lastReady atomic.Uint32
	quiet     atomic.Bool
	// tags counts the COMMIT and ROLLBACK answers since the last ReadyForQuery.
	tags atomic.Int32
	// application is the connection's application_name, and calledAt the start of the traced
	// call in progress (zero between calls): both are written and read on the caller alone.
	application string
	calledAt    time.Time

	mu    sync.Mutex
	cand  candidate
	timer *time.Timer
	// queued is whether a read is queued for the candidate queuedFor.
	queued    bool
	queuedFor uint64
	// evidenceTimer, evidenceQueued and evidenceQueuedFor are timer, queued and queuedFor for the
	// evidence looks (fireEvidence), used only where the evidence threshold is set.
	evidenceTimer     *time.Timer
	evidenceQueued    bool
	evidenceQueuedFor uint64
	// spanTimer is the span threshold's timer (fireSpan), used only where it is set.
	spanTimer *time.Timer
	// backendStart is the backend's start: read as the connection connects (identify) on the
	// observer's own connection and, while the span threshold is set, on every connection; on any
	// other from the first read that finds the backend.
	backendStart time.Time
	seq          uint64
	// evidenceBackend is the backend's start as the first evidence look found it where none of the
	// candidate's own reads had found it yet: no evidence look sets backendStart, which those reads
	// are judged by.
	evidenceBackend time.Time
	// retired is whether pgx has closed this, the observer's own, connection (retire).
	retired bool
	// settledStart is the earliest any transaction the backend holds can have begun, on the
	// database's clock, by its last settled read: the xact_start that read found, or, where it
	// found none, the start of its snapshot (backendView.lower). Zero before the first.
	settledStart time.Time
	// whole is whether the watch sees every message on the connection. A ReadyForQuery that
	// answers no Sync, Query or FunctionCall the writer saw shows a message that went past it.
	whole bool
	// The client's groups of messages, against the ReadyForQuery answering each, on the
	// observer's monotonic clock: groupStart is when the writer began the group its next Sync,
	// Query or FunctionCall ends, zero where none is begun; syncs holds the starts of the oldest
	// syncLen groups no ReadyForQuery has answered yet, from syncHead, and unanswered counts
	// those groups, those past syncs' room among them, which take a place in syncs only once every
	// older one has its own; answeredStart is the start of the group the latest ReadyForQuery
	// answered, which no group unanswered began before.
	groupStart                    time.Time
	syncs                         [syncRoom]time.Time
	syncHead, syncLen, unanswered int
	answeredStart                 time.Time
	// idleSeen is whether a ReadyForQuery 'I' has come since the connection connected, and
	// idleAfter when the client began the first message the latest one does not answer: zero
	// until the writer begins one.
	idleSeen  bool
	idleAfter time.Time
}

// candidate is the client's work from a write that can open a transaction to the ReadyForQuery
// that says none is open.
type candidate struct {
	open        bool
	exempt      bool
	seq         uint64
	application string
	depth       int
	pcs         [pathDepth]uintptr
	path        string
	// epoch is the earliest any transaction not yet seen can have started, on the client's clock.
	epoch time.Time
	// due is when the next read of the backend is due.
	due     time.Time
	tracked tracked
	// closing is set once the client wrote Terminate; closeOutcome is how the server ends the
	// transaction it holds then, and closeReads how many reads followed.
	closing      bool
	closeOutcome string
	closeReads   int
	unsettled    int
	incomplete   bool
	// endedSince counts the transactions the candidate saw end since the last ReadyForQuery.
	endedSince int
	// failed, stopped and ownRead are whether the candidate wrote that coverage record already.
	// failed resets when a read settles the incomplete episode.
	failed, stopped, ownRead bool
	// evidence is the transaction the evidence threshold follows (evidenceRead), apart from
	// tracked, which nothing of it changes. evidenceDue is when the next evidence look is due, zero
	// for none; evidenceEpoch is the latest a read sent found no transaction open, so a transaction
	// found later began after it; and evidenced is the virtual transaction id whose evidence record
	// is written.
	evidence      tracked
	evidenceDue   time.Time
	evidenceEpoch time.Time
	evidenced     string
	// spanStart is the epoch the candidate opened at, which no later read moves; tripsAt is the
	// connection's round trips then (watchedConn.trips); spanID is its span's id once the span wrote
	// a record, and spanEnded whether the span has ended: at the server's answer, a close or a
	// failure (endSpan).
	spanStart time.Time
	tripsAt   int64
	spanID    string
	spanEnded bool
}

// tracked is the transaction an observation found on the candidate's backend.
type tracked struct {
	valid bool
	vxid  string
	// xactStart is pg_stat_activity's xact_start, on the database's clock. trusted is whether it
	// is the transaction's start; otherwise it bounds the start from below only.
	xactStart time.Time
	trusted   bool
	// firstUpper is the database's time no earlier than the first read that found it, and
	// lastLower the database's time no later than the latest.
	firstUpper, lastLower time.Time
	// startLo is the earliest it can have started on the client's clock: the candidate's epoch
	// when it was found, since its xact_start is on the database's clock. lastSeen is the client's
	// time no later than the latest read that found it open.
	startLo, lastSeen time.Time
	confirmed         bool
	// marks is how many longtx.After its records have proven.
	marks int64
}

func (t *tracked) id(pid uint32, backendStart time.Time) string {
	return longtx.TxID(int(pid), backendStart, t.vxid)
}

// lengthMin is the least Postgres's view proves the transaction lasted.
func (t *tracked) lengthMin() time.Duration {
	start := t.firstUpper
	if t.trusted {
		start = t.xactStart
	}
	return max(t.lastLower.Sub(start), 0)
}

// begin opens a candidate before the message that can open a transaction is written.
func (c *watchedConn) begin() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.cand.open {
		return
	}
	epoch := c.calledAt
	if epoch.IsZero() {
		epoch = time.Now()
	}
	c.seq++
	c.cand = candidate{open: true, exempt: c.exempt.Load(), seq: c.seq, application: c.application, epoch: epoch}
	c.cand.depth = runtime.Callers(4, c.cand.pcs[:])
	c.errored.Store(false)
	c.lastTag.Store(0)
	c.quiet.Store(false)
	c.active.Store(true)
	c.cand.tripsAt = c.trips.Load()
	if c.watch.spansAfter > 0 {
		c.cand.spanStart = epoch
		c.scheduleSpan()
	}
	if c.cand.exempt {
		return
	}
	c.watch.unresolved.Add(1)
	c.schedule(epoch.Add(firstLook))
	if c.watch.evidenceAfter > 0 && !c.own {
		c.scheduleEvidence(epoch, 0)
	}
}

// schedule arms the timer for the next read at due. The caller holds mu.
func (c *watchedConn) schedule(due time.Time) {
	c.cand.due = due
	wait := time.Until(due)
	if c.timer == nil {
		c.timer = time.AfterFunc(wait, c.fire)
	} else {
		c.timer.Reset(wait)
	}
}

// finish closes the candidate. The caller holds mu.
func (c *watchedConn) finish() {
	if !c.cand.open {
		return
	}
	if c.timer != nil {
		c.timer.Stop()
	}
	if c.evidenceTimer != nil {
		c.evidenceTimer.Stop()
	}
	if c.spanTimer != nil {
		c.spanTimer.Stop()
	}
	c.settle()
	if !c.cand.exempt {
		c.watch.unresolved.Add(-1)
	}
	c.cand.open = false
	c.active.Store(false)
}

// fire is the timer: a read of the backend is due.
func (c *watchedConn) fire() {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := time.Now()
	if !c.cand.open || c.cand.exempt || now.Before(c.cand.due) {
		return
	}
	if c.own {
		// The observer cannot read its own backend while that read is the one in question, so a
		// read still open at firstLook is a coverage fault, never a pass: the candidate stays
		// incomplete until it ends. A retired connection's candidate writes it too, once overdue,
		// and goes on asking for the read a replacement connection makes.
		if !c.cand.ownRead && !now.Before(c.cand.epoch.Add(firstLook)) {
			c.setIncomplete(longtx.ReasonOwnRead, backendView{})
			c.cand.ownRead = true
			c.coverage(longtx.ReasonOwnRead, c.cand.epoch, -1, -1, nil)
		}
		if !c.retired {
			return
		}
	}
	c.request()
}

// request queues a read of the backend. The caller holds mu.
func (c *watchedConn) request() {
	if c.queued {
		return
	}
	if !c.watch.observer.request(c) {
		if !c.cand.stopped {
			c.cand.stopped = true
			c.coverage(longtx.ReasonStopped, c.cand.epoch, -1, -1, nil)
		}
		return
	}
	c.queued, c.queuedFor = true, c.cand.seq
}

// ready is a ReadyForQuery with status, read at at.
func (c *watchedConn) ready(status byte, at time.Time) {
	left := c.pending.Add(-1)
	if left < 0 {
		c.pending.Store(0)
		left = 0
	}
	if left == 0 {
		c.multi.Store(false)
	}
	c.lastReady.Store(uint32(status))
	c.mu.Lock()
	defer c.mu.Unlock()
	c.answer(status)
	if !c.cand.open {
		c.answered()
		return
	}
	if status != 'I' {
		if status == 'E' && c.cand.tracked.valid && !c.cand.exempt && !c.own {
			// A failed block: the top-level transaction ended, or only a savepoint's did.
			c.request()
		}
		c.answered()
		return
	}
	// No transaction is open on the server: every one the candidate ran has ended, and with the
	// last of the client's groups answered, so has its span.
	if (!c.cand.exempt && !c.own) || c.watch.spansAfter > 0 {
		outcome := c.readyOutcome()
		if !c.cand.exempt && !c.own {
			c.ended(at, outcome, longtx.SeenReady, false, time.Time{})
		}
		if left == 0 {
			c.endSpan(at, outcome, "")
		}
	}
	c.errored.Store(false)
	c.answered()
	if left == 0 {
		c.finish()
	}
}

// readyOutcome is how the last transaction the candidate ran ended, read at a ReadyForQuery that
// says none is open from the answers since the previous ReadyForQuery, which all come now: each
// COMMIT or ROLLBACK answered belongs to a transaction in the order they ran, and each one the
// observer saw end came before the last. A COMMIT or ROLLBACK answered right before this one ended
// the last transaction, when no more answers came than transactions the observer saw end before
// it, plus that one; with no answer of its own, the last transaction ran with no BEGIN, and
// Postgres committed it unless an error came. Any other count leaves the outcome unknown. The
// caller holds mu.
func (c *watchedConn) readyOutcome() string {
	answers, ended := int(c.tags.Load()), c.cand.endedSince
	switch {
	case answers > ended+1:
	case c.quiet.Load():
		if c.lastTag.Load() == tagRollback {
			return longtx.Rollback
		}
		return longtx.Commit
	case answers > ended:
	case c.errored.Load():
		return longtx.Rollback
	default:
		return longtx.Commit
	}
	return longtx.Unknown
}

// answered starts the count of answers and observed ends of the next group of messages, which the
// next ReadyForQuery ends. The caller holds mu.
func (c *watchedConn) answered() {
	c.lastTag.Store(0)
	c.quiet.Store(false)
	c.tags.Store(0)
	c.cand.endedSince = 0
}

// tag is a CommandComplete of COMMIT or ROLLBACK. It ends nothing by itself: a pipeline's or a
// multi-statement message's answers all come at its end, and ROLLBACK also answers a rollback to a
// savepoint, which leaves the transaction open. An error before it belongs to the transaction it
// ended.
func (c *watchedConn) tag(tag uint32) {
	c.lastTag.Store(tag)
	c.tags.Add(1)
	c.errored.Store(false)
	c.quiet.Store(true)
}

// terminating is the client writing Terminate, which ends the candidate's span closed.
func (c *watchedConn) terminating() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.endSpan(time.Now(), longtx.SpanClosed, "")
	if !c.cand.open || c.cand.exempt || c.cand.closing {
		return
	}
	c.cand.closing = true
	c.cand.closeOutcome = longtx.Unknown
	if ready := byte(c.lastReady.Load()); c.pending.Load() == 0 && (ready == 'T' || ready == 'E') {
		// An open or failed block with nothing in flight: Postgres rolls it back.
		c.cand.closeOutcome = longtx.Rollback
	}
	if c.own {
		c.retireLocked()
		return
	}
	c.schedule(time.Now())
	c.request()
}

// retire is the end of the observer's own connection on the client's side: pgx has closed it and
// sends nothing on it again. Its backend may still be running what it was sent, or still be
// leaving, so an open candidate stays open and incomplete and asks for a read, which the observer
// makes on a replacement connection and which ends the candidate only once the backend it names
// is gone (observed). The own-read and failed coverage records it wrote stay. A later call does
// nothing.
func (c *watchedConn) retire() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.retireLocked()
}

// retireLocked is retire with mu held.
func (c *watchedConn) retireLocked() {
	if c.retired {
		return
	}
	c.retired = true
	if !c.cand.open || c.cand.exempt {
		return
	}
	c.setIncomplete(longtx.ReasonOwnRead, backendView{})
	c.schedule(time.Now())
	c.request()
}

// ended is evidence at at that every transaction the candidate ran so far has ended: the tracked
// one ends with outcome found by seen, within idle, the state_change of its backend found idle
// where the evidence is such a read (zero otherwise), and one never seen is short only if the
// epoch says so. The caller holds mu.
func (c *watchedConn) ended(at time.Time, outcome, seen string, closed bool, idle time.Time) {
	if c.cand.tracked.valid {
		next := c.cand.tracked.lastSeen
		c.endTracked(at, outcome, seen, closed, idle)
		c.cand.epoch = maxTime(c.cand.epoch, next)
		c.cand.endedSince++
		return
	}
	if length := at.Sub(c.cand.epoch); length > longtx.After {
		c.coverage(longtx.ReasonUnresolved, c.cand.epoch, 0, length, nil)
	}
}

// endTracked writes the tracked transaction's end at the latest at: its end record where it was
// proven long, nothing where it is known short, a short record where its bounds straddle
// longtx.After and idle, the state_change of its backend found idle, which is no earlier than
// the transaction's end, bounds it within longtx.After of its xact_start, and a coverage record
// otherwise, naming that bound where there is one. idle never proves a transaction long. The
// caller holds mu.
func (c *watchedConn) endTracked(at time.Time, outcome, seen string, closed bool, idle time.Time) {
	t := &c.cand.tracked
	least := t.lengthMin()
	most := max(at.Sub(t.startLo), least)
	switch {
	case t.confirmed:
		c.writeEnd(least, most, outcome, seen, closed)
	case most <= longtx.After:
	case idle.IsZero():
		c.coverage(longtx.ReasonUnresolved, t.startLo, least, most, nil)
	case idle.Sub(t.xactStart) <= longtx.After:
		c.writeShort(least, idle)
	default:
		c.coverage(longtx.ReasonUnresolved, t.startLo, least, most, nil,
			append([]slog.Attr{slog.String(longtx.XactStartKey, stamp(t.xactStart))}, c.idleBound(idle)...)...)
	}
	t.valid = false
}

// setIncomplete counts the candidate incomplete, from its first failed or unsettled read until a
// read settles it or it ends, and names it (incompleteName) by reason and by what the read found
// (view, empty where none answered). The caller holds mu.
func (c *watchedConn) setIncomplete(reason string, view backendView) {
	c.cand.incomplete = true
	c.watch.incomplete.name(c, c.incompleteName(reason, view))
}

// settle ends the candidate's run of unsettled reads and its incomplete episode. The caller holds
// mu.
func (c *watchedConn) settle() {
	c.cand.unsettled = 0
	if c.cand.incomplete {
		c.cand.incomplete = false
		c.cand.failed = false
		c.watch.incomplete.drop(c)
	}
}

// incompleteName names the candidate on the lifecycle records: its backend's pid and start, what
// each of the latest read's two looks at the backend's lock found, the earliest its work in
// question can have begun on the client's clock, and why it is incomplete. The caller holds mu.
func (c *watchedConn) incompleteName(reason string, view backendView) string {
	earliest := c.cand.epoch
	if c.cand.tracked.valid {
		earliest = c.cand.tracked.startLo
	}
	return "pid=" + strconv.FormatUint(uint64(c.pid), 10) + " backend_start=" + cmp.Or(stamp(c.backendStart), "-") +
		" looks=" + cmp.Or(view.before, "-") + "," + cmp.Or(view.after, "-") +
		" earliest_start=" + stamp(earliest) + " reason=" + reason
}

// heldAtMost is the most any transaction the backend holds at an unsettled read can have been
// open when the read's answer came: the youngest of the ages that the sources that apply give,
// each a time no transaction the backend holds at the read can predate. On the database's clock,
// to the end of the read's snapshot (upper): the last settled read's settledStart, else the
// backend's start. On the observer's monotonic clock, to the read's answer: when the client began
// the first message that the latest ReadyForQuery 'I' does not answer, where the watch sees every
// message on the connection, and the read's backend is the one of the connection's BackendKeyData
// pid, with the start the watch held for it before this read (identified). It answers false where
// no source applies. The caller holds mu.
func (c *watchedConn) heldAtMost(view backendView, answered time.Time, identified bool) (time.Duration, bool) {
	var held time.Duration
	bounded := false
	if !view.upper.IsZero() {
		start := c.settledStart
		if start.IsZero() {
			start = c.backendStart
		}
		held, bounded = view.upper.Sub(start), true
	}
	if identified && c.whole && view.pid == c.pid && !c.idleAfter.IsZero() {
		if sinceSent := answered.Sub(c.idleAfter); !bounded || sinceSent < held {
			held, bounded = sinceSent, true
		}
	}
	return held, bounded
}

// sent is the writer about to write a message that begins a group of messages a ReadyForQuery
// will answer, ends one, or both. The caller does not hold mu.
func (c *watchedConn) sent(begins, ends bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if begins {
		c.groupStart = time.Now()
		if c.idleSeen && c.idleAfter.IsZero() {
			c.idleAfter = c.groupStart
		}
	}
	if ends {
		if c.syncLen == c.unanswered && c.syncLen < len(c.syncs) {
			c.syncs[(c.syncHead+c.syncLen)%len(c.syncs)] = c.groupStart
			c.syncLen++
		}
		c.unanswered++
		c.groupStart = time.Time{}
	}
}

// answer is a ReadyForQuery with status, which answers the oldest group of messages unanswered.
// The caller holds mu.
func (c *watchedConn) answer(status byte) {
	if c.unanswered == 0 {
		c.whole = false
	} else {
		c.unanswered--
		if c.syncLen > 0 {
			c.answeredStart = c.syncs[c.syncHead]
			c.syncHead = (c.syncHead + 1) % len(c.syncs)
			c.syncLen--
		}
	}
	if status != 'I' {
		return
	}
	// Postgres held no transaction when it sent this answer, so any it holds later serves a
	// message this answer does not answer, which may have been sent before this answer came.
	c.idleSeen = true
	switch {
	case c.syncLen > 0:
		c.idleAfter = c.syncs[c.syncHead]
	case c.unanswered > 0:
		// A group past syncs' room began no earlier than the one this answers.
		c.idleAfter = c.answeredStart
	default:
		c.idleAfter = c.groupStart
	}
}

// observed is the observer's read of the backend: sent and answered are the client's times
// around it.
func (c *watchedConn) observed(view backendView, sent, answered time.Time, readErr error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	stale := c.queuedFor != c.cand.seq
	c.queued = false
	if !c.cand.open || c.cand.exempt || stale {
		return
	}
	if c.watch.evidenceAfter > 0 {
		// The read is an evidence look too, taken once this read has done all it does here.
		defer c.evidenceRead(view, sent, answered, readErr)
	}
	if readErr != nil {
		c.setIncomplete(longtx.ReasonFailed, backendView{})
		if !c.cand.failed {
			c.cand.failed = true
			c.coverage(longtx.ReasonFailed, c.cand.epoch, -1, -1, readErr)
		}
		c.schedule(answered.Add(retryLook))
		return
	}
	if c.retired {
		// A read on a replacement of the observer's own connection, which only the end of the
		// old backend settles: its pid gone, or held by a backend of another start. That backend
		// still there settles nothing, even idle: what the closed client sent may still wait
		// unread in its socket.
		if view.found && (c.backendStart.IsZero() || view.backendStart.Equal(c.backendStart)) {
			c.schedule(answered.Add(retryLook))
			return
		}
		c.endSpan(answered, longtx.SpanTransportError, spanBackendGone)
		outcome := longtx.Unknown
		if c.cand.closing {
			outcome = c.cand.closeOutcome
		}
		c.ended(answered, outcome, longtx.SeenClosed, true, time.Time{})
		c.finish()
		return
	}
	identified := !c.backendStart.IsZero()
	if view.found && !identified {
		c.backendStart = view.backendStart
	}
	switch {
	case !view.found || !view.backendStart.Equal(c.backendStart):
		// The backend is gone: its connection closed, and Postgres ended what it held. A span the
		// client has seen no end of ends here.
		c.settle()
		c.endSpan(answered, longtx.SpanTransportError, spanBackendGone)
		outcome := longtx.Unknown
		if c.cand.closing {
			outcome = c.cand.closeOutcome
		}
		c.ended(answered, outcome, longtx.SeenClosed, true, time.Time{})
		c.finish()
		return
	case view.xactStart.IsZero():
		// No transaction at the read: the tracked one, and any before, ended before it, and any
		// later one begins after its snapshot.
		c.settle()
		c.settledStart = view.lower
		outcome, seen := longtx.Unknown, longtx.SeenObserved
		if c.cand.closing {
			outcome, seen = c.cand.closeOutcome, longtx.SeenClosed
		} else if c.errored.Load() && byte(c.lastReady.Load()) == 'E' {
			// A failed block whose transaction the read no longer finds: it was aborted.
			outcome = longtx.Rollback
		}
		c.ended(answered, outcome, seen, c.cand.closing, view.idleSince)
		if c.cand.closing {
			c.finish()
			return
		}
		c.cand.epoch = sent
		c.schedule(sent.Add(firstLook))
		return
	case view.vxid == "":
		// The transaction changed between the read's two looks at its lock. That hides nothing
		// where no transaction the backend can hold at the read began longtx.After or more before
		// it, so the candidate is incomplete from the first read where one may have.
		c.cand.unsettled++
		if c.cand.unsettled == unsettledReads {
			c.coverage(longtx.ReasonUnsettled, c.cand.epoch, -1, -1, nil)
		}
		if held, bounded := c.heldAtMost(view, answered, identified); !bounded || held >= longtx.After {
			c.setIncomplete(longtx.ReasonUnsettled, view)
		}
		c.schedule(answered.Add(unsettledLook))
		return
	}
	c.settle()
	c.settledStart = view.xactStart
	t := &c.cand.tracked
	if !t.valid || t.vxid != view.vxid {
		if t.valid {
			// The tracked transaction ended before this one was found.
			c.ended(answered, longtx.Unknown, longtx.SeenObserved, false, time.Time{})
		}
		trusted := !c.multi.Load()
		*t = tracked{valid: true, vxid: view.vxid, xactStart: view.xactStart, trusted: trusted,
			firstUpper: view.upper, lastLower: view.lower, lastSeen: sent, startLo: c.cand.epoch}
		// A transaction may have run and ended unseen before this one started.
		before := answered
		if trusted {
			before = answered.Add(view.xactStart.Sub(view.lower))
		}
		if gap := before.Sub(c.cand.epoch); gap > longtx.After {
			c.coverage(longtx.ReasonUnseen, c.cand.epoch, 0, gap, nil)
		}
	} else {
		t.lastLower, t.lastSeen = view.lower, sent
	}
	least := t.lengthMin()
	switch {
	case !t.confirmed && least > longtx.After:
		t.confirmed = true
		t.marks = int64(least / longtx.After)
		c.writeOpen(least)
	case t.confirmed && least >= time.Duration(t.marks+1)*longtx.After:
		t.marks = int64(least / longtx.After)
		c.writeOpen(least)
	}
	margin, look := thresholdMargin, unconfirmedLook
	if t.confirmed {
		margin, look = markMargin, confirmedLook
	}
	due := answered.Add(time.Duration(t.marks+1)*longtx.After - least + margin)
	due = minTime(due, answered.Add(look))
	if before := t.startLo.Add(beforeLook); !t.confirmed && before.After(answered) {
		// The look just before longtx.After, while it is still ahead: a read answered past it
		// schedules none, so a late read makes no catch-up read.
		due = minTime(due, before)
	}
	if c.cand.closing {
		c.cand.closeReads++
		look := retryLook
		if c.cand.closeReads <= closeLooks {
			look = closeLook
		}
		due = minTime(due, answered.Add(look))
	}
	c.schedule(due)
}

// writeOpen writes the tracked transaction's long-transaction record at age. The caller holds mu.
func (c *watchedConn) writeOpen(age time.Duration) {
	attrs := c.transactionAttrs(&c.cand.tracked, c.backendStart, longtx.AgeKey, age.Milliseconds())
	c.watch.logger().LogAttrs(context.Background(), slog.LevelWarn, longtx.OpenMessage, attrs...)
}

// writeEnd writes the tracked transaction's end record. The caller holds mu.
func (c *watchedConn) writeEnd(least, most time.Duration, outcome, seen string, closed bool) {
	attrs := c.transactionAttrs(&c.cand.tracked, c.backendStart, longtx.LengthMinKey, least.Milliseconds())
	attrs = append(attrs, slog.Int64(longtx.LengthKey, most.Milliseconds()),
		slog.String(longtx.EndKey, outcome), slog.String(longtx.SeenKey, seen))
	if closed {
		attrs = append(attrs, slog.Bool(longtx.ClosedKey, true))
	}
	c.watch.logger().LogAttrs(context.Background(), slog.LevelWarn, longtx.EndMessage, attrs...)
}

// transactionAttrs is what every record of t, a transaction of the backend that started at
// backendStart, carries, then key=value. The caller holds mu.
func (c *watchedConn) transactionAttrs(t *tracked, backendStart time.Time, key string, value int64) []slog.Attr {
	return []slog.Attr{
		slog.String(longtx.ProcessKey, c.watch.process),
		slog.String(longtx.TxKey, t.id(c.pid, backendStart)),
		slog.String(longtx.PathKey, c.path()),
		slog.Int(longtx.PIDKey, int(c.pid)),
		slog.String(longtx.BackendStartKey, stamp(backendStart)),
		slog.String(longtx.VXIDKey, t.vxid),
		slog.String(longtx.XactStartKey, stamp(t.xactStart)),
		slog.String(longtx.EarliestStartKey, stamp(t.startLo)),
		slog.String(longtx.ApplicationKey, c.cand.application),
		slog.Int64(key, value),
	}
}

// coverage writes a coverage record of reason for the time from from, with the bounds of the
// length in question where they are known (negative where not), the read's error where one
// failed, and evidence. The caller holds mu.
func (c *watchedConn) coverage(reason string, from time.Time, least, most time.Duration, readErr error, evidence ...slog.Attr) {
	attrs := []slog.Attr{
		slog.String(longtx.ProcessKey, c.watch.process),
		slog.String(longtx.ReasonKey, reason),
		slog.String(longtx.FromKey, stamp(from)),
		slog.String(longtx.PathKey, c.path()),
		slog.Int(longtx.PIDKey, int(c.pid)),
		slog.String(longtx.ApplicationKey, c.cand.application),
	}
	if t := &c.cand.tracked; t.valid {
		attrs = append(attrs, slog.String(longtx.TxKey, t.id(c.pid, c.backendStart)), slog.String(longtx.VXIDKey, t.vxid))
	}
	if least >= 0 {
		attrs = append(attrs, slog.Int64(longtx.LengthMinKey, least.Milliseconds()))
	}
	if most >= 0 {
		attrs = append(attrs, slog.Int64(longtx.LengthKey, most.Milliseconds()))
	}
	attrs = append(attrs, evidence...)
	if readErr != nil {
		attrs = append(attrs, slog.String(longtx.ErrorKey, readErr.Error()))
	}
	c.watch.observer.failures.Add(1)
	c.watch.logger().LogAttrs(context.Background(), slog.LevelWarn, longtx.CoverageMessage, attrs...)
}

// writeShort writes the record of the tracked transaction that idle, the state_change of its
// backend found idle, proves ended within longtx.After of its xact_start. The caller holds mu.
func (c *watchedConn) writeShort(least time.Duration, idle time.Time) {
	attrs := append(c.transactionAttrs(&c.cand.tracked, c.backendStart, longtx.LengthMinKey, least.Milliseconds()), c.idleBound(idle)...)
	c.watch.logger().LogAttrs(context.Background(), slog.LevelInfo, longtx.ShortMessage, attrs...)
}

// idleBound names idle, the state_change of the tracked transaction's backend found idle, and the
// bound it sets on the transaction's length: idle less its xact_start, rounded up to the
// millisecond. The caller holds mu.
func (c *watchedConn) idleBound(idle time.Time) []slog.Attr {
	bound := idle.Sub(c.cand.tracked.xactStart)
	return []slog.Attr{slog.String(longtx.StateChangeKey, stamp(idle)),
		slog.Int64(longtx.BoundKey, int64((bound+time.Millisecond-1)/time.Millisecond))}
}

// fireEvidence is the evidence timer: an evidence look at the backend is due. A read of the
// candidate's own already queued is that look (observed takes it to evidenceRead).
func (c *watchedConn) fireEvidence() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.cand.open || c.cand.evidenceDue.IsZero() || time.Now().Before(c.cand.evidenceDue) || c.evidenceQueued ||
		(c.queued && c.queuedFor == c.cand.seq) {
		return
	}
	if c.watch.observer.requestEvidence(c) {
		c.evidenceQueued, c.evidenceQueuedFor = true, c.cand.seq
	}
}

// evidenceObserved is the observer's read of the backend for an evidence look: sent and answered
// are the client's times around it.
func (c *watchedConn) evidenceObserved(view backendView, sent, answered time.Time, readErr error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	stale := c.evidenceQueuedFor != c.cand.seq
	c.evidenceQueued = false
	if stale {
		return
	}
	c.evidenceRead(view, sent, answered, readErr)
}

// evidenceRead takes a read of the backend, an evidence look or one of the candidate's own, for
// the evidence threshold: it follows the transaction the read found (cand.evidence) as observed
// follows tracked, writes that transaction's evidence record the first time a read proves it open
// at least the threshold, and schedules the next evidence look (scheduleEvidence). It writes no
// other record, counts nothing incomplete or unsettled, and changes nothing the candidate's own
// reads are made or judged by: a read that failed or found the backend's transaction changing
// only asks for another look, and one that found the backend gone ends the looks and leaves the
// candidate to its own reads. The caller holds mu.
func (c *watchedConn) evidenceRead(view backendView, sent, answered time.Time, readErr error) {
	if !c.cand.open || c.cand.exempt || c.own {
		return
	}
	e := &c.cand.evidence
	backendStart := c.backendStart
	if backendStart.IsZero() {
		backendStart = c.evidenceBackend
	}
	var retry time.Duration
	switch {
	case readErr != nil:
		retry = retryLook
	case !view.found || (!backendStart.IsZero() && !view.backendStart.Equal(backendStart)):
		e.valid = false
		c.stopEvidence()
		return
	case view.xactStart.IsZero():
		e.valid = false
		c.cand.evidenceEpoch = maxTime(c.cand.evidenceEpoch, sent)
	case view.vxid == "":
		retry = unsettledLook
	default:
		if backendStart.IsZero() {
			backendStart = view.backendStart
			c.evidenceBackend = backendStart
		}
		if !e.valid || e.vxid != view.vxid {
			startLo := maxTime(c.cand.epoch, c.cand.evidenceEpoch)
			if e.valid {
				// The transaction followed before this one ended after a read last found it open.
				startLo = maxTime(startLo, e.lastSeen)
			}
			*e = tracked{valid: true, vxid: view.vxid, xactStart: view.xactStart, trusted: !c.multi.Load(),
				firstUpper: view.upper, lastLower: view.lower, lastSeen: sent, startLo: startLo}
		} else {
			e.lastLower, e.lastSeen = view.lower, sent
		}
		if age := e.lengthMin(); age >= c.watch.evidenceAfter && e.vxid != c.cand.evidenced {
			c.cand.evidenced = e.vxid
			c.writeEvidence(backendStart, age)
		}
	}
	c.scheduleEvidence(answered, retry)
}

// scheduleEvidence arms the evidence timer for the next evidence look after a read answered at
// answered, or retry after it where retry is set, as observed schedules the candidate's own reads
// around longtx.After: while it follows no transaction, just before the earliest a transaction
// begun since the last read that found none can reach the threshold; while it follows one not
// yet proven, 1 ms past the moment its proven age would reach the threshold, at most
// unconfirmedLook on, and just before that moment while that is still ahead; and none once its
// record is written. A look due within observerBatchInterval of the candidate's own next read, or
// after it, is left to that read, which evidenceRead takes too, so evidence looks fill only the
// gaps the candidate's own reads leave. The caller holds mu.
func (c *watchedConn) scheduleEvidence(answered time.Time, retry time.Duration) {
	e := &c.cand.evidence
	threshold := c.watch.evidenceAfter
	var due time.Time
	switch {
	case retry > 0:
		due = answered.Add(retry)
	case !e.valid:
		due = maxTime(c.cand.epoch, c.cand.evidenceEpoch).Add(threshold - evidenceBefore)
	case e.vxid != c.cand.evidenced:
		due = minTime(answered.Add(threshold-e.lengthMin()+thresholdMargin), answered.Add(unconfirmedLook))
		if before := e.startLo.Add(threshold - evidenceBefore); before.After(answered) {
			due = minTime(due, before)
		}
	}
	if due.IsZero() || !due.Before(c.cand.due.Add(-observerBatchInterval)) {
		c.stopEvidence()
		return
	}
	c.cand.evidenceDue = due
	wait := time.Until(due)
	if c.evidenceTimer == nil {
		c.evidenceTimer = time.AfterFunc(wait, c.fireEvidence)
	} else {
		c.evidenceTimer.Reset(wait)
	}
}

// stopEvidence leaves the candidate no evidence look due. The caller holds mu.
func (c *watchedConn) stopEvidence() {
	c.cand.evidenceDue = time.Time{}
	if c.evidenceTimer != nil {
		c.evidenceTimer.Stop()
	}
}

// writeEvidence writes the evidence record of the transaction the evidence threshold follows, a
// transaction of the backend that started at backendStart proven open age: the attributes of its
// long-transaction record, the threshold, and the whole stack that opened the candidate
// (initiatingPath). The caller holds mu.
func (c *watchedConn) writeEvidence(backendStart time.Time, age time.Duration) {
	attrs := append(c.transactionAttrs(&c.cand.evidence, backendStart, longtx.AgeKey, age.Milliseconds()),
		slog.Int64(longtx.ThresholdKey, c.watch.evidenceAfter.Milliseconds()),
		slog.String(longtx.InitiatingPathKey, c.initiatingPath()))
	c.watch.logger().LogAttrs(context.Background(), slog.LevelInfo, longtx.EvidenceMessage, attrs...)
}

// initiatingPath is every frame begin captured of the stack that opened the candidate (pathDepth),
// by function name, from the first one path names on, " < " between two: the callers path leaves
// out past its pathFrames, up to the request handler or the loop that began the work where the
// capture reaches it. A statement pgx sends from a goroutine of its own, such as pgxpool's ping of
// a connection it hands out, has no frame outside the plumbing, and is named by every frame from
// the first outside the watch's own file. The caller holds mu.
func (c *watchedConn) initiatingPath() string {
	if path := c.framesFrom(plumbing); path != "" {
		return path
	}
	return c.framesFrom(watchFrame)
}

// framesFrom is every frame begin captured of the stack that opened the candidate, by function
// name, from the first that skip does not hold for on, " < " between two. The caller holds mu.
func (c *watchedConn) framesFrom(skip func(runtime.Frame) bool) string {
	var path strings.Builder
	frames := runtime.CallersFrames(c.cand.pcs[:c.cand.depth])
	opened := false
	for more := c.cand.depth > 0; more; {
		var frame runtime.Frame
		frame, more = frames.Next()
		if !opened && skip(frame) {
			continue
		}
		if opened {
			path.WriteString(" < ")
		}
		opened = true
		path.WriteString(strings.TrimPrefix(frame.Function, modulePrefix))
	}
	return path.String()
}

// watchFrame is whether frame is the watch's own, the writer that opened the candidate.
func watchFrame(frame runtime.Frame) bool {
	return strings.HasPrefix(frame.Function, storePackage) && filepath.Base(frame.File) == "transaction_watch.go"
}

// stamp is t as a record writes it, empty for the zero time.
func stamp(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339Nano)
}

func maxTime(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

func minTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}

// storePlumbing is the store's files whose frames a path skips: they open and run a caller's
// transaction, or run a caller's work again after a failover cut it (failover.go), so the caller's
// own frame comes first. transaction_spans.go is not one: the only candidate it opens is its own
// backend-start read at connect (identify), which a path names.
var storePlumbing = []string{"pool.go", "pool_cut.go", "failover.go", "hold.go", "session_lock.go", "request_time.go", "large_arguments.go", "transaction_watch.go", "transaction_observer.go"}

const (
	storePackage  = "github.com/sjawhar/envoy/internal/dispatch/store."
	modulePrefix  = "github.com/sjawhar/envoy/internal/"
	pgxPackage    = "github.com/jackc/pgx/"
	runtimePrefix = "runtime."
)

// path is the candidate's opening code path, symbolized once. The caller holds mu.
func (c *watchedConn) path() string {
	if c.cand.path != "" {
		return c.cand.path
	}
	var path strings.Builder
	named := 0
	frames := runtime.CallersFrames(c.cand.pcs[:c.cand.depth])
	for named < pathFrames {
		frame, more := frames.Next()
		if !plumbing(frame) {
			if named > 0 {
				path.WriteString(" < ")
			}
			path.WriteString(strings.TrimPrefix(frame.Function, modulePrefix))
			if named == 0 {
				path.WriteString(" " + filepath.Base(frame.File) + ":" + strconv.Itoa(frame.Line))
			}
			named++
		}
		if !more {
			break
		}
	}
	c.cand.path = path.String()
	return c.cand.path
}

func plumbing(frame runtime.Frame) bool {
	switch {
	case strings.HasPrefix(frame.Function, runtimePrefix), strings.HasPrefix(frame.Function, pgxPackage):
		return true
	case strings.HasPrefix(frame.Function, storePackage):
		return slices.Contains(storePlumbing, filepath.Base(frame.File))
	}
	return false
}

// protocolReader reads the server's messages after decryption, skipping each body by its length
// and keeping only what ReadyForQuery, a CommandComplete of COMMIT or ROLLBACK and ErrorResponse
// say.
type protocolReader struct {
	io.Reader
	conn         *watchedConn
	header       [5]byte
	headerFilled int
	body         int
	kind         byte
	tag          [9]byte
	tagFilled    int
}

func (r *protocolReader) Read(b []byte) (int, error) {
	n, err := r.Reader.Read(b)
	if n > 0 && r.conn.connected.Load() {
		r.scan(b[:n])
	}
	if err != nil {
		r.conn.failed(err)
	}
	return n, err
}

func (r *protocolReader) scan(b []byte) {
	for len(b) > 0 {
		if r.body > 0 {
			take := min(r.body, len(b))
			switch r.kind {
			case 'Z':
				r.conn.ready(b[0], time.Now())
			case 'C':
				r.tagFilled += copy(r.tag[min(r.tagFilled, len(r.tag)):], b[:take])
			}
			r.body -= take
			b = b[take:]
			if r.body == 0 && r.kind == 'C' {
				r.completed()
			}
			continue
		}
		filled := copy(r.header[r.headerFilled:], b)
		r.headerFilled += filled
		b = b[filled:]
		if r.headerFilled < len(r.header) {
			return
		}
		r.headerFilled = 0
		r.kind = r.header[0]
		switch r.kind {
		case 'Z', 'N', 'S', 'A':
		default:
			r.conn.quiet.Store(false)
		}
		r.body = max(int(binary.BigEndian.Uint32(r.header[1:]))-4, 0)
		r.tagFilled = 0
		if r.kind == 'E' {
			r.conn.errored.Store(true)
		}
	}
}

// completed reads the command tag of the CommandComplete just read whole.
func (r *protocolReader) completed() {
	tag := r.tag[:min(r.tagFilled, len(r.tag))]
	switch {
	case bytes.Equal(tag, []byte("COMMIT\x00")):
		r.conn.tag(tagCommit)
	case bytes.Equal(tag, []byte("ROLLBACK\x00")):
		r.conn.tag(tagRollback)
	}
}

// protocolWriter reads the client's messages before they are written, so a candidate opens, and
// an unanswered Sync is counted, before the server can answer.
type protocolWriter struct {
	io.Writer
	conn         *watchedConn
	header       [5]byte
	headerFilled int
	body         int
	kind         byte
	// semicolon is whether the Query being written holds a ";" with nothing after it yet but
	// white space.
	semicolon bool
	// grouped is whether the writer began a group of messages that no Sync, Query or FunctionCall
	// has ended yet.
	grouped bool
}

func (w *protocolWriter) Write(b []byte) (int, error) {
	w.scan(b)
	n, err := w.Writer.Write(b)
	if err != nil {
		w.conn.failed(err)
	}
	return n, err
}

func (w *protocolWriter) scan(b []byte) {
	for len(b) > 0 {
		if w.body > 0 {
			take := min(w.body, len(b))
			if w.kind == 'Q' && w.conn.connected.Load() {
				w.statements(b[:take])
			}
			w.body -= take
			b = b[take:]
			continue
		}
		filled := copy(w.header[w.headerFilled:], b)
		w.headerFilled += filled
		b = b[filled:]
		if w.headerFilled < len(w.header) {
			return
		}
		w.headerFilled = 0
		w.kind = w.header[0]
		w.body = max(int(binary.BigEndian.Uint32(w.header[1:]))-4, 0)
		w.semicolon = false
		if w.conn.connected.Load() {
			w.message()
		}
	}
}

// message is the header of a message about to be written.
func (w *protocolWriter) message() {
	c := w.conn
	switch w.kind {
	case 'Q', 'S', 'F':
		c.pending.Add(1)
	case 'X':
		c.terminating()
		return
	}
	switch w.kind {
	case 'Q', 'P', 'B', 'E', 'D', 'F':
		if !c.active.Load() {
			c.begin()
		}
	}
	ends := w.kind == 'Q' || w.kind == 'S' || w.kind == 'F'
	if !w.grouped || ends {
		c.sent(!w.grouped, ends)
		w.grouped = !ends
	}
}

// statements marks a Query that holds more than one statement: a ";" followed by anything but
// white space and the closing NUL. A ";" inside a literal marks it too, which only loosens a
// bound.
func (w *protocolWriter) statements(body []byte) {
	if w.conn.multi.Load() {
		return
	}
	for _, b := range body {
		switch b {
		case ';':
			w.semicolon = true
		case ' ', '\t', '\r', '\n', 0:
		default:
			if w.semicolon {
				w.conn.multi.Store(true)
				return
			}
		}
	}
}
