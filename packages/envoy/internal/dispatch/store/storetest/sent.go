package storetest

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"net"
	"regexp"
	"slices"
	"strconv"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5/pgproto3"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// PoolPing is the statement pgxpool sends to check a connection that sat idle before it hands the
// connection out (pgconn.PgConn.Ping): a comment, which reads and writes nothing.
const PoolPing = "-- ping"

// SentStatements records the statements the server runs on the connections SentStore opens,
// including those that fail. It reads the bytes each connection writes and the answers on the same
// connection, so a statement shows whatever sent it: a query, a batch or pipeline, a statement
// prepared and then run by its name, a portal bound in one round trip and run in a later one, or a
// call on the pgconn under a pgx connection. A pgx tracer sees only some of these: a QueryTracer
// misses a batch's statements, and no tracer sees a call on the pgconn.
//
// Every effect follows the server's answer, not the client's send. A Parse, a Bind and a Close
// take effect on their ParseComplete, BindComplete and CloseComplete. A statement is recorded when
// the server says it ran it: an Execute of a portal on its CommandComplete, EmptyQueryResponse or
// PortalSuspended, with the SQL and values the portal was bound with; each statement of a simple
// query on its CommandComplete or EmptyQueryResponse; a function call on its result. A statement
// the server answers with an error during Execute, a simple query or a function call is recorded
// as Failed, once. A Bind that no Execute follows runs nothing and adds nothing to Statements.
// The messages the server discards, up to the next Sync, have no effect. A FATAL or PANIC error
// ends the connection: the server answers nothing after it, and nothing after it is read.
//
// RoundTrips records exchanges in ReadyForQuery order, including startup as a separate exchange.
// Each entry names its connection and startup application_name, has the statements run in it
// with their DataRow counts and largest column sizes, and names the Parse, Describe and Close
// effects the server acknowledged. It also records refusals at Parse, Describe and Bind, which
// are not executed statements.
//
// Its boundary is the store's own connections: those of its pool, the lease and listener
// connections opened from its configuration, and any connection opened from a copy of that
// configuration, since each dials through the same recorder. A connection the code under test
// opens itself from a connection string dials past it, and what that connection sends is not
// recorded.
type SentStatements struct {
	mu             sync.Mutex
	sent           []SentStatement
	trips          []RoundTrip
	blind          []string
	nextConnection int
}

// RoundTripKind identifies which PostgreSQL message begins or ends an exchange.
type RoundTripKind string

const (
	RoundTripStartup  RoundTripKind = "startup"
	RoundTripSync     RoundTripKind = "sync"
	RoundTripSimple   RoundTripKind = "simple"
	RoundTripFunction RoundTripKind = "function"
)

// RoundTrip is one connection's exchange, ended by the server's ReadyForQuery.
type RoundTrip struct {
	Kind            RoundTripKind
	Connection      int
	ApplicationName string
	Statements      []SentStatement
	// Prepared holds SQL in acknowledgement order. A statement prepared and described
	// in the same exchange appears only once.
	Prepared []string
	Closes   int // Number of CloseComplete answers.
	Refused  []RefusedStatement
}

// RefusalPhase is the extended-protocol phase in which a statement was refused.
type RefusalPhase string

const (
	RefusalParse    RefusalPhase = "parse"
	RefusalDescribe RefusalPhase = "describe"
	RefusalBind     RefusalPhase = "bind"
)

// RefusedStatement is a Parse, Describe or Bind the server refused before it could execute.
// SQL is empty if the named statement or portal was not known. Code is the SQLSTATE.
type RefusedStatement struct {
	SQL   string
	Phase RefusalPhase
	Code  string
}

// SentStatement is a statement the server ran or an Execute, simple query or function call it
// answered with an error. Code holds the SQLSTATE of a failure.
// ResultBytes is the bytes of the data rows the server answered for it: the whole DataRow
// messages, each with its type byte and length, as they crossed the wire, of every row it sent
// before the statement completed or failed. A statement that answers no row, as a write without
// returning does, has none.
type SentStatement struct {
	SQL            string
	Failed         bool
	Code           string
	ResultBytes    int
	Rows           int // Number of DataRow answers, even for a statement that later fails.
	MaxColumnBytes int // Largest non-null column value in any of those rows, in wire bytes.
	oids           []uint32
	formats        []int16
	values         [][]byte
}

// Text is the index'th value bound to s, as text: a text value's bytes are the same in either
// format.
func (s SentStatement) Text(index int) (string, bool) {
	if index >= len(s.values) || s.values[index] == nil {
		return "", false
	}
	return string(s.values[index]), true
}

// Int8 is the index'th value bound to s, as a bigint: eight bytes, big-endian, in the binary
// format, and its decimal digits in the text format.
func (s SentStatement) Int8(index int) (int64, bool) {
	if index >= len(s.values) || s.values[index] == nil {
		return 0, false
	}
	value := s.values[index]
	if s.format(index) == 1 {
		if len(value) != 8 {
			return 0, false
		}
		return int64(binary.BigEndian.Uint64(value)), true
	}
	number, err := strconv.ParseInt(string(value), 10, 64)
	return number, err == nil
}

// Some clients (including pgx's Exec mode) send neither a parameter OID nor a statement
// Describe. For a text Bind in that case, an explicit $n::text[] or $n::uuid[] cast gives
// the type. Braces alone cannot distinguish an array from a scalar string.
var sentArrayCast = regexp.MustCompile(`(?i)\$([1-9][0-9]*)\s*::\s*(?:pg_catalog\.)?(?:text|uuid)\s*\[\s*\]`)

var sentTypeMaps = sync.Pool{New: func() any { return pgtype.NewMap() }}

// Strings reads the index'th bound value as a one-dimensional text[] or uuid[]. It returns
// false for NULL, a multidimensional array, an array containing NULL, or a value whose
// array type is not known.
func (s SentStatement) Strings(index int) ([]string, bool) {
	if index < 0 || index >= len(s.values) || s.values[index] == nil {
		return nil, false
	}
	value, format := s.values[index], s.format(index)
	var oid uint32
	if index < len(s.oids) {
		oid = s.oids[index]
	}
	if oid == 0 {
		oid = inferredArrayOID(s.SQL, index, format, value)
	}
	if oid != pgtype.TextArrayOID && oid != pgtype.UUIDArrayOID {
		return nil, false
	}
	if format == pgtype.TextFormatCode {
		// Both types have the same text array syntax. Keep the UUID strings as sent.
		oid = pgtype.TextArrayOID
	}
	var array pgtype.Array[pgtype.Text]
	types := sentTypeMaps.Get().(*pgtype.Map)
	err := types.Scan(oid, format, value, &array)
	sentTypeMaps.Put(types)
	if err != nil || len(array.Dims) > 1 {
		return nil, false
	}
	result := make([]string, len(array.Elements))
	for i, element := range array.Elements {
		if !element.Valid {
			return nil, false
		}
		result[i] = element.String
	}
	return result, true
}

func inferredArrayOID(sql string, index int, format int16, value []byte) uint32 {
	switch format {
	case pgtype.BinaryFormatCode:
		// The binary array header identifies the element type.
		if len(value) >= 12 {
			switch binary.BigEndian.Uint32(value[8:12]) {
			case pgtype.TextOID:
				return pgtype.TextArrayOID
			case pgtype.UUIDOID:
				return pgtype.UUIDArrayOID
			}
		}
	case pgtype.TextFormatCode:
		number := strconv.Itoa(index + 1)
		for _, match := range sentArrayCast.FindAllStringSubmatch(sql, -1) {
			if match[1] == number {
				return pgtype.TextArrayOID
			}
		}
	}
	return 0
}

// format is the format code of s's index'th value: none given is text for every value, and one
// given is for every value.
func (s SentStatement) format(index int) int16 {
	switch {
	case len(s.formats) == 0:
		return 0
	case len(s.formats) == 1:
		return s.formats[0]
	case index < len(s.formats):
		return s.formats[index]
	default:
		return 0
	}
}

// Statements is every statement recorded, in the order the server answered them.
func (r *SentStatements) Statements() []SentStatement {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]SentStatement(nil), r.sent...)
}

// RoundTrips is every completed exchange, in the order the recorder read their ReadyForQuery.
func (r *SentStatements) RoundTrips() []RoundTrip {
	return r.RoundTripsSince(0)
}

// RoundTripCount is the number of completed exchanges so far.
func (r *SentStatements) RoundTripCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.trips)
}

// RoundTripsSince returns the completed exchanges after the count from an earlier read.
func (r *SentStatements) RoundTripsSince(from int) []RoundTrip {
	r.mu.Lock()
	defer r.mu.Unlock()
	trips := slices.Clone(r.trips[from:])
	for i := range trips {
		trip := &trips[i]
		trip.Statements = slices.Clone(trip.Statements)
		trip.Prepared = slices.Clone(trip.Prepared)
		trip.Refused = slices.Clone(trip.Refused)
	}
	return trips
}

// Blind is each thing the recorder could not read: a connection that asked for encryption, a
// message it could not decode, or an answer of the server it could not pair with what the
// connection sent - a statement run from a portal or prepared statement it never saw made, an
// answer nothing sent asked for. A connection it could not read it reads no further. A test that
// reads Statements or RoundTrips must fail on any of them, since a message the recorder could
// not read may be the one the test looks for.
func (r *SentStatements) Blind() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.blind...)
}

func (r *SentStatements) record(statement SentStatement) {
	r.mu.Lock()
	r.sent = append(r.sent, statement)
	r.mu.Unlock()
}

func (r *SentStatements) blindTo(what string) {
	r.mu.Lock()
	r.blind = append(r.blind, what)
	r.mu.Unlock()
}

// SentStoreOption configures the recorded pool.
type SentStoreOption func(*pgxpool.Config)

// SentStoreWithMaxConns sets the recorded pool's maximum number of connections.
func SentStoreWithMaxConns(maxConns int32) SentStoreOption {
	return func(config *pgxpool.Config) {
		config.MaxConns = maxConns
		config.MinConns = min(config.MinConns, maxConns)
		config.MinIdleConns = min(config.MinIdleConns, maxConns)
	}
}

// SentStore is a store on database's database whose every connection records what it sends in
// sent: the pool's connections, and the lease and listener connections opened from its
// configuration (store.Pool.Leases, store.Pool.Listener). It opens no encrypted connection, since
// sent could not read one: a server that requires encryption refuses the connection, and the test
// fails rather than reading nothing. The store ends the settings restore and the lock-holder
// diagnosis of its migrations at t's give-up (withTestDeadline).
func SentStore(t testing.TB, database *store.Store, sent *SentStatements, options ...SentStoreOption) *store.Store {
	t.Helper()
	sending := &store.Store{Pool: reopenedPool(t, database.Pool, func(config *pgxpool.Config) {
		for _, option := range options {
			option(config)
		}
		config.ConnConfig.TLSConfig = nil
		for _, fallback := range config.ConnConfig.Fallbacks {
			fallback.TLSConfig = nil
		}
		dial := config.ConnConfig.DialFunc
		if dial == nil {
			dial = (&net.Dialer{}).DialContext
		}
		config.ConnConfig.DialFunc = func(ctx context.Context, network, address string) (net.Conn, error) {
			conn, err := dial(ctx, network, address)
			if err != nil {
				return nil, err
			}
			return newSendingConn(conn, sent), nil
		}
	})}
	return withTestDeadline(t, sending)
}

// The codes of the packets a client may send before its startup packet, in place of the protocol
// version.
const (
	cancelRequestCode  = 80877102
	sslRequestCode     = 80877103
	gssEncRequestCode  = 80877104
	startupHeaderBytes = 8
	messageHeaderBytes = 5
)

// copyEnd is the kind of the mark a CopyDone or a CopyFail leaves among the messages waiting when
// it is sent before the server's CopyInResponse is read: where copy-in will end (copyIn). The
// server answers neither. It is left only while a message waiting may still start a copy
// (copyMayStart).
const copyEnd byte = 'c'

// sent is one message a connection sent that the server answers, waiting for that answer: its
// type, and what the answer makes of it.
type sent struct {
	kind byte
	// name is a Parse's statement, a Bind's or an Execute's portal, a Close's or a Describe's
	// object.
	name string
	// statement is a Bind's prepared statement.
	statement string
	// query is a Parse's SQL or a simple query's text.
	query string
	oids  []uint32
	// object is a Close's or a Describe's object type: 'S' a statement, 'P' a portal.
	object  byte
	formats []int16
	values  [][]byte
	// function is a function call's object id.
	function uint32
	// refused is whether the server refused a simple query or a function call, which then waits
	// for its ReadyForQuery: an error after it, such as the FATAL that ends the connection, records
	// it no second time.
	refused bool
	// resultBytes is the bytes of the DataRow messages the server has answered an Execute or a
	// simple query's current statement with so far (SentStatement.ResultBytes).
	resultBytes int
}

type sentPrepared struct {
	query string
	oids  []uint32
	id    uint64
}

type sentPortal struct {
	SentStatement
	preparedID uint64
}

// sendingConn is a connection whose writes and reads its SentStatements reads. written and
// answered hold the bytes of a message not yet whole each way. waiting holds, in order, the
// messages sent that the server has not yet answered; discarding is set from a refusal in an
// extended query until the client's next Sync, since the server discards everything sent in
// between. copying is set while the server is in copy-in, from its CopyInResponse until the
// client's CopyDone or CopyFail, since the server ignores a Sync or a Flush sent then. prepared
// holds the connection's prepared statements and portals its portals, by name, each as the server
// last acknowledged it. lost is set once the recorder reads no more of the connection: one it
// could not read (lose), or one the server ended with a FATAL error (refused).
type sendingConn struct {
	net.Conn
	recorder       *SentStatements
	mu             sync.Mutex
	written        []byte
	answered       []byte
	started        bool
	greeted        bool
	lost           bool
	waiting        []sent
	discarding     bool
	copying        bool
	prepared       map[string]sentPrepared
	portals        map[string]sentPortal
	trip           RoundTrip
	rows           int // DataRow answers to the statement at the head of waiting.
	maxColumn      int
	nextPreparedID uint64
	listedPrepared []uint64
}

func newSendingConn(conn net.Conn, recorder *SentStatements) *sendingConn {
	recorder.mu.Lock()
	recorder.nextConnection++
	number := recorder.nextConnection
	recorder.mu.Unlock()
	return &sendingConn{
		Conn: conn, recorder: recorder, prepared: map[string]sentPrepared{}, portals: map[string]sentPortal{},
		trip: RoundTrip{Connection: number},
	}
}

func (c *sendingConn) Write(p []byte) (int, error) {
	c.readWritten(p)
	return c.Conn.Write(p)
}

func (c *sendingConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	if n > 0 {
		c.readAnswered(p[:n])
	}
	return n, err
}

// readWritten reads the whole messages the bytes written so far hold. A packet before the startup
// packet has no type byte: its length, then a code. Every message after it has a type byte, then
// its length, which counts itself and not the type byte.
func (c *sendingConn) readWritten(p []byte) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.lost {
		return
	}
	c.written = append(c.written, p...)
	for !c.lost {
		if !c.started {
			if len(c.written) < startupHeaderBytes {
				return
			}
			length := int(binary.BigEndian.Uint32(c.written))
			if length < startupHeaderBytes {
				c.lose(fmt.Sprintf("a startup packet of length %d", length))
				return
			}
			if len(c.written) < length {
				return
			}
			switch code := binary.BigEndian.Uint32(c.written[4:8]); code {
			case sslRequestCode, gssEncRequestCode:
				c.lose(fmt.Sprintf("a connection asked for encryption (code %d), and what it sends after cannot be read", code))
				return
			case cancelRequestCode:
			default:
				c.started = true
				parameters := c.written[startupHeaderBytes:length]
				for len(parameters) > 1 {
					key, rest, ok := bytes.Cut(parameters, []byte{0})
					if !ok {
						break
					}
					value, rest, ok := bytes.Cut(rest, []byte{0})
					if !ok {
						break
					}
					if string(key) == "application_name" {
						c.trip.ApplicationName = string(value)
					}
					parameters = rest
				}
			}
			c.written = c.written[length:]
			continue
		}
		kind, body, length, whole := c.next(c.written)
		if !whole {
			return
		}
		c.written = c.written[length:]
		c.sentMessage(kind, body)
	}
}

// readAnswered reads the whole messages the bytes read so far hold, every one of which, from the
// server, has a type byte.
func (c *sendingConn) readAnswered(p []byte) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.lost {
		return
	}
	c.answered = append(c.answered, p...)
	for !c.lost {
		kind, body, length, whole := c.next(c.answered)
		if !whole {
			return
		}
		c.answered = c.answered[length:]
		c.answer(kind, body)
	}
}

// next is the first message pending holds: its type, its body and its whole length, or false when
// pending does not yet hold all of it. A length too short to be one loses the connection.
func (c *sendingConn) next(pending []byte) (kind byte, body []byte, length int, whole bool) {
	if len(pending) < messageHeaderBytes {
		return 0, nil, 0, false
	}
	length = int(binary.BigEndian.Uint32(pending[1:5])) + 1
	if length < messageHeaderBytes {
		c.lose(fmt.Sprintf("a %q message of length %d", pending[0], length-1))
		return 0, nil, 0, false
	}
	if len(pending) < length {
		return 0, nil, 0, false
	}
	return pending[0], pending[messageHeaderBytes:length], length, true
}

// lose records what could not be read and reads nothing more of this connection, whose later
// messages it can no longer pair with their answers.
func (c *sendingConn) lose(what string) {
	c.lost = true
	c.written, c.answered, c.waiting = nil, nil, nil
	c.recorder.blindTo(what)
}

// sentMessage reads one whole message the connection sent, and keeps the ones the server answers -
// a Parse, a Bind, a Close, a Describe, an Execute, a Sync, a simple query, a function call - in
// order, until their answers come. A Flush, a Terminate, a CopyData and the authentication
// messages get no answer of their own. While the server discards what follows a refusal,
// everything before the next Sync has no effect. In copy-in the server ignores a Sync and a Flush,
// and a CopyDone or a CopyFail ends it; any other message ends the copy and the connection
// (refused). A CopyDone or a CopyFail sent before the server's CopyInResponse is read is kept as
// the mark where copy-in will end (copyIn), while a message waiting may still start a copy
// (copyMayStart); one sent when none may is one the server ignores, and leaves no mark.
func (c *sendingConn) sentMessage(kind byte, body []byte) {
	if c.discarding {
		if kind != 'S' {
			return
		}
		c.discarding = false
	}
	if c.copying {
		switch kind {
		case 'd', 'S', 'H':
			return
		case 'c', 'f':
			c.copying = false
			return
		}
		// Since PostgreSQL 14 the server checks the type of any other message before it reads
		// the body: it refuses the copy with 08P01 and ends the connection with a FATAL 08P01. The
		// message is kept as any other, and that FATAL drops it with everything else waiting.
	}
	switch kind {
	case 'c', 'f':
		if c.copyMayStart() {
			c.waiting = append(c.waiting, sent{kind: copyEnd})
		}
	case 'P':
		var parse pgproto3.Parse
		if err := parse.Decode(body); err != nil {
			c.lose(fmt.Sprintf("a Parse that does not decode: %v", err))
			return
		}
		c.waiting = append(c.waiting, sent{kind: kind, name: parse.Name, query: parse.Query, oids: parse.ParameterOIDs})
	case 'B':
		var bind pgproto3.Bind
		if err := bind.Decode(body); err != nil {
			c.lose(fmt.Sprintf("a Bind that does not decode: %v", err))
			return
		}
		values := make([][]byte, len(bind.Parameters))
		for index, value := range bind.Parameters {
			if value != nil {
				values[index] = append([]byte{}, value...)
			}
		}
		c.waiting = append(c.waiting, sent{
			kind: kind, name: bind.DestinationPortal, statement: bind.PreparedStatement,
			formats: append([]int16(nil), bind.ParameterFormatCodes...), values: values,
		})
	case 'C':
		var closing pgproto3.Close
		if err := closing.Decode(body); err != nil {
			c.lose(fmt.Sprintf("a Close that does not decode: %v", err))
			return
		}
		c.waiting = append(c.waiting, sent{kind: kind, name: closing.Name, object: closing.ObjectType})
	case 'D':
		var describe pgproto3.Describe
		if err := describe.Decode(body); err != nil {
			c.lose(fmt.Sprintf("a Describe that does not decode: %v", err))
			return
		}
		c.waiting = append(c.waiting, sent{kind: kind, name: describe.Name, object: describe.ObjectType})
	case 'E':
		var execute pgproto3.Execute
		if err := execute.Decode(body); err != nil {
			c.lose(fmt.Sprintf("an Execute that does not decode: %v", err))
			return
		}
		c.waiting = append(c.waiting, sent{kind: kind, name: execute.Portal})
	case 'S':
		c.waiting = append(c.waiting, sent{kind: kind})
	case 'Q':
		var query pgproto3.Query
		if err := query.Decode(body); err != nil {
			c.lose(fmt.Sprintf("a simple query that does not decode: %v", err))
			return
		}
		c.waiting = append(c.waiting, sent{kind: kind, query: query.String})
	case 'F':
		var call pgproto3.FunctionCall
		if err := call.Decode(body); err != nil {
			c.lose(fmt.Sprintf("a function call that does not decode: %v", err))
			return
		}
		c.waiting = append(c.waiting, sent{kind: kind, function: call.Function})
	}
}

// copyMayStart is whether a message waiting may still be answered with a CopyInResponse: an
// Execute, or a simple query the server has not refused. Once none may, a CopyDone or a CopyFail
// the client sends ends no copy, and the server ignores it. pgx's CopyFrom sends its CopyDone after
// it reads the server's refusal of the COPY, and that refusal's ReadyForQuery may not have been
// read yet: the refused query still waits, but no copy will start for it, and a mark there would
// be left at the head of the messages waiting, where the next statement's answers would meet it.
func (c *sendingConn) copyMayStart() bool {
	for _, waiting := range c.waiting {
		if waiting.kind == 'E' || (waiting.kind == 'Q' && !waiting.refused) {
			return true
		}
	}
	return false
}

// answer reads one whole message from the server and pairs it with the oldest message sent that
// waits for it. The startup's own messages, up to its ReadyForQuery, answer nothing sent; a
// notice, a parameter status or a notification answers nothing either, wherever it comes.
func (c *sendingConn) answer(kind byte, body []byte) {
	if !c.greeted {
		if kind == 'Z' {
			c.greeted = true
			c.endTrip(RoundTripStartup)
		}
		return
	}
	switch kind {
	case 'N', 'S', 'A':
		return
	case 'E':
		c.refused(body)
		return
	}
	if len(c.waiting) == 0 {
		c.lose(fmt.Sprintf("a %q message from the server, which nothing the connection sent waits for", kind))
		return
	}
	head := &c.waiting[0]
	switch {
	case kind == 'Z':
		c.readyForQuery(body)
	case kind == '1' && head.kind == 'P':
		c.nextPreparedID++
		c.prepared[head.name] = sentPrepared{query: head.query, oids: head.oids, id: c.nextPreparedID}
		c.listPrepared(head.query, c.nextPreparedID)
		c.done()
	case kind == '2' && head.kind == 'B':
		statement, known := c.prepared[head.statement]
		if !known {
			c.lose(fmt.Sprintf("a BindComplete for the statement %q, which the server never acknowledged preparing", head.statement))
			return
		}
		c.portals[head.name] = sentPortal{
			SentStatement: SentStatement{SQL: statement.query, oids: statement.oids, formats: head.formats, values: head.values},
			preparedID:    statement.id,
		}
		c.done()
	case kind == '3' && head.kind == 'C':
		if head.object == 'S' {
			delete(c.prepared, head.name)
		} else {
			delete(c.portals, head.name)
		}
		c.trip.Closes++
		c.done()
	case kind == 't' && head.kind == 'D' && head.object == 'S':
		var params pgproto3.ParameterDescription
		if err := params.Decode(body); err != nil {
			c.lose(fmt.Sprintf("a ParameterDescription that does not decode: %v", err))
			return
		}
		if statement, known := c.prepared[head.name]; known {
			statement.oids = params.ParameterOIDs
			c.prepared[head.name] = statement
		}
	case (kind == 'T' || kind == 'n') && head.kind == 'D':
		if query, id := c.described(head); id != 0 && !slices.Contains(c.listedPrepared, id) {
			c.listPrepared(query, id)
		}
		c.done()
	case (kind == 'C' || kind == 'I' || kind == 's') && head.kind == 'E':
		portal, bound := c.portals[head.name]
		if !bound {
			c.lose(fmt.Sprintf("the server ran the portal %q, which it never acknowledged binding", head.name))
			return
		}
		portal.ResultBytes = head.resultBytes
		c.record(portal.SentStatement)
		c.done()
	case (kind == 'C' || kind == 'I') && head.kind == 'Q':
		// A simple query may hold several statements, each ended by its own CommandComplete: the
		// rows read so far are this one's, and the next statement's start from none.
		c.record(SentStatement{SQL: head.query, ResultBytes: head.resultBytes})
		head.resultBytes = 0
	case kind == 'V' && head.kind == 'F':
		c.record(SentStatement{SQL: functionCallSQL(head.function)})
	case kind == 'G' && (head.kind == 'E' || head.kind == 'Q'):
		c.copyIn()
	case kind == 'D' && (head.kind == 'E' || head.kind == 'Q'):
		head.resultBytes += messageHeaderBytes + len(body)
		c.dataRow(body)
	case (kind == 'H' || kind == 'W' || kind == 'd' || kind == 'c') && (head.kind == 'E' || head.kind == 'Q'):
	case kind == 'T' && head.kind == 'Q':
	default:
		c.lose(fmt.Sprintf("a %q message from the server, which the %q waiting for an answer does not expect", kind, head.kind))
	}
}

func functionCallSQL(oid uint32) string {
	return fmt.Sprintf("a call of the function with object id %d", oid)
}

func (c *sendingConn) described(message *sent) (string, uint64) {
	if message.object == 'S' {
		statement := c.prepared[message.name]
		return statement.query, statement.id
	}
	portal := c.portals[message.name]
	return portal.SQL, portal.preparedID
}

func (c *sendingConn) listPrepared(sql string, id uint64) {
	c.trip.Prepared = append(c.trip.Prepared, sql)
	c.listedPrepared = append(c.listedPrepared, id)
}

// dataRow measures the contents of a DataRow without retaining or copying column values.
func (c *sendingConn) dataRow(body []byte) {
	if len(body) >= 2 {
		columns := int(binary.BigEndian.Uint16(body))
		body = body[2:]
		longest := 0
		for ; columns > 0 && len(body) >= 4; columns-- {
			length := int(int32(binary.BigEndian.Uint32(body)))
			body = body[4:]
			if length < -1 || length > len(body) {
				break
			}
			if length >= 0 {
				longest = max(longest, length)
				body = body[length:]
			}
		}
		if columns == 0 && len(body) == 0 {
			c.rows++
			c.maxColumn = max(c.maxColumn, longest)
			return
		}
	}
	c.lose("a DataRow whose column lengths do not match its body")
}

func (c *sendingConn) record(statement SentStatement) {
	statement.Rows, statement.MaxColumnBytes = c.rows, c.maxColumn
	c.rows, c.maxColumn = 0, 0
	c.recorder.record(statement)
	c.trip.Statements = append(c.trip.Statements, statement)
}

func (c *sendingConn) endTrip(kind RoundTripKind) {
	c.trip.Kind = kind
	c.recorder.mu.Lock()
	c.recorder.trips = append(c.recorder.trips, c.trip)
	c.recorder.mu.Unlock()
	c.trip = RoundTrip{Connection: c.trip.Connection, ApplicationName: c.trip.ApplicationName}
	c.listedPrepared = c.listedPrepared[:0]
}

// done drops the oldest message waiting, which its answer has ended.
func (c *sendingConn) done() {
	c.waiting = c.waiting[1:]
}

// copyIn reads the server's CopyInResponse to the oldest message waiting: the server is in copy-in
// until the client's CopyDone or CopyFail, and ignores every Sync the client sends before it. The
// Syncs already waiting, up to a CopyDone or CopyFail already sent, are dropped; if none was sent
// yet, the Syncs to come are dropped as they are sent (copying). Any other message waiting ends
// the copy and the connection (refused).
func (c *sendingConn) copyIn() {
	for index := 1; index < len(c.waiting); {
		switch c.waiting[index].kind {
		case 'S':
			c.waiting = append(c.waiting[:index], c.waiting[index+1:]...)
		case copyEnd:
			c.waiting = append(c.waiting[:index], c.waiting[index+1:]...)
			return
		default:
			return
		}
	}
	c.copying = true
}

// refused reads an ErrorResponse from the server. An Execute, a simple query or a function call
// waiting for an answer that it refuses is recorded as Failed, once: a simple query or a function
// call it refused waits for its ReadyForQuery, and an error after the refusal records it no second
// time. A refusal ends any copy-in, and with it the marks of a CopyDone or CopyFail sent before a
// CopyInResponse that will not come now (copyEnd): every mark up to the first message the server
// will still run that may start a copy (an Execute or a simple query). In an extended query that is
// past the next Sync, since the server discards everything before it, the Execute of the COPY
// among them, though a client may send the copy's data and end after that Sync, all in one write.
//
// A FATAL or PANIC error ends the connection: the server closes it and answers nothing more, so
// nothing after it is read and nothing still waiting ran. It ends a statement the server was
// running, such as one a second connection terminates, and it follows the refusal of a message
// the server cannot read, such as one sent in copy-in that is not the copy's own. With nothing
// waiting it is no answer the recorder failed to pair; any other error with nothing waiting is
// (lose).
//
// After any other refusal in an extended query the server discards every message up to the next
// Sync, so none of them has any effect, and those sent after this answer are discarded as they
// come (discarding). A simple query, a function call or a Sync it refuses still waits for its
// ReadyForQuery.
func (c *sendingConn) refused(body []byte) {
	var refusal pgproto3.ErrorResponse
	if err := refusal.Decode(body); err != nil {
		c.lose(fmt.Sprintf("an ErrorResponse that does not decode: %v", err))
		return
	}
	severity := refusal.SeverityUnlocalized
	if severity == "" {
		severity = refusal.Severity
	}
	ends := severity == "FATAL" || severity == "PANIC"
	if len(c.waiting) == 0 && !ends {
		c.lose("an ErrorResponse from the server, which nothing the connection sent waits for")
		return
	}
	c.copying = false
	pastSync := true
	if !ends && len(c.waiting) > 0 {
		switch c.waiting[0].kind {
		case 'Q', 'F', 'S':
		default:
			pastSync = false
		}
	}
	for index := 1; index < len(c.waiting); {
		kind := c.waiting[index].kind
		if kind == copyEnd {
			c.waiting = append(c.waiting[:index], c.waiting[index+1:]...)
			continue
		}
		if kind == 'S' {
			pastSync = true
		} else if pastSync && (kind == 'E' || kind == 'Q') {
			break
		}
		index++
	}
	if len(c.waiting) > 0 && !c.waiting[0].refused {
		head := &c.waiting[0]
		switch head.kind {
		case 'Q':
			c.record(SentStatement{SQL: head.query, Failed: true, Code: refusal.Code, ResultBytes: head.resultBytes})
			head.refused = true
		case 'F':
			c.record(SentStatement{SQL: functionCallSQL(head.function), Failed: true, Code: refusal.Code})
			head.refused = true
		case 'E':
			portal, bound := c.portals[head.name]
			statement := portal.SentStatement
			if !bound {
				statement = SentStatement{SQL: fmt.Sprintf("the portal %q, which the server never acknowledged binding", head.name)}
			}
			statement.Failed, statement.Code, statement.ResultBytes = true, refusal.Code, head.resultBytes
			c.record(statement)
		case 'P':
			c.trip.Refused = append(c.trip.Refused, RefusedStatement{SQL: head.query, Phase: RefusalParse, Code: refusal.Code})
		case 'D':
			query, _ := c.described(head)
			c.trip.Refused = append(c.trip.Refused, RefusedStatement{SQL: query, Phase: RefusalDescribe, Code: refusal.Code})
		case 'B':
			statement := c.prepared[head.statement]
			c.trip.Refused = append(c.trip.Refused, RefusedStatement{SQL: statement.query, Phase: RefusalBind, Code: refusal.Code})
		}
	}
	if ends {
		c.lost = true
		c.written, c.answered, c.waiting = nil, nil, nil
		return
	}
	switch c.waiting[0].kind {
	case 'Q', 'F', 'S':
		return
	}
	for len(c.waiting) > 0 && c.waiting[0].kind != 'S' {
		c.done()
	}
	c.discarding = len(c.waiting) == 0
}

// readyForQuery reads the server's ReadyForQuery, which ends a Sync, a simple query or a function
// call, and says whether a transaction is still open there. When none is ('I'), every portal has
// ended with the transaction that held it; a simple query has also dropped the unnamed statement
// and the unnamed portal.
func (c *sendingConn) readyForQuery(body []byte) {
	head := c.waiting[0]
	if head.kind != 'S' && head.kind != 'Q' && head.kind != 'F' {
		c.lose(fmt.Sprintf("a ReadyForQuery, which the %q waiting for an answer does not expect", head.kind))
		return
	}
	if len(body) != 1 {
		c.lose(fmt.Sprintf("a ReadyForQuery of %d bytes", len(body)))
		return
	}
	c.done()
	switch head.kind {
	case 'S':
		c.endTrip(RoundTripSync)
	case 'Q':
		c.endTrip(RoundTripSimple)
	case 'F':
		c.endTrip(RoundTripFunction)
	}
	if head.kind == 'Q' {
		delete(c.prepared, "")
		delete(c.portals, "")
	}
	if body[0] == 'I' {
		clear(c.portals)
	}
}
