package storetest

import (
	"context"
	"encoding/binary"
	"fmt"
	"net"
	"strconv"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgproto3"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const PoolPing = "-- ping"

type SentStatements struct {
	mu    sync.Mutex
	sent  []SentStatement
	blind []string
	// conns is how many connections the recorder has wrapped: the id of the last (SentStatement.Conn).
	conns uint64
}

type SentStatement struct {
	SQL         string
	Failed      bool
	Code        string
	ResultBytes int
	Conn        uint64
	formats     []int16
	values      [][]byte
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
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]SentStatement(nil), r.sent...)
}

func (r *SentStatements) Blind() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.blind...)
}

func (r *SentStatements) record(statement SentStatement) {
	if HiddenObservation(statement.SQL) {
		return
	}
	r.mu.Lock()
	r.sent = append(r.sent, statement)
	r.mu.Unlock()
}

func (r *SentStatements) blindTo(what string) {
	r.mu.Lock()
	r.blind = append(r.blind, what)
	r.mu.Unlock()
}

// nextConn is the id of a connection the recorder wraps now: one more than the last.
func (r *SentStatements) nextConn() uint64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.conns++
	return r.conns
}

// SentConn is the id the recorder gave conn's connection (SentStatement.Conn), or false when conn
// is not a connection of a store SentStore opened.
func SentConn(conn *pgx.Conn) (uint64, bool) {
	wrapped, ok := conn.PgConn().Conn().(*sendingConn)
	if !ok {
		return 0, false
	}
	return wrapped.id, true
}

func SentStore(t testing.TB, database *store.Store, sent *SentStatements) *store.Store {
	t.Helper()
	sending := &store.Store{Pool: reopenedPool(t, database.Pool, func(config *pgxpool.Config) {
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

const (
	cancelRequestCode  = 80877102
	sslRequestCode     = 80877103
	gssEncRequestCode  = 80877104
	startupHeaderBytes = 8
	messageHeaderBytes = 5
)

const copyEnd byte = 'c'

type sent struct {
	kind        byte
	name        string
	statement   string
	query       string
	object      byte
	formats     []int16
	values      [][]byte
	function    uint32
	refused     bool
	resultBytes int
}

type sendingConn struct {
	net.Conn
	recorder   *SentStatements
	id         uint64
	mu         sync.Mutex
	written    []byte
	answered   []byte
	started    bool
	greeted    bool
	lost       bool
	waiting    []sent
	discarding bool
	copying    bool
	prepared   map[string]string
	portals    map[string]SentStatement
}

func newSendingConn(conn net.Conn, recorder *SentStatements) *sendingConn {
	return &sendingConn{
		Conn: conn, recorder: recorder, id: recorder.nextConn(),
		prepared: map[string]string{}, portals: map[string]SentStatement{},
	}
}

// record records statement as one this connection sent.
func (c *sendingConn) record(statement SentStatement) {
	statement.Conn = c.id
	c.recorder.record(statement)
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
		c.waiting = append(c.waiting, sent{kind: kind, name: parse.Name, query: parse.Query})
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
		c.prepared[head.name] = head.query
		c.done()
	case kind == '2' && head.kind == 'B':
		query, known := c.prepared[head.statement]
		if !known {
			c.lose(fmt.Sprintf("a BindComplete for the statement %q, which the server never acknowledged preparing", head.statement))
			return
		}
		c.portals[head.name] = SentStatement{SQL: query, formats: head.formats, values: head.values}
		c.done()
	case kind == '3' && head.kind == 'C':
		if head.object == 'S' {
			delete(c.prepared, head.name)
		} else {
			delete(c.portals, head.name)
		}
		c.done()
	case kind == 't' && head.kind == 'D' && head.object == 'S':
	case (kind == 'T' || kind == 'n') && head.kind == 'D':
		c.done()
	case (kind == 'C' || kind == 'I' || kind == 's') && head.kind == 'E':
		portal, bound := c.portals[head.name]
		if !bound {
			c.lose(fmt.Sprintf("the server ran the portal %q, which it never acknowledged binding", head.name))
			return
		}
		portal.ResultBytes = head.resultBytes
		c.record(portal)
		c.done()
	case (kind == 'C' || kind == 'I') && head.kind == 'Q':
		c.record(SentStatement{SQL: head.query, ResultBytes: head.resultBytes})
		head.resultBytes = 0
	case kind == 'V' && head.kind == 'F':
		c.record(SentStatement{SQL: fmt.Sprintf("a call of the function with object id %d", head.function)})
	case kind == 'G' && (head.kind == 'E' || head.kind == 'Q'):
		c.copyIn()
	case kind == 'D' && (head.kind == 'E' || head.kind == 'Q'):
		head.resultBytes += messageHeaderBytes + len(body)
	case (kind == 'H' || kind == 'W' || kind == 'd' || kind == 'c') && (head.kind == 'E' || head.kind == 'Q'):
	case kind == 'T' && head.kind == 'Q':
	default:
		c.lose(fmt.Sprintf("a %q message from the server, which the %q waiting for an answer does not expect", kind, head.kind))
	}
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
			c.record(SentStatement{SQL: head.query, Failed: true, Code: refusal.Code, ResultBytes: head.resultBytes})
			head.refused = true
		case 'F':
			c.record(SentStatement{SQL: fmt.Sprintf("a call of the function with object id %d", head.function), Failed: true, Code: refusal.Code})
			head.refused = true
		case 'E':
			statement, bound := c.portals[head.name]
			if !bound {
				statement = SentStatement{SQL: fmt.Sprintf("the portal %q, which the server never acknowledged binding", head.name)}
			}
			statement.Failed, statement.Code, statement.ResultBytes = true, refusal.Code, head.resultBytes
			c.record(statement)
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
	if head.kind == 'Q' {
		delete(c.prepared, "")
		delete(c.portals, "")
	}
	if body[0] == 'I' {
		clear(c.portals)
	}
}
