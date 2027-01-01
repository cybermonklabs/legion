package pgmigrate

import (
	"context"
	"errors"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testpg"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testport"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

type restoreForwarder struct {
	addr    *net.TCPAddr
	stopped chan struct{}
	close   sync.Once
	wg      sync.WaitGroup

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
				<-f.stopped
				return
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
	listener, err := testport.ListenLoopback()
	if err != nil {
		t.Fatal(err)
	}
	f := &restoreForwarder{
		addr:    listener.Addr().(*net.TCPAddr),
		stopped: make(chan struct{}),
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
		testwait.Returns(t, "the restore forwarder's goroutines to end", f.wg.Wait)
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

func heldStatementRestore(t *testing.T, ctx context.Context, locking Locking) (context.Context, <-chan error) {
	t.Helper()
	dsn := testpg.URL(t)
	forwarder, stop := startRestoreForwarder(t, dsn)
	config, err := pgx.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	config.Host, config.Port = forwarder.addr.IP.String(), uint16(forwarder.addr.Port)
	config.TLSConfig, config.Fallbacks = nil, nil
	migration := indexMigration()
	restore := make(chan context.Context, 1)
	config.Tracer = &holdAtStatementRestore{forwarder: forwarder, statement: migration.SQL, restore: restore}
	conn, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		t.Fatalf("connect through the restore forwarder: %v", err)
	}
	t.Cleanup(func() { conn.Close(context.Background()) })
	done := make(chan error, 1)
	finished := make(chan struct{})
	go func() {
		defer close(finished)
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
	return testwait.Receive(t, "the traced restore context", restore), done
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
	if !errors.As(err, &statementErr) || statementErr.Code != pgerrcode.UndefinedTable {
		t.Fatalf("ExecNonTransactional returned %v, want the original undefined_table (42P01) error", err)
	}
}

func requireRestoreDeadline(t *testing.T, err error) {
	t.Helper()
	if !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), "restore role") {
		t.Fatalf("ExecNonTransactional returned %v, want the role restore's deadline error, not caller cancellation", err)
	}
}

// If this test fails because it is brittle, delete it.
func TestExecNonTransactionalBoundsTheRestoreAfterAFailedStatement(t *testing.T) {
	t.Parallel()
	ctx, cancelCaller := context.WithCancel(context.Background())
	t.Cleanup(cancelCaller)
	fake := clocktest.New(time.Unix(0, 0).UTC())
	restore, done := heldStatementRestore(t, ctx, Locking{Clock: fake})
	cancelCaller()
	requireRestorePending(t, restore, done)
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

func TestExecIndexBuildOutlivingCancelRebuildsAndRestoresAfterCancellation(t *testing.T) {
	t.Parallel()
	background := testwait.Context(t)
	conn := connect(t, background, testpg.URL(t))
	if _, err := conn.Exec(background, "create table things (kind text); insert into things values ('same'), ('same'); set lock_timeout = '123ms'"); err != nil {
		t.Fatal(err)
	}
	leftover := leaveInvalidIndex(t, background, conn, "things_kind", "things", "kind")
	build := IndexBuild{Name: "things_kind build", Schema: "public", Table: "things", Index: "things_kind", Definition: "(kind)"}
	ctx, endCtx := context.WithCancel(background)
	defer endCtx()
	locking := Locking{Clock: clocktest.New(time.Unix(0, 0).UTC())}
	sent := 0
	if err := locking.ExecIndexBuildOutlivingCancel(ctx, conn, build, nil, func() {
		sent++
		endCtx()
	}); err != nil {
		t.Fatalf("the build whose context ended at send returned %v, want nil", err)
	}
	if ctx.Err() == nil {
		t.Fatal("ctx did not end at the statement's send: the test proves nothing")
	}
	built := indexState(t, background, conn, "things_kind")
	if !built.Index || !built.Valid || built.Table != "things" || built.OID == leftover.OID {
		t.Fatalf("things_kind = %+v, want a new valid index on things, replacing %+v", built, leftover)
	}
	var lockTimeout string
	if err := conn.QueryRow(background, "show lock_timeout").Scan(&lockTimeout); err != nil {
		t.Fatal(err)
	}
	if lockTimeout != "123ms" {
		t.Fatalf("lock_timeout after the build = %q, want the session's own 123ms given back", lockTimeout)
	}
	if err := locking.ExecIndexBuildOutlivingCancel(background, conn, build, nil, func() { sent++ }); err != nil {
		t.Fatalf("rerun the build: %v", err)
	}
	if got := indexState(t, background, conn, "things_kind"); got != built || sent != 2 {
		t.Errorf("rerun left %+v after %d total sends, want the same index %+v and one send per run", got, sent, built)
	}
}
