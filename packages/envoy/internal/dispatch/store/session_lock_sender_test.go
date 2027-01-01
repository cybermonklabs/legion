package store

import (
	"bytes"
	"context"
	"database/sql/driver"
	"encoding/binary"
	"errors"
	"net"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgproto3"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testpg/testdb"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const sessionLegacyRoomSQL = `select pg_advisory_lock(hashtext($1))`

type sessionLockWire struct {
	mu       sync.Mutex
	active   bool
	written  []byte
	writeErr error
	drainErr error
}

type sessionLockWireConn struct {
	net.Conn
	wire          *sessionLockWire
	readHeader    [5]byte
	readHeaderLen int
	readRemaining int
	readFailed    bool
}

func observeSessionLockWire(config *pgxpool.Config) *sessionLockWire {
	wire := &sessionLockWire{}
	dial := testdb.PlaintextObserverDial(&config.ConnConfig.Config)
	config.ConnConfig.DialFunc = func(ctx context.Context, network, address string) (net.Conn, error) {
		conn, err := dial(ctx, network, address)
		if err != nil {
			return nil, err
		}
		return &sessionLockWireConn{Conn: conn, wire: wire}, nil
	}
	return wire
}

func (wire *sessionLockWire) reset() {
	wire.mu.Lock()
	defer wire.mu.Unlock()
	wire.active = true
	wire.written = nil
}

func (wire *sessionLockWire) snapshot() []byte {
	wire.mu.Lock()
	defer wire.mu.Unlock()
	return slices.Clone(wire.written)
}

func (conn *sessionLockWireConn) Write(p []byte) (int, error) {
	conn.wire.mu.Lock()
	active, injected := conn.wire.active, conn.wire.writeErr
	conn.wire.mu.Unlock()
	if active && injected != nil {
		return 0, injected
	}
	n, err := conn.Conn.Write(p)
	if active && n > 0 {
		conn.wire.mu.Lock()
		conn.wire.written = append(conn.wire.written, p[:n]...)
		conn.wire.mu.Unlock()
	}
	return n, err
}

func (conn *sessionLockWireConn) Read(p []byte) (int, error) {
	conn.wire.mu.Lock()
	active, injected := conn.wire.active, conn.wire.drainErr
	conn.wire.mu.Unlock()
	if conn.readFailed {
		return 0, injected
	}
	n, err := conn.Conn.Read(p)
	if !active || injected == nil {
		return n, err
	}
	for i, b := range p[:n] {
		if conn.readRemaining > 0 {
			conn.readRemaining--
			continue
		}
		if conn.readHeaderLen == 0 && b == 'Z' {
			conn.readFailed = true
			if i == 0 {
				return 0, injected
			}
			return i, nil
		}
		conn.readHeader[conn.readHeaderLen] = b
		conn.readHeaderLen++
		if conn.readHeaderLen == len(conn.readHeader) {
			conn.readRemaining = int(binary.BigEndian.Uint32(conn.readHeader[1:])) - 4
			conn.readHeaderLen = 0
		}
	}
	return n, err
}

func sessionLockMessages(t *testing.T, wire *sessionLockWire) []pgproto3.FrontendMessage {
	t.Helper()
	var messages []pgproto3.FrontendMessage
	for raw := wire.snapshot(); len(raw) > 0; {
		if len(raw) < 5 {
			t.Fatalf("incomplete session socket message header: %x", raw)
		}
		length := int(binary.BigEndian.Uint32(raw[1:5])) + 1
		if length < 5 || length > len(raw) {
			t.Fatalf("invalid session socket message length %d in %x", length, raw)
		}
		message, err := pgproto3.NewBackend(bytes.NewReader(raw[:length]), nil).Receive()
		raw = raw[length:]
		if err != nil {
			t.Fatalf("decode the session socket writes: %v", err)
		}
		switch message := message.(type) {
		case *pgproto3.Parse:
			messages = append(messages, &pgproto3.Parse{Name: message.Name, Query: message.Query, ParameterOIDs: slices.Clone(message.ParameterOIDs)})
		case *pgproto3.Bind:
			parameters := make([][]byte, len(message.Parameters))
			for i := range parameters {
				parameters[i] = slices.Clone(message.Parameters[i])
			}
			messages = append(messages, &pgproto3.Bind{DestinationPortal: message.DestinationPortal, PreparedStatement: message.PreparedStatement,
				Parameters: parameters, ParameterFormatCodes: slices.Clone(message.ParameterFormatCodes), ResultFormatCodes: slices.Clone(message.ResultFormatCodes)})
		case *pgproto3.Describe:
			messages = append(messages, &pgproto3.Describe{ObjectType: message.ObjectType, Name: message.Name})
		case *pgproto3.Execute:
			messages = append(messages, &pgproto3.Execute{Portal: message.Portal, MaxRows: message.MaxRows})
		case *pgproto3.Sync:
			messages = append(messages, &pgproto3.Sync{})
		case *pgproto3.Close:
			messages = append(messages, &pgproto3.Close{ObjectType: message.ObjectType, Name: message.Name})
		case *pgproto3.Query:
			messages = append(messages, &pgproto3.Query{String: message.String})
		case *pgproto3.Terminate:
			messages = append(messages, &pgproto3.Terminate{})
		default:
			t.Fatalf("unexpected session socket message %T", message)
		}
	}
	return messages
}

func requireSessionLockPipeline(t *testing.T, wire *sessionLockWire, sql string, textArgs ...string) {
	t.Helper()
	messages := sessionLockMessages(t, wire)
	if len(messages) != 9 {
		t.Fatalf("the session wait wrote %d messages, want Parse/Bind/Describe/Execute twice and one Sync: %v", len(messages), messages)
	}
	for i, wantSQL := range []string{LiftDefaultStatementTimeout, sql} {
		parse, ok := messages[i*4].(*pgproto3.Parse)
		if !ok || parse.Name != "" || parse.Query != wantSQL || len(parse.ParameterOIDs) != 0 {
			t.Fatalf("statement %d Parse = %#v, want unnamed unchanged SQL %q with server-inferred OIDs", i, messages[i*4], wantSQL)
		}
		bind, ok := messages[i*4+1].(*pgproto3.Bind)
		if !ok || bind.PreparedStatement != "" || bind.DestinationPortal != "" || len(bind.ResultFormatCodes) != 0 {
			t.Fatalf("statement %d Bind = %#v, want the unnamed statement and text results", i, messages[i*4+1])
		}
		wantArgs := textArgs
		if i == 0 {
			wantArgs = nil
		}
		if len(bind.Parameters) != len(wantArgs) {
			t.Fatalf("statement %d bound %d arguments, want %d", i, len(bind.Parameters), len(wantArgs))
		}
		for j, want := range wantArgs {
			if string(bind.Parameters[j]) != want || len(bind.ParameterFormatCodes) != len(wantArgs) || bind.ParameterFormatCodes[j] != 0 {
				t.Fatalf("statement %d argument %d = %q, formats %v, want bound text %q", i, j, bind.Parameters[j], bind.ParameterFormatCodes, want)
			}
		}
		describe, ok := messages[i*4+2].(*pgproto3.Describe)
		if !ok || describe.ObjectType != 'P' || describe.Name != "" {
			t.Fatalf("statement %d Describe = %#v, want the unnamed portal", i, messages[i*4+2])
		}
		if execute, ok := messages[i*4+3].(*pgproto3.Execute); !ok || execute.Portal != "" || execute.MaxRows != 0 {
			t.Fatalf("statement %d Execute = %#v, want the unnamed portal without a row limit", i, messages[i*4+3])
		}
	}
	if _, ok := messages[8].(*pgproto3.Sync); !ok {
		t.Fatalf("the final message is %T, want the only Sync", messages[8])
	}
}

func openSessionSenderPool(t *testing.T, config *pgxpool.Config) (*pgxpool.Conn, *sessionLockWire) {
	t.Helper()
	config.MaxConns, config.MinConns, config.MinIdleConns = 1, 0, 0
	wire := observeSessionLockWire(config)
	pool, err := pgxpool.NewWithConfig(t.Context(), config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	conn, err := pool.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(conn.Release)
	wire.reset()
	return conn, wire
}

//nolint:paralleltest // the control intentionally expires the database role's 200 ms statement timeout.
func TestSessionLockSenderLiftsBeforeColdLegacyRoomParse(t *testing.T) {
	ctx := t.Context()
	s := openEmptyTestStore(t)
	if _, err := s.Pool.Exec(ctx, `create table session_room_descriptor (pg_advisory_lock integer);
		create function public.hashtext(pg_catalog.text) returns session_room_descriptor language plpgsql as $$
		declare key integer := pg_catalog.hashtext($1);
		begin perform pg_catalog.pg_advisory_lock(key::pg_catalog.int8); return row(key)::session_room_descriptor; end $$`); err != nil {
		t.Fatal(err)
	}
	var database string
	if err := s.Pool.QueryRow(ctx, `select current_database()`).Scan(&database); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Pool.Exec(ctx, testdb.WithRoleStatementTimeout(database, lockWaitRoleDefault)); err != nil {
		t.Fatal(err)
	}
	holder, err := s.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(context.Background()) }()
	if _, err := holder.Exec(ctx, `lock table session_room_descriptor in access exclusive mode`); err != nil {
		t.Fatal(err)
	}
	config := s.Pool.Config()
	config.ConnConfig.RuntimeParams["search_path"] = "public, pg_catalog"
	config.ConnConfig.DefaultQueryExecMode = pgx.QueryExecModeCacheStatement
	const room = "room:'; select pg_advisory_unlock_all(); --"
	requireRoleDefault := func(t *testing.T, conn *pgxpool.Conn) {
		t.Helper()
		var setting, resetVal int64
		if err := conn.QueryRow(ctx, `select setting::pg_catalog.int8, reset_val::pg_catalog.int8
			from pg_catalog.pg_settings where name = 'statement_timeout'`).Scan(&setting, &resetVal); err != nil {
			t.Fatal(err)
		}
		if time.Duration(setting)*time.Millisecond != lockWaitRoleDefault || time.Duration(resetVal)*time.Millisecond != lockWaitRoleDefault {
			t.Fatalf("session statement_timeout setting=%d ms, reset_val=%d ms, want role default %s", setting, resetVal, lockWaitRoleDefault)
		}
	}
	t.Run("direct cold prepare control", func(t *testing.T) {
		conn, _ := openSessionSenderPool(t, config.Copy())
		requireRoleDefault(t, conn)
		boundCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		if _, err := conn.Conn().Prepare(boundCtx, "cold_legacy_room", sessionLegacyRoomSQL); !ReadSQLState(err).Is(pgerrcode.QueryCanceled) || boundCtx.Err() != nil {
			t.Fatalf("direct cold prepare answered %v, context=%v, want PostgreSQL 57014 at role default", err, boundCtx.Err())
		}
	})
	t.Run("cache-mode preprepare control", func(t *testing.T) {
		conn, _ := openSessionSenderPool(t, config.Copy())
		requireRoleDefault(t, conn)
		boundCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		batch := &pgx.Batch{}
		batch.Queue(LiftDefaultStatementTimeout)
		batch.Queue(sessionLegacyRoomSQL, room)
		if err := conn.SendBatch(boundCtx, batch).Close(); !ReadSQLState(err).Is(pgerrcode.QueryCanceled) || boundCtx.Err() != nil {
			t.Fatalf("the preprepare control answered %v, context=%v, want PostgreSQL 57014 before its lift", err, boundCtx.Err())
		}
	})
	trace := &sessionSenderTrace{}
	config.ConnConfig.Tracer = trace
	conn, wire := openSessionSenderPool(t, config.Copy())
	requireRoleDefault(t, conn)
	wire.reset()
	pid := conn.Conn().PgConn().PID()
	waited := make(chan error, 1)
	waitCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	exited := make(chan struct{})
	go func() {
		defer close(exited)
		waited <- ExecSessionLockWait(waitCtx, conn.Conn(), sessionLegacyRoomSQL, room)
	}()
	defer func() {
		cancel()
		<-exited
	}()
	waitPastTheDefault(t, holder, pid, waited)
	requireSessionLockPipeline(t, wire, sessionLegacyRoomSQL, room)
	trace.require(t, []string{LiftDefaultStatementTimeout, sessionLegacyRoomSQL}, []string{"", ""}, nil)
	if trace.results[1].ReadStartTime.Before(trace.results[0].ReadStartTime) || time.Since(trace.results[0].ReadStartTime) < lockWaitRoleDefault {
		t.Fatalf("batch result reads started at %s and %s, want ordered reads beginning before the held relation's wait", trace.results[0].ReadStartTime, trace.results[1].ReadStartTime)
	}
	var milliseconds int64
	if err := conn.QueryRow(ctx, `select setting::pg_catalog.int8 from pg_catalog.pg_settings where name = 'statement_timeout'`).Scan(&milliseconds); err != nil || time.Duration(milliseconds)*time.Millisecond != lockWaitRoleDefault {
		t.Fatalf("the session restored statement_timeout to %d ms: %v, want %s", milliseconds, err, lockWaitRoleDefault)
	}
	var free bool
	if err := s.Pool.QueryRow(ctx, `select pg_catalog.pg_try_advisory_lock(pg_catalog.hashtext($1::pg_catalog.text))`, room).Scan(&free); err != nil || free {
		t.Fatalf("the legacy room key is free=%t: %v, want the session wait to hold it", free, err)
	}
	var released bool
	if err := conn.QueryRow(ctx, `select pg_catalog.pg_advisory_unlock(pg_catalog.hashtext($1::pg_catalog.text))`, room).Scan(&released); err != nil || !released {
		t.Fatalf("release the exact legacy key: released=%t, error=%v", released, err)
	}
}

type sessionSenderContextKey struct{}

type sessionSenderTrace struct {
	starts      int
	batch       *pgx.Batch
	results     []pgx.TraceBatchQueryData
	ends        []pgx.TraceBatchEndData
	badContext  bool
	closedAtEnd bool
	busyAtEnd   bool
	statusAtEnd byte
	change      func(*pgx.Batch)
}

func (*sessionSenderTrace) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	return ctx
}

func (*sessionSenderTrace) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (trace *sessionSenderTrace) TraceBatchStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	trace.starts++
	trace.batch = data.Batch
	if trace.change != nil {
		trace.change(data.Batch)
	}
	return context.WithValue(ctx, sessionSenderContextKey{}, trace)
}

func (trace *sessionSenderTrace) TraceBatchQuery(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchQueryData) {
	trace.badContext = trace.badContext || ctx.Value(sessionSenderContextKey{}) != trace
	trace.results = append(trace.results, data)
}

func (trace *sessionSenderTrace) TraceBatchEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchEndData) {
	trace.badContext = trace.badContext || ctx.Value(sessionSenderContextKey{}) != trace
	trace.ends = append(trace.ends, data)
	trace.closedAtEnd = conn.IsClosed()
	trace.busyAtEnd = conn.PgConn().IsBusy()
	trace.statusAtEnd = conn.PgConn().TxStatus()
}

func (trace *sessionSenderTrace) require(t *testing.T, sql, states []string, wantErr error) {
	t.Helper()
	if trace.starts != 1 || len(trace.ends) != 1 || trace.badContext || trace.batch == nil || trace.batch.Len() != 2 {
		t.Fatalf("batch callbacks: starts=%d, ends=%d, wrong context=%t, batch=%v", trace.starts, len(trace.ends), trace.badContext, trace.batch)
	}
	if len(trace.results) != len(sql) {
		t.Fatalf("batch query callbacks = %v, want %d ordered statements", trace.results, len(sql))
	}
	for i, query := range trace.results {
		if query.SQL != sql[i] || query.ReadStartTime.IsZero() || query.ReadStartTime.After(time.Now()) {
			t.Errorf("query callback %d = %+v, want %q with its read start", i, query, sql[i])
		}
		if states[i] == "" {
			if query.Err != nil || query.CommandTag.String() != "SELECT 1" {
				t.Errorf("query callback %d answered tag=%q, error=%v, want SELECT 1 and nil", i, query.CommandTag, query.Err)
			}
		} else if states[i] != "transport" && !ReadSQLState(query.Err).Is(states[i]) {
			t.Errorf("query callback %d error=%v, want SQLSTATE %s", i, query.Err, states[i])
		} else if states[i] == "transport" && !errors.Is(query.Err, wantErr) {
			t.Errorf("query callback %d error=%v, want %v", i, query.Err, wantErr)
		}
	}
	if wantErr == nil && trace.ends[0].Err != nil || wantErr != nil && !errors.Is(trace.ends[0].Err, wantErr) {
		t.Errorf("batch end error=%v, want %v", trace.ends[0].Err, wantErr)
	}
}

func TestSessionLockSenderBindsArgumentsWithoutPreprepare(t *testing.T) {
	t.Parallel()
	s := openEmptyTestStore(t)
	for _, row := range []struct {
		name string
		sql  string
		args []any
		text []string
	}{
		{"integer", `select pg_catalog.pg_advisory_lock($1::pg_catalog.int8)`, []any{int64(7287471)}, []string{"7287471"}},
		{"unqualified integer", `select pg_advisory_lock($1)`, []any{int64(7287479)}, []string{"7287479"}},
		{"boolean", `select pg_advisory_lock(` + graphQLSlotSQLKey + `)`, []any{int64(7287472), false}, []string{"7287472", "f"}},
		{"text", sessionLegacyRoomSQL, []any{"bound:'; select 1; --"}, []string{"bound:'; select 1; --"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			trace := &sessionSenderTrace{}
			config := s.Pool.Config()
			config.ConnConfig.Tracer = trace
			conn, wire := openSessionSenderPool(t, config)
			defer func() { _ = conn.Conn().Close(context.Background()) }()
			for range 2 {
				*trace = sessionSenderTrace{}
				wire.reset()
				if err := ExecSessionLockWait(t.Context(), conn.Conn(), row.sql, row.args...); err != nil {
					t.Fatal(err)
				}
				requireSessionLockPipeline(t, wire, row.sql, row.text...)
				trace.require(t, []string{LiftDefaultStatementTimeout, row.sql}, []string{"", ""}, nil)
				if !slices.Equal(trace.results[1].Args, row.args) || trace.closedAtEnd || trace.busyAtEnd || trace.statusAtEnd != 'I' {
					t.Fatalf("the traced wait did not drain on its original arguments: args=%v, closed=%t, busy=%t, status=%q", trace.results[1].Args, trace.closedAtEnd, trace.busyAtEnd, trace.statusAtEnd)
				}
			}
		})
	}
}

type sessionLockRewriter struct {
	called bool
}

func (rewriter *sessionLockRewriter) RewriteQuery(context.Context, *pgx.Conn, string, []any) (string, []any, error) {
	rewriter.called = true
	return `select pg_catalog.pg_advisory_lock(7287499::pg_catalog.int8)`, nil, nil
}

func TestSessionLockSenderRefusesQueryRewritersWithoutCallingThem(t *testing.T) {
	t.Parallel()
	s := openEmptyTestStore(t)
	conn, wire := openSessionSenderPool(t, s.Pool.Config())
	defer func() { _ = conn.Conn().Close(context.Background()) }()
	pid := conn.Conn().PgConn().PID()
	rewriter := &sessionLockRewriter{}
	err := ExecSessionLockWait(t.Context(), conn.Conn(), `select pg_catalog.pg_advisory_lock($1::pg_catalog.int8)`, rewriter, int64(7287473))
	if err == nil || rewriter.called || len(wire.snapshot()) != 0 || conn.Conn().IsClosed() {
		t.Fatalf("query rewriter refusal: error=%v, called=%t, wire=%x, closed=%t", err, rewriter.called, wire.snapshot(), conn.Conn().IsClosed())
	}
	var still uint32
	if err := conn.QueryRow(t.Context(), `select pg_catalog.pg_backend_pid()`).Scan(&still); err != nil || still != pid {
		t.Fatalf("the refused session is no longer backend %d: backend=%d, error=%v", pid, still, err)
	}
}

type sessionLockEncodingFailure struct {
	err error
}

func (failure sessionLockEncodingFailure) Value() (driver.Value, error) {
	return nil, failure.err
}

func TestSessionLockSenderEndsEncodingFailureOnceWithoutSending(t *testing.T) {
	t.Parallel()
	s := openEmptyTestStore(t)
	trace := &sessionSenderTrace{}
	config := s.Pool.Config()
	config.ConnConfig.Tracer = trace
	conn, wire := openSessionSenderPool(t, config)
	failure := errors.New("session lock argument encoding failed")
	err := ExecSessionLockWait(t.Context(), conn.Conn(), `select pg_catalog.pg_advisory_lock($1::pg_catalog.int8)`, sessionLockEncodingFailure{failure})
	if !errors.Is(err, failure) || !conn.Conn().IsClosed() {
		t.Fatalf("encoding failure=%v, closed=%t, want the first error and retirement", err, conn.Conn().IsClosed())
	}
	trace.require(t, nil, nil, failure)
	if trace.closedAtEnd {
		t.Fatal("the encoding failure retired its session before the batch end callback")
	}
	for _, message := range sessionLockMessages(t, wire) {
		if _, ok := message.(*pgproto3.Terminate); !ok {
			t.Fatalf("encoding failure sent %T before retiring its session, want no query messages", message)
		}
	}
}

func TestSessionLockSenderTracesRealServerFailures(t *testing.T) {
	t.Parallel()
	s := openEmptyTestStore(t)
	if _, err := s.Pool.Exec(t.Context(), `create function session_lock_execution_failure() returns integer language plpgsql as $$
		begin raise exception using errcode = 'raise_exception', message = 'first session lock failure'; end $$`); err != nil {
		t.Fatal(err)
	}
	const lockSQL = `select pg_catalog.pg_advisory_lock($1::pg_catalog.int8)`
	for _, row := range []struct {
		name, firstSQL, state string
		queries               int
		closeOnError          bool
	}{
		{"parse failure reports remaining failures", `select no_such_session_lock_lift()`, pgerrcode.UndefinedFunction, 2, false},
		{"statement failure stops later events", `select session_lock_execution_failure()`, pgerrcode.RaiseException, 1, false},
		{"first statement error survives failed drain", `select session_lock_execution_failure()`, pgerrcode.RaiseException, 1, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			trace := &sessionSenderTrace{change: func(batch *pgx.Batch) { batch.QueuedQueries[0].SQL = row.firstSQL }}
			config := s.Pool.Config()
			config.ConnConfig.Tracer = trace
			if row.closeOnError {
				config.ConnConfig.OnPgError = func(*pgconn.PgConn, *pgconn.PgError) bool { return false }
			}
			conn, _ := openSessionSenderPool(t, config)
			err := ExecSessionLockWait(t.Context(), conn.Conn(), lockSQL, int64(7287474))
			if !ReadSQLState(err).Is(row.state) || !conn.Conn().IsClosed() {
				t.Fatalf("server failure=%v, closed=%t, want SQLSTATE %s and retirement", err, conn.Conn().IsClosed(), row.state)
			}
			queries, states := []string{row.firstSQL}, []string{row.state}
			if row.queries == 2 {
				queries, states = append(queries, lockSQL), append(states, row.state)
			}
			trace.require(t, queries, states, ReadSQLState(err).PgError())
			if !row.closeOnError && (trace.closedAtEnd || trace.busyAtEnd || trace.statusAtEnd != 'I') {
				t.Fatalf("the server error did not drain before tracing and retirement: closed=%t, busy=%t, status=%q", trace.closedAtEnd, trace.busyAtEnd, trace.statusAtEnd)
			}
		})
	}
}

func TestSessionLockSenderTracesTransportFailuresOnce(t *testing.T) {
	t.Parallel()
	s := openEmptyTestStore(t)
	const lockSQL = `select pg_catalog.pg_advisory_lock($1::pg_catalog.int8)`
	for _, phase := range []string{"write", "drain"} {
		t.Run(phase, func(t *testing.T) {
			trace := &sessionSenderTrace{}
			config := s.Pool.Config()
			config.ConnConfig.Tracer = trace
			conn, wire := openSessionSenderPool(t, config)
			failure := errors.New("session lock " + phase + " failed")
			wire.mu.Lock()
			if phase == "write" {
				wire.writeErr = failure
			} else {
				wire.drainErr = failure
			}
			wire.mu.Unlock()
			err := ExecSessionLockWait(t.Context(), conn.Conn(), lockSQL, int64(7287475))
			if !errors.Is(err, failure) || !conn.Conn().IsClosed() {
				t.Fatalf("transport failure=%v, closed=%t, want the original failure and retirement", err, conn.Conn().IsClosed())
			}
			states := []string{"", ""}
			if phase == "write" {
				states = []string{"transport", "transport"}
			}
			trace.require(t, []string{LiftDefaultStatementTimeout, lockSQL}, states, failure)
		})
	}
}

func TestSessionLockSocketObserverDetectsAnUncheckedRawBatch(t *testing.T) {
	t.Parallel()
	s := openEmptyTestStore(t)
	conn, wire := openSessionSenderPool(t, s.Pool.Config())
	defer func() { _ = conn.Conn().Close(context.Background()) }()
	const unchecked = `select pg_catalog.pg_advisory_lock(k) from (values (7287476::pg_catalog.int8)) as v(k)`
	if err := ExecSessionLockWait(t.Context(), conn.Conn(), unchecked); err == nil || len(wire.snapshot()) != 0 {
		t.Fatalf("the unknown SQL must refuse before the observer control: error=%v, wire=%x", err, wire.snapshot())
	}
	batch := &pgconn.Batch{}
	batch.ExecParams(LiftDefaultStatementTimeout, nil, nil, nil, nil)
	batch.ExecParams(unchecked, nil, nil, nil, nil)
	if err := conn.Conn().PgConn().ExecBatch(t.Context(), batch).Close(); err != nil {
		t.Fatalf("execute the refusal-bypass socket control: %v", err)
	}
	requireSessionLockPipeline(t, wire, unchecked)
}

//nolint:paralleltest // the failure case measures the caller's 200 ms statement timeout.
func TestSessionLockSenderKeepsTheCallersOwnBound(t *testing.T) {
	s := openEmptyTestStore(t)
	const lockSQL = `select pg_catalog.pg_advisory_lock($1::pg_catalog.int8)`
	for _, row := range []struct {
		name    string
		key     int64
		bound   string
		release bool
	}{
		{"ends at its own bound", 7287477, "200ms", false},
		{"restores its own bound after success", 7287478, "2s", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			holder, err := s.Pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = holder.Rollback(context.Background()) }()
			if _, err := holder.Exec(t.Context(), `select pg_catalog.pg_advisory_xact_lock($1::pg_catalog.int8)`, row.key); err != nil {
				t.Fatal(err)
			}
			trace := &sessionSenderTrace{}
			config := s.Pool.Config()
			config.ConnConfig.Tracer = trace
			config.ConnConfig.RuntimeParams["statement_timeout"] = "5s"
			conn, wire := openSessionSenderPool(t, config)
			if _, err := conn.Exec(t.Context(), `select pg_catalog.set_config('statement_timeout', $1, false)`, row.bound); err != nil {
				t.Fatal(err)
			}
			var recorded string
			if err := conn.QueryRow(t.Context(), `select pg_catalog.current_setting('dispatch.default_statement_timeout')`).Scan(&recorded); err != nil || recorded != "5s" {
				t.Fatalf("the recorded default is %q: %v, want 5s distinct from the caller's bound", recorded, err)
			}
			wire.reset()
			waitCtx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			waited, exited := make(chan error, 1), make(chan struct{})
			go func() {
				defer close(exited)
				waited <- ExecSessionLockWait(waitCtx, conn.Conn(), lockSQL, row.key)
			}()
			defer func() {
				cancel()
				<-exited
			}()
			if row.release {
				testwait.Until(t, "the bounded session to queue for the advisory lock", func() (bool, bool) {
					queued := lockWaitQueued(t, holder, conn.Conn().PgConn().PID())
					return queued, queued
				})
				if err := holder.Commit(t.Context()); err != nil {
					t.Fatal(err)
				}
			}
			err = testwait.Receive(t, "the session wait under its caller's own bound", waited)
			if !row.release {
				if !ReadSQLState(err).Is(pgerrcode.QueryCanceled) || waitCtx.Err() != nil || !conn.Conn().IsClosed() {
					t.Fatalf("the caller-bound wait answered %v, context=%v, closed=%t, want PostgreSQL timeout and retirement", err, waitCtx.Err(), conn.Conn().IsClosed())
				}
				trace.require(t, []string{LiftDefaultStatementTimeout, lockSQL}, []string{"", pgerrcode.QueryCanceled}, ReadSQLState(err).PgError())
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			requireSessionLockPipeline(t, wire, lockSQL, "7287478")
			trace.require(t, []string{LiftDefaultStatementTimeout, lockSQL}, []string{"", ""}, nil)
			var bound string
			if err := conn.QueryRow(t.Context(), `show statement_timeout`).Scan(&bound); err != nil || bound != row.bound {
				t.Fatalf("the successful session restored %q: %v, want caller bound %q", bound, err, row.bound)
			}
			if _, err := conn.Exec(t.Context(), `select pg_catalog.pg_advisory_unlock($1::pg_catalog.int8)`, row.key); err != nil {
				t.Fatal(err)
			}
		})
	}
}
