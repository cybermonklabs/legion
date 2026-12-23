package pgmigrate

import (
	"context"
	"errors"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testpg"
	"github.com/sjawhar/envoy/internal/testport/testloopback"
	"github.com/sjawhar/envoy/internal/testwait"
)

// restoreForwarder holds the first client bytes read after arm, without discarding them or
// closing either connection. release forwards that chunk and every later byte unchanged.
// Unlike stallingForwarder, it can resume an explicitly unbounded restore.
type restoreForwarder struct {
	addr     *net.TCPAddr
	released chan struct{}
	stopped  chan struct{}
	once     sync.Once
	close    sync.Once
	wg       sync.WaitGroup

	mu      sync.Mutex
	armed   bool
	held    bool
	closing bool
	conns   []net.Conn
}

func (f *restoreForwarder) arm() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.armed = true
}

func (f *restoreForwarder) holding() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.held
}

func (f *restoreForwarder) release() { f.once.Do(func() { close(f.released) }) }

func (f *restoreForwarder) track(conn net.Conn) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.closing {
		conn.Close()
		return false
	}
	f.conns = append(f.conns, conn)
	return true
}

func (f *restoreForwarder) pump(dst, src net.Conn, fromClient bool) {
	defer f.wg.Done()
	buf := make([]byte, 16*1024)
	for {
		n, err := src.Read(buf)
		if n > 0 {
			f.mu.Lock()
			hold := fromClient && f.armed
			if hold {
				f.held = true
			}
			f.mu.Unlock()
			if hold {
				select {
				case <-f.released:
				case <-f.stopped:
					return
				}
			}
			if _, writeErr := dst.Write(buf[:n]); writeErr != nil {
				return
			}
		}
		if err != nil {
			return
		}
	}
}

func startRestoreForwarder(t *testing.T, dsn string) (*restoreForwarder, func()) {
	t.Helper()
	config, err := pgx.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	network, address := pgconn.NetworkAddress(config.Host, config.Port)
	listener, err := testloopback.ListenLoopback()
	if err != nil {
		t.Fatal(err)
	}
	f := &restoreForwarder{
		addr:     listener.Addr().(*net.TCPAddr),
		released: make(chan struct{}),
		stopped:  make(chan struct{}),
	}
	stop := func() {
		f.close.Do(func() {
			listener.Close()
			f.mu.Lock()
			defer f.mu.Unlock()
			f.closing = true
			close(f.stopped)
			for _, conn := range f.conns {
				conn.Close()
			}
		})
		testwait.Returns(t, "the releasable restore forwarder's goroutines to end", f.wg.Wait)
	}
	t.Cleanup(stop)
	f.wg.Add(1)
	go func() {
		defer f.wg.Done()
		for {
			client, err := listener.Accept()
			if err != nil {
				return
			}
			if !f.track(client) {
				return
			}
			server, err := net.Dial(network, address)
			if err != nil {
				t.Errorf("dial the test database: %v", err)
				client.Close()
				return
			}
			if !f.track(server) {
				return
			}
			f.wg.Add(2)
			go f.pump(server, client, true)
			go f.pump(client, server, false)
		}
	}()
	return f, stop
}

// holdAtStatementRestore traces only this connection's calling goroutine. PinSession's role
// reset cannot arm the forwarder: the migration statement must have finished first, successfully
// or otherwise. The captured context lets the test read cancellation without a scheduling sleep.
type holdAtStatementRestore struct {
	forwarder   *restoreForwarder
	statement   string
	inStatement bool
	finished    bool
	restore     chan context.Context
}

func (s *holdAtStatementRestore) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	s.inStatement = data.SQL == s.statement
	if s.finished && data.SQL == "select set_config($1, $2, false)" && len(data.Args) == 2 && data.Args[0] == "role" {
		s.forwarder.arm()
		s.restore <- ctx
	}
	return ctx
}

func (s *holdAtStatementRestore) TraceQueryEnd(_ context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) {
	if s.inStatement {
		s.finished = true
	}
}

// heldStatementRestore starts one real migration on a clean database and returns only once
// bytes of its role restore are trapped. With sent, it runs the migration as a build that outlives
// ctx (ExecNonTransactionalOutlivingCancel), calling sent just before the statement is sent.
// Cleanup stops the transport and joins the caller before closing pgx, including when a behavioral
// assertion fails with the restore still in flight.
func heldStatementRestore(t *testing.T, ctx context.Context, locking Locking, success bool, sent func()) (*restoreForwarder, context.Context, <-chan error) {
	t.Helper()
	dsn := testpg.URL(t)
	forwarder, stop := startRestoreForwarder(t, dsn)
	config, err := pgx.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	config.Host, config.Port = forwarder.addr.IP.String(), uint16(forwarder.addr.Port)
	// Neither TLS nor a fallback can hide or bypass this test's loopback transport.
	config.TLSConfig, config.Fallbacks = nil, nil
	migration := indexMigration()
	restore := make(chan context.Context, 1)
	config.Tracer = &holdAtStatementRestore{forwarder: forwarder, statement: migration.SQL, restore: restore}
	conn, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		t.Fatalf("connect through the restore forwarder: %v", err)
	}
	t.Cleanup(func() { conn.Close(context.Background()) })
	if success {
		if _, err := conn.Exec(ctx, "create table things (kind text)"); err != nil {
			t.Fatal(err)
		}
	}
	done := make(chan error, 1)
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		if sent != nil {
			done <- locking.ExecNonTransactionalOutlivingCancel(ctx, conn, migration, nil, sent)
			return
		}
		done <- locking.ExecNonTransactional(ctx, conn, migration, nil)
	}()
	t.Cleanup(func() {
		stop()
		testwait.Receive(t, "ExecNonTransactional to end after its transport closes", finished)
	})
	testwait.Until(t, "the forwarder to trap bytes of the statement's role restore", func() (bool, bool) {
		held := forwarder.holding()
		select {
		case err := <-done:
			t.Fatalf("ExecNonTransactional returned %v before its restore was held", err)
		default:
		}
		return held, held
	})
	return forwarder, testwait.Receive(t, "the traced restore context", restore), done
}

func requireRestorePending(t *testing.T, restore context.Context, done <-chan error) {
	t.Helper()
	if err := restore.Err(); err != nil {
		returned := testwait.Receive(t, "the restore that ended before its configured bound", done)
		t.Fatalf("restore context ended with %v before its configured bound or release; ExecNonTransactional returned %v", err, returned)
	}
	select {
	case err := <-done:
		t.Fatalf("ExecNonTransactional returned %v while restoration must remain held", err)
	default:
	}
}

func requireUndefinedTable(t *testing.T, err error) {
	t.Helper()
	var statementErr *pgconn.PgError
	if !errors.As(err, &statementErr) || statementErr.Code != "42P01" {
		t.Fatalf("ExecNonTransactional returned %v, want the original undefined_table (42P01) error", err)
	}
}

func requireRestoreDeadline(t *testing.T, err error) {
	t.Helper()
	if !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), "restore role") {
		t.Fatalf("ExecNonTransactional returned %v, want the role restore's deadline error, not caller cancellation", err)
	}
}

func TestExecNonTransactionalBoundsTheRestoreAfterAFailedStatement(t *testing.T) {
	t.Parallel()
	ctx, cancelCaller := context.WithCancel(context.Background())
	t.Cleanup(cancelCaller)
	fake := clocktest.New(time.Unix(0, 0).UTC())
	_, restore, done := heldStatementRestore(t, ctx, Locking{Clock: fake}, false, nil)
	cancelCaller()
	requireRestorePending(t, restore, done)
	// Independent of diagnosisCleanupTimeout: changing the production duration must fail here.
	const bound = time.Second
	if armed := fake.Armed(); len(armed) != 1 || !armed[0].Equal(fake.Now().Add(bound)) {
		t.Fatalf("failed restore armed %v at %v, want only its detached +1s deadline", armed, fake.Now())
	}
	fake.Advance(bound / 2)
	requireRestorePending(t, restore, done)
	fake.Advance(bound / 2)
	err := testwait.Receive(t, "the failed statement's restore to end at +1s", done)
	requireUndefinedTable(t, err)
	requireRestoreDeadline(t, err)
	t.Logf("caller cancellation ignored; at +1s: %v", err)
}

func TestExecNonTransactionalKeepsExplicitDeadlineOnRestore(t *testing.T) {
	t.Parallel()
	const bound = 3 * time.Second
	for _, row := range []struct {
		name    string
		success bool
		finite  bool
	}{
		{name: "success/finite", success: true, finite: true},
		{name: "failed/finite", finite: true},
		{name: "success/unbounded", success: true},
		{name: "failed/unbounded"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx, cancelCaller := context.WithCancel(context.Background())
			t.Cleanup(cancelCaller)
			fake := clocktest.New(time.Unix(0, 0).UTC())
			deadline := clock.DeadlineAt(time.Time{}, false)
			if row.finite {
				deadline = clock.DeadlineAt(fake.Now().Add(bound), true)
			}
			forwarder, restore, done := heldStatementRestore(t, ctx, Locking{Clock: fake, Deadline: deadline}, row.success, nil)
			cancelCaller()
			requireRestorePending(t, restore, done)
			if row.finite {
				if armed := fake.Armed(); len(armed) != 1 || !armed[0].Equal(fake.Now().Add(bound)) {
					t.Fatalf("explicit finite restore armed %v, want only +3s, not +1s", armed)
				}
				fake.Advance(time.Second)
				requireRestorePending(t, restore, done)
				fake.Advance(bound - time.Second)
				err := testwait.Receive(t, "the explicit finite restore to end at +3s", done)
				requireRestoreDeadline(t, err)
				if !row.success {
					requireUndefinedTable(t, err)
				}
				t.Logf("caller cancellation and +1s left restore pending; at +3s: %v", err)
				return
			}
			if armed := fake.Armed(); len(armed) != 0 {
				t.Fatalf("explicit unbounded restore armed cleanup timers: %v", armed)
			}
			fake.Advance(10 * time.Second)
			requireRestorePending(t, restore, done)
			forwarder.release()
			err := testwait.Receive(t, "the explicit unbounded restore to finish after release", done)
			if row.success {
				if err != nil {
					t.Fatalf("successful statement after restore release: %v", err)
				}
			} else {
				requireUndefinedTable(t, err)
				if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || strings.Contains(err.Error(), "restore") {
					t.Fatalf("failed statement after restore release returned %v, want only the original 42P01 error", err)
				}
			}
			t.Logf("no cleanup timer; caller cancellation and +10s left restore pending; after release: %v", err)
		})
	}
}

// A build whose ctx ends once its statement is sent (ExecNonTransactionalOutlivingCancel, as
// Dispatch's search index build at a shutdown) builds its index and gives the session's settings
// back, answering nil: its restore runs on ctx without its cancellation. A restore on ctx would
// answer ctx's end over a valid index, and store.Store would log every such build as one that
// built its index and then failed.
func TestExecNonTransactionalOutlivingCancelRestoresAfterItsContextEnds(t *testing.T) {
	t.Parallel()
	background := context.Background()
	conn := connect(t, background, testpg.URL(t))
	if _, err := conn.Exec(background, "create table things (kind text); set lock_timeout = '123ms'"); err != nil {
		t.Fatal(err)
	}
	ctx, endCtx := context.WithCancel(background)
	defer endCtx()
	locking := Locking{Clock: clocktest.New(time.Unix(0, 0).UTC())}
	if err := locking.ExecNonTransactionalOutlivingCancel(ctx, conn, indexMigration(), nil, endCtx); err != nil {
		t.Fatalf("ExecNonTransactionalOutlivingCancel whose ctx ended once its statement was sent = %v, want nil", err)
	}
	if ctx.Err() == nil {
		t.Fatal("ctx did not end at the statement's send: the test proves nothing")
	}
	if got := indexState(t, background, conn, "things_kind"); !got.Index || !got.Valid {
		t.Fatalf("things_kind = %+v, want a valid index", got)
	}
	var lockTimeout string
	if err := conn.QueryRow(background, "show lock_timeout").Scan(&lockTimeout); err != nil {
		t.Fatal(err)
	}
	if lockTimeout != "123ms" {
		t.Fatalf("lock_timeout after the build = %q, want the session's own 123ms given back", lockTimeout)
	}
}

// That restore keeps its detached one-second bound on l's Clock (diagnosisCleanupTimeout): a
// build that outlived ctx is no migration whose version waits for the restore, so a restore that
// never answers ends there, and the build answers the restore's deadline.
func TestExecNonTransactionalOutlivingCancelBoundsItsRestore(t *testing.T) {
	t.Parallel()
	ctx, endCtx := context.WithCancel(context.Background())
	t.Cleanup(endCtx)
	fake := clocktest.New(time.Unix(0, 0).UTC())
	_, restore, done := heldStatementRestore(t, ctx, Locking{Clock: fake}, true, endCtx)
	if ctx.Err() == nil {
		t.Fatal("ctx did not end at the statement's send: the test proves nothing")
	}
	requireRestorePending(t, restore, done)
	// Independent of diagnosisCleanupTimeout: changing the production duration must fail here.
	const bound = time.Second
	if armed := fake.Armed(); len(armed) != 1 || !armed[0].Equal(fake.Now().Add(bound)) {
		t.Fatalf("the outlived build's restore armed %v at %v, want only its detached +1s deadline", armed, fake.Now())
	}
	fake.Advance(bound / 2)
	requireRestorePending(t, restore, done)
	fake.Advance(bound / 2)
	err := testwait.Receive(t, "the outlived build's restore to end at +1s", done)
	requireRestoreDeadline(t, err)
}
