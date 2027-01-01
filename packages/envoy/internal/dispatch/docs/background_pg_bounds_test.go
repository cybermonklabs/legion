package docs

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/poolguard"
)

const backgroundPGBound = 5500 * time.Millisecond

func TestBackgroundReadsCarryThePostgresLimit(t *testing.T) {
	t.Parallel()
	for _, read := range []struct {
		name, lock, query string
		roomsPool         bool
		run               func(context.Context, *Service, *store.Pool, string, *crdt.Doc) error
	}{
		{
			name: "catch-up", lock: "lock table doc_updates in access exclusive mode", query: catchUpStatement, roomsPool: true,
			run: func(ctx context.Context, service *Service, pool *store.Pool, room string, live *crdt.Doc) error {
				rooms, err := pool.Rooms()
				if err != nil {
					return err
				}
				_, err = service.catchUpRoomFromPool(ctx, rooms, room, live)
				return err
			},
		},
		{
			name: "reread", lock: "lock table artifacts in access exclusive mode", query: currentRoomsStatement,
			run: func(ctx context.Context, service *Service, _ *store.Pool, _ string, _ *crdt.Doc) error {
				_, err := service.readResidentRooms(ctx)
				return err
			},
		},
	} {
		t.Run(read.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			room := createDocument(t, database, "# Background read\n")
			recorded, sent, pid, stop := backgroundPGStore(t, database)
			service := newTestServiceOn(t, recorded)
			service.settle = time.Hour
			if err := service.warmLiveDocument(t.Context(), room); err != nil {
				t.Fatalf("warm room %s: %v", room, err)
			}
			waitForLandedAppends(t, service, room)
			live := service.srv.GetDoc(room)
			if live == nil || service.instanceOf(live) == nil {
				t.Fatalf("room %s has no live document instance", room)
			}
			holder := holdBackgroundPGLock(t, database, read.lock)
			if read.roomsPool {
				pid = 0
			}
			checkBackgroundPGBound(t, database, holder, pid, read.query, sent, stop, func(ctx context.Context) error {
				return read.run(ctx, service, recorded.Pool, room, live)
			})
		})
	}
}

func TestAwaitSettlementWaitsInBoundedTransactionsUntilItsContextEnds(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	room := createDocument(t, database, "# Wait for a settlement\n")
	recorded, sent, pid, _ := backgroundPGStore(t, database)
	service := newTestServiceOn(t, recorded)
	state := service.lockState(room)
	state.settling++
	service.unlockState(room, state)
	t.Cleanup(func() {
		state.mu.Lock()
		state.settling--
		service.unlockState(room, state)
	})

	holder := holdBackgroundRoomLock(t, database, room)
	holderPID := store.BackendPID(holder)
	first := len(sent.Statements())
	ctx, cancel := context.WithCancel(poolguard.WithTransactionTracking(t.Context()))
	defer cancel()
	answered := make(chan error, 1)
	go func() { answered <- service.awaitSettlement(ctx, room) }()
	const tries = 3
	testwait.Until(t, "the settlement wait to try the held room lock three times", func() (int, bool) {
		n := len(roomLockTransactions(sent.Statements()[first:]))
		return n, n >= tries
	})
	canceled := time.Now()
	cancel()
	result, ok := testwait.Within(answered, lockWaitSliceMax+time.Second)
	if !ok {
		t.Fatalf("the settlement wait did not return within %s of its context's end", lockWaitSliceMax+time.Second)
	}
	if !errors.Is(result, context.Canceled) {
		t.Fatalf("the settlement wait returned %v after its context ended, want context.Canceled", result)
	}
	t.Logf("the settlement wait returned %s after its context ended", time.Since(canceled))

	if blind := sent.Blind(); len(blind) != 0 {
		t.Fatalf("PostgreSQL statement recorder lost visibility: %v", blind)
	}
	for _, tx := range roomLockTransactions(sent.Statements()[first:]) {
		if len(tx) < 3 || tx[1].SQL != store.LimitTransactionToDeadlineQuery || tx[2].SQL != `select set_config('lock_timeout', $1, true)` {
			t.Fatalf("a settlement wait transaction did not set its server limits and then bound its lock wait: %+v", tx)
		}
		limit, _ := tx[1].Text(0)
		if span, err := time.ParseDuration(limit); err != nil || span <= 0 || span > store.ServerTransactionBound {
			t.Fatalf("a settlement wait transaction's limit = %q, want at most %s", limit, store.ServerTransactionBound)
		}
		text, _ := tx[2].Text(0)
		ms, err := strconv.Atoi(strings.TrimSuffix(text, "ms"))
		if !strings.HasSuffix(text, "ms") || err != nil || ms <= 0 || time.Duration(ms)*time.Millisecond > lockWaitSliceMax {
			t.Fatalf("a settlement wait transaction's lock_timeout = %q, want between 1ms and %s", text, lockWaitSliceMax)
		}
	}
	testwait.Until(t, "no backend of the settlement wait to wait on the room lock", func() (bool, bool) {
		var waiting bool
		if err := database.Pool.QueryRow(t.Context(), `select coalesce($2 = any(pg_blocking_pids($1)), false)`, pid, holderPID).Scan(&waiting); err != nil {
			t.Fatalf("inspect backend %d: %v", pid, err)
		}
		return waiting, !waiting
	})
}

func roomLockTransactions(statements []storetest.SentStatement) [][]storetest.SentStatement {
	var locking [][]storetest.SentStatement
	var open []storetest.SentStatement
	for _, statement := range statements {
		switch strings.ToLower(statement.SQL) {
		case "begin":
			open = []storetest.SentStatement{statement}
			continue
		case "commit", "rollback", "end":
			if slices.ContainsFunc(open, func(s storetest.SentStatement) bool { return s.SQL == backgroundRoomLockSQL }) {
				locking = append(locking, open)
			}
			open = nil
			continue
		}
		if open != nil {
			open = append(open, statement)
		}
	}
	return locking
}

var backgroundRoomLockSQL = sentStatement(advisorystore.LockDocumentRoom("", advisorystore.Exclusive, advisorystore.Transaction))

func holdBackgroundRoomLock(t *testing.T, database *store.Store, room string) pgx.Tx {
	t.Helper()
	sql, args := advisorystore.LockDocumentRoom(room, advisorystore.Exclusive, advisorystore.Transaction).SQL()
	return holdBackgroundPGLock(t, database, sql, args...)
}

type settlementFixtureWait struct {
	testing.TB
	end time.Time
}

func (w settlementFixtureWait) Deadline() (time.Time, bool) {
	return testwait.DeadlineGivingUpAt(w.end), true
}

func settlementFixtureWithin(t *testing.T, span time.Duration) testing.TB {
	end := time.Now().Add(testwait.Bounded(t, span, testwait.Margin()))
	return settlementFixtureWait{TB: t, end: end}
}

func holdBackgroundPGLock(t *testing.T, database *store.Store, sql string, args ...any) pgx.Tx {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin lock holder: %v", err)
	}
	t.Cleanup(func() { releaseBackgroundPGLock(t, holder) })
	if _, err := holder.Exec(ctx, sql, args...); err != nil {
		t.Fatalf("hold PostgreSQL lock with %q: %v", sql, err)
	}
	return holder
}

func releaseBackgroundPGLock(t *testing.T, holder pgx.Tx) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := holder.Rollback(ctx); err != nil && !errors.Is(err, pgx.ErrTxClosed) {
		t.Errorf("release held PostgreSQL lock: %v", err)
	}
}

type backgroundPGActivity struct {
	state, query                     string
	inTx, locks, waiting, holderHeld bool
}

func checkBackgroundPGBound(t *testing.T, database *store.Store, holder pgx.Tx, pid uint32, query string, sent *storetest.SentStatements, stopProxy func(), run func(context.Context) error) {
	t.Helper()
	first := len(sent.Statements())
	type answer struct {
		err error
		at  time.Time
	}
	answered := make(chan answer, 1)
	done := make(chan struct{})
	work, cancelWork := context.WithCancel(t.Context())
	started := time.Now()
	by := started.Add(backgroundPGBound)
	go func() {
		defer close(done)
		err := run(work)
		answered <- answer{err: err, at: time.Now()}
	}()
	defer func() {
		cancelWork()
		releaseBackgroundPGLock(t, holder)
		if _, ok := testwait.Within(done, 2*time.Second); !ok {
			stopProxy()
			if _, ok := testwait.Within(done, 2*time.Second); !ok {
				t.Error("background call did not return after closing its PostgreSQL connection")
			}
		}
	}()

	probe, cancel := context.WithDeadline(t.Context(), by)
	defer cancel()
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	holderPID := store.BackendPID(holder)
	var activity backgroundPGActivity
	var beforeRead []storetest.SentStatement
	observed, cleared := false, false
observe:
	for {
		if pid == 0 {
			var found int32
			err := database.Pool.QueryRow(probe, `
				select coalesce((select pid from pg_stat_activity where $1 = any(pg_blocking_pids(pid)) and query = $2 limit 1), 0)
			`, holderPID, query).Scan(&found)
			if err != nil {
				if probe.Err() != nil {
					break
				}
				t.Fatalf("find the backend running %q behind lock holder %d: %v", query, holderPID, err)
			}
			if found == 0 {
				select {
				case <-probe.Done():
					break observe
				case <-tick.C:
				}
				continue
			}
			pid = uint32(found)
		}
		var now backgroundPGActivity
		err := database.Pool.QueryRow(probe, `
			select coalesce(a.state, 'absent'), coalesce(a.query, ''), a.xact_start is not null,
			       exists (select from pg_locks where pid = $1),
			       coalesce($2 = any(pg_blocking_pids(a.pid)), false),
			       exists (select from pg_locks where pid = $2 and granted
			               and (locktype = 'advisory' or mode = 'AccessExclusiveLock'))
			from (select 1) probe left join pg_stat_activity a on a.pid = $1`, pid, holderPID).
			Scan(&now.state, &now.query, &now.inTx, &now.locks, &now.waiting, &now.holderHeld)
		if err != nil {
			if probe.Err() != nil {
				break
			}
			t.Fatalf("inspect PostgreSQL backend %d: %v", pid, err)
		}
		activity = now
		if !now.holderHeld {
			t.Fatalf("backend %d released the contested lock before the observation finished", holderPID)
		}
		if !observed && now.state == "absent" {
			t.Logf("backend %d of the one-connection pool is gone before the read waited; find the read's backend by its statement", pid)
			pid = 0
			continue
		}
		if !observed && now.waiting && now.state == "active" && now.inTx && now.locks && now.query == query {
			observed = true
			beforeRead = sent.Statements()[first:]
		}
		if observed && !now.inTx && !now.locks && (now.state == "idle" || now.state == "absent") && !time.Now().After(by) {
			cleared = true
			break
		}
		select {
		case <-probe.Done():
			break observe
		case <-tick.C:
		}
	}
	if !observed {
		t.Fatalf("pg_stat_activity never showed backend %d running %q behind lock holder %d; last observation: %+v", pid, query, holderPID, activity)
	}
	t.Logf("pg_stat_activity showed backend %d waiting for lock holder %d while running %q", pid, holderPID, query)
	if !cleared {
		t.Errorf("want no transaction or lock by the bound plus 0.5 s while the holder still owns the lock; backend %d last observed: %+v", pid, activity)
	}
	if result, ok := testwait.Within(answered, time.Until(by)); !ok || result.at.After(by) {
		t.Errorf("background call did not return within %s", backgroundPGBound)
	} else if !backgroundPGTimedOut(result.err) {
		t.Errorf("background call returned %v, want SQLSTATE 57014, 55P03, 25P04 or context deadline exceeded", result.err)
	}
	requireBackgroundPGLimitFirst(t, sent, beforeRead)
}

func backgroundPGTimedOut(err error) bool {
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		switch pgErr.Code {
		case "57014", "55P03", "25P04":
			return true
		}
	}
	return false
}

func requireBackgroundPGLimitFirst(t *testing.T, sent *storetest.SentStatements, beforeRead []storetest.SentStatement) {
	t.Helper()
	if blind := sent.Blind(); len(blind) != 0 {
		t.Fatalf("PostgreSQL statement recorder lost visibility: %v", blind)
	}
	beforeRead = slices.DeleteFunc(slices.Clone(beforeRead), func(s storetest.SentStatement) bool {
		return s.ConnectionFirst && s.SQL == store.RecordDefaultStatementTimeoutQuery
	})
	if len(beforeRead) < 2 || beforeRead[0].SQL != "begin" || beforeRead[0].Failed || beforeRead[1].SQL != store.LimitTransactionToDeadlineQuery || beforeRead[1].Failed {
		t.Fatalf("want BEGIN then the transaction-local PostgreSQL limit before the blocked statement; got %+v", beforeRead)
	}
	text, ok := beforeRead[1].Text(0)
	ms, err := strconv.Atoi(strings.TrimSuffix(text, "ms"))
	if !ok || !strings.HasSuffix(text, "ms") || err != nil || ms <= 0 || ms > 5000 {
		t.Errorf("transaction-local PostgreSQL limit = %q, want between 1ms and 5000ms", text)
	}
	for _, step := range beforeRead[2:] {
		switch strings.ToLower(step.SQL) {
		case "begin", "commit", "rollback", "end":
			t.Fatalf("blocked statement was not in the transaction that set the limit: %+v", beforeRead)
		}
	}
}

func backgroundPGStore(t *testing.T, database *store.Store) (*store.Store, *storetest.SentStatements, uint32, func()) {
	t.Helper()
	lifetime, stop := context.WithCancel(context.Background())
	var dialing sync.Mutex
	var relays duty.Work
	t.Cleanup(func() {
		dialing.Lock()
		stop()
		dialing.Unlock()
		cleanup, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if err := relays.WaitContext(cleanup); err != nil {
			t.Errorf("the PostgreSQL proxy did not close its connections: %v", err)
		}
	})
	proxied := storetest.Reopened(t, database, func(config *pgxpool.Config) {
		config.MaxConns, config.MinConns, config.MinIdleConns = 1, 0, 0
		config.ShouldPing = func(context.Context, pgxpool.ShouldPingParams) bool { return false }
		config.ConnConfig.TLSConfig = nil
		config.ConnConfig.Fallbacks = nil
		network, address := pgconn.NetworkAddress(config.ConnConfig.Host, config.ConnConfig.Port)
		dial := config.ConnConfig.DialFunc
		if dial == nil {
			dial = (&net.Dialer{}).DialContext
		}
		config.ConnConfig.DialFunc = func(ctx context.Context, _, _ string) (net.Conn, error) {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			dialing.Lock()
			defer dialing.Unlock()
			if err := lifetime.Err(); err != nil {
				return nil, err
			}
			server, err := dial(ctx, network, address)
			if err != nil {
				return nil, err
			}
			client, proxy := net.Pipe()
			relays.Go(func() { relayBackgroundPG(t, lifetime, proxy, server) })
			// The wire observer admits only a connection that reached the fixture's own address.
			return relayedBackgroundConn{Conn: client, remote: server.RemoteAddr()}, nil
		}
	})
	sent := &storetest.SentStatements{}
	recorded := storetest.SentStore(t, proxied, sent)
	conn, err := recorded.Pool.Acquire(t.Context())
	if err != nil {
		t.Fatalf("connect to PostgreSQL through the cancel-dropping proxy: %v", err)
	}
	pid := conn.Conn().PgConn().PID()
	conn.Release()
	return recorded, sent, pid, stop
}

type relayedBackgroundConn struct {
	net.Conn
	remote net.Addr
}

func (c relayedBackgroundConn) RemoteAddr() net.Addr { return c.remote }

func relayBackgroundPG(t *testing.T, lifetime context.Context, client, server net.Conn) {
	defer client.Close()
	defer server.Close()
	closeClient := context.AfterFunc(lifetime, func() { _ = client.Close() })
	defer closeClient()
	closeServer := context.AfterFunc(lifetime, func() { _ = server.Close() })
	defer closeServer()
	const cancelRequest = 80877102
	const protocolMajor = 3
	var startup [8]byte
	if _, err := io.ReadFull(client, startup[:]); err != nil {
		return
	}
	size, code := binary.BigEndian.Uint32(startup[:4]), binary.BigEndian.Uint32(startup[4:])
	if size < uint32(len(startup)) || code == cancelRequest || code>>16 != protocolMajor {
		return
	}
	if _, err := server.Write(startup[:]); err != nil {
		return
	}
	if _, err := io.CopyN(server, client, int64(size)-int64(len(startup))); err != nil {
		return
	}
	replies := make(chan struct{})
	go func() {
		defer close(replies)
		defer client.Close()
		_, _ = io.Copy(client, server)
	}()
	copyBackgroundPGRequests(server, client)
	_ = client.Close()
	_ = server.Close()
	if _, stopped := testwait.Within(replies, time.Second); !stopped {
		t.Error("the PostgreSQL proxy did not stop forwarding replies after both connections closed")
	}
}

func copyBackgroundPGRequests(server, client net.Conn) {
	var header [5]byte
	for {
		if _, err := io.ReadFull(client, header[:]); err != nil || header[0] == 'X' {
			return
		}
		size := binary.BigEndian.Uint32(header[1:])
		if size < 4 {
			return
		}
		if _, err := server.Write(header[:]); err != nil {
			return
		}
		if _, err := io.CopyN(server, client, int64(size)-4); err != nil {
			return
		}
	}
}
