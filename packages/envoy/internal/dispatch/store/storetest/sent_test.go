package storetest

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgproto3"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func encoded[M interface{ Encode([]byte) ([]byte, error) }](t *testing.T, messages ...M) []byte {
	t.Helper()
	var bytes []byte
	for _, message := range messages {
		var err error
		if bytes, err = message.Encode(bytes); err != nil {
			t.Fatalf("encode %T: %v", message, err)
		}
	}
	return bytes
}

func fed(written, answered []byte, width int) (*SentStatements, *sendingConn) {
	sent := &SentStatements{}
	conn := newSendingConn(nil, sent)
	for start := 0; start < len(written); start += width {
		conn.readWritten(written[start:min(start+width, len(written))])
	}
	for start := 0; start < len(answered); start += width {
		conn.readAnswered(answered[start:min(start+width, len(answered))])
	}
	return sent, conn
}

func startup() []byte {
	packet := make([]byte, startupHeaderBytes)
	binary.BigEndian.PutUint32(packet, startupHeaderBytes)
	binary.BigEndian.PutUint32(packet[4:], 196608)
	return packet
}

func TestSentStatementsReadEveryWriteWhateverItsCut(t *testing.T) {
	const query = "select $1::bigint, $2::text"
	written := append(startup(), encoded[pgproto3.FrontendMessage](t,
		&pgproto3.Parse{Name: "rule", Query: query},
		&pgproto3.Bind{DestinationPortal: "named", PreparedStatement: "rule", Parameters: [][]byte{[]byte("42"), []byte("destination")}},
		&pgproto3.Bind{DestinationPortal: "unused", PreparedStatement: "rule", Parameters: [][]byte{[]byte("7"), []byte("elsewhere")}},
		&pgproto3.Execute{Portal: "named"},
		&pgproto3.Sync{},
		&pgproto3.Query{String: PoolPing},
	)...)
	row := &pgproto3.DataRow{Values: [][]byte{[]byte("42"), []byte("destination")}}
	rowBytes := len(encoded[pgproto3.BackendMessage](t, row))
	answered := encoded[pgproto3.BackendMessage](t,
		&pgproto3.AuthenticationOk{},
		&pgproto3.ReadyForQuery{TxStatus: 'I'},
		&pgproto3.ParseComplete{},
		&pgproto3.BindComplete{},
		&pgproto3.BindComplete{},
		row,
		&pgproto3.CommandComplete{CommandTag: []byte("SELECT 1")},
		&pgproto3.ReadyForQuery{TxStatus: 'I'},
		&pgproto3.EmptyQueryResponse{},
		&pgproto3.ReadyForQuery{TxStatus: 'I'},
	)
	for width := 1; width <= max(len(written), len(answered)); width++ {
		sent, _ := fed(written, answered, width)
		got := sent.Statements()
		if len(got) != 2 || got[0].SQL != query || got[0].Failed || got[1].SQL != PoolPing || len(sent.Blind()) != 0 {
			t.Fatalf("read %d bytes at a time: recorded %+v, blind %v; want the Execute and the ping", width, got, sent.Blind())
		}
		event, readEvent := got[0].Integer(0)
		destination, readDestination := got[0].Text(1)
		if !readEvent || !readDestination || event != 42 || destination != "destination" {
			t.Fatalf("read %d bytes at a time: the Execute's values read %d %q, want 42 and destination", width, event, destination)
		}
		if got[0].Rows != 1 || got[0].MaxColumnBytes != 11 || got[0].ResultBytes != rowBytes ||
			got[1].Rows != 0 || got[1].MaxColumnBytes != 0 || got[1].ResultBytes != 0 {
			t.Fatalf("read %d bytes at a time: the Execute answered %+v and the ping %+v, want one row with an 11-byte column and %d wire bytes, then no rows",
				width, got[0], got[1], rowBytes)
		}
	}

	greeted := encoded[pgproto3.BackendMessage](t, &pgproto3.ReadyForQuery{TxStatus: 'I'})
	sent, _ := fed(startup(), append(greeted, encoded[pgproto3.BackendMessage](t, &pgproto3.BindComplete{})...), 1)
	if blind := sent.Blind(); len(blind) != 1 {
		t.Fatalf("an answer nothing sent waits for: blind %v, want it reported", blind)
	}
	sent, _ = fed(append(startup(), encoded[pgproto3.FrontendMessage](t, &pgproto3.Execute{Portal: "never bound"}, &pgproto3.Sync{})...),
		append(greeted, encoded[pgproto3.BackendMessage](t, &pgproto3.CommandComplete{CommandTag: []byte("SELECT 1")})...), 1)
	if blind := sent.Blind(); len(blind) != 1 || len(sent.Statements()) != 0 {
		t.Fatalf("a run of a portal never bound: blind %v, recorded %+v; want it reported and nothing recorded", blind, sent.Statements())
	}
	sent, _ = fed(append(startup(), encoded[pgproto3.FrontendMessage](t,
		&pgproto3.Parse{Query: query}, &pgproto3.Bind{}, &pgproto3.Execute{}, &pgproto3.Sync{})...),
		append(greeted, encoded[pgproto3.BackendMessage](t,
			&pgproto3.ParseComplete{}, &pgproto3.BindComplete{},
			&pgproto3.ErrorResponse{Severity: "ERROR", Code: pgerrcode.InFailedSQLTransaction, Message: "current transaction is aborted"},
			&pgproto3.ReadyForQuery{TxStatus: 'E'})...), 1)
	if got := sent.Statements(); len(got) != 1 || !got[0].Failed || !store.SQLStateOf(got[0].Code).Is(pgerrcode.InFailedSQLTransaction) || got[0].SQL != query || len(sent.Blind()) != 0 {
		t.Fatalf("an Execute the server refused: recorded %+v, blind %v; want it recorded as failed, with its code", got, sent.Blind())
	}
}

func drain(t *testing.T, frontend *pgproto3.Frontend, refused bool) bool {
	t.Helper()
	failed := false
	for {
		message, err := frontend.Receive()
		if err != nil {
			t.Fatalf("read the server's answer: %v", err)
		}
		switch message := message.(type) {
		case *pgproto3.ErrorResponse:
			if !refused {
				t.Fatalf("the server refused: %s %s", message.Code, message.Message)
			}
			failed = true
		case *pgproto3.ReadyForQuery:
			return failed
		}
	}
}

func counted(sent *SentStatements, before int, query string) (ran, refused int) {
	for _, statement := range sent.Statements()[before:] {
		switch {
		case statement.Failed:
			refused++
		case statement.SQL == query:
			ran++
		}
	}
	return ran, refused
}

func TestSentStatementsCountWhatTheServerRuns(t *testing.T) {
	ctx := context.Background()
	database := Open(t)
	sent := &SentStatements{}
	recorded := SentStore(t, database, sent)
	conn, err := recorded.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire a connection: %v", err)
	}
	defer conn.Release()
	for _, statement := range []string{"create sequence sent_runs", "create sequence sent_bound", "begin"} {
		if _, err := conn.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	const run, bound = "select nextval('sent_runs')", "select nextval('sent_bound')"
	frontend := conn.Conn().PgConn().Frontend()
	before := len(sent.Statements())
	frontend.Send(&pgproto3.Parse{Name: "runs", Query: run})
	frontend.Send(&pgproto3.Bind{DestinationPortal: "later", PreparedStatement: "runs"})
	frontend.Send(&pgproto3.Parse{Name: "bound", Query: bound})
	frontend.Send(&pgproto3.Bind{DestinationPortal: "never run", PreparedStatement: "bound"})
	frontend.Send(&pgproto3.Sync{})
	if err := frontend.Flush(); err != nil {
		t.Fatalf("bind the portals: %v", err)
	}
	drain(t, frontend, false)
	ranAtBind, _ := counted(sent, before, run)
	boundAtBind, _ := counted(sent, before, bound)
	before = len(sent.Statements())
	frontend.Send(&pgproto3.Execute{Portal: "later"})
	frontend.Send(&pgproto3.Sync{})
	if err := frontend.Flush(); err != nil {
		t.Fatalf("run the portal: %v", err)
	}
	drain(t, frontend, false)
	ranLater, _ := counted(sent, before, run)
	if _, err := conn.Exec(ctx, "commit"); err != nil {
		t.Fatalf("commit: %v", err)
	}
	var runs int64
	var boundCalled bool
	if err := database.Pool.QueryRow(ctx, `select (select last_value from sent_runs), (select is_called from sent_bound)`).Scan(&runs, &boundCalled); err != nil {
		t.Fatalf("read the sequences: %v", err)
	}
	if runs != 1 || boundCalled || ranAtBind+boundAtBind != 0 || ranLater != 1 {
		t.Fatalf("the server ran the bound-then-run portal %d times and the never-run one %v; recorded %d at the Binds and %d at the later Execute; want 1, false, 0 and 1",
			runs, boundCalled, ranAtBind+boundAtBind, ranLater)
	}

	before = len(sent.Statements())
	frontend.Send(&pgproto3.Execute{Portal: "later"})
	frontend.Send(&pgproto3.Sync{})
	if err := frontend.Flush(); err != nil {
		t.Fatalf("run the portal after its transaction: %v", err)
	}
	if !drain(t, frontend, true) {
		t.Fatal("control: the server ran a portal whose transaction had ended")
	}
	if ran, refused := counted(sent, before, run); ran != 0 || refused != 1 || len(sent.Blind()) != 0 {
		t.Fatalf("an Execute of a portal whose transaction ended: recorded %d run and %d refused, blind %v; want 0, 1 and nothing it could not read",
			ran, refused, sent.Blind())
	}

	sent = &SentStatements{}
	recorded = SentStore(t, database, sent)
	const read = "select $1::bigint"
	ways := 0
	for _, mode := range []pgx.QueryExecMode{pgx.QueryExecModeCacheStatement, pgx.QueryExecModeCacheDescribe, pgx.QueryExecModeDescribeExec, pgx.QueryExecModeExec} {
		for range 2 {
			var value int64
			if err := recorded.Pool.QueryRow(ctx, read, mode, int64(42)).Scan(&value); err != nil {
				t.Fatalf("run the read in mode %v: %v", mode, err)
			}
			ways++
		}
	}
	named, err := recorded.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire a connection: %v", err)
	}
	if _, err := named.Conn().Prepare(ctx, "named", read); err != nil {
		t.Fatalf("prepare the read by name: %v", err)
	}
	for range 2 {
		var value int64
		if err := named.QueryRow(ctx, "named", int64(42)).Scan(&value); err != nil {
			t.Fatalf("run the read by name: %v", err)
		}
		ways++
	}
	if err := named.Conn().PgConn().Ping(ctx); err != nil {
		t.Fatalf("ping: %v", err)
	}
	named.Release()
	batch := &pgx.Batch{}
	batch.Queue(read, int64(42))
	batch.Queue(read, int64(42))
	if err := recorded.Pool.SendBatch(ctx, batch).Close(); err != nil {
		t.Fatalf("run the batch: %v", err)
	}
	ways += 2
	reads, pings := 0, 0
	for _, statement := range sent.Statements() {
		switch {
		case statement.Failed:
			t.Errorf("the server refused %q (%s), want every statement run", statement.SQL, statement.Code)
		case statement.SQL == read:
			reads++
			if value, readValue := statement.Integer(0); !readValue || value != 42 {
				t.Errorf("a read was recorded with the value %d (read %v), want 42", value, readValue)
			}
		case statement.SQL == PoolPing:
			pings++
		}
	}
	if reads != ways || pings == 0 || len(sent.Blind()) != 0 {
		t.Fatalf("recorded %d reads and %d pings, blind %v; want %d reads, the ping and nothing it could not read", reads, pings, sent.Blind(), ways)
	}
}

func TestSentStatementsCountTheBytesOfTheRowsEachStatementAnswers(t *testing.T) {
	ctx := context.Background()
	database := Open(t)
	sent := &SentStatements{}
	recorded := SentStore(t, database, sent)
	rowBytes := len(encoded[pgproto3.BackendMessage](t, &pgproto3.DataRow{Values: [][]byte{[]byte(strings.Repeat("x", 1000))}}))
	if rowBytes != 1011 {
		t.Fatalf("control: a DataRow of one 1,000-byte column encodes to %d bytes, want 1,011", rowBytes)
	}

	const twoRows = "select repeat('x', 1000) from generate_series(1, 2)"
	rows, err := recorded.Pool.Query(ctx, twoRows)
	if err != nil {
		t.Fatalf("read two rows: %v", err)
	}
	read := 0
	for rows.Next() {
		read++
	}
	if rows.Close(); rows.Err() != nil || read != 2 {
		t.Fatalf("read two rows: %d rows, %v", read, rows.Err())
	}
	conn, err := recorded.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire a connection: %v", err)
	}
	defer conn.Release()
	const oneThenNone = "select repeat('x', 1000); select 1 where false"
	if _, err := conn.Conn().PgConn().Exec(ctx, oneThenNone).ReadAll(); err != nil {
		t.Fatalf("run two statements in one simple query: %v", err)
	}
	const write = "create table sent_row_bytes (v text)"
	if _, err := conn.Exec(ctx, write); err != nil {
		t.Fatalf("%s: %v", write, err)
	}

	var got []string
	for _, statement := range sent.Statements() {
		switch statement.SQL {
		case twoRows, oneThenNone, write:
			got = append(got, fmt.Sprintf("%s: rows=%d longest=%d bytes=%d", statement.SQL, statement.Rows, statement.MaxColumnBytes, statement.ResultBytes))
		}
	}
	want := []string{
		fmt.Sprintf("%s: rows=2 longest=1000 bytes=%d", twoRows, 2*rowBytes),
		fmt.Sprintf("%s: rows=1 longest=1000 bytes=%d", oneThenNone, rowBytes),
		fmt.Sprintf("%s: rows=0 longest=0 bytes=0", oneThenNone),
		fmt.Sprintf("%s: rows=0 longest=0 bytes=0", write),
	}
	if !slices.Equal(got, want) || len(sent.Blind()) != 0 {
		t.Fatalf("recorded the statements with their row bytes %q, blind %v; want %q and nothing it could not read", got, sent.Blind(), want)
	}
}

// A connection's first statement is its pool's connect hook's record of the session's default
// statement_timeout (store.RecordDefaultStatementTimeoutQuery), marked ConnectionFirst; no later
// statement of that connection is, the same text sent again included, and the first statement of a
// second connection is.
func TestSentStatementsMarkEachConnectionsFirstStatement(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := Open(t)
	sent := &SentStatements{}
	recorded := SentStore(t, database, sent)
	first, err := recorded.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire a connection: %v", err)
	}
	defer first.Release()
	second, err := recorded.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire a second connection: %v", err)
	}
	defer second.Release()
	for _, conn := range []*pgx.Conn{first.Conn(), second.Conn()} {
		if _, err := conn.PgConn().Exec(ctx, store.RecordDefaultStatementTimeoutQuery).ReadAll(); err != nil {
			t.Fatalf("send the record again: %v", err)
		}
	}
	var got []string
	for _, statement := range sent.Statements() {
		if statement.SQL == store.RecordDefaultStatementTimeoutQuery {
			got = append(got, fmt.Sprintf("%t %s", statement.ConnectionFirst, statement.SQL))
		}
	}
	record := store.RecordDefaultStatementTimeoutQuery
	want := []string{"true " + record, "true " + record, "false " + record, "false " + record}
	if !slices.Equal(got, want) || len(sent.Blind()) != 0 {
		t.Fatalf("recorded %q, blind %v; want %q: each connection's connect hook first, then the same text sent again", got, sent.Blind(), want)
	}
}

func TestSentStatementsCountNothingTheServerRefuses(t *testing.T) {
	ctx := context.Background()
	database := Open(t)
	const read = "select $1::bigint"
	for _, scenario := range []struct {
		name         string
		ran, refused int
	}{
		{name: "a Bind refused after the statement is closed", ran: 1},
		{name: "an Execute in a failed transaction", refused: 1},
		{name: "an Execute after a refused Parse"},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			sent := &SentStatements{}
			conn, err := SentStore(t, database, sent).Pool.Acquire(ctx)
			if err != nil {
				t.Fatalf("acquire a connection: %v", err)
			}
			defer conn.Release()
			if _, err := conn.Exec(ctx, "begin"); err != nil {
				t.Fatalf("begin: %v", err)
			}
			frontend := conn.Conn().PgConn().Frontend()
			round := func(refused bool, messages ...pgproto3.FrontendMessage) {
				t.Helper()
				for _, message := range messages {
					frontend.Send(message)
				}
				if err := frontend.Flush(); err != nil {
					t.Fatalf("send: %v", err)
				}
				if drain(t, frontend, refused) != refused {
					t.Fatalf("the server refused nothing, want the refusal the scenario makes")
				}
			}
			messages := []pgproto3.FrontendMessage{
				&pgproto3.Parse{Name: "statement", Query: read},
				&pgproto3.Bind{DestinationPortal: "portal", PreparedStatement: "statement", Parameters: [][]byte{[]byte("55")}},
			}
			switch scenario.name {
			case "a Bind refused after the statement is closed":
				messages = append(messages,
					&pgproto3.Execute{Portal: "portal"},
					&pgproto3.Close{ObjectType: 'S', Name: "statement"},
					&pgproto3.Parse{Name: "statement", Query: read},
					&pgproto3.Bind{DestinationPortal: "portal", PreparedStatement: "statement", Parameters: [][]byte{[]byte("56")}},
				)
			case "an Execute in a failed transaction":
				round(false, append(messages, &pgproto3.Sync{})...)
				round(true, &pgproto3.Query{String: "select 1/0"})
				messages = nil
			case "an Execute after a refused Parse":
				messages = append(messages, &pgproto3.Parse{Name: "refused", Query: "select ("})
			}
			before := len(sent.Statements())
			round(true, append(messages, &pgproto3.Execute{Portal: "portal"}, &pgproto3.Sync{})...)
			ran, refused := counted(sent, before, read)
			if ran != scenario.ran || refused != scenario.refused || len(sent.Blind()) != 0 {
				t.Fatalf("recorded %d run and %d refused, blind %v; want %d run, %d refused and nothing it could not read",
					ran, refused, sent.Blind(), scenario.ran, scenario.refused)
			}
			for _, statement := range sent.Statements()[before:] {
				if value, readValue := statement.Integer(0); statement.SQL == read && !statement.Failed && (!readValue || value != 55) {
					t.Errorf("the run was recorded with the value %d (read %v), want 55, the portal's value before the refused Bind", value, readValue)
				}
			}
		})
	}
}

func TestSentStatementsEndsARoundTripAtEachSync(t *testing.T) {
	if os.Getenv(captureDirEnv) == "" {
		t.Parallel()
	}
	ctx := testwait.Context(t)
	database := Open(t)
	acquire := func(t *testing.T, pool *store.Pool) *pgxpool.Conn {
		t.Helper()
		conn, err := pool.Acquire(ctx)
		if err != nil {
			t.Fatalf("acquire recorded connection: %v", err)
		}
		testcleanup.Add(t, conn.Release)
		return conn
	}
	batch := func(t *testing.T, conn *pgx.Conn, queries []string, middle any, code string) {
		t.Helper()
		var batch pgx.Batch
		batch.Queue(queries[0], 1)
		batch.Queue(queries[1], middle)
		batch.Queue(queries[2], 3)
		err := conn.SendBatch(ctx, &batch).Close()
		if (code == "" && err != nil) || (code != "" && !store.ReadSQLState(err).Is(code)) {
			t.Fatalf("send batch %q: got %v, want SQLSTATE %q (empty means success)", queries, err, code)
		}
	}
	type action func(*testing.T, *pgxpool.Conn, *store.Pool, *SentStatements)
	send := func(queries []string, middle any, code string) action {
		return func(t *testing.T, conn *pgxpool.Conn, _ *store.Pool, _ *SentStatements) {
			batch(t, conn.Conn(), queries, middle, code)
		}
	}
	selectOne := func(t *testing.T, conn *pgx.Conn) {
		t.Helper()
		var n int
		if err := conn.QueryRow(ctx, "select 1", pgx.QueryExecModeSimpleProtocol).Scan(&n); err != nil || n != 1 {
			t.Fatalf("select 1: got %d (%v), want 1", n, err)
		}
	}
	warmBatch := wantTrip{kind: RoundTripSync, executed: batchSQL}
	prepareBatch := wantTrip{kind: RoundTripSync, prepared: batchSQL}
	simpleRead := wantTrip{kind: RoundTripSimple, executed: []string{"select 1"}}
	badBind := []string{batchFirst, bindRefused, batchSkipped}
	badExecute := []string{batchFirst, executeFails, batchSkipped}
	bindFailure := wantTrip{kind: RoundTripSync, executed: []string{batchFirst}, refused: []RefusedStatement{{SQL: bindRefused, Phase: RefusalBind, Code: pgerrcode.DivisionByZero}}}
	for _, tc := range []struct {
		name       string
		ping       bool
		setup, run action
		want       []wantTrip
	}{
		{name: "warm batch", want: []wantTrip{warmBatch},
			setup: send(batchSQL, "a", ""), run: send(batchSQL, "a", "")},
		{name: "new connection", want: []wantTrip{prepareBatch, warmBatch}, run: send(batchSQL, "a", "")},
		{name: "three unnamed statements sent in one write are one exchange of three",
			want: []wantTrip{{kind: RoundTripSync, prepared: batchSQL, executed: batchSQL}},
			run: func(t *testing.T, conn *pgxpool.Conn, _ *store.Pool, _ *SentStatements) {
				frontend := conn.Conn().PgConn().Frontend()
				for i, value := range []string{"1", "a", "3"} {
					frontend.Send(&pgproto3.Parse{Query: batchSQL[i]})
					frontend.Send(&pgproto3.Bind{Parameters: [][]byte{[]byte(value)}})
					frontend.Send(&pgproto3.Describe{ObjectType: 'P'})
					frontend.Send(&pgproto3.Execute{})
				}
				frontend.Send(&pgproto3.Sync{})
				if err := frontend.Flush(); err != nil {
					t.Fatalf("send three unnamed statements: %v", err)
				}
				drain(t, frontend, false)
			}},
		{name: "unprepared QueryRow", want: []wantTrip{
			{kind: RoundTripSync, prepared: []string{unpreparedRead}},
			{kind: RoundTripSync, executed: []string{unpreparedRead}},
		}, run: func(t *testing.T, conn *pgxpool.Conn, _ *store.Pool, _ *SentStatements) {
			var n int
			if err := conn.QueryRow(ctx, unpreparedRead, 21).Scan(&n); err != nil || n != 42 {
				t.Fatalf("unprepared QueryRow: got %d (%v), want 42", n, err)
			}
		}},
		{name: "simple query", want: []wantTrip{simpleRead},
			run: func(t *testing.T, conn *pgxpool.Conn, _ *store.Pool, _ *SentStatements) {
				selectOne(t, conn.Conn())
			}},
		{name: "Describe of already prepared statements", want: []wantTrip{{kind: RoundTripSync, prepared: []string{batchFirst, batchFirst}}},
			setup: func(t *testing.T, conn *pgxpool.Conn, _ *store.Pool, _ *SentStatements) {
				for _, name := range []string{"first", "second"} {
					if _, err := conn.Conn().Prepare(ctx, name, batchFirst); err != nil {
						t.Fatalf("prepare %s: %v", name, err)
					}
				}
			},
			run: func(t *testing.T, conn *pgxpool.Conn, _ *store.Pool, _ *SentStatements) {
				frontend := conn.Conn().PgConn().Frontend()
				for _, name := range []string{"first", "first", "second"} {
					frontend.Send(&pgproto3.Describe{ObjectType: 'S', Name: name})
				}
				frontend.Send(&pgproto3.Sync{})
				if err := frontend.Flush(); err != nil {
					t.Fatalf("flush Describes: %v", err)
				}
				drain(t, frontend, false)
			}},
		{name: "refused Bind", want: []wantTrip{{kind: RoundTripSync, prepared: badBind}, bindFailure}, run: send(badBind, 0, pgerrcode.DivisionByZero)},
		{name: "failed Execute", want: []wantTrip{
			{kind: RoundTripSync, prepared: badExecute},
			{kind: RoundTripSync, executed: []string{batchFirst, executeFails}, codes: []string{"", pgerrcode.DivisionByZero}},
		}, run: send(badExecute, 3, pgerrcode.DivisionByZero)},
		{name: "interleaved connections", want: []wantTrip{
			{kind: RoundTripStartup}, {kind: RoundTripSimple, executed: []string{store.RecordDefaultStatementTimeoutQuery}},
			simpleRead, {kind: RoundTripSync, prepared: []string{batchFirst}, executed: []string{batchFirst}}, simpleRead,
		}, run: func(t *testing.T, conn *pgxpool.Conn, pool *store.Pool, sent *SentStatements) {
			other := acquire(t, pool).Conn()
			trip, statement := len(sent.RoundTrips()), len(sent.Statements())
			frontend := conn.Conn().PgConn().Frontend()
			frontend.Send(&pgproto3.Parse{Query: batchFirst})
			frontend.Send(&pgproto3.Bind{Parameters: [][]byte{[]byte("1")}})
			frontend.Send(&pgproto3.Execute{})
			frontend.Send(&pgproto3.Flush{})
			if err := frontend.Flush(); err != nil {
				t.Fatalf("flush before Sync: %v", err)
			}
			for {
				message, err := frontend.Receive()
				if err != nil {
					t.Fatalf("receive before Sync: %v", err)
				}
				switch message := message.(type) {
				case *pgproto3.CommandComplete:
				case *pgproto3.ErrorResponse:
					t.Fatalf("server refused the first connection: %s %s", message.Code, message.Message)
				default:
					continue
				}
				break
			}
			if len(sent.RoundTrips()) != trip || len(sent.Statements()) != statement+1 {
				t.Fatal("the first statement completed before Sync, but its exchange must still be open")
			}
			selectOne(t, other)
			frontend.Send(&pgproto3.Sync{})
			if err := frontend.Flush(); err != nil {
				t.Fatalf("send Sync: %v", err)
			}
			drain(t, frontend, false)
			selectOne(t, other)
			trips := sent.RoundTrips()
			if len(trips) != trip+3 || trip < 4 || trips[trip-4].Kind != RoundTripStartup || trips[trip-2].Kind != RoundTripStartup {
				t.Fatalf("got exchanges %+v, want two startups with their setup followed by three queries", trips)
			}
			first, second := trips[trip-4].Connection, trips[trip-2].Connection
			if first == second || trips[trip].Connection != second || trips[trip+1].Connection != first || trips[trip+2].Connection != second {
				t.Fatalf("connections in ReadyForQuery order: %+v, want %d, %d, %d", trips[trip:], second, first, second)
			}
		}},
		{name: "pool idle check", ping: true, want: []wantTrip{{kind: RoundTripSimple, executed: []string{PoolPing}}},
			run: func(t *testing.T, conn *pgxpool.Conn, pool *store.Pool, _ *SentStatements) {
				previous := conn.Conn()
				conn.Release()
				if got := acquire(t, pool).Conn(); got != previous {
					t.Fatal("the idle check did not acquire the connection just released")
				}
			}},
		{name: "close after failed batch", want: []wantTrip{
			{kind: RoundTripSync, closes: 3}, {kind: RoundTripSync, prepared: badBind}, bindFailure,
		}, setup: send(badBind, 0, pgerrcode.DivisionByZero), run: send(badBind, 0, pgerrcode.DivisionByZero)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sent := &SentStatements{}
			ping := false
			recorded := SentStore(t, database, sent, SentStoreWithMaxConns(2), func(config *pgxpool.Config) {
				config.ShouldPing = func(context.Context, pgxpool.ShouldPingParams) bool { return ping }
			}, captureWire(t))
			pool := recorded.Pool
			if got := pool.Config().MaxConns; got != 2 {
				t.Fatalf("recorded pool has MaxConns %d, want 2", got)
			}
			conn := acquire(t, pool)
			if tc.setup != nil {
				tc.setup(t, conn, pool, sent)
			}
			before, beforeStatement := len(sent.RoundTrips()), len(sent.Statements())
			ping = tc.ping
			tc.run(t, conn, pool, sent)
			trips := sent.RoundTrips()
			if len(trips)-before != len(tc.want) {
				t.Fatalf("exchanges after %d: got %+v, want %+v", before, trips, tc.want)
			}
			for i, want := range tc.want {
				checkTrip(t, 0, i, trips[before+i], want)
			}
			if blind := sent.Blind(); len(blind) != 0 {
				t.Fatalf("the recorder could not read %v", blind)
			}
			if tc.name == "refused Bind" || tc.name == "close after failed batch" {
				if got := sent.Statements()[beforeStatement:]; len(got) != 1 || got[0].SQL != batchFirst || got[0].Failed {
					t.Fatalf("Statements after Bind refusal: got %+v, want only %q", got, batchFirst)
				}
			}
		})
	}
}

func TestSentStatementsNamesEachConnectionsApplication(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	sent := &SentStatements{}
	recorded := SentStore(t, Open(t), sent, func(config *pgxpool.Config) {
		config.ConnConfig.RuntimeParams["application_name"] = "a"
	})
	if _, err := recorded.Pool.Exec(ctx, "set application_name to 'not-the-startup-name'"); err != nil {
		t.Fatal(err)
	}
	config := recorded.Pool.Config().ConnConfig
	config.RuntimeParams["application_name"] = "b"
	conn, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(ctx) }()
	if _, err := conn.Exec(ctx, "select 1"); err != nil {
		t.Fatal(err)
	}
	trips := sent.RoundTrips()
	if len(trips) != 6 {
		t.Fatalf("exchanges: %+v, want a startup, the connect hook's setup and a query per connection", trips)
	}
	for i, name := range []string{"a", "b"} {
		startup, setup, query := trips[3*i], trips[3*i+1], trips[3*i+2]
		if startup.Kind != RoundTripStartup || startup.ApplicationName != name || setup.ApplicationName != name || query.ApplicationName != name ||
			setup.Connection != startup.Connection || query.Connection != startup.Connection {
			t.Fatalf("application %q: got startup %+v, setup %+v and query %+v", name, startup, setup, query)
		}
		if setup.Kind != RoundTripSimple || len(setup.Statements) != 1 ||
			!setup.Statements[0].ConnectHook() {
			t.Fatalf("application %q: setup exchange %+v, want the connect hook's record of the default statement_timeout", name, setup)
		}
	}
	if trips[0].Connection == trips[3].Connection || len(sent.Blind()) != 0 {
		t.Fatalf("got connection numbers %d and %d, blind %v; want distinct connections and no blind messages", trips[0].Connection, trips[3].Connection, sent.Blind())
	}
}

func TestSentStatementsNumberEachStatementWithTheConnectionThatSentIt(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	sent := &SentStatements{}
	recorded := SentStore(t, Open(t), sent, SentStoreWithMaxConns(2))
	sentOn := map[string]int{}
	for _, sql := range []string{"select 1 as first_held", "select 2 as second_held"} {
		conn, err := recorded.Pool.Acquire(ctx)
		if err != nil {
			t.Fatal(err)
		}
		testcleanup.Add(t, conn.Release)
		number, known := sent.ConnectionOf(conn.Conn())
		if !known {
			t.Fatalf("the recorder gave no number to the connection that sends %q", sql)
		}
		if _, other := (&SentStatements{}).ConnectionOf(conn.Conn()); other {
			t.Fatalf("another recorder gave a number to the connection that sends %q", sql)
		}
		if _, err := conn.Exec(ctx, sql, pgx.QueryExecModeSimpleProtocol); err != nil {
			t.Fatal(err)
		}
		sentOn[sql] = number
	}
	if first, second := sentOn["select 1 as first_held"], sentOn["select 2 as second_held"]; first == second {
		t.Fatalf("two connections held at once have the one number %d", first)
	}
	seen := 0
	for _, statement := range sent.Statements() {
		if want, ours := sentOn[statement.SQL]; ours {
			seen++
			if statement.Connection != want {
				t.Errorf("%q records connection %d, want %d, the number of the connection that sent it", statement.SQL, statement.Connection, want)
			}
		}
	}
	if seen != len(sentOn) {
		t.Errorf("recorded %d of the %d statements the test sent", seen, len(sentOn))
	}
	for _, trip := range sent.RoundTrips() {
		for _, statement := range trip.Statements {
			if statement.Connection != trip.Connection {
				t.Errorf("%q records connection %d in a round trip on connection %d", statement.SQL, statement.Connection, trip.Connection)
			}
		}
	}
	if _, known := sent.ConnectionOf(new(pgx.Conn)); known {
		t.Error("the recorder gave a number to a connection that never opened")
	}
}

func TestSentStatementsCountsTheRowsAndTheLongestColumnOfEachStatement(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	sent := &SentStatements{}
	recorded := SentStore(t, Open(t), sent)
	const query = "select repeat('s', n), case when n = 2 then repeat('é', 632) || 'x' end from generate_series(1, $1::int) n"
	conn, err := recorded.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	for _, mode := range []pgx.QueryExecMode{pgx.QueryExecModeCacheStatement, pgx.QueryExecModeSimpleProtocol} {
		before := len(sent.Statements())
		if _, err := conn.Exec(ctx, query, mode, 3); err != nil {
			t.Fatalf("%v: %v", mode, err)
		}
		got := sent.Statements()[before:]
		if len(got) != 1 || got[0].Rows != 3 || got[0].MaxColumnBytes != 1265 || got[0].ResultBytes != 1316 {
			t.Fatalf("%v: got %+v, want one statement with 3 rows, a 1,265-byte column and 1,316 wire bytes", mode, got)
		}
		trips := sent.RoundTrips()
		last := trips[len(trips)-1].Statements
		if len(last) != 1 || last[0].Rows != 3 || last[0].MaxColumnBytes != 1265 || last[0].ResultBytes != 1316 {
			t.Fatalf("%v: last exchange executed %+v, want one statement with 3 rows, a 1,265-byte column and 1,316 wire bytes", mode, last)
		}
	}
	if blind := sent.Blind(); len(blind) != 0 {
		t.Fatalf("the recorder could not read %v", blind)
	}
}

func TestSentStatementStringsReadsABoundArray(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := Open(t)
	rawIDs := make([][16]byte, len(ids))
	for i, id := range ids {
		var uuid pgtype.UUID
		if err := uuid.Scan(id); err != nil {
			t.Fatal(err)
		}
		rawIDs[i] = uuid.Bytes
	}
	for _, tc := range []struct {
		name, sql string
		mode      pgx.QueryExecMode
		arg       any
		want      []string
		format    int16
	}{
		{"binary text array", textArrayRead, pgx.QueryExecModeCacheStatement, words, words, 1},
		{"text text array", textArrayRead, pgx.QueryExecModeExec, words, words, 0},
		{"binary UUID array", uuidArrayRead, pgx.QueryExecModeCacheStatement, rawIDs, ids, 1},
		{"text UUID array with Describe", uuidArrayRead, pgx.QueryExecModeCacheStatement, ids, ids, 0},
		{"text UUID array without Describe", uuidArrayRead, pgx.QueryExecModeExec, ids, ids, 0},
		{"empty text array", textArrayRead, pgx.QueryExecModeCacheStatement, []string{}, []string{}, 1},
		{"scalar text with braces", "select length($1::text)", pgx.QueryExecModeExec, "{a,b}", nil, 0},
		{"multidimensional text array", textArrayRead, pgx.QueryExecModeCacheStatement, [][]string{{"a"}, {"b"}}, nil, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sent := &SentStatements{}
			recorded := SentStore(t, database, sent)
			var n int
			if err := recorded.Pool.QueryRow(ctx, tc.sql, tc.mode, tc.arg).Scan(&n); err != nil {
				t.Fatal(err)
			}
			statements := sent.Statements()
			if len(statements) != 2 || !statements[0].ConnectHook() || statements[1].SQL != tc.sql || len(sent.Blind()) != 0 {
				t.Fatalf("got %+v, blind %v; want setup, then the array query, and no blind messages", statements, sent.Blind())
			}
			query := statements[1]
			got, ok := query.Strings(0)
			if ok != (tc.want != nil) || !slices.Equal(got, tc.want) || query.format(0) != tc.format {
				t.Fatalf("Strings(0) = %q (%v) in format %d; want %q (%v) in format %d", got, ok, query.format(0), tc.want, tc.want != nil, tc.format)
			}
			if _, ok := query.Strings(1); ok {
				t.Fatal("Strings(1) read an argument that was not bound")
			}
		})
	}
}

func TestSentStoreRefusesTLSBeforeDial(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, host, mode string
	}{
		{name: "require", host: "127.0.0.1", mode: "require"},
		{name: "allow", host: "127.0.0.1", mode: "allow"},
		{name: "prefer", host: "127.0.0.1", mode: "prefer"},
		{name: "verify-ca", host: "127.0.0.1", mode: "verify-ca"},
		{name: "verify-full", host: "127.0.0.1", mode: "verify-full"},
		{name: "mixed originals", host: "127.0.0.1,192.0.2.1", mode: "disable"},
		{name: "mixed answers", host: "127.0.0.1,localhost", mode: "disable"},
	} {
		t.Run(row.name, func(t *testing.T) {
			config, err := pgxpool.ParseConfig("host=" + row.host + " user=observer sslmode=" + row.mode)
			if err != nil {
				t.Fatal(err)
			}
			config.MaxConns, config.MinConns, config.MinIdleConns = 1, 0, 0
			config.ConnConfig.LookupFunc = func(context.Context, string) ([]string, error) {
				return []string{"127.0.0.1", "192.0.2.1"}, nil
			}
			var dials atomic.Int32
			config.ConnConfig.DialFunc = func(context.Context, string, string) (net.Conn, error) {
				dials.Add(1)
				return nil, errors.New("the recorder dialed a protected fixture")
			}
			base, err := pgxpool.NewWithConfig(t.Context(), config)
			if err != nil {
				t.Fatal(err)
			}
			defer base.Close()
			recorded := SentStore(t, &store.Store{Pool: store.NewPool(base)}, &SentStatements{})
			conn, err := recorded.Pool.Acquire(t.Context())
			if conn != nil {
				conn.Release()
			}
			if err == nil || dials.Load() != 0 {
				t.Fatalf("protected or mixed recorder fixture: error=%v, dials=%d; want refusal before dial", err, dials.Load())
			}
		})
	}
}

func TestSentStorePinsLookupAndUsesTheSuppliedPeer(t *testing.T) {
	t.Parallel()
	config, err := pgxpool.ParseConfig("host=localhost port=6543 user=observer sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	config.MaxConns, config.MinConns, config.MinIdleConns = 1, 0, 0
	var lookups atomic.Int32
	config.ConnConfig.LookupFunc = func(context.Context, string) ([]string, error) {
		if lookups.Add(1) != 1 {
			return []string{"192.0.2.1"}, nil
		}
		return []string{"::1", "127.0.0.7"}, nil
	}
	stopped := errors.New("the supplied peer dial")
	addresses := make(chan string, 4)
	config.ConnConfig.DialFunc = func(_ context.Context, network, address string) (net.Conn, error) {
		if network != "tcp" {
			t.Errorf("network=%q; want tcp", network)
		}
		addresses <- address
		return nil, stopped
	}
	base, err := pgxpool.NewWithConfig(t.Context(), config)
	if err != nil {
		t.Fatal(err)
	}
	defer base.Close()
	recorded := SentStore(t, &store.Store{Pool: store.NewPool(base)}, &SentStatements{})
	for range 2 {
		conn, err := recorded.Pool.Acquire(t.Context())
		if conn != nil {
			conn.Release()
		}
		if !errors.Is(err, stopped) {
			t.Fatalf("pinned fixture acquisition: error=%v; want the configured peer dial", err)
		}
	}
	var got []string
	for range 4 {
		select {
		case address := <-addresses:
			got = append(got, address)
		default:
			t.Fatalf("peer attempts=%v; want both approved peers on each acquisition", got)
		}
	}
	want := []string{"[::1]:6543", "127.0.0.7:6543", "[::1]:6543", "127.0.0.7:6543"}
	if !slices.Equal(got, want) || lookups.Load() != 1 {
		t.Fatalf("pinned peer attempts=%v, lookups=%d; want %v and one original lookup", got, lookups.Load(), want)
	}
}
