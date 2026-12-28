//go:build storeaudit

package siterecord

import (
	"context"
	"fmt"
	"net"
	"os"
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

// Source is a dialed socket as its dialer last saw it. Socket is the exact connection that the dialer
// returned, so it compares equal only for the same dial.
type Source struct {
	Socket      any
	LocalAddr   string
	RemoteAddr  string
	WriteFailed bool
	Closed      bool
}

// Transport reads a connection's dialed sockets without nats.go's connection lock, which a stalled
// write holds for up to its write deadline. Snapshot reads the newest socket and that socket's state as
// one, Resolve the socket that a native receipt names, and Timeout bounds each fence.
type Transport struct {
	Snapshot func() Source
	Resolve  func(net.Conn) Source
	Timeout  time.Duration
}

var transports atomic.Pointer[func(*nats.Conn) Transport]

// UseTransports sets how a connection the recorder has not seen gets its Transport.
func UseTransports(of func(*nats.Conn) Transport) { transports.Store(&of) }

type connection struct {
	id        uint64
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
	c := &connection{id: nextEvidence.Add(1), conn: conn, transport: transport}
	connections.by[conn] = c
	go c.followRefusal()
	return c
}

func (c *connection) followRefusal() {
	statuses := c.conn.StatusChanged(nats.CLOSED, nats.DRAINING_SUBS, nats.DRAINING_PUBS)
	defer c.conn.RemoveStatusListener(statuses)
	var fencing sync.WaitGroup
	for status := c.conn.Status(); status != nats.CLOSED; status = <-statuses {
		switch status {
		case nats.DRAINING_SUBS:
			fencing.Go(c.fenceWhileDraining)
		case nats.DRAINING_PUBS:
			c.refusing.Store(true)
		}
	}
	c.refusing.Store(true)
	fencing.Wait()
	dropOpen(c)
	connections.Lock()
	defer connections.Unlock()
	delete(connections.by, c.conn)
}

func (c *connection) fenceWhileDraining() {
	for ; !c.conn.IsClosed(); time.Sleep(100 * time.Microsecond) {
		if batch := eligibleCandidates(c, c.source().Socket); len(batch) > 0 && c.flush() == nil {
			finishFence(c, batch, nil)
		}
	}
}

func dropOpen(c *connection) {
	requests.Lock()
	defer requests.Unlock()
	for _, r := range requests.open {
		if r.connection == c {
			terminalLocked(r, record{Event: "dropped"})
		}
	}
}

func (c *connection) source() Source {
	if c == nil || c.transport.Snapshot == nil {
		return Source{}
	}
	return c.transport.Snapshot()
}

func (c *connection) resolve(socket net.Conn) Source {
	if socket == nil {
		return Source{}
	}
	if c.transport.Resolve != nil {
		source := c.transport.Resolve(socket)
		if source.Socket != socket {
			return Source{}
		}
		return source
	}
	source := Source{Socket: socket}
	if address := socket.LocalAddr(); address != nil {
		source.LocalAddr = address.String()
	}
	if address := socket.RemoteAddr(); address != nil {
		source.RemoteAddr = address.String()
	}
	return source
}

type publicationActivation struct {
	candidate *candidate
	owner     uint64
	before    *publicationActivation
	consumed  bool
	ended     bool
}

// ObservePublications returns the hook that the observed NATS package calls once at each native entry.
// The hook consumes the calling goroutine's innermost armed activation. It returns that candidate's
// receipt cell only where the connection and subject match, and nil otherwise.
func ObservePublications() func(*nats.Conn, string) *atomic.Pointer[net.Conn] {
	return observePublication
}

func observePublication(conn *nats.Conn, subject string) *atomic.Pointer[net.Conn] {
	id := goroutine()
	requests.Lock()
	defer requests.Unlock()
	activation := requests.activations[id]
	if activation == nil || activation.consumed {
		return nil
	}
	activation.consumed = true
	r := activation.candidate
	if r == nil || r.terminal || r.connection == nil || r.connection.conn != conn || r.subject != subject {
		return nil
	}
	return &r.receipt
}

func armPublication(activation *publicationActivation, r *candidate) {
	id := goroutine()
	requests.Lock()
	defer requests.Unlock()
	before := requests.activations[id]
	if r != nil && r.terminal && (before == nil || before.consumed) {
		return
	}
	*activation = publicationActivation{candidate: r, owner: id, before: before}
	requests.activations[id] = activation
}

func disarmPublicationLocked(activation *publicationActivation) {
	activation.ended = true
	forgetEndedLocked(activation.owner)
}

func forgetEndedLocked(owner uint64) {
	current := requests.activations[owner]
	for current != nil && current.ended {
		current = current.before
	}
	if current == nil {
		delete(requests.activations, owner)
	} else {
		requests.activations[owner] = current
	}
}

func disarmPublication(activation *publicationActivation) {
	requests.Lock()
	defer requests.Unlock()
	disarmPublicationLocked(activation)
}

// LegacyTrace returns opts, a legacy handle's, with the recorder's trace of conn's requests
// (withLegacyTrace).
func LegacyTrace(conn *nats.Conn, opts []nats.JSOpt) []nats.JSOpt {
	if conn == nil {
		return opts
	}
	return withLegacyTrace(connectionFor(conn), nil, opts, handleWait(opts))
}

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
			r := openRequest(c, s, subject, wait)
			ownResponse(r)
			if caller.RequestSent != nil {
				caller.RequestSent(subject, payload)
			}
			if r != nil {
				armPublication(&r.activation, r)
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
		RequestSent: func(subject string, _ []byte) {
			r := openRequest(c, s, subject, timeout)
			ownResponse(r)
			if r != nil {
				armPublication(&r.activation, r)
			}
		},
		ResponseReceived: func(subject string, _ []byte, _ nats.Header) { response(c, subject) },
	}
}

type scope struct {
	callee  callee
	method  string
	frames  []frame
	ctx     context.Context
	wait    time.Duration
	native  *nativeScope
	release func()
	origin  *ancestry
	owner   uint64
	attempt uint64
}

func (s *scope) deadline(sent time.Time, wait time.Duration) time.Time {
	if s.ctx != nil {
		if at, ok := s.ctx.Deadline(); ok {
			return at
		}
	}
	if s.wait > 0 {
		wait = s.wait
	}
	if wait <= 0 {
		return time.Time{}
	}
	return sent.Add(wait)
}

type candidate struct {
	id         uint64
	path       string
	connection *connection
	receipt    atomic.Pointer[net.Conn]
	activation publicationActivation
	response   responsePath
	goroutine  uint64
	subject    string
	scope      *scope
	published  bool
	terminal   bool
	evidence   *Evidence
	attempt    *rawAttempt
}

const (
	legacyRequest = "github.com/nats-io/nats%2ego.(*js).apiRequestWithContext"
	typedRequest  = "github.com/nats-io/nats.go/jetstream.(*jetStream).apiRequest"
)

type responsePath struct {
	goroutine uint64
	frames    string
}

// Request is the candidate of one raw stream request.
type Request struct{ candidate *candidate }

var nextCandidate atomic.Uint64

var requests = struct {
	sync.Mutex
	open        map[uint64]*candidate
	scopes      map[uint64]*scope
	activations map[uint64]*publicationActivation
	responders  map[responsePath]*candidate
}{open: map[uint64]*candidate{}, scopes: map[uint64]*scope{}, activations: map[uint64]*publicationActivation{}, responders: map[responsePath]*candidate{}}

func (c callee) begin(ctx context.Context) (*scope, func(error)) { return c.start(ctx, 0) }

func (c callee) beginLegacy(opts []nats.JSOpt) (*scope, func(error)) {
	ctx, wait := legacyCall(opts)
	return c.start(ctx, wait)
}

func (c callee) start(ctx context.Context, wait time.Duration) (*scope, func(error)) {
	if os.Getenv(sitesVariable) == "" {
		return &scope{ctx: ctx, wait: wait}, func(error) {}
	}
	pcs := callers(2)
	frames := framesOf(append(pcs[:len(pcs):len(pcs)], adopted()...))
	state := currentExecution()
	native, release := beginNative("native")
	s := &scope{callee: c, ctx: ctx, frames: frames, wait: wait, native: native, release: release,
		origin: captured(state, pcs, "native"), owner: goroutine()}
	if len(frames) > 0 {
		s.method = frames[0].Function[strings.LastIndexByte(frames[0].Function, '.')+1:]
	}
	id := goroutine()
	requests.Lock()
	before := requests.scopes[id]
	requests.scopes[id] = s
	requests.Unlock()
	return s, func(error) {
		requests.Lock()
		if before == nil {
			delete(requests.scopes, id)
		} else {
			requests.scopes[id] = before
		}
		requests.Unlock()
		release()
		endScope(s)
	}
}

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

func endScope(s *scope) {
	requests.Lock()
	var pending []*candidate
	for _, r := range requests.open {
		if r.scope == s {
			pending = append(pending, r)
			disownResponseLocked(r)
		}
	}
	for owner, held := range requests.activations {
		for ; held != nil; held = held.before {
			if held.candidate != nil && held.candidate.scope == s {
				held.ended = true
			}
		}
		forgetEndedLocked(owner)
	}
	requests.Unlock()
	for _, r := range pending {
		Request{r}.Returned(nil)
	}
}

func openRequest(c *connection, s *scope, subject string, wait time.Duration) *candidate {
	path := os.Getenv(sitesVariable)
	if path == "" {
		return nil
	}
	id := goroutine()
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
	var contextEnded bool
	var deadline time.Time
	gated(path, func() {
		contextEnded = s.ctx != nil && s.ctx.Err() != nil
		if !contextEnded {
			deadline = s.deadline(sent, wait)
		}
	}, func(held bool) {
		source := c.source()
		verb, store := streamSubject(subject)
		now := time.Now()
		r = &candidate{id: nextCandidate.Add(1), path: path, connection: c, goroutine: id, subject: subject, scope: s, evidence: proof}
		requests.Lock()
		defer requests.Unlock()
		requests.open[r.id] = r
		write(path, record{ID: r.id, Event: "candidate", Time: time.Now().UnixNano(), Package: s.callee.pkg, Type: s.callee.declaring,
			Method: s.method, Subject: subject, Verb: verb, Store: store, LocalAddr: source.LocalAddr, RemoteAddr: source.RemoteAddr, Frames: frames,
			Gated: held, Evidence: proof})
		if source.Closed || c != nil && c.refusing.Load() || contextEnded || !deadline.IsZero() && !now.Before(deadline) {
			terminalLocked(r, record{Event: "dropped"})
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

func gated(path string, prepare func(), open func(held bool)) {
	held, prepared := false, false
	for {
		lock, err := os.OpenFile(path+".lock", os.O_CREATE|os.O_RDWR, 0o600)
		if err == nil {
			if err = syscall.Flock(int(lock.Fd()), syscall.LOCK_SH); err != nil {
				_ = lock.Close()
			}
		}
		if err != nil {
			fmt.Fprintf(os.Stderr, "siterecord: hold a stream request at the gate of %s: %v\n", path, err)
			if !prepared {
				prepare()
			}
			open(held)
			return
		}
		_, absent := os.Stat(path + ".gate")
		if absent != nil && prepared {
			open(held)
		}
		_ = lock.Close()
		if absent != nil {
			if prepared {
				return
			}
			prepare()
			prepared = true
			continue
		}
		held = true
		prepared = false
		time.Sleep(10 * time.Millisecond)
	}
}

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

func terminalLocked(r *candidate, ended record) {
	if r == nil || r.terminal {
		return
	}
	r.terminal = true
	delete(requests.open, r.id)
	disownResponseLocked(r)
	disarmPublicationLocked(&r.activation)
	ended.ID = r.id
	write(r.path, ended)
}

func callingResponsePath() responsePath {
	frames := runtime.CallersFrames(callers(3))
	frame, more := frames.Next()
	if frame.Function != legacyRequest && frame.Function != typedRequest {
		return responsePath{}
	}
	var path strings.Builder
	frame.PC = 0
	for {
		path.WriteString(frame.Function)
		path.WriteByte(0)
		var addresses [34]byte
		b := strconv.AppendUint(addresses[:0], uint64(frame.Entry), 16)
		b = append(b, 0)
		b = strconv.AppendUint(b, uint64(frame.PC), 16)
		b = append(b, 0)
		path.Write(b)
		if !more {
			return responsePath{goroutine: goroutine(), frames: path.String()}
		}
		frame, more = frames.Next()
	}
}

func ownResponse(r *candidate) {
	path := callingResponsePath()
	if path == (responsePath{}) {
		return
	}
	requests.Lock()
	defer requests.Unlock()
	if r == nil || r.terminal {
		delete(requests.responders, path)
		return
	}
	r.response = path
	requests.responders[path] = r
}

func disownResponseLocked(r *candidate) {
	if requests.responders[r.response] == r {
		delete(requests.responders, r.response)
	}
}

func response(c *connection, subject string) {
	path := callingResponsePath()
	requests.Lock()
	r := requests.responders[path]
	if r != nil && r.connection == c && r.subject == subject {
		delete(requests.responders, path)
	} else {
		r = nil
	}
	requests.Unlock()
	answered(r)
}

func answered(r *candidate) {
	if r == nil {
		return
	}
	socket, known := r.queued()
	settle(r, socket, known)
}

func (r *candidate) queued() (source Source, known bool) {
	receipt := r.receipt.Load()
	if receipt == nil {
		return Source{}, false
	}
	source = r.connection.resolve(*receipt)
	return source, source.Socket != nil && source.LocalAddr != "" && source.RemoteAddr != ""
}

func settle(r *candidate, socket Source, confirmed bool) {
	requests.Lock()
	defer requests.Unlock()
	if confirmed {
		terminalLocked(r, record{Event: "confirmed", LocalAddr: socket.LocalAddr, RemoteAddr: socket.RemoteAddr})
	} else {
		terminalLocked(r, record{Event: "dropped"})
	}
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

func (r Request) Answered() { answered(r.candidate) }

// Published marks a raw request whose publication call returned. It proves neither the published
// subject nor a send.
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
	terminalLocked(r.candidate, record{Event: "dropped"})
}

func markReturned(r *candidate) bool {
	if r == nil {
		return false
	}
	requests.Lock()
	defer requests.Unlock()
	if r.terminal || requests.open[r.id] != r {
		return false
	}
	if r.receipt.Load() == nil {
		terminalLocked(r, record{Event: "dropped"})
		return false
	}
	r.published = true
	return true
}

func (r Request) Returned(error) {
	endAttempt(r.candidate)
	if markReturned(r.candidate) {
		go fence(r.candidate.connection, []*candidate{r.candidate})
	}
}

// Denied fences each candidate queued on conn's newest socket, so a refused request is confirmed before
// a later kick can end its wait.
func Denied(conn *nats.Conn) {
	if conn == nil || os.Getenv(sitesVariable) == "" {
		return
	}
	c := connectionFor(conn)
	go fence(c, eligibleCandidates(c, c.source().Socket))
}

// Closing fences each candidate queued on conn's newest socket and returns once the fence ends, so a
// close that then cuts off its wait leaves it confirmed. While another goroutine's open candidate has
// an empty receipt, Closing first waits for it, up to the transport's Timeout. A candidate still
// without a receipt stays open, and the close drops it. A socket that reads closed is read once more,
// since a reconnect may have replaced it; a connection still down gets no wait and no fence. A drain
// takes publishes after this fence, so the recorder goes on fencing what was sent until the drain
// closes the connection. A request sent just before the drain's own last flush can still be dropped.
func Closing(conn *nats.Conn) {
	if conn == nil || os.Getenv(sitesVariable) == "" {
		return
	}
	c := connectionFor(conn)
	end := time.Now().Add(c.transport.Timeout)
	for {
		source := c.source()
		if source.Socket == nil || source.Closed {
			source = c.source()
		}
		if source.Socket == nil || source.Closed {
			return
		}
		if !time.Now().Before(end) || !unsettled(c) {
			queued := queuedCandidates(c)
			fence(c, candidatesOn(queued, c.source().Socket))
			return
		}
		time.Sleep(time.Millisecond)
	}
}

func unsettled(c *connection) bool {
	self := goroutine()
	requests.Lock()
	defer requests.Unlock()
	for _, r := range requests.open {
		if r.connection == c && r.goroutine != self && r.receipt.Load() == nil {
			return true
		}
	}
	return false
}

func queuedCandidates(c *connection) map[*candidate]net.Conn {
	requests.Lock()
	defer requests.Unlock()
	queued := map[*candidate]net.Conn{}
	for _, r := range requests.open {
		if receipt := r.receipt.Load(); r.connection == c && receipt != nil {
			queued[r] = *receipt
		}
	}
	return queued
}

func candidatesOn(queued map[*candidate]net.Conn, socket any) []*candidate {
	var batch []*candidate
	for r, receipt := range queued {
		if receipt == socket {
			batch = append(batch, r)
		}
	}
	return batch
}

func eligibleCandidates(c *connection, socket any) []*candidate {
	return candidatesOn(queuedCandidates(c), socket)
}

func fence(c *connection, batch []*candidate) {
	if len(batch) == 0 {
		return
	}
	if err := c.flush(); err == nil || !c.conn.IsClosed() {
		finishFence(c, batch, err)
	}
}

func (c *connection) flush() error {
	if c.transport.Timeout <= 0 {
		return nats.ErrBadTimeout
	}
	ctx, cancel := context.WithTimeout(context.Background(), c.transport.Timeout)
	defer cancel()
	return c.conn.FlushWithContext(ctx)
}

func finishFence(c *connection, batch []*candidate, err error) {
	for _, r := range batch {
		queued, known := r.queued()
		newest := c.source()
		settle(r, queued, err == nil && known && newest.Socket == queued.Socket && !newest.WriteFailed)
	}
}
