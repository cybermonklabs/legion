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

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/multitracer"
	"github.com/jackc/pgx/v5/pgproto3"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

const PoolPing = "-- ping"

type SentStatements struct {
	RecordSteps bool
	RequestOf   func(context.Context) int

	mu             sync.Mutex
	sent           []SentStatement
	trips          []RoundTrip
	blind          []string
	nextConnection int
}

type RoundTripKind string

const (
	RoundTripStartup  RoundTripKind = "startup"
	RoundTripSync     RoundTripKind = "sync"
	RoundTripSimple   RoundTripKind = "simple"
	RoundTripFunction RoundTripKind = "function"
)

type RoundTrip struct {
	Kind            RoundTripKind
	Connection      int
	Request         int `json:",omitempty"`
	ApplicationName string
	Statements      []SentStatement
	Prepared        []string
	Closes          int
	Refused         []RefusedStatement
	Steps           []ProtocolStep `json:",omitempty"`
}

type ProtocolStep struct {
	Kind string
	SQL  string
}

type RefusalPhase string

const (
	RefusalParse    RefusalPhase = "parse"
	RefusalDescribe RefusalPhase = "describe"
	RefusalBind     RefusalPhase = "bind"
)

type RefusedStatement struct {
	SQL   string
	Phase RefusalPhase
	Code  string
}

// SentStatement records a completed or failed execution. Rows counts its DataRow messages,
// MaxColumnBytes is the largest non-null column in bytes, and ResultBytes includes each
// DataRow's framing and column lengths. These counters exclude other backend messages.
type SentStatement struct {
	SQL             string
	Failed          bool
	Code            string
	Rows            int
	MaxColumnBytes  int
	ResultBytes     int
	oids            []uint32
	formats         []int16
	values          [][]byte
	ConnectionFirst bool
}

// ConnectHook reports whether s is the connect hook's record of the session's default
// statement_timeout (store.RecordDefaultStatementTimeoutQuery), the first statement of each
// connection a pool opens and none of a read's own.
func (s SentStatement) ConnectHook() bool {
	return s.ConnectionFirst && s.SQL == store.RecordDefaultStatementTimeoutQuery
}

// ArgumentBytes is the size of s's arguments on the wire. It holds those of a batch that the store
// encodes itself at a cut (store.SendBatchInOneTrip), which reach no tracer.
func (s SentStatement) ArgumentBytes() int {
	size := 0
	for _, value := range s.values {
		size += len(value)
	}
	return size
}

// SameWireArguments compares encoded parameters without exposing their values.
func (s SentStatement) SameWireArguments(other SentStatement) bool {
	return slices.Equal(s.oids, other.oids) && slices.Equal(s.formats, other.formats) &&
		slices.EqualFunc(s.values, other.values, func(a, b []byte) bool {
			return (a == nil) == (b == nil) && bytes.Equal(a, b)
		})
}

func (s SentStatement) Text(index int) (string, bool) {
	if index >= len(s.values) || s.values[index] == nil {
		return "", false
	}
	return string(s.values[index]), true
}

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

var sentArrayCast = regexp.MustCompile(`(?i)\$([1-9][0-9]*)\s*::\s*(?:pg_catalog\.)?(?:text|uuid)\s*\[\s*\]`)

var sentTypeMaps = sync.Pool{New: func() any { return pgtype.NewMap() }}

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

func (r *SentStatements) Statements() []SentStatement {
	return r.StatementsSince(0)
}

func (r *SentStatements) StatementCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.sent)
}

func (r *SentStatements) StatementsSince(from int) []SentStatement {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]SentStatement(nil), r.sent[from:]...)
}

func (r *SentStatements) RoundTrips() []RoundTrip {
	return r.RoundTripsSince(0)
}

func (r *SentStatements) RoundTripCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.trips)
}

func (r *SentStatements) RoundTripsSince(from int) []RoundTrip {
	r.mu.Lock()
	defer r.mu.Unlock()
	trips := slices.Clone(r.trips[from:])
	for i := range trips {
		trip := &trips[i]
		trip.Statements = slices.Clone(trip.Statements)
		trip.Prepared = slices.Clone(trip.Prepared)
		trip.Refused = slices.Clone(trip.Refused)
		trip.Steps = slices.Clone(trip.Steps)
	}
	return trips
}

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

type SentStoreOption func(*pgxpool.Config)

func SentStoreWithMaxConns(maxConns int32) SentStoreOption {
	return func(config *pgxpool.Config) {
		config.MaxConns = maxConns
		config.MinConns = min(config.MinConns, maxConns)
		config.MinIdleConns = min(config.MinIdleConns, maxConns)
	}
}

func SentStore(t testing.TB, database *store.Store, sent *SentStatements, options ...SentStoreOption) *store.Store {
	t.Helper()
	return Reopened(t, database, func(config *pgxpool.Config) {
		for _, option := range options {
			option(config)
		}
		sent.Observe(config)
	})
}

func (sent *SentStatements) Observe(config *pgxpool.Config) {
	if sent.RequestOf != nil {
		wire := wireRequestTracer{sent}
		if previous := config.ConnConfig.Tracer; previous != nil {
			// End request ownership before the store's release hooks send cleanup traffic.
			config.ConnConfig.Tracer = multitracer.New(wire, previous)
		} else {
			config.ConnConfig.Tracer = multitracer.New(wire)
		}
	}
	dial := testdb.PlaintextObserverDial(&config.ConnConfig.Config)
	config.ConnConfig.DialFunc = func(ctx context.Context, network, address string) (net.Conn, error) {
		conn, err := dial(ctx, network, address)
		if err != nil {
			return nil, err
		}
		return newSendingConn(conn, sent), nil
	}
}

type wireRequestTracer struct {
	sent *SentStatements
}

func (wireRequestTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	return ctx
}

func (wireRequestTracer) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (wireRequestTracer) TraceAcquireStart(ctx context.Context, _ *pgxpool.Pool, _ pgxpool.TraceAcquireStartData) context.Context {
	return ctx
}

func (r wireRequestTracer) TraceAcquireEnd(ctx context.Context, _ *pgxpool.Pool, data pgxpool.TraceAcquireEndData) {
	if data.Conn == nil {
		return
	}
	id := r.sent.RequestOf(ctx)
	if conn, ok := data.Conn.PgConn().Conn().(*sendingConn); ok {
		conn.setRequest(id)
	} else if id != 0 {
		r.sent.blindTo("a request connection without the wire recorder")
	}
}

func (wireRequestTracer) TraceRelease(_ *pgxpool.Pool, data pgxpool.TraceReleaseData) {
	if conn, ok := data.Conn.PgConn().Conn().(*sendingConn); ok {
		conn.setRequest(0)
	}
}

const (
	cancelRequestCode  = 80877102
	sslRequestCode     = 80877103
	gssEncRequestCode  = 80877104
	startupHeaderBytes = 8
	messageHeaderBytes = 5
)

const copyEnd byte = 'c'

type sent struct {
	kind      byte
	name      string
	statement string
	query     string
	oids      []uint32
	object    byte
	formats   []int16
	values    [][]byte
	function  uint32
	refused   bool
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
	request        int
	trip           RoundTrip
	rows           int
	maxColumn      int
	resultBytes    int
	nextPreparedID uint64
	listedPrepared []uint64
	ran            bool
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

func (c *sendingConn) NetConn() net.Conn { return c.Conn }

func (c *sendingConn) setRequest(id int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.lost && c.request != 0 && (len(c.waiting) != 0 || len(c.written) != 0 || len(c.answered) != 0) {
		c.lose("a request released a connection with an unfinished exchange")
	}
	c.request = id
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

func (c *sendingConn) lose(what string) {
	c.lost = true
	c.written, c.answered, c.waiting = nil, nil, nil
	c.recorder.blindTo(what)
}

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

func (c *sendingConn) copyMayStart() bool {
	for _, waiting := range c.waiting {
		if waiting.kind == 'E' || (waiting.kind == 'Q' && !waiting.refused) {
			return true
		}
	}
	return false
}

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
		c.recordStep("parse", head.query)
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
		c.recordStep("bind", statement.query)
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
		query, id := c.described(head)
		if head.object == 'S' {
			c.recordStep("describe-statement", query)
		} else {
			c.recordStep("describe-portal", query)
		}
		if id != 0 && !slices.Contains(c.listedPrepared, id) {
			c.listPrepared(query, id)
		}
		c.done()
	case (kind == 'C' || kind == 'I' || kind == 's') && head.kind == 'E':
		portal, bound := c.portals[head.name]
		if !bound {
			c.lose(fmt.Sprintf("the server ran the portal %q, which it never acknowledged binding", head.name))
			return
		}
		c.recordStep("execute", portal.SQL)
		c.record(portal.SentStatement)
		c.done()
	case (kind == 'C' || kind == 'I') && head.kind == 'Q':
		c.record(SentStatement{SQL: head.query})
	case kind == 'V' && head.kind == 'F':
		c.record(SentStatement{SQL: functionCallSQL(head.function)})
	case kind == 'G' && (head.kind == 'E' || head.kind == 'Q'):
		c.copyIn()
	case kind == 'D' && (head.kind == 'E' || head.kind == 'Q'):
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

func (c *sendingConn) recordStep(kind, sql string) {
	if c.recorder.RecordSteps {
		c.trip.Steps = append(c.trip.Steps, ProtocolStep{Kind: kind, SQL: sql})
	}
}

func (c *sendingConn) dataRow(body []byte) {
	wire := messageHeaderBytes + len(body)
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
			c.resultBytes += wire
			return
		}
	}
	c.lose("a DataRow whose column lengths do not match its body")
}

func (c *sendingConn) record(statement SentStatement) {
	statement.ConnectionFirst = !c.ran
	c.ran = true
	statement.Rows, statement.MaxColumnBytes, statement.ResultBytes = c.rows, c.maxColumn, c.resultBytes
	c.rows, c.maxColumn, c.resultBytes = 0, 0, 0
	c.recorder.record(statement)
	c.trip.Statements = append(c.trip.Statements, statement)
}

func (c *sendingConn) endTrip(kind RoundTripKind) {
	c.trip.Kind = kind
	c.trip.Request = c.request
	c.recorder.mu.Lock()
	c.recorder.trips = append(c.recorder.trips, c.trip)
	c.recorder.mu.Unlock()
	c.trip = RoundTrip{Connection: c.trip.Connection, ApplicationName: c.trip.ApplicationName}
	c.listedPrepared = c.listedPrepared[:0]
}

func (c *sendingConn) done() {
	c.waiting = c.waiting[1:]
}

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
			c.record(SentStatement{SQL: head.query, Failed: true, Code: refusal.Code})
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
			statement.Failed, statement.Code = true, refusal.Code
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
		if c.request != 0 {
			c.lose("a fatal PostgreSQL response ended a request exchange")
			return
		}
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
		c.recordStep("simple", head.query)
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
