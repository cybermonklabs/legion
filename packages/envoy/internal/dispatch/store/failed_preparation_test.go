package store

import (
	"context"
	"crypto/tls"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgproto3"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/aborttest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	failedPreparationSQL    = "select $1::int + 41 /* failed preparation */"
	failedPreparationSleep  = "failed preparation sleeps"
	otherPreparationName    = "other_preparation"
	otherPreparationSQL     = "select $1::int * 2 /* other preparation */"
	unpreparedStatementSQL  = "select $1::int + 1 /* prepared for the first time */"
	missingPreparationState = "26000"
)

type preparationFaults struct {
	describe    atomic.Pointer[[]byte]
	refuseClose atomic.Bool
	stallClose  atomic.Bool
	terminate   func()
	stalled     chan struct{}
}

type faultyPreparationConn struct {
	net.Conn
	faults *preparationFaults
}

func (c *faultyPreparationConn) Write(b []byte) (int, error) {
	sent := b
	switch {
	case len(b) < 5:
	case b[0] == 'X' && c.faults.terminate != nil:
		c.faults.terminate()
		return len(b), nil
	case b[0] == 'P':
		if instead := c.faults.describe.Swap(nil); instead != nil {
			describe := frontendMessageLength(b)
			if describe+5 > len(b) || b[describe] != 'D' {
				return 0, fmt.Errorf("the armed Parse is followed by %x, want its Describe", b[describe:])
			}
			sent = slices.Concat(b[:describe], *instead, b[describe+frontendMessageLength(b[describe:]):])
		}
	case b[0] == 'C' && c.faults.refuseClose.Swap(false):
		sent = slices.Clone(b)
		sent[5] = 'X'
	case b[0] == 'C' && c.faults.stallClose.Swap(false):
		close(c.faults.stalled)
		return len(b), nil
	}
	if _, err := c.Conn.Write(sent); err != nil {
		return 0, err
	}
	return len(b), nil
}

func frontendMessageLength(b []byte) int { return 1 + int(binary.BigEndian.Uint32(b[1:5])) }

func (f *preparationFaults) answerDescribeWith(t *testing.T, messages ...pgproto3.FrontendMessage) {
	t.Helper()
	var instead []byte
	for _, message := range messages {
		var err error
		if instead, err = message.Encode(instead); err != nil {
			t.Fatalf("encode what the server answers in place of a Describe: %v", err)
		}
	}
	f.describe.Store(&instead)
}

func missingPreparation() []pgproto3.FrontendMessage {
	return []pgproto3.FrontendMessage{&pgproto3.Describe{ObjectType: 'S', Name: "no_such_preparation"}}
}

func sleepingPreparation() []pgproto3.FrontendMessage {
	return []pgproto3.FrontendMessage{
		&pgproto3.Parse{Query: "select pg_sleep(30) /* " + failedPreparationSleep + " */"},
		&pgproto3.Bind{},
		&pgproto3.Execute{},
	}
}

func failedPreparationPool(t *testing.T, database *Store, configure ...func(*pgxpool.Config)) (*Pool, *preparationFaults, *sessionLockWire) {
	t.Helper()
	faults, wire := newPreparationFaults()
	pool := abortPool(t, database, func(config *pgxpool.Config) {
		config.MaxConns, config.MinConns, config.MinIdleConns = 1, 0, 0
		for _, change := range configure {
			change(config)
		}
		observeFailedPreparation(config, faults, wire)
	})
	return pool, faults, wire
}

func newPreparationFaults() (*preparationFaults, *sessionLockWire) {
	return &preparationFaults{stalled: make(chan struct{})}, &sessionLockWire{}
}

func observeFailedPreparation(config *pgxpool.Config, faults *preparationFaults, wire *sessionLockWire) {
	dial := testdb.PlaintextObserverDial(&config.ConnConfig.Config)
	config.ConnConfig.DialFunc = func(ctx context.Context, network, address string) (net.Conn, error) {
		conn, err := dial(ctx, network, address)
		if err != nil {
			return nil, err
		}
		if socket, ok := conn.(*pooledSocket); ok {
			socket.Conn = &sessionLockWireConn{Conn: &faultyPreparationConn{Conn: socket.Conn, faults: faults}, wire: wire}
			return socket, nil
		}
		return &sessionLockWireConn{Conn: &faultyPreparationConn{Conn: conn, faults: faults}, wire: wire}, nil
	}
}

func prepareOther(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	if err := pool.AcquireFunc(context.Background(), func(conn *pgxpool.Conn) error {
		_, err := conn.Conn().Prepare(context.Background(), otherPreparationName, otherPreparationSQL)
		return err
	}); err != nil {
		t.Fatalf("prepare another statement: %v", err)
	}
}

func requireOneBackend(t *testing.T, pool *pgxpool.Pool) func(when string) {
	t.Helper()
	read := func() (uint32, int64) {
		t.Helper()
		var backend uint32
		if err := pool.QueryRow(context.Background(), `select pg_backend_pid()`, pgx.QueryExecModeSimpleProtocol).Scan(&backend); err != nil {
			t.Fatalf("read the pool's backend: %v", err)
		}
		return backend, pool.Stat().NewConnsCount()
	}
	backend, dialed := read()
	return func(when string) {
		t.Helper()
		if now, dials := read(); now != backend || dials != dialed {
			t.Errorf("%s the pool runs on backend %d after %d dials, want backend %d after %d", when, now, dials, backend, dialed)
		}
	}
}

func requireFailedDescribe(t *testing.T, err error, code, message string) {
	t.Helper()
	failed, preparing := errors.AsType[*pgconn.PrepareError](err)
	refused, answered := errors.AsType[*pgconn.PgError](err)
	if !preparing || !failed.ParseComplete || !answered || refused.Code != code || !strings.Contains(refused.Message, message) {
		t.Fatalf("the statement answered %v, want its preparation to fail after its Parse with SQLSTATE %s %q", err, code, message)
	}
}

func batchTheFailedText(t *testing.T, turn string, send func(ctx context.Context, batch *pgx.Batch) pgx.BatchResults) {
	t.Helper()
	var answer int
	batch := &pgx.Batch{}
	batch.Queue(failedPreparationSQL, 1).QueryRow(func(row pgx.Row) error { return row.Scan(&answer) })
	if err := send(context.Background(), batch).Close(); err != nil || answer != 42 {
		t.Errorf("the %s batch of the failed text answered %d, %v, want 42", turn, answer, err)
	}
}

func requirePreparationsUsable(t *testing.T, pool *pgxpool.Pool, wire *sessionLockWire, sameBackend func(when string)) {
	t.Helper()
	ctx := context.Background()
	sameBackend("before the first batch")
	batchTheFailedText(t, "first", pool.SendBatch)
	sameBackend("after the first batch")

	wire.reset()
	prepareOther(t, pool)
	if frames := preparationFrames(t, wire); len(frames) != 0 {
		t.Errorf("preparing the other statement again sent %v, want nothing: it is already prepared", frames)
	}
	var answer int
	if err := pool.QueryRow(ctx, otherPreparationName, 21).Scan(&answer); err != nil || answer != 42 {
		t.Errorf("the other prepared statement answered %d, %v, want 42", answer, err)
	}
	batchTheFailedText(t, "second", pool.SendBatch)

	if err := pool.QueryRow(ctx, unpreparedStatementSQL, 6).Scan(&answer); err != nil || answer != 7 {
		t.Errorf("a statement prepared for the first time answered %d, %v, want 7", answer, err)
	}
	batchTheFailedText(t, "third", pool.SendBatch)
	sameBackend("at the end")
}

func preparationFrames(t *testing.T, wire *sessionLockWire) []string {
	t.Helper()
	var frames []string
	for _, message := range sessionLockMessages(t, wire) {
		switch message := message.(type) {
		case *pgproto3.Parse:
			frames = append(frames, "Parse "+message.Name)
		case *pgproto3.Describe:
			frames = append(frames, fmt.Sprintf("Describe %c %s", message.ObjectType, message.Name))
		case *pgproto3.Close:
			frames = append(frames, fmt.Sprintf("Close %c %s", message.ObjectType, message.Name))
		case *pgproto3.Sync:
			frames = append(frames, "Sync")
		default:
			frames = append(frames, fmt.Sprintf("%T", message))
		}
	}
	return frames
}

//nolint:paralleltest // the server's cancel must reach the database inside AbortedStatementBound, which the parallel tests' load could pass.
func TestAFailedDescribeLeavesItsBackendUsable(t *testing.T) {
	database := openEmptyTestStore(t)
	for _, row := range []struct {
		name, pool    string
		answer        []pgproto3.FrontendMessage
		timeout       string
		leaves        bool
		code, message string
	}{
		{name: "the server refuses the Describe", pool: "requests", answer: missingPreparation(), code: missingPreparationState, message: "does not exist"},
		{name: "the server refuses the Describe on a separate pool", pool: "rooms", answer: missingPreparation(), code: missingPreparationState, message: "does not exist"},
		{name: "the server's cancel ends the Describe", pool: "requests", answer: sleepingPreparation(), leaves: true, code: "57014", message: "due to user request"},
		{name: "a live client's statement timeout ends the Describe", pool: "requests", answer: sleepingPreparation(), timeout: "500ms", code: "57014", message: "due to statement timeout"},
	} {
		t.Run(row.name, func(t *testing.T) {
			opened, faults, wire := failedPreparationPool(t, database)
			pool := pooledByName(t, opened, row.pool)
			prepareOther(t, pool)
			if row.timeout != "" {
				if _, err := pool.Exec(context.Background(), "set statement_timeout = '"+row.timeout+"'"); err != nil {
					t.Fatalf("bound the session's statements: %v", err)
				}
			}
			sameBackend := requireOneBackend(t, pool)
			faults.answerDescribeWith(t, row.answer...)
			request := aborttest.Serve(t, func(ctx context.Context) error {
				var answer int
				return pool.QueryRow(ctx, failedPreparationSQL, 1).Scan(&answer)
			})
			if row.leaves {
				awaitRunning(t, database.Pool, failedPreparationSleep, false, 1, request)
				request.End()
			}
			requireFailedDescribe(t, request.Answer(t, "the statement whose Describe fails"), row.code, row.message)
			requirePreparationsUsable(t, pool, wire, sameBackend)
		})
	}
}

func TestAFailedDescribeInATransactionRecoversAtItsSavepoint(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openEmptyTestStore(t)
	if _, err := database.Pool.Exec(ctx, `create table failed_preparation_rows (id int primary key)`); err != nil {
		t.Fatalf("create the table the transaction writes: %v", err)
	}
	pool, faults, wire := failedPreparationPool(t, database)
	prepareOther(t, pool.pool)
	sameBackend := requireOneBackend(t, pool.pool)
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the transaction: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	for _, statement := range []string{`insert into failed_preparation_rows values (1)`, `savepoint kept`} {
		if _, err := tx.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	faults.answerDescribeWith(t, missingPreparation()...)
	var answer int
	requireFailedDescribe(t, tx.QueryRow(ctx, failedPreparationSQL, 1).Scan(&answer), missingPreparationState, "does not exist")
	if status := tx.Conn().PgConn().TxStatus(); tx.Conn().IsClosed() || status != 'E' {
		t.Fatalf("the failed statement left its connection closed %t with transaction status %q, want it open in a failed transaction", tx.Conn().IsClosed(), status)
	}
	if _, err := tx.Exec(ctx, `rollback to savepoint kept`); err != nil {
		t.Fatalf("roll back to the savepoint: %v", err)
	}
	batchTheFailedText(t, "transaction's", tx.SendBatch)
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the recovered transaction: %v", err)
	}
	var stored int
	if err := database.Pool.QueryRow(ctx, `select count(*) from failed_preparation_rows`).Scan(&stored); err != nil || stored != 1 {
		t.Errorf("the recovered transaction stored %d rows, %v, want the 1 it wrote before its savepoint", stored, err)
	}
	requirePreparationsUsable(t, pool.pool, wire, sameBackend)
}

type replacingPrepareTracer struct {
	starts int
	ends   []replacedPreparation
}

type replacedPreparation struct {
	start int
	err   error
}

type replacedPreparationKey struct{}

func (*replacingPrepareTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	return ctx
}

func (*replacingPrepareTracer) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (r *replacingPrepareTracer) TracePrepareStart(context.Context, *pgx.Conn, pgx.TracePrepareStartData) context.Context {
	r.starts++
	return context.WithValue(context.Background(), replacedPreparationKey{}, r.starts)
}

func (r *replacingPrepareTracer) TracePrepareEnd(ctx context.Context, _ *pgx.Conn, data pgx.TracePrepareEndData) {
	start, _ := ctx.Value(replacedPreparationKey{}).(int)
	r.ends = append(r.ends, replacedPreparation{start: start, err: data.Err})
}

func TestAFailedDescribeCostsOneCloseAndNoSecondParse(t *testing.T) {
	t.Parallel()
	database := openEmptyTestStore(t)
	for _, row := range []struct {
		name     string
		replaces bool
	}{
		{name: "the store's own tracers"},
		{name: "beside a tracer that replaces the context", replaces: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			replacing := &replacingPrepareTracer{}
			pool, faults, wire := failedPreparationPool(t, database, func(config *pgxpool.Config) {
				if row.replaces {
					config.ConnConfig.Tracer = withFailedPreparationCleanup(withArgumentRelease(withRequestTime(replacing, requestTimer{})))
				}
			})
			conn, err := pool.pool.Acquire(ctx)
			if err != nil {
				t.Fatalf("take the pool's connection: %v", err)
			}
			defer conn.Release()
			faults.answerDescribeWith(t, missingPreparation()...)
			wire.reset()
			_, err = conn.Conn().Prepare(ctx, "failed_preparation", failedPreparationSQL)
			requireFailedDescribe(t, err, missingPreparationState, "does not exist")
			want := []string{"Parse failed_preparation", "Describe S failed_preparation", "Sync", "Close S failed_preparation", "Sync"}
			if frames := preparationFrames(t, wire); !slices.Equal(frames, want) {
				t.Errorf("the failed preparation sent %q, want %q", frames, want)
			}
			if row.replaces {
				if len(replacing.ends) != 2 || replacing.ends[0].start != 1 || replacing.ends[1].start != 2 {
					t.Fatalf("the other tracer's preparations ended as %+v, want the failed one and its cleanup, each on the context it started", replacing.ends)
				}
				requireFailedDescribe(t, replacing.ends[0].err, missingPreparationState, "does not exist")
			}
			wire.reset()
			if _, err := conn.Conn().Prepare(ctx, "failed_preparation", failedPreparationSQL); err != nil {
				t.Fatalf("prepare the failed statement again: %v", err)
			}
			want = []string{"Parse failed_preparation", "Describe S failed_preparation", "Sync"}
			if frames := preparationFrames(t, wire); !slices.Equal(frames, want) {
				t.Errorf("a preparation that succeeds sent %q, want %q", frames, want)
			}
		})
	}
}

//nolint:paralleltest // it sets the process-wide accesslog.SetOutput.
func TestAFailedDescribeIsOneDatabaseCall(t *testing.T) {
	pool, faults, _ := failedPreparationPool(t, openEmptyTestStore(t))
	warmConnections(t, pool.pool, 1)
	faults.answerDescribeWith(t, missingPreparation()...)
	logged := captureRequestLines(t)
	var failed error
	serveLogged(func(_ http.ResponseWriter, r *http.Request) {
		var answer int
		failed = pool.QueryRow(r.Context(), failedPreparationSQL, 1).Scan(&answer)
	})
	requireFailedDescribe(t, failed, missingPreparationState, "does not exist")
	if calls := requestTimingsOf(t, logged)[1]; calls != 1 {
		t.Errorf("db_calls = %d, want the request's one statement: its cleanup is no statement", calls)
	}
}

func TestAConnectionWhoseFailedPreparationTheServerWillNotCloseIsRetired(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openEmptyTestStore(t)
	pool, faults, _ := failedPreparationPool(t, database)
	conn, err := pool.pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("take the pool's connection: %v", err)
	}
	backend, dialed := conn.Conn().PgConn().PID(), pool.pool.Stat().NewConnsCount()
	faults.answerDescribeWith(t, missingPreparation()...)
	faults.refuseClose.Store(true)
	var answer int
	failed := conn.QueryRow(ctx, failedPreparationSQL, 1).Scan(&answer)
	closed := conn.Conn().IsClosed()
	conn.Release()
	requireFailedDescribe(t, failed, missingPreparationState, "does not exist")
	if faults.refuseClose.Load() {
		t.Fatal("the failed preparation sent no Close, so the server refused none")
	}
	if !closed {
		t.Fatal("the connection is open after the server refused to close its failed preparation, want it retired")
	}
	aborttest.RequireBackendGone(t, database.Pool, backend)
	batchTheFailedText(t, "next", pool.pool.SendBatch)
	if next, dials := backendRunning(t, pool.pool), pool.pool.Stat().NewConnsCount(); next == backend || dials != dialed+1 {
		t.Errorf("the next batch ran on backend %d after %d dials, want another than %d after %d", next, dials, backend, dialed+1)
	}
}

//nolint:paralleltest // it measures the cleanup's bound, which the parallel tests' load could pass.
func TestAFailedPreparationsCleanupEndsAtItsBound(t *testing.T) {
	database := openEmptyTestStore(t)
	pool, faults, _ := failedPreparationPool(t, database)
	backend := backendRunning(t, pool.pool)
	faults.answerDescribeWith(t, missingPreparation()...)
	faults.stallClose.Store(true)
	var closed bool
	request := aborttest.Serve(t, func(ctx context.Context) error {
		conn, err := pool.pool.Acquire(ctx)
		if err != nil {
			return err
		}
		defer conn.Release()
		var answer int
		err = conn.QueryRow(ctx, failedPreparationSQL, 1).Scan(&answer)
		closed = conn.Conn().IsClosed()
		return err
	})
	testwait.Receive(t, "the Close of the failed preparation", faults.stalled)
	stalled := time.Now()
	request.End()
	err := request.Answer(t, "the statement whose cleanup goes unanswered")
	if took := time.Since(stalled); took < AbortedStatementBound-500*time.Millisecond || took >= AbortedStatementBound+time.Second {
		t.Errorf("the statement answered %s after its cleanup stalled, want the one bound of %s", took.Round(time.Millisecond), AbortedStatementBound)
	}
	requireFailedDescribe(t, err, missingPreparationState, "does not exist")
	if !closed {
		t.Error("the connection is open after its cleanup went unanswered, want it retired")
	}
	aborttest.RequireBackendGone(t, database.Pool, backend)
	batchTheFailedText(t, "next", pool.pool.SendBatch)
}

//nolint:paralleltest // the cancel must reach the database inside AbortedStatementBound, which the parallel tests' load could pass.
func TestADescribeThatTimesOutAsItsClientLeavesClosesItsConnection(t *testing.T) {
	database := openEmptyTestStore(t)
	proxy := aborttest.NewCancelProxy(t, database.Pool.Config().ConnConfig, aborttest.RelayCancelClose, nil, AbortedStatementBound)
	pool, faults, _ := failedPreparationPool(t, database, proxy.Carries(1))
	if _, err := pool.pool.Exec(context.Background(), `set statement_timeout = '1s'`); err != nil {
		t.Fatalf("bound the session's statements: %v", err)
	}
	dialed := pool.pool.Stat().NewConnsCount()
	faults.answerDescribeWith(t, sleepingPreparation()...)
	request := aborttest.Serve(t, func(ctx context.Context) error {
		var answer int
		return pool.QueryRow(ctx, failedPreparationSQL, 1).Scan(&answer)
	})
	awaitRunning(t, database.Pool, failedPreparationSleep, false, 1, request)
	request.End()
	held := testwait.Receive(t, "the server's cancel at the proxy", proxy.Held)
	awaitIdle(t, database.Pool, held.PID)
	proxy.Forward(t, held)
	requireFailedDescribe(t, request.Answer(t, "the statement whose Describe timed out"), "57014", "due to statement timeout")
	aborttest.RequireBackendGone(t, database.Pool, held.PID)
	batchTheFailedText(t, "next", pool.pool.SendBatch)
	if next, dials := backendRunning(t, pool.pool), pool.pool.Stat().NewConnsCount(); next == held.PID || dials != dialed+1 {
		t.Errorf("the next batch ran on backend %d after %d dials, want another than %d after %d", next, dials, held.PID, dialed+1)
	}
}

//nolint:paralleltest // the probe must return at its 250 ms deadline, before the detached cleanup's 3 s bound.
func TestAFailedHealthDescribeKeepsItsOriginalDeadline(t *testing.T) {
	const bound = 250 * time.Millisecond
	database := openEmptyTestStore(t)
	if _, err := database.Pool.Exec(context.Background(), `create table schema_migrations (version bigint)`); err != nil {
		t.Fatalf("create the health probe's table: %v", err)
	}
	pool, faults, _ := failedPreparationPool(t, database)
	health := pooledByName(t, pool, "health")
	backend := backendRunning(t, health)
	dialed := health.Stat().NewConnsCount()
	faults.answerDescribeWith(t, missingPreparation()...)
	faults.stallClose.Store(true)
	started := time.Now()
	_, err := pool.HealthyWithin(context.Background(), bound)
	elapsed := time.Since(started)
	select {
	case <-faults.stalled:
	default:
		t.Fatal("the health probe did not reach its failed Describe's Close")
	}
	requireFailedDescribe(t, err, missingPreparationState, "does not exist")
	if elapsed < bound || elapsed >= time.Second {
		t.Errorf("the failed health probe answered after %s, want its original %s deadline and before 1 s", elapsed, bound)
	}
	aborttest.RequireBackendGone(t, database.Pool, backend)
	if version, err := pool.HealthyWithin(context.Background(), time.Second); err != nil || version != 0 {
		t.Fatalf("the next health probe answered %d, %v, want 0 on a new connection", version, err)
	}
	if next, dials := backendRunning(t, health), health.Stat().NewConnsCount(); next == backend || dials != dialed+1 {
		t.Errorf("the next health probe uses backend %d after %d dials, want another than %d after %d", next, dials, backend, dialed+1)
	}
}

type preparationTLSShutdown struct {
	net.Conn
	blocked net.Conn
	stall   atomic.Bool
}

func (c *preparationTLSShutdown) Write(b []byte) (int, error) {
	if c.stall.Load() {
		return c.blocked.Write(b)
	}
	return c.Conn.Write(b)
}

func (c *preparationTLSShutdown) SetDeadline(at time.Time) error {
	_ = c.blocked.SetDeadline(at)
	return c.Conn.SetDeadline(at)
}

func (c *preparationTLSShutdown) SetWriteDeadline(at time.Time) error {
	_ = c.blocked.SetWriteDeadline(at)
	return c.Conn.SetWriteDeadline(at)
}

func (c *preparationTLSShutdown) Close() error {
	_ = c.blocked.Close()
	return c.Conn.Close()
}

//nolint:paralleltest // a refused cleanup must retire before 4 s even when TLS close_notify would wait 5 s.
func TestARefusedPreparationCloseCannotWaitForTLSShutdown(t *testing.T) {
	database := openEmptyTestStore(t)
	serverTLS, roots := abortTestCertificates(t)
	proxy := aborttest.NewCancelProxy(t, database.Pool.Config().ConnConfig, aborttest.CloseCancelAtOnce, serverTLS, AbortedStatementBound)
	faults, _ := newPreparationFaults()
	var transport *preparationTLSShutdown
	pool := abortPool(t, database, func(config *pgxpool.Config) {
		proxy.Carries(1)(config)
		config.ConnConfig.TLSConfig = &tls.Config{RootCAs: roots, ServerName: "localhost"}
		dial := config.ConnConfig.DialFunc
		config.ConnConfig.DialFunc = func(ctx context.Context, network, address string) (net.Conn, error) {
			conn, err := dial(ctx, network, address)
			if err != nil {
				return nil, err
			}
			blocked, unread := net.Pipe()
			t.Cleanup(func() { _ = unread.Close() })
			transport = &preparationTLSShutdown{Conn: conn, blocked: blocked}
			return transport, nil
		}
		build := config.ConnConfig.BuildFrontend
		config.ConnConfig.BuildFrontend = func(r io.Reader, w io.Writer) *pgproto3.Frontend {
			return build(r, &faultyPreparationConn{Conn: w.(net.Conn), faults: faults})
		}
	})
	conn, err := pool.pool.Acquire(context.Background())
	if err != nil {
		t.Fatalf("take the TLS connection: %v", err)
	}
	defer conn.Release()
	if _, secured := conn.Conn().PgConn().Conn().(*tls.Conn); !secured {
		t.Fatal("the connection hides its concrete TLS transport from pgx")
	}
	backend := conn.Conn().PgConn().PID()
	faults.terminate = func() { transport.stall.Store(true) }
	faults.answerDescribeWith(t, missingPreparation()...)
	faults.refuseClose.Store(true)
	started := time.Now()
	var answer int
	err = conn.QueryRow(context.Background(), failedPreparationSQL, 1).Scan(&answer)
	elapsed := time.Since(started)
	requireFailedDescribe(t, err, missingPreparationState, "does not exist")
	if faults.refuseClose.Load() {
		t.Fatal("the failed preparation sent no Close, so the server refused none")
	}
	if !conn.Conn().IsClosed() {
		t.Fatal("the TLS connection is open after its cleanup was refused")
	}
	if elapsed >= AbortedStatementBound+time.Second {
		t.Errorf("the refused cleanup answered after %s, want retirement within %s without a fresh TLS shutdown wait", elapsed, AbortedStatementBound)
	}
	select {
	case <-conn.Conn().PgConn().CleanupDone():
	default:
		t.Error("the refused cleanup answered before its transport closed")
	}
	aborttest.RequireBackendGone(t, database.Pool, backend)
}
