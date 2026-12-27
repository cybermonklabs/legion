//go:build storeaudit

package siterecord

import (
	"bytes"
	"context"
	"errors"
	"fmt"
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
	id        uint64
	conn      *nats.Conn
	transport Transport
	stacks    func() []byte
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
	c := &connection{id: nextEvidence.Add(1), conn: conn, transport: transport, stacks: allStacks}
	connections.by[conn] = c
	go c.followRefusal()
	return c
}

// followRefusal registers on its own goroutine, since StatusChanged takes nats.go's connection
// lock. CLOSED and DRAINING_PUBS are both final for publishes, so the first one starts the refusal.
// CLOSED also drops each request still open on the connection, since no reply can reach it now.
func (c *connection) followRefusal() {
	statuses := c.conn.StatusChanged(nats.CLOSED, nats.DRAINING_PUBS)
	defer c.conn.RemoveStatusListener(statuses)
	for status := c.conn.Status(); status != nats.CLOSED; status = <-statuses {
		if status == nats.DRAINING_PUBS {
			c.refusing.Store(true)
		}
	}
	c.refusing.Store(true)
	dropOpen(c)
	connections.Lock()
	defer connections.Unlock()
	delete(connections.by, c.conn)
}

func dropOpen(c *connection) {
	requests.Lock()
	defer requests.Unlock()
	for _, r := range requests.open {
		if r.connection == c {
			terminalLocked(r, "dropped")
		}
	}
}

func (c *connection) source() Source {
	if c == nil || c.transport.Snapshot == nil {
		return Source{}
	}
	return c.transport.Snapshot()
}

// LegacyTrace returns opts, a legacy handle's, with the recorder's trace of conn's requests
// (withLegacyTrace).
func LegacyTrace(conn *nats.Conn, opts []nats.JSOpt) []nats.JSOpt {
	if conn == nil {
		return opts
	}
	return withLegacyTrace(connectionFor(conn), nil, opts, handleWait(opts))
}

// withLegacyTrace returns opts with their ClientTraces taken out and the recorder's trace of c's
// requests, in scope s where it is set, added: nats.go keeps only the last ClientTrace it is given,
// so the recorder's runs the last one of opts, the caller's, after its own callbacks. wait is the
// handle's wait for a call that brings neither a context nor a wait of its own.
func withLegacyTrace(c *connection, s *scope, opts []nats.JSOpt, wait time.Duration) []nats.JSOpt {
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
			openRequest(c, s, subject, wait)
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

// TypedTrace is the recorder's trace of conn's requests, for a typed handle made with opts: a call
// whose context has no deadline gets the DefaultTimeout that jetstream gives a handle made with opts.
func TypedTrace(conn *nats.Conn, opts []jetstream.JetStreamOpt) []jetstream.JetStreamOpt {
	if conn == nil {
		return nil
	}
	made, err := jetstream.New(conn, opts...)
	if err != nil {
		return nil
	}
	return []jetstream.JetStreamOpt{jetstream.WithClientTrace(typedTrace(connectionFor(conn), nil, made.Options().DefaultTimeout))}
}

func typedTrace(c *connection, s *scope, timeout time.Duration) *jetstream.ClientTrace {
	return &jetstream.ClientTrace{
		RequestSent:      func(subject string, _ []byte) { openRequest(c, s, subject, timeout) },
		ResponseReceived: func(subject string, _ []byte, _ nats.Header) { response(c, subject) },
	}
}

type scope struct {
	callee  callee
	method  string
	frames  []frame
	ctx     context.Context
	wait    time.Duration
	began   time.Time
	native  *nativeScope
	release func()
	origin  *ancestry
	owner   uint64
	attempt uint64
}

func (s *scope) deadlines(sent time.Time, wait time.Duration) (earliest, latest time.Time) {
	if s.ctx != nil {
		if at, ok := s.ctx.Deadline(); ok {
			return at, at
		}
	}
	if s.wait > 0 {
		wait = s.wait
	}
	if wait <= 0 {
		return time.Time{}, time.Time{}
	}
	earliest = sent
	if !s.began.IsZero() {
		earliest = s.began
	}
	return earliest.Add(wait), sent.Add(wait)
}

// ended says the request of s's call that nats.go was about to send at sent gives up before the
// publish: its context ended, or its deadline passed, so nats.go returns that error and publishes
// nothing.
func (s *scope) ended(sent time.Time, wait time.Duration) bool {
	if s.ctx != nil && s.ctx.Err() != nil {
		return true
	}
	_, latest := s.deadlines(sent, wait)
	return !latest.IsZero() && !time.Now().Before(latest)
}

func (s *scope) mayHaveEnded(sent time.Time, wait time.Duration) bool {
	earliest, _ := s.deadlines(sent, wait)
	return !earliest.IsZero() && !time.Now().Before(earliest)
}

type candidate struct {
	id           uint64
	path         string
	connection   *connection
	socket       any
	localAddr    string
	remoteAddr   string
	goroutine    uint64
	subject      string
	scope        *scope
	sent         time.Time
	wait         time.Duration
	published    bool
	maybeExpired bool
	superseded   bool
	terminal     bool
	evidence     *Evidence
	attempt      *rawAttempt
}

// Request is the candidate of one raw stream request.
type Request struct{ candidate *candidate }

var nextCandidate atomic.Uint64

var requests = struct {
	sync.Mutex
	open   map[uint64]*candidate
	scopes map[uint64]*scope
}{open: map[uint64]*candidate{}, scopes: map[uint64]*scope{}}

func (c callee) begin(ctx context.Context) (*scope, func(error)) { return c.start(ctx, 0) }

func (c callee) beginLegacy(opts []nats.JSOpt) (*scope, func(error)) {
	ctx, wait := legacyCall(opts)
	return c.start(ctx, wait)
}

// start opens the scope of the wrapper method that called begin or beginLegacy: its frames start at
// that method, two calls out from here.
func (c callee) start(ctx context.Context, wait time.Duration) (*scope, func(error)) {
	if os.Getenv(sitesVariable) == "" {
		return &scope{ctx: ctx, wait: wait}, func(error) {}
	}
	began := time.Now()
	pcs := callers(2)
	frames := framesOf(append(pcs[:len(pcs):len(pcs)], adopted()...))
	state := currentExecution()
	native, release := beginNative("native")
	s := &scope{callee: c, ctx: ctx, frames: frames, wait: wait, began: began, native: native, release: release,
		origin: captured(state, pcs, "native"), owner: goroutine()}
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
		release()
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
	if s.release != nil {
		s.release()
	}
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

// openRequest opens the candidate of a request of s, its call, as nats.go is about to send it on
// c, once the rig's gate lets it (gated). wait is the handle's wait for a call that brings neither
// a context nor a wait of its own. A request whose deadline passed while it waited at the gate gets
// its context's error from nats.go before the publish, so its candidate is dropped at once and no
// later fence can confirm it.
func openRequest(c *connection, s *scope, subject string, wait time.Duration) *candidate {
	path := os.Getenv(sitesVariable)
	if path == "" {
		return nil
	}
	id := goroutine()
	supersede(id)
	if !strings.HasPrefix(subject, "$JS.API.STREAM.") {
		return nil
	}
	if s == nil {
		requests.Lock()
		s = requests.scopes[id]
		requests.Unlock()
	}
	pcs := callers(1)
	current := callers(0)
	frames := framesOf(append(pcs[:len(pcs):len(pcs)], adopted()...))
	if s == nil {
		s = &scope{frames: frames}
	} else {
		frames = causalFrames(frames, s.frames)
	}
	sent := time.Now()
	state := currentExecution()
	native := s.native
	if native == nil {
		native = &nativeScope{id: nextEvidence.Add(1), kind: "native", before: state.native}
	}
	proof := newEvidence(logicalSegment(current, "request"), state, native.id, nativeID(native.before))
	if s.origin != nil && s.owner != id {
		saved := newEvidence(s.origin.segment, execution{application: s.origin.application, adoption: s.origin.adoption}, native.id, nativeID(native.before))
		proof = appendEvidence(proof, saved)
		proof.Joins = append(proof.Joins, AncestryJoin{ID: nextEvidence.Add(1), Kind: "native", From: proof.Segment,
			To: saved.Segment, Application: proof.Application, Ancestor: saved.Application})
		proof.Application = saved.Application
	}
	proof.Attempt = s.attempt
	if c != nil {
		proof.Connection = c.id
	}
	var r *candidate
	gated(path, func(held bool) {
		source := c.source()
		verb, store := streamSubject(subject)
		r = &candidate{id: nextCandidate.Add(1), path: path, connection: c, socket: source.Socket, localAddr: source.LocalAddr,
			remoteAddr: source.RemoteAddr, goroutine: id, subject: subject, scope: s, sent: sent, wait: wait, evidence: proof}
		requests.Lock()
		defer requests.Unlock()
		requests.open[r.id] = r
		write(path, record{ID: r.id, Event: "candidate", Time: time.Now().UnixNano(), Package: s.callee.pkg, Type: s.callee.declaring,
			Method: s.method, Subject: subject, Verb: verb, Store: store, LocalAddr: source.LocalAddr, RemoteAddr: source.RemoteAddr, Frames: frames,
			Gated: held, Evidence: proof})
		if source.Closed || c != nil && c.refusing.Load() || s.ended(sent, wait) {
			terminalLocked(r, "dropped")
		} else {
			r.maybeExpired = s.mayHaveEnded(sent, wait)
		}
	})
	return r
}

func causalFrames(current, saved []frame) []frame {
	i, j := len(current), len(saved)
	for i > 0 && j > 0 && current[i-1] == saved[j-1] {
		i--
		j--
	}
	if j == 0 {
		return current
	}
	if i == 0 {
		return saved
	}
	return append(current[:i], saved...)
}

func supersede(id uint64) {
	requests.Lock()
	defer requests.Unlock()
	for _, r := range requests.open {
		if r.goroutine == id {
			r.superseded = true
		}
	}
}

// gated runs open, which opens a request's record before the request is sent, once the gate file
// beside the record file (path with ".gate") is absent, holding a shared lock of path with ".lock"
// across the check and open, and tells open whether the request waited for the gate. The rig makes
// the gate, then takes that lock exclusively, then waits for every candidate to end and kicks the
// process's connections: once it holds the lock, each request that found no gate has its candidate
// line, and each later one waits for the gate to go, so a request a periodic task starts meanwhile
// is sent on the new connection, not cut off. A lock that cannot be taken lets the request through
// unheld, reported on standard error.
func gated(path string, open func(held bool)) {
	held := false
	for {
		lock, err := os.OpenFile(path+".lock", os.O_CREATE|os.O_RDWR, 0o600)
		if err == nil {
			if err = syscall.Flock(int(lock.Fd()), syscall.LOCK_SH); err != nil {
				_ = lock.Close()
			}
		}
		if err != nil {
			fmt.Fprintf(os.Stderr, "siterecord: hold a stream request at the gate of %s: %v\n", path, err)
			open(held)
			return
		}
		_, absent := os.Stat(path + ".gate")
		if absent != nil {
			open(held)
		}
		_ = lock.Close()
		if absent != nil {
			return
		}
		held = true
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
	native, release := beginNative("raw")
	s := &scope{ctx: ctx, frames: framesOf(append(callers(0), adopted()...)), native: native, release: release,
		owner: goroutine(), attempt: nextEvidence.Add(1)}
	r := openRequest(connectionFor(conn), s, subject, 0)
	installAttempt(r, conn, subject, s)
	return Request{r}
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
	endAttempt(r.candidate)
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

var errUnshown = errors.New("siterecord: a legacy listing shows no error")

func markReturned(r *candidate, err error) bool {
	requests.Lock()
	defer requests.Unlock()
	if r == nil || r.terminal {
		return false
	}
	if prepublished(err) || r.maybeExpired && (errors.Is(err, context.DeadlineExceeded) || errors.Is(err, nats.ErrTimeout) || errors.Is(err, errUnshown)) {
		terminalLocked(r, "dropped")
		return false
	}
	r.published = true
	return true
}

func (r Request) Returned(err error) {
	endAttempt(r.candidate)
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

// Closing fences, on conn's newest socket, each request of conn that nats.go has sent and that
// still waits for its reply, and returns once the fence ends: a close or an exit that then cuts the
// wait off leaves the request confirmed by the PONG. A request that Closing's look finds neither
// returned nor parked in nats.go's wait may have been sent all the same: its reply or its context's
// end has just woken it, or it opened during the look. So Closing looks again, up to the fence's own
// timeout, until it finds none; one of its caller's own goroutine cannot move meanwhile, and gets no
// wait. A request it cannot prove sent stays open, and the close drops it, as it drops each request
// of a connection whose socket has closed, where no PONG can come.
func Closing(conn *nats.Conn) {
	if conn == nil || os.Getenv(sitesVariable) == "" {
		return
	}
	c := connectionFor(conn)
	end := time.Now().Add(c.transport.Timeout)
	for {
		awaitEndedCalls(c, time.Until(end))
		newest := newestOpen(c)
		source := c.source()
		if source.Socket == nil || source.Closed {
			return
		}
		parked := parkedRequests(c.stacks())
		if !time.Now().Before(end) || !unsettled(c, source.Socket, newest, parked) {
			flushFence(c, eligibleCandidates(c, source.Socket, newest, parked))
			return
		}
		time.Sleep(time.Millisecond)
	}
}

func awaitEndedCalls(c *connection, bound time.Duration) {
	end := time.Now().Add(bound)
	for time.Now().Before(end) && endedUnreturned(c) {
		time.Sleep(time.Millisecond)
	}
}

func endedUnreturned(c *connection) bool {
	requests.Lock()
	defer requests.Unlock()
	for _, r := range requests.open {
		if r.connection == c && !r.published && r.scope.ended(r.sent, r.wait) {
			return true
		}
	}
	return false
}

func unsettled(c *connection, socket any, newest map[uint64]uint64, parked map[uint64]bool) bool {
	self := goroutine()
	requests.Lock()
	defer requests.Unlock()
	for _, r := range requests.open {
		if r.connection == c && r.socket == socket && !r.published && r.goroutine != self &&
			(!parked[r.goroutine] || !r.superseded && newest[r.goroutine] != r.id) {
			return true
		}
	}
	return false
}

func newestOpen(c *connection) map[uint64]uint64 {
	requests.Lock()
	defer requests.Unlock()
	newest := map[uint64]uint64{}
	for _, r := range requests.open {
		if r.connection == c && !r.superseded {
			newest[r.goroutine] = r.id
		}
	}
	return newest
}

func eligibleCandidates(c *connection, socket any, newest map[uint64]uint64, parked map[uint64]bool) []*candidate {
	requests.Lock()
	defer requests.Unlock()
	var eligible []*candidate
	for _, r := range requests.open {
		if r.connection == c && r.socket == socket && (r.published || parked[r.goroutine] && newest[r.goroutine] == r.id && !r.superseded) {
			eligible = append(eligible, r)
		}
	}
	return eligible
}

func scheduleFence(c *connection, socket any, inspectParked bool) {
	if c == nil || c.conn == nil || socket == nil {
		return
	}
	go fence(c, socket, inspectParked)
}

func fence(c *connection, socket any, inspectParked bool) {
	var newest map[uint64]uint64
	var parked map[uint64]bool
	if inspectParked {
		newest = newestOpen(c)
		parked = parkedRequests(c.stacks())
	}
	flushFence(c, eligibleCandidates(c, socket, newest, parked))
}

func flushFence(c *connection, batch []*candidate) {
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
		allowed = allowed || mappedRequestCaller(lines[6])
		if allowed {
			parked[id] = true
		}
	}
	return parked
}
