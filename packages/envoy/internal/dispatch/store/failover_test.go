package store

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/retry"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// testRelay is a TCP relay between a test's pool and its Postgres server. It forwards each
// connection's bytes both ways until the test freezes the connections it holds (freeze), which
// then forward nothing and stay open, as connections to a primary a failover stopped without a
// reset do; a connection made later forwards as before. Armed (armCut), it holds the server's
// answer to the next statement that completes, and closes that connection at the answer's
// ReadyForQuery, so the statement has committed and its client reads no answer of it.
type testRelay struct {
	listener net.Listener
	target   string
	mu       sync.Mutex
	pipes    []*relayPipe
	armed    bool
	cuts     chan struct{}
}

type relayPipe struct {
	client, server net.Conn
	frozen         atomic.Bool
}

func startRelay(t *testing.T, target string) *testRelay {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen for the relay: %v", err)
	}
	relay := &testRelay{listener: listener, target: target, cuts: make(chan struct{}, 1)}
	go relay.accept()
	t.Cleanup(func() {
		_ = listener.Close()
		relay.mu.Lock()
		defer relay.mu.Unlock()
		for _, pipe := range relay.pipes {
			_ = pipe.client.Close()
			_ = pipe.server.Close()
		}
	})
	return relay
}

func (r *testRelay) accept() {
	for {
		client, err := r.listener.Accept()
		if err != nil {
			return
		}
		server, err := net.Dial("tcp", r.target)
		if err != nil {
			_ = client.Close()
			continue
		}
		pipe := &relayPipe{client: client, server: server}
		r.mu.Lock()
		r.pipes = append(r.pipes, pipe)
		r.mu.Unlock()
		go r.forward(pipe)
		go r.answer(pipe)
	}
}

// forward copies the client's bytes to the server, dropping them while the pipe is frozen.
func (r *testRelay) forward(pipe *relayPipe) {
	defer pipe.close()
	buffer := make([]byte, 32<<10)
	for {
		n, err := pipe.client.Read(buffer)
		if n > 0 && !pipe.frozen.Load() {
			if _, err := pipe.server.Write(buffer[:n]); err != nil {
				return
			}
		}
		if err != nil {
			return
		}
	}
}

// answer copies the server's messages to the client, one message at a time, dropping them while
// the pipe is frozen and holding them while the relay is armed (armCut).
func (r *testRelay) answer(pipe *relayPipe) {
	defer pipe.close()
	reader := bufio.NewReader(pipe.server)
	var held []byte
	completed := false
	for {
		header := make([]byte, 5)
		if _, err := io.ReadFull(reader, header); err != nil {
			return
		}
		message := make([]byte, 1+int(binary.BigEndian.Uint32(header[1:])))
		copy(message, header)
		if _, err := io.ReadFull(reader, message[5:]); err != nil {
			return
		}
		if pipe.frozen.Load() {
			continue
		}
		r.mu.Lock()
		armed := r.armed
		r.mu.Unlock()
		if !armed && held == nil {
			if _, err := pipe.client.Write(message); err != nil {
				return
			}
			continue
		}
		held = append(held, message...)
		switch message[0] {
		case 'C':
			completed = true
		case 'Z':
			if completed && r.takeCut() {
				r.cuts <- struct{}{}
				return
			}
			if _, err := pipe.client.Write(held); err != nil {
				return
			}
			held, completed = nil, false
		}
	}
}

func (r *testRelay) takeCut() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	armed := r.armed
	r.armed = false
	return armed
}

func (r *testRelay) armCut() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.armed = true
}

func (r *testRelay) freeze() {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, pipe := range r.pipes {
		pipe.frozen.Store(true)
	}
}

func (p *relayPipe) close() {
	_ = p.client.Close()
	_ = p.server.Close()
}

// openedStore is a store Open opens on a database of the test's own at the newest schema, and that
// database's URL.
func openedStore(t *testing.T) (*Store, string) {
	t.Helper()
	databaseURL := latestTemplateCopy(t)
	store, err := Open(context.Background(), databaseURL)
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	t.Cleanup(func() {
		testwait.Returns(t, "every connection of the store's pool to come back, so the pool closes", store.Pool.Close)
	})
	return store, databaseURL
}

// relayedStore is openedStore with the store's connections made through a relay of the test's own
// (testRelay), and the database's URL past the relay.
func relayedStore(t *testing.T) (*Store, *testRelay, string) {
	t.Helper()
	databaseURL := latestTemplateCopy(t)
	relayed, err := url.Parse(databaseURL)
	if err != nil {
		t.Fatal("the test database URL does not parse")
	}
	if relayed.Port() == "" {
		t.Skip("the test database is reached by no TCP port a relay can stand in front of")
	}
	relay := startRelay(t, relayed.Host)
	relayed.Host = relay.listener.Addr().String()
	query := relayed.Query()
	query.Set("sslmode", "disable")
	relayed.RawQuery = query.Encode()
	store, err := Open(context.Background(), relayed.String())
	if err != nil {
		t.Fatalf("open the store through the relay: %v", err)
	}
	t.Cleanup(func() {
		testwait.Returns(t, "every connection of the relayed pool to come back, so the pool closes", store.Pool.Close)
	})
	return store, relay, databaseURL
}

// loggedPool has store's pool write its lines of work it runs again (rerun) to the buffer it
// answers.
func loggedPool(store *Store) *logtest.Buffer {
	logs := &logtest.Buffer{}
	store.Pool.logger = slog.New(slog.NewJSONHandler(logs, nil))
	return logs
}

// directConn is a connection of the test's own to databaseURL, past any relay and any pool.
func directConn(t *testing.T, databaseURL string) *pgx.Conn {
	t.Helper()
	conn, err := pgx.Connect(context.Background(), databaseURL)
	if err != nil {
		t.Fatalf("connect to the test database: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	return conn
}

// terminateBackend ends the backend pid on admin and waits until pg_stat_activity lists it no more.
func terminateBackend(t *testing.T, admin *pgx.Conn, pid uint32) {
	t.Helper()
	var terminated bool
	if err := admin.QueryRow(context.Background(), `select pg_terminate_backend($1)`, int32(pid)).Scan(&terminated); err != nil || !terminated {
		t.Fatalf("terminate backend %d: %t, %v", pid, terminated, err)
	}
	testwait.Until(t, fmt.Sprintf("backend %d to leave pg_stat_activity", pid), func() (bool, bool) {
		var present bool
		if err := admin.QueryRow(context.Background(), `select exists (select from pg_stat_activity where pid = $1)`, int32(pid)).Scan(&present); err != nil {
			t.Fatalf("read whether backend %d runs: %v", pid, err)
		}
		return !present, !present
	})
}

// terminateWhileRunning waits until a backend of admin's database runs statement, ends it, and
// answers its pid.
func terminateWhileRunning(t *testing.T, admin *pgx.Conn, statement string) uint32 {
	t.Helper()
	pid := testwait.Until(t, "the statement to run: "+statement, func() (uint32, bool) {
		var pid int32
		err := admin.QueryRow(context.Background(), `select pid from pg_stat_activity
			where datname = current_database() and state = 'active' and query = $1 and pid <> pg_backend_pid()`, statement).Scan(&pid)
		if errors.Is(err, pgx.ErrNoRows) {
			return 0, false
		}
		if err != nil {
			t.Fatalf("read the statement's backend: %v", err)
		}
		return uint32(pid), true
	})
	terminateBackend(t, admin, pid)
	return pid
}

// rerunLines is each line the pool wrote of work it ran again, decoded.
func rerunLines(t *testing.T, logs *logtest.Buffer) (retries, ends []map[string]any) {
	t.Helper()
	for _, line := range logtest.JSONLines(t, logs.String()) {
		switch line["msg"] {
		case FailoverRetryLine:
			retries = append(retries, line)
		case FailoverEndLine:
			ends = append(ends, line)
		}
	}
	return retries, ends
}

// requireRanAgain holds logs to one run again of the work named work, a read whose first run was
// cut with code, and to its end with outcome after two runs.
func requireRanAgain(t *testing.T, logs *logtest.Buffer, work, code, outcome string) {
	t.Helper()
	retries, ends := rerunLines(t, logs)
	if len(retries) != 1 || len(ends) != 1 {
		t.Fatalf("the pool wrote %d lines of a run again and %d of its end, want one of each:\n%s", len(retries), len(ends), logs.String())
	}
	retry, end := retries[0], ends[0]
	if retry["work"] != work || retry["read"] != true || retry["code"] != code || retry["attempt"] != float64(2) || retry["path"] == "" {
		t.Errorf("the line of the run again reads %v; want work %q, read true, code %q, attempt 2 and the caller's path", retry, work, code)
	}
	if end["outcome"] != outcome || end["attempts"] != float64(2) || end["work"] != work {
		t.Errorf("the end line reads %v; want work %q, outcome %q after 2 runs", end, work, outcome)
	}
}

// A read-only transaction whose backend a failover ends while it reads runs again from its begin
// on a new connection, and answers: RunReadOnly ran its read twice, the second time on another
// backend, and the pool wrote one line of the run again and one of its answer.
func TestARunReadOnlyTransactionCutWhileItReadsRunsAgainAndAnswers(t *testing.T) {
	t.Parallel()
	store, databaseURL := openedStore(t)
	logs := loggedPool(store)
	admin := directConn(t, databaseURL)
	var backends []uint32
	var answer int
	err := store.Pool.RunReadOnly(context.Background(), pgx.TxOptions{IsoLevel: pgx.RepeatableRead}, func(tx pgx.Tx) error {
		backends = append(backends, tx.Conn().PgConn().PID())
		if len(backends) == 1 {
			terminateBackend(t, admin, backends[0])
		}
		return tx.QueryRow(context.Background(), `select 42`).Scan(&answer)
	})
	if err != nil {
		t.Fatalf("the read-only transaction cut while it read answered %v; want it run again and answered", err)
	}
	if len(backends) != 2 || backends[0] == backends[1] || answer != 42 {
		t.Fatalf("the read ran on backends %v and answered %d; want two runs on two backends and 42", backends, answer)
	}
	requireRanAgain(t, logs, workReadOnly, "57P01", FailoverAnswered)
}

// A lone read whose backend a failover ends while it runs runs again on a new connection and
// answers, whichever way the pool sends it: a row, rows, a statement alone and a batch.
func TestALoneReadCutWhileItRunsRunsAgainAndAnswers(t *testing.T) {
	t.Parallel()
	for name, read := range map[string]func(ctx context.Context, pool *Pool, statement string) (int, error){
		"query row": func(ctx context.Context, pool *Pool, statement string) (int, error) {
			var answer int
			err := pool.QueryRow(ctx, statement).Scan(&answer)
			return answer, err
		},
		"query": func(ctx context.Context, pool *Pool, statement string) (int, error) {
			rows, err := pool.Query(ctx, statement)
			if err != nil {
				return 0, err
			}
			answers, err := pgx.CollectRows(rows, pgx.RowTo[int])
			if err != nil || len(answers) != 1 {
				return 0, fmt.Errorf("%d rows: %w", len(answers), err)
			}
			return answers[0], nil
		},
		"exec": func(ctx context.Context, pool *Pool, statement string) (int, error) {
			tag, err := pool.Exec(ctx, statement)
			return int(tag.RowsAffected()) * 7, err
		},
		"batch": func(ctx context.Context, pool *Pool, statement string) (int, error) {
			var answer int
			batch := &pgx.Batch{}
			batch.Queue(statement).QueryRow(func(row pgx.Row) error { return row.Scan(&answer) })
			batch.Queue(`select 1`)
			return answer, pool.SendBatch(ctx, batch).Close()
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			store, databaseURL := openedStore(t)
			logs := loggedPool(store)
			admin := directConn(t, databaseURL)
			statement := "select 7 from pg_sleep(1) /* " + name + " */"
			answered := make(chan error, 1)
			var answer int
			go func() {
				var err error
				answer, err = read(context.Background(), store.Pool, statement)
				answered <- err
			}()
			terminateWhileRunning(t, admin, statement)
			if err := testwait.Receive(t, "the read's answer", answered); err != nil || answer != 7 {
				t.Fatalf("the read cut while it ran answered %d, %v; want it run again and 7", answer, err)
			}
			requireRanAgain(t, logs, map[string]string{"query row": workQueryRow, "query": workQuery, "exec": workExec, "batch": workBatch}[name],
				"57P01", FailoverAnswered)
		})
	}
}

// A read that calls a function that writes, which asof.Reads reads as a read, and whose answer a
// failover cuts after it committed, runs again in a read-only transaction: its run again answers
// Postgres's 25006, and the row its first run wrote is the only one.
func TestALoneReadThatWroteBeforeItsCutRunsAgainReadOnlyAndWritesNothingTwice(t *testing.T) {
	t.Parallel()
	store, relay, databaseURL := relayedStore(t)
	logs := loggedPool(store)
	ctx := context.Background()
	if _, err := store.Pool.Exec(ctx, `create table failover_writes (n int);
		create function failover_write() returns int language sql volatile as $$ insert into failover_writes values (1) returning 1 $$`); err != nil {
		t.Fatalf("create the writing function: %v", err)
	}
	relay.armCut()
	var answer int
	err := store.Pool.QueryRow(ctx, `select failover_write()`).Scan(&answer)
	testwait.Receive(t, "the relay's cut of the committed answer", relay.cuts)
	var refused *pgconn.PgError
	if !errors.As(err, &refused) || refused.Code != "25006" {
		t.Fatalf("the read that wrote before its cut answered %d, %v; want its run again refused with 25006 in a read-only transaction", answer, err)
	}
	var written int
	if err := directConn(t, databaseURL).QueryRow(ctx, `select count(*) from failover_writes`).Scan(&written); err != nil {
		t.Fatalf("count the rows written: %v", err)
	}
	if written != 1 {
		t.Fatalf("the read that wrote before its cut left %d rows; want the one its first run committed", written)
	}
	requireRanAgain(t, logs, workQueryRow, "network", FailoverGaveUp)
}

// A write whose statement was sent and that a failover ends while it runs is not run again: it
// answers the server's 57P01, it wrote nothing, and the pool wrote no line of a run again.
func TestAWriteCutAfterItWasSentIsNotRunAgain(t *testing.T) {
	t.Parallel()
	store, databaseURL := openedStore(t)
	logs := loggedPool(store)
	admin := directConn(t, databaseURL)
	ctx := context.Background()
	if _, err := store.Pool.Exec(ctx, `create table failover_writes (n int)`); err != nil {
		t.Fatalf("create the table: %v", err)
	}
	statement := `insert into failover_writes select 1 from pg_sleep(1)`
	answered := make(chan error, 1)
	go func() {
		_, err := store.Pool.Exec(ctx, statement)
		answered <- err
	}()
	terminateWhileRunning(t, admin, statement)
	var ended *pgconn.PgError
	if err := testwait.Receive(t, "the write's answer", answered); !errors.As(err, &ended) || ended.Code != "57P01" {
		t.Fatalf("the write cut after it was sent answered %v; want the server's 57P01, not a run again", err)
	}
	var written int
	if err := admin.QueryRow(ctx, `select count(*) from failover_writes`).Scan(&written); err != nil {
		t.Fatalf("count the rows written: %v", err)
	}
	if retries, ends := rerunLines(t, logs); written != 0 || len(retries) != 0 || len(ends) != 0 {
		t.Fatalf("the write cut after it was sent wrote %d rows and the pool logged %v and %v; want no row and no run again", written, retries, ends)
	}
}

// poolPingIdleWhy is the reason a test waits for a pooled connection to sit idle.
const poolPingIdleWhy = "pgxpool pings a connection it hands out only once it has been idle past a second (its default ShouldPing), which only the clock measures"

// A pooled connection whose backend was terminated is replaced at the next acquire after it has
// been idle past a second: the ping before the hand-out fails, and the acquire answers a
// connection to another backend within the ping's bound, on which a statement runs.
func TestAPooledConnectionWhoseBackendWasTerminatedIsReplacedAtTheNextAcquire(t *testing.T) {
	t.Parallel()
	store, databaseURL := openedStore(t)
	admin := directConn(t, databaseURL)
	ctx := context.Background()
	conn, err := store.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	terminated := conn.Conn().PgConn().PID()
	conn.Release()
	terminateBackend(t, admin, terminated)
	testwait.Span(t, 1100*time.Millisecond, poolPingIdleWhy)
	start := time.Now()
	conn, err = store.Pool.Acquire(ctx)
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("acquire after the backend was terminated: %v", err)
	}
	defer conn.Release()
	if _, err := conn.Exec(ctx, `select 1`); err != nil || conn.Conn().PgConn().PID() == terminated || elapsed > poolPingTimeout {
		t.Fatalf("the acquire after the backend was terminated took %v and answered backend %d (terminated %d), whose statement answered %v; want another backend within %v, whose statement runs",
			elapsed, conn.Conn().PgConn().PID(), terminated, err, poolPingTimeout)
	}
}

// A pooled connection that a failover leaves open but silent is given up at the ping's bound: the
// acquire after it has been idle past a second waits out the ping, about a second, and answers a
// new connection, made past the frozen one, rather than wait out the caller's deadline.
func TestAnAcquireGivesUpOnASilentConnectionAtThePingBound(t *testing.T) {
	t.Parallel()
	store, relay, _ := relayedStore(t)
	ctx := context.Background()
	conn, err := store.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	silent := conn.Conn().PgConn().PID()
	conn.Release()
	relay.freeze()
	testwait.Span(t, 1100*time.Millisecond, poolPingIdleWhy)
	deadline, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	start := time.Now()
	conn, err = store.Pool.Acquire(deadline)
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("the acquire past the silent connection answered %v after %v; want a new connection once the ping's %v bound ended its ping", err, elapsed, poolPingTimeout)
	}
	defer conn.Release()
	if conn.Conn().PgConn().PID() == silent || elapsed < poolPingTimeout-100*time.Millisecond || elapsed > poolPingTimeout+2*time.Second {
		t.Fatalf("the acquire past the silent connection took %v and answered backend %d (silent %d); want another backend after about %v",
			elapsed, conn.Conn().PgConn().PID(), silent, poolPingTimeout)
	}
}

// Every pool a serving store opens bounds its ping at poolPingTimeout and keeps pgx's ping of a
// connection idle past a second, but the transaction observer's, which pings nothing.
func TestEveryPoolBoundsItsPing(t *testing.T) {
	t.Parallel()
	databaseURL := latestTemplateCopy(t)
	store, err := OpenServer(context.Background(), databaseURL)
	if err != nil {
		t.Fatalf("open the serving store: %v", err)
	}
	t.Cleanup(func() { testwait.Returns(t, "the serving store's pools to close", store.Pool.Close) })
	pool := store.Pool
	configs := map[string]*pgxpool.Config{"shared": pool.Config()}
	for name, open := range map[string]func() (*pgxpool.Pool, error){
		"rooms": pool.Rooms, "room appends": pool.RoomAppends, "compaction": pool.Compaction, "horizon": pool.Horizon,
		"health": pool.healthPool,
		"listener": func() (*pgxpool.Pool, error) {
			return pool.separate(&pool.listen, listenerPoolSize, "listener", "", nil)
		},
	} {
		opened, err := open()
		if err != nil {
			t.Fatalf("open the %s pool: %v", name, err)
		}
		configs[name] = opened.Config()
	}
	for name, open := range map[string]func() (*Pool, error){"outbox": pool.Outbox, "text trees": pool.TextTrees} {
		opened, err := open()
		if err != nil {
			t.Fatalf("open the %s pool: %v", name, err)
		}
		configs[name] = opened.Config()
	}
	leases, err := pool.Leases()
	if err != nil {
		t.Fatalf("open the lease pool: %v", err)
	}
	configs["leases"] = leases.pool.pool.Config()
	for name, config := range configs {
		if config.PingTimeout != poolPingTimeout || config.ShouldPing != nil {
			t.Errorf("the %s pool bounds its ping at %v and sets ShouldPing %t; want %v and pgx's ping of a connection idle past a second",
				name, config.PingTimeout, config.ShouldPing != nil, poolPingTimeout)
		}
	}
	observer := pool.observer.Config()
	if observer.ShouldPing == nil || observer.ShouldPing(context.Background(), pgxpool.ShouldPingParams{IdleDuration: time.Hour}) {
		t.Errorf("the transaction observer's pool pings a connection idle an hour; want it to ping none (configureObserver)")
	}
}

// A connection string that sets the ping's bound is refused, naming the parameter, as one that
// sets the pool's size is; one that sets the health check's period is honoured.
func TestOpenRefusesAConnectionStringThatSetsThePingBound(t *testing.T) {
	t.Parallel()
	base, err := url.Parse(latestTemplateCopy(t))
	if err != nil {
		t.Fatal("the test database URL does not parse")
	}
	with := func(param string) string {
		withParam := *base
		query := withParam.Query()
		query.Set(param, "5s")
		withParam.RawQuery = query.Encode()
		return withParam.String()
	}
	if _, err := Open(context.Background(), with(poolPingParam)); err == nil || !strings.Contains(err.Error(), poolPingParam) {
		t.Errorf("open with %s answered %v; want the refusal naming it", poolPingParam, err)
	}
	opened, err := Open(context.Background(), with("pool_health_check_period"))
	if err != nil {
		t.Fatalf("open with pool_health_check_period answered %v; want the parameter honoured", err)
	}
	testwait.Returns(t, "the pool to close", opened.Pool.Close)
}

// Work a failover cuts at every run is given up within its bound: the pool starts no wait and no run
// again that, with the longest run again so far, would not end before the bound, so its error comes
// back before the bound and its end line's elapsed_ms is within bound_ms. Each run here fails 40 ms
// after it starts, as a connect to a server that refuses connections does, under a context whose
// deadline, 900 ms away, is the bound; the waits are the schedule's with no jitter, 100, 200 and
// 400 ms, so the third run again fails 40 ms before the bound and the fourth wait, 800 ms, would
// pass it.
func TestWorkAFailoverCutsAtEveryRunIsGivenUpWithinItsBound(t *testing.T) {
	// Not parallel: it replaces the package variable failoverRetryWaits, and each run's 40 ms, which the test waits out, must not outgrow the reserve the pool measured of the runs before it, which a loaded host's late wake could.
	const run = 40 * time.Millisecond
	const failoverRunWhy = "the span stands for a run's 40 ms of work, which the pool measures to keep its reserve, and only the clock measures it"
	scheduled := failoverRetryWaits
	t.Cleanup(func() { failoverRetryWaits = scheduled })
	failoverRetryWaits = retry.Backoff{Base: scheduled.Base, Cap: scheduled.Cap}
	logs := &logtest.Buffer{}
	ctx, cancel := context.WithTimeout(context.Background(), 900*time.Millisecond)
	defer cancel()
	bound, _ := ctx.Deadline()
	work := rerun{ctx: ctx, logger: slog.New(slog.NewJSONHandler(logs, nil)), work: workQueryRow, access: accessReads}
	cut := fmt.Errorf("receive: %w", io.ErrUnexpectedEOF)
	testwait.Span(t, run, failoverRunWhy)
	for work.again(cut) {
		testwait.Span(t, run, failoverRunWhy)
	}
	if past := time.Since(bound); past >= 0 {
		t.Errorf("the pool gave up the work %v past its bound", past)
	}
	_, ends := rerunLines(t, logs)
	if len(ends) != 1 || ends[0]["outcome"] != FailoverGaveUp || ends[0]["elapsed_ms"].(float64) >= ends[0]["bound_ms"].(float64) {
		t.Errorf("the pool ended the work with %v; want one end line, gave_up within its bound:\n%s", ends, logs.String())
	}
}

// FailoverCut names the failures a failover or a restart of the database cuts a connection's work
// with, and no other: not a timeout or a cancel, not a refusal of the rows, not a context's end.
func TestFailoverCutNamesTheCutsOfAFailoverAndNoOther(t *testing.T) {
	t.Parallel()
	for name, row := range map[string]struct {
		err  error
		code string
		cut  bool
	}{
		"admin shutdown":           {&pgconn.PgError{Code: "57P01"}, "57P01", true},
		"crash shutdown":           {&pgconn.PgError{Code: "57P02"}, "57P02", true},
		"cannot connect now":       {fmt.Errorf("wrapped: %w", &pgconn.PgError{Code: "57P03"}), "57P03", true},
		"connection failure":       {&pgconn.PgError{Code: "08006"}, "08006", true},
		"query canceled":           {&pgconn.PgError{Code: "57014"}, "57014", false},
		"idle session timeout":     {&pgconn.PgError{Code: "57P05"}, "57P05", false},
		"serialization failure":    {&pgconn.PgError{Code: "40001"}, "40001", false},
		"read only transaction":    {&pgconn.PgError{Code: "25006"}, "25006", false},
		"end of the server's side": {fmt.Errorf("receive: %w", io.ErrUnexpectedEOF), "network", true},
		"reset":                    {fmt.Errorf("write: %w", syscall.ECONNRESET), "network", true},
		"closed by pgx":            {fmt.Errorf("query: %w", pgconn.ErrConnClosed), "network", true},
		"canceled context":         {fmt.Errorf("query: %w", context.Canceled), "", false},
		"deadline":                 {fmt.Errorf("query: %w", context.DeadlineExceeded), "", false},
		"no rows":                  {pgx.ErrNoRows, "", false},
	} {
		if code, cut := FailoverCut(row.err); code != row.code || cut != row.cut {
			t.Errorf("%s: FailoverCut(%v) = %q, %t; want %q, %t", name, row.err, code, cut, row.code, row.cut)
		}
	}
	if code, server := ServerFailure(&pgconn.PgError{Code: "53300"}); code != "53300" || !server {
		t.Errorf("ServerFailure(too_many_connections) = %q, %t; want a failure of the server", code, server)
	}
	if code, server := ServerFailure(&pgconn.PgError{Code: "23505"}); code != "23505" || server {
		t.Errorf("ServerFailure(unique_violation) = %q, %t; want a refusal of the rows", code, server)
	}
}
