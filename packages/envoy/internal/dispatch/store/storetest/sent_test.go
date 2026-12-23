package storetest

import (
	"context"
	"encoding/binary"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgproto3"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// encoded is the wire bytes of messages, in order.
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

// fed is a sendingConn on no network connection that has read written as the connection's writes
// and then answered as the server's answers, each in pieces of width bytes.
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

// startup is a startup packet of protocol 3.0 with no parameters.
func startup() []byte {
	packet := make([]byte, startupHeaderBytes)
	binary.BigEndian.PutUint32(packet, startupHeaderBytes)
	binary.BigEndian.PutUint32(packet[4:], 196608)
	return packet
}

// The recorder reads a statement whatever the reads and writes cut its bytes into: here a startup,
// a statement prepared by name, a portal bound to it and a second bound and never run, an Execute
// of the first, a Sync and a ping, and the server's answers to each, a few bytes at a time at every
// width. It records the Execute, with the values its portal was bound with and the bytes of the row
// the server answered it with, once the server says it ran it, and the ping, which answers no row -
// not the Bind that nothing ran. An answer nothing waits for, and a run of a portal the server never
// acknowledged binding, are each something it cannot read, which it reports rather than passing
// over; an Execute the server refuses is recorded as failed.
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
		event, readEvent := got[0].Int8(0)
		destination, readDestination := got[0].Text(1)
		if !readEvent || !readDestination || event != 42 || destination != "destination" {
			t.Fatalf("read %d bytes at a time: the Execute's values read %d %q, want 42 and destination", width, event, destination)
		}
		if got[0].ResultBytes != rowBytes || got[1].ResultBytes != 0 {
			t.Fatalf("read %d bytes at a time: the Execute answered %d bytes of rows and the ping %d, want the one DataRow's %d and none",
				width, got[0].ResultBytes, got[1].ResultBytes, rowBytes)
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

// drain reads the server's messages up to its next ReadyForQuery, failing on an error unless
// refused, and answers whether it refused one.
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

// counted is how many statements recorded since the before'th one the server ran with the SQL
// query, and how many it refused.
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

// The recorder counts what the server runs, which a sequence it advances counts too: each
// statement is recorded when the server says it ran it, so a portal bound in one round trip of a
// transaction and run in a later one is recorded in the later, and a Bind nothing runs is not
// recorded at all. A portal ends with its transaction: once the server says none is open, an
// Execute of it is one the server refuses, which the recorder records as failed. Every way pgx
// sends a statement shows - each of its four modes of running a query, a statement prepared and
// run by name, a batch - and so does the pool's ping, with nothing the recorder could not read.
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
			if value, readValue := statement.Int8(0); !readValue || value != 42 {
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

// Each statement carries the bytes of the rows the server answered it with: here two rows of one
// text column of 1,000 bytes read through pgx's extended protocol, whose statement carries two of
// that row's DataRow messages; a simple query of two statements, whose first answers one such row
// and whose second answers none, each counted apart; and a write that answers no row. One such row
// is 1,011 bytes on the wire: its type byte, its length, its column count, the column's length and
// its 1,000 bytes.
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
			got = append(got, fmt.Sprintf("%s: %d", statement.SQL, statement.ResultBytes))
		}
	}
	want := []string{
		fmt.Sprintf("%s: %d", twoRows, 2*rowBytes),
		fmt.Sprintf("%s: %d", oneThenNone, rowBytes),
		fmt.Sprintf("%s: %d", oneThenNone, 0),
		fmt.Sprintf("%s: %d", write, 0),
	}
	if !slices.Equal(got, want) || len(sent.Blind()) != 0 {
		t.Fatalf("recorded the statements with their row bytes %q, blind %v; want %q and nothing it could not read", got, sent.Blind(), want)
	}
}

// What the server refuses or skips is not a statement it ran: a Bind it refuses binds nothing, and
// the Execute after it is skipped with every message up to the Sync; an Execute in a transaction
// that already failed is refused; an Execute after a Parse the server refuses is skipped. In each
// the recorder counts as run only what the server ran, keeps the values the portal held before the
// refused Bind, and records each refused Execute as failed, with nothing it could not read.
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
				if value, readValue := statement.Int8(0); statement.SQL == read && !statement.Failed && (!readValue || value != 55) {
					t.Errorf("the run was recorded with the value %d (read %v), want 55, the portal's value before the refused Bind", value, readValue)
				}
			}
		})
	}
}

// Each connection the recorder wraps has an id of its own: two connections' statements carry
// different ids, one connection's statements share its id, and SentConn names the id a
// connection's statements carry. A connection the recorder does not wrap has none. A test keeps
// one transaction's statements apart from what the store's other connections send meanwhile by
// that id.
func TestSentStatementsNameTheConnectionThatSentEach(t *testing.T) {
	ctx := context.Background()
	database := Open(t)
	sent := &SentStatements{}
	recorded := SentStore(t, database, sent)
	first, err := recorded.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire the first connection: %v", err)
	}
	defer first.Release()
	second, err := recorded.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire the second connection: %v", err)
	}
	defer second.Release()
	firstID, firstRecorded := SentConn(first.Conn())
	secondID, secondRecorded := SentConn(second.Conn())
	if !firstRecorded || !secondRecorded || firstID == 0 || secondID == 0 || firstID == secondID {
		t.Fatalf("SentConn named %d (%t) and %d (%t), want two different ids of recorded connections",
			firstID, firstRecorded, secondID, secondRecorded)
	}
	before := len(sent.Statements())
	order := []*pgxpool.Conn{first, second, first}
	for _, conn := range order {
		if _, err := conn.Exec(ctx, "select 1"); err != nil {
			t.Fatalf("select 1: %v", err)
		}
	}
	var got []uint64
	for _, statement := range sent.Statements()[before:] {
		if statement.SQL != "select 1" {
			t.Fatalf("recorded %q, want only the three select 1", statement.SQL)
		}
		got = append(got, statement.Conn)
	}
	if want := []uint64{firstID, secondID, firstID}; !slices.Equal(got, want) || len(sent.Blind()) != 0 {
		t.Fatalf("recorded the three statements with the connections %v, blind %v; want %v and nothing it could not read",
			got, sent.Blind(), want)
	}
	plain, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire a connection the recorder does not wrap: %v", err)
	}
	defer plain.Release()
	if id, wrapped := SentConn(plain.Conn()); wrapped {
		t.Fatalf("SentConn named %d for a connection the recorder does not wrap", id)
	}
}
