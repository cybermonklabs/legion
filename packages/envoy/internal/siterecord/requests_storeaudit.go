//go:build storeaudit

package siterecord

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

// Source is a connection's newest dialed socket as its dialer last saw it. Socket compares equal
// only for the same socket, so a candidate is confirmed only on the socket that carried it.
type Source struct {
	Socket      any
	LocalAddr   string
	RemoteAddr  string
	WriteFailed bool
	Closed      bool
}

// Transport reads a connection's Source without nats.go's connection lock, which a stalled write
// holds for up to its write deadline, and bounds each fence.
type Transport struct {
	Snapshot func() Source
	Timeout  time.Duration
}

var transports atomic.Pointer[func(*nats.Conn) Transport]

// UseTransports sets how a connection the recorder has not seen gets its Transport.
func UseTransports(of func(*nats.Conn) Transport) { transports.Store(&of) }

type connection struct {
	conn      *nats.Conn
	transport Transport
	refusing  atomic.Bool
}

var connections = struct {
	sync.Mutex
	by map[*nats.Conn]*connection
}{by: map[*nats.Conn]*connection{}}

func connectionFor(conn *nats.Conn) *connection {
	if conn == nil {
		return nil
	}
	connections.Lock()
	c := connections.by[conn]
	connections.Unlock()
	if c != nil {
		return c
	}
	var transport Transport
	if of := transports.Load(); of != nil {
		transport = (*of)(conn)
	}
	return registerConnection(conn, transport)
}

func registerConnection(conn *nats.Conn, transport Transport) *connection {
	connections.Lock()
	defer connections.Unlock()
	if c := connections.by[conn]; c != nil {
		return c
	}
	c := &connection{conn: conn, transport: transport}
	connections.by[conn] = c
	if transport.Snapshot != nil {
		go c.followRefusal()
	}
	return c
}

// followRefusal registers on its own goroutine, since StatusChanged takes nats.go's connection
// lock. CLOSED and DRAINING_PUBS are both final for publishes, so the first one is enough.
func (c *connection) followRefusal() {
	statuses := c.conn.StatusChanged(nats.CLOSED, nats.DRAINING_PUBS)
	if _, open := <-statuses; open {
		c.refusing.Store(true)
	}
	c.conn.RemoveStatusListener(statuses)
}

func (c *connection) source() Source {
	if c == nil || c.transport.Snapshot == nil {
		return Source{}
	}
	return c.transport.Snapshot()
}

// LegacyTrace returns opts with the recorder's trace of conn's requests (withLegacyTrace).
func LegacyTrace(conn *nats.Conn, opts []nats.JSOpt) []nats.JSOpt {
	if conn == nil {
		return opts
	}
	return withLegacyTrace(connectionFor(conn), nil, opts)
}

// withLegacyTrace returns opts with their ClientTraces taken out and the recorder's trace of c's
// requests, in scope s where it is set, added: nats.go keeps only the last ClientTrace it is given,
// so the recorder's runs the last one of opts, the caller's, after its own callbacks.
func withLegacyTrace(c *connection, s *scope, opts []nats.JSOpt) []nats.JSOpt {
	var caller nats.ClientTrace
	kept := make([]nats.JSOpt, 0, len(opts)+1)
	for _, opt := range opts {
		switch trace := opt.(type) {
		case nats.ClientTrace:
			caller = trace
		case *nats.ClientTrace:
			caller = *trace
		default:
			kept = append(kept, opt)
		}
	}
	return append(kept, nats.ClientTrace{
		RequestSent: func(subject string, payload []byte) {
			openRequest(c, s, subject)
			if caller.RequestSent != nil {
				caller.RequestSent(subject, payload)
			}
		},
		ResponseReceived: func(subject string, payload []byte, header nats.Header) {
			response(c, subject)
			if caller.ResponseReceived != nil {
				caller.ResponseReceived(subject, payload, header)
			}
		},
	})
}

func TypedTrace(conn *nats.Conn) []jetstream.JetStreamOpt {
	if conn == nil {
		return nil
	}
	return []jetstream.JetStreamOpt{jetstream.WithClientTrace(typedTrace(connectionFor(conn), nil))}
}

func typedTrace(c *connection, s *scope) *jetstream.ClientTrace {
	return &jetstream.ClientTrace{
		RequestSent:      func(subject string, _ []byte) { openRequest(c, s, subject) },
		ResponseReceived: func(subject string, _ []byte, _ nats.Header) { response(c, subject) },
	}
}

// scope is the call a request belongs to: the wrapper method that started it, its callers and
// its context, so an internal goroutine of nats.go keeps the call that started it.
type scope struct {
	callee callee
	method string
	frames []frame
	ctx    context.Context
}

type candidate struct {
	id         uint64
	path       string
	connection *connection
	socket     any
	localAddr  string
	remoteAddr string
	goroutine  uint64
	subject    string
	scope      *scope
	// published: the request is in nats.go's write buffer, so a later fence's PONG can answer it.
	published bool
	terminal  bool
}

// Request is the candidate of one raw stream request.
type Request struct{ candidate *candidate }

var nextCandidate atomic.Uint64

var requests = struct {
	sync.Mutex
	open   map[uint64]*candidate
	scopes map[uint64]*scope
}{open: map[uint64]*candidate{}, scopes: map[uint64]*scope{}}

func (c callee) begin(ctx context.Context) (*scope, func(error)) {
	if os.Getenv(sitesVariable) == "" {
		return &scope{ctx: ctx}, func(error) {}
	}
	frames := framesOf(append(callers(1), adopted()...))
	s := &scope{callee: c, ctx: ctx, frames: frames}
	if len(frames) > 0 {
		s.method = frames[0].Function[strings.LastIndexByte(frames[0].Function, '.')+1:]
	}
	id := goroutine()
	requests.Lock()
	before := requests.scopes[id]
	requests.scopes[id] = s
	requests.Unlock()
	return s, func(err error) {
		requests.Lock()
		if before == nil {
			delete(requests.scopes, id)
		} else {
			requests.scopes[id] = before
		}
		requests.Unlock()
		endScope(s, err)
	}
}

// detachedScope leaves s to the per-call trace of a listing, whose requests run on a goroutine of
// nats.go and end with the listing.
func detachedScope(s *scope) {
	id := goroutine()
	requests.Lock()
	if requests.scopes[id] == s {
		delete(requests.scopes, id)
	}
	requests.Unlock()
}

func endScope(s *scope, err error) {
	requests.Lock()
	var pending []*candidate
	for _, r := range requests.open {
		if r.scope == s {
			pending = append(pending, r)
		}
	}
	requests.Unlock()
	for _, r := range pending {
		Request{r}.Returned(err)
	}
}

func openRequest(c *connection, s *scope, subject string) *candidate {
	path := os.Getenv(sitesVariable)
	if path == "" || !strings.HasPrefix(subject, "$JS.API.STREAM.") {
		return nil
	}
	id := goroutine()
	if s == nil {
		requests.Lock()
		s = requests.scopes[id]
		requests.Unlock()
	}
	if s == nil {
		s = &scope{frames: framesOf(append(callers(1), adopted()...))}
	}
	var r *candidate
	gated(path, func() {
		source := c.source()
		verb, store := streamSubject(subject)
		r = &candidate{id: nextCandidate.Add(1), path: path, connection: c, socket: source.Socket, localAddr: source.LocalAddr,
			remoteAddr: source.RemoteAddr, goroutine: id, subject: subject, scope: s}
		requests.Lock()
		defer requests.Unlock()
		requests.open[r.id] = r
		write(path, record{ID: r.id, Event: "candidate", Time: time.Now().UnixNano(), Package: s.callee.pkg, Type: s.callee.declaring,
			Method: s.method, Subject: subject, Verb: verb, Store: store, LocalAddr: source.LocalAddr, RemoteAddr: source.RemoteAddr, Frames: s.frames})
		if source.Closed || c != nil && c.refusing.Load() || s.ctx != nil && s.ctx.Err() != nil {
			terminalLocked(r, "dropped")
		}
	})
	return r
}

// gated runs open, which opens a request's record before the request is sent, once the gate file
// beside the record file (path with ".gate") is absent, holding a shared lock of path with ".lock"
// across the check and open. The rig makes the gate, then takes that lock exclusively, then waits
// for every candidate to end and kicks the process's connections: once it holds the lock, each
// request that found no gate has its candidate line, and each later one waits for the gate to go,
// so a request a periodic task starts meanwhile is sent on the new connection, not cut off.
func gated(path string, open func()) {
	for {
		lock, err := os.OpenFile(path+".lock", os.O_CREATE|os.O_RDWR, 0o600)
		if err != nil {
			open()
			return
		}
		if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_SH); err != nil {
			_ = lock.Close()
			open()
			return
		}
		_, err = os.Stat(path + ".gate")
		if err != nil {
			open()
		}
		_ = lock.Close()
		if err != nil {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// streamSubject is the verb and the store of a $JS.API.STREAM. subject. A list or names request
// names no store, whatever its filter.
func streamSubject(subject string) (verb, store string) {
	rest := strings.TrimPrefix(subject, "$JS.API.STREAM.")
	verb, store, _ = strings.Cut(rest, ".")
	if verb == "MSG" || verb == "LEADER" || verb == "PEER" {
		second, name, _ := strings.Cut(store, ".")
		verb, store = verb+"."+second, name
	}
	if verb == "LIST" || verb == "NAMES" {
		store = ""
	}
	return verb, store
}

func terminalLocked(r *candidate, event string) {
	if r == nil || r.terminal {
		return
	}
	r.terminal = true
	delete(requests.open, r.id)
	write(r.path, record{ID: r.id, Event: event})
}

func response(c *connection, subject string) {
	id := goroutine()
	requests.Lock()
	defer requests.Unlock()
	var newest *candidate
	for _, r := range requests.open {
		if r.connection == c && r.goroutine == id && r.subject == subject && (newest == nil || r.id > newest.id) {
			newest = r
		}
	}
	answeredLocked(newest)
}

// answeredLocked confirms r by its own reply, which only a request that reached the server gets;
// a request with no known source still names no connection the audit can match.
func answeredLocked(r *candidate) {
	if r == nil || r.terminal {
		return
	}
	if r.localAddr == "" || r.remoteAddr == "" {
		terminalLocked(r, "dropped")
		return
	}
	terminalLocked(r, "confirmed")
}

func Raw(ctx context.Context, conn *nats.Conn, subject string) Request {
	if conn == nil || os.Getenv(sitesVariable) == "" {
		return Request{}
	}
	s := &scope{ctx: ctx, frames: framesOf(append(callers(0), adopted()...))}
	return Request{openRequest(connectionFor(conn), s, subject)}
}

func (r Request) Answered() {
	requests.Lock()
	defer requests.Unlock()
	answeredLocked(r.candidate)
}

// Published marks a raw request whose publish returned, so a refusal's fence covers it while its
// caller still waits for the reply.
func (r Request) Published() {
	requests.Lock()
	defer requests.Unlock()
	if r.candidate != nil {
		r.candidate.published = true
	}
}

func (r Request) Dropped() {
	requests.Lock()
	defer requests.Unlock()
	terminalLocked(r.candidate, "dropped")
}

// prepublished says nats.go gave err before the publish. ErrConnectionClosed and a context's
// error come both before and after it, so they are left to the fence.
func prepublished(err error) bool {
	for _, local := range []error{nats.ErrMaxPayload, nats.ErrBadSubject, nats.ErrHeadersNotSupported, nats.ErrReconnectBufExceeded,
		nats.ErrConnectionReconnecting, nats.ErrInvalidConnection, nats.ErrInvalidContext, nats.ErrConnectionDraining,
		nats.ErrInvalidMsg, nats.ErrBadHeaderMsg} {
		if errors.Is(err, local) {
			return true
		}
	}
	return false
}

func markReturned(r *candidate, err error) bool {
	requests.Lock()
	defer requests.Unlock()
	if r == nil || r.terminal {
		return false
	}
	if prepublished(err) {
		terminalLocked(r, "dropped")
		return false
	}
	r.published = true
	return true
}

func (r Request) Returned(err error) {
	if markReturned(r.candidate, err) {
		scheduleFence(r.candidate.connection, r.candidate.socket, false)
	}
}

// Denied fences the requests on conn's newest socket that are in its write buffer, so a refused
// request is confirmed before a later kick can end its wait.
func Denied(conn *nats.Conn) {
	if conn == nil || os.Getenv(sitesVariable) == "" {
		return
	}
	c := connectionFor(conn)
	scheduleFence(c, c.source().Socket, true)
}

func eligibleCandidates(c *connection, socket any, parked map[uint64]bool) []*candidate {
	requests.Lock()
	defer requests.Unlock()
	latest := map[uint64]*candidate{}
	for _, r := range requests.open {
		if r.connection == c && (latest[r.goroutine] == nil || latest[r.goroutine].id < r.id) {
			latest[r.goroutine] = r
		}
	}
	var eligible []*candidate
	for _, r := range requests.open {
		if r.connection == c && r.socket == socket && (r.published || parked[r.goroutine] && latest[r.goroutine] == r) {
			eligible = append(eligible, r)
		}
	}
	return eligible
}

func scheduleFence(c *connection, socket any, inspectParked bool) {
	if c == nil || c.conn == nil || socket == nil {
		return
	}
	go func() {
		var parked map[uint64]bool
		if inspectParked {
			parked = parkedRequests(allStacks())
		}
		batch := eligibleCandidates(c, socket, parked)
		if len(batch) == 0 {
			return
		}
		if c.transport.Timeout <= 0 {
			finishFence(c, batch, nats.ErrBadTimeout)
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), c.transport.Timeout)
		defer cancel()
		finishFence(c, batch, c.conn.FlushWithContext(ctx))
	}()
}

// finishFence reads the socket only after the PONG, since a flush begun while nats.go reconnects
// is answered on the next socket.
func finishFence(c *connection, batch []*candidate, err error) {
	source := c.source()
	requests.Lock()
	defer requests.Unlock()
	for _, r := range batch {
		if err == nil && r.socket != nil && source.Socket == r.socket && !source.WriteFailed && r.localAddr != "" && r.remoteAddr != "" {
			terminalLocked(r, "confirmed")
		} else {
			terminalLocked(r, "dropped")
		}
	}
}

func allStacks() []byte {
	data := make([]byte, 64<<10)
	for {
		n := runtime.Stack(data, true)
		if n < len(data) {
			return data[:n]
		}
		data = make([]byte, len(data)*2)
	}
}

// linked is how this build's tracebacks print the linked nats.go and its jetstream package: their
// directories, which differ between the module cache, -trimpath and Bazel, and their function
// prefixes, whose last path element the runtime escapes ("nats%2ego").
type linked struct{ legacyDir, typedDir, legacy, typed string }

var natsSource = sync.OnceValue(func() linked {
	request := runtime.FuncForPC(reflect.ValueOf((*nats.Conn).RequestWithContext).Pointer())
	create := runtime.FuncForPC(reflect.ValueOf(jetstream.New).Pointer())
	requestFile, _ := request.FileLine(request.Entry())
	createFile, _ := create.FileLine(create.Entry())
	return linked{
		legacyDir: path.Dir(requestFile),
		typedDir:  path.Dir(createFile),
		legacy:    strings.TrimSuffix(request.Name(), ".(*Conn).RequestWithContext"),
		typed:     strings.TrimSuffix(create.Name(), ".New"),
	}
})

func atLine(frame, dir, file string, line int) bool {
	fields := strings.Fields(frame)
	return len(fields) > 0 && fields[0] == dir+"/"+file+":"+strconv.Itoa(line)
}

// rawRequesters are the functions of internal/bus whose RequestWithContext a raw hook records.
// The module's last path element holds no dot, so the runtime prints them as written.
var rawRequesters = []string{
	"github.com/sjawhar/envoy/internal/bus.requestStreamCreate(",
	"github.com/sjawhar/envoy/internal/bus.ServedStreamConfig.func1(",
	"github.com/sjawhar/envoy/internal/bus.subjectListed(",
	"github.com/sjawhar/envoy/internal/bus.lastOnSubject(",
}

// parkedRequests are the goroutines parked in the select that follows the publish of nats.go's
// requestWithContext (context.go:67 of the pinned module), called through RequestWithContext by
// a traced or raw-hooked request. A parked select has no runtime frame above it, so a goroutine
// with requestWithContext lower on its stack, such as one blocked on the connection lock before
// its publish, does not match.
func parkedRequests(dump []byte) map[uint64]bool {
	lib := natsSource()
	parked := map[uint64]bool{}
	for _, stack := range bytes.Split(dump, []byte("\n\n")) {
		lines := strings.Split(string(stack), "\n")
		if len(lines) < 7 {
			continue
		}
		prefix, state, ok := strings.Cut(lines[0], "[")
		header := strings.Fields(prefix)
		if !ok || !strings.HasPrefix(state, "select") || len(header) < 2 || header[0] != "goroutine" {
			continue
		}
		id, err := strconv.ParseUint(header[1], 10, 64)
		if err != nil {
			continue
		}
		if !strings.HasPrefix(lines[1], lib.legacy+".(*Conn).requestWithContext(") || !atLine(lines[2], lib.legacyDir, "context.go", 67) ||
			!strings.HasPrefix(lines[3], lib.legacy+".(*Conn).RequestWithContext(") || !atLine(lines[4], lib.legacyDir, "context.go", 37) {
			continue
		}
		caller := lines[5]
		allowed := strings.HasPrefix(caller, lib.legacy+".(*js).apiRequestWithContext(") && atLine(lines[6], lib.legacyDir, "js.go", 3749) ||
			strings.HasPrefix(caller, lib.typed+".(*jetStream).apiRequest(") && atLine(lines[6], lib.typedDir, "api.go", 139)
		for _, raw := range rawRequesters {
			allowed = allowed || strings.HasPrefix(caller, raw)
		}
		if allowed {
			parked[id] = true
		}
	}
	return parked
}
