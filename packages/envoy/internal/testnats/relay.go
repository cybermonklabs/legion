//go:build unix

package testnats

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"runtime"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

type relay struct {
	listener   *net.TCPListener
	target     func() (string, error)
	clientPort bool
	announce   string
	done       chan struct{}
	closing    sync.Once

	mu      sync.Mutex
	gate    chan struct{}
	replies chan struct{}
	holds   int
	closed  bool
	moved   *sync.Cond
	joins   map[*joined]struct{}
	links   map[int]chan struct{}
}

type joined struct {
	upstream net.Conn
	sent     protocolStream
	writing  bool
	injected int64
	pongs    int64
	drop     map[int64]bool
	received protocolStream
}

func (j *joined) port() int { return j.upstream.LocalAddr().(*net.TCPAddr).Port }

func newRelay(listener *net.TCPListener, target func() (string, error), clientPort bool, announce string) *relay {
	r := &relay{listener: listener, target: target, clientPort: clientPort, announce: announce, done: make(chan struct{}), joins: map[*joined]struct{}{}, links: map[int]chan struct{}{}}
	r.moved = sync.NewCond(&r.mu)
	go r.serve()
	return r
}

func (r *relay) serve() {
	for {
		client, err := r.listener.Accept()
		if err != nil {
			return
		}
		go r.join(client)
	}
}

func (r *relay) join(client net.Conn) {
	address, err := r.target()
	if err != nil {
		_ = client.Close()
		return
	}
	upstream, err := net.Dial("tcp", address)
	if err != nil {
		_ = client.Close()
		return
	}
	if r.clientPort {
		r.joinClient(client, upstream)
		return
	}
	port := upstream.LocalAddr().(*net.TCPAddr).Port
	r.mu.Lock()
	r.links[port] = nil
	r.mu.Unlock()
	ended := sync.OnceFunc(func() {
		_ = upstream.Close()
		_ = client.Close()
		r.mu.Lock()
		delete(r.links, port)
		r.mu.Unlock()
	})
	if hold := routeHolding(); hold != nil {
		hold.join(r, client, upstream, port, ended)
		return
	}
	go func() {
		defer ended()
		r.stream(upstream, client, port)
	}()
	defer ended()
	r.stream(client, upstream, port)
}

func (r *relay) joinClient(client, upstream net.Conn) {
	j := &joined{upstream: upstream, drop: map[int64]bool{}, received: protocolStream{fromServer: true, announce: r.announce}}
	r.mu.Lock()
	r.joins[j] = struct{}{}
	r.mu.Unlock()
	defer func() {
		_ = upstream.Close()
		_ = client.Close()
		r.mu.Lock()
		delete(r.joins, j)
		r.mu.Unlock()
	}()
	go r.streamClient(j, upstream, client)
	buffer := make([]byte, 32*1024)
	delivering := true
	for {
		r.passReplies()
		read, err := upstream.Read(buffer)
		if read > 0 {
			passed := j.received.filter(buffer[:read], func() bool { return r.pong(j) })
			if len(passed) > 0 && delivering {
				r.passReplies()
				if _, err := client.Write(passed); err != nil {
					delivering = false
				}
			}
		}
		if err != nil {
			return
		}
	}
}

func (r *relay) pong(j *joined) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	j.pongs++
	own := j.drop[j.pongs]
	delete(j.drop, j.pongs)
	return own
}

func (r *relay) streamClient(j *joined, upstream, client net.Conn) {
	send := func(data []byte) bool {
		for rest := data; len(rest) > 0; {
			r.pass()
			written, werr := upstream.Write(rest[:r.enter(j, rest)])
			r.leave(j, rest[:written])
			if werr != nil {
				return false
			}
			rest = rest[written:]
		}
		return true
	}
	creates := newCreateHold()
	buffer := make([]byte, 32*1024)
	for {
		r.pass()
		read, err := client.Read(buffer)
		if !creates.pass(r, buffer[:read], err != nil, send) {
			return
		}
		if err != nil {
			if half, ok := upstream.(interface{ CloseWrite() error }); ok {
				_ = half.CloseWrite()
			}
			return
		}
	}
}

func (r *relay) stream(dst io.Writer, src io.Reader, port int) {
	buffer := make([]byte, 32*1024)
	for {
		r.passLink(port)
		read, err := src.Read(buffer)
		if read > 0 {
			r.passLink(port)
			if _, err := dst.Write(buffer[:read]); err != nil {
				return
			}
		}
		if err != nil {
			return
		}
	}
}

func (r *relay) pass() {
	r.mu.Lock()
	gate := r.gate
	r.mu.Unlock()
	if gate == nil {
		return
	}
	select {
	case <-gate:
	case <-r.done:
	}
}

func (r *relay) passLink(port int) {
	r.pass()
	r.mu.Lock()
	gate := r.links[port]
	r.mu.Unlock()
	if gate == nil {
		return
	}
	select {
	case <-gate:
	case <-r.done:
	}
}

func (r *relay) freezeLinks(ports []int) (thaw func(), frozen int) {
	gate := make(chan struct{})
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, port := range ports {
		if held, joined := r.links[port]; joined && held == nil {
			r.links[port] = gate
			frozen++
		}
	}
	return sync.OnceFunc(func() {
		r.mu.Lock()
		for port, held := range r.links {
			if held == gate {
				r.links[port] = nil
			}
		}
		r.mu.Unlock()
		close(gate)
	}), frozen
}

func (r *relay) passReplies() {
	for {
		r.mu.Lock()
		gate := r.gate
		if gate == nil {
			gate = r.replies
		}
		r.mu.Unlock()
		if gate == nil {
			return
		}
		select {
		case <-gate:
		case <-r.done:
			return
		}
	}
}

func (r *relay) freeze() func() { return r.shut(&r.gate) }

func (r *relay) freezeReplies() func() { return r.shut(&r.replies) }

func (r *relay) shut(gate *chan struct{}) func() {
	r.mu.Lock()
	if *gate == nil {
		*gate = make(chan struct{})
	}
	held := *gate
	r.mu.Unlock()
	return sync.OnceFunc(func() {
		r.mu.Lock()
		owned := *gate == held
		if owned {
			*gate = nil
		}
		r.mu.Unlock()
		if !owned {
			return
		}
		close(held)
	})
}

func (r *relay) hold(t testing.TB, end waitEnd) (func(), error) {
	t.Helper()
	r.mu.Lock()
	r.holds++
	frozen := r.gate != nil || r.replies != nil
	r.mu.Unlock()
	release := sync.OnceFunc(func() {
		r.mu.Lock()
		r.holds--
		r.moved.Broadcast()
		r.mu.Unlock()
	})
	returned := false
	defer func() {
		if !returned {
			release()
		}
	}()
	if frozen {
		returned = true
		return release, errors.New("the relay is frozen or holds the server's replies, so the server's answer to the relay's PING could not reach it")
	}
	err := r.await(t, end, "every client's bytes to the server to stop at the end of an operation", func() (string, bool, error) {
		var partway []string
		for j := range r.joins {
			if j.sent.broken != nil {
				return "", false, fmt.Errorf("the relay cannot read what the client on port %d sends as NATS protocol: %w", j.port(), j.sent.broken)
			}
			if j.writing || !j.sent.atBoundary() {
				partway = append(partway, fmt.Sprintf("port %d (writing %t, at the end of an operation %t)", j.port(), j.writing, j.sent.atBoundary()))
			}
		}
		slices.Sort(partway)
		return fmt.Sprintf("%d of %d connections part-way through an operation: %v", len(partway), len(r.joins), partway), len(partway) == 0, nil
	})
	returned = true
	return release, err
}

func (r *relay) enter(j *joined, data []byte) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	for r.holds > 0 && !r.closed && j.sent.atBoundary() {
		r.moved.Wait()
	}
	j.writing = true
	if r.holds > 0 && !r.closed {
		return j.sent.toBoundary(data)
	}
	return len(data)
}

func (r *relay) leave(j *joined, written []byte) {
	r.mu.Lock()
	j.sent.wrote(written)
	j.writing = false
	r.mu.Unlock()
}

func (r *relay) barrier(t testing.TB, end waitEnd) error {
	t.Helper()
	type ping struct {
		j      *joined
		number int64
	}
	var pings []ping
	r.mu.Lock()
	for j := range r.joins {
		if !j.sent.connected {
			continue
		}
		j.injected++
		number := j.sent.pings + j.injected
		j.drop[number] = true
		pings = append(pings, ping{j, number})
	}
	r.mu.Unlock()
	for _, p := range pings {
		_, _ = p.j.upstream.Write([]byte("PING\r\n"))
	}
	return r.await(t, end, "the server's answer to the relay's PING on every connection", func() (string, bool, error) {
		var unanswered []string
		for _, p := range pings {
			if _, open := r.joins[p.j]; open && p.j.pongs < p.number {
				unanswered = append(unanswered, fmt.Sprintf("port %d (%d PONGs of the %d that answer it)", p.j.port(), p.j.pongs, p.number))
			}
		}
		return fmt.Sprintf("%d of %d PINGs unanswered on open connections: %v", len(unanswered), len(pings), unanswered), len(unanswered) == 0, nil
	})
}

func (r *relay) await(t testing.TB, end waitEnd, what string, settled func() (reading string, done bool, err error)) error {
	t.Helper()
	var failed error
	until(t, end, what, func() (string, bool) {
		r.mu.Lock()
		defer r.mu.Unlock()
		reading, done, err := settled()
		switch {
		case err != nil:
			failed = err
			return err.Error(), true
		case r.closed:
			return "the relay has closed", true
		}
		return reading, done
	})
	return failed
}

func (r *relay) Close(t testing.TB) {
	t.Helper()
	if err := r.close(); err != nil {
		t.Errorf("%v", err)
	}
}

func (r *relay) close() error {
	var err error
	r.closing.Do(func() {
		close(r.done)
		syscall.ForkLock.RLock()
		if runtime.GOOS == "linux" {
			raw, rawErr := r.listener.SyscallConn()
			if rawErr != nil {
				err = fmt.Errorf("get the raw listener for relay at %s: %w", r.listener.Addr(), rawErr)
			} else {
				var shutdownErr error
				if controlErr := raw.Control(func(fd uintptr) {
					shutdownErr = syscall.Shutdown(int(fd), syscall.SHUT_RDWR)
				}); controlErr != nil {
					err = fmt.Errorf("control the listener for relay at %s: %w", r.listener.Addr(), controlErr)
				}
				if shutdownErr != nil {
					err = errors.Join(err, fmt.Errorf("shut down the listener for relay at %s: %w", r.listener.Addr(), shutdownErr))
				}
			}
		}
		_ = r.listener.Close()
		syscall.ForkLock.RUnlock()
		r.mu.Lock()
		r.closed = true
		r.moved.Broadcast()
		r.mu.Unlock()
	})
	return err
}

const maxControlLine = 1 << 20

type protocolStream struct {
	fromServer bool
	line       []byte
	payload    int
	broken     error
	connected  bool
	pings      int64
	announce   string
}

func (p *protocolStream) atBoundary() bool {
	return p.broken == nil && len(p.line) == 0 && p.payload == 0
}

func (p *protocolStream) toBoundary(data []byte) int {
	if p.broken != nil {
		return len(data)
	}
	if p.payload > 0 {
		return min(p.payload, len(data))
	}
	end := bytes.IndexByte(data, '\n')
	if end < 0 {
		return len(data)
	}
	line := append(p.line[:len(p.line):len(p.line)], data[:end+1]...)
	payload, err := payloadAfter(line, p.fromServer)
	if err != nil {
		return len(data)
	}
	return min(end+1+payload, len(data))
}

func (p *protocolStream) wrote(piece []byte) {
	p.lines(piece, func(line []byte) {
		switch operation(line) {
		case "CONNECT":
			p.connected = true
		case "PING":
			p.pings++
		}
	})
}

func (p *protocolStream) lines(piece []byte, whole func(line []byte)) {
	for len(piece) > 0 && p.broken == nil {
		if p.payload > 0 {
			taken := min(p.payload, len(piece))
			p.payload -= taken
			piece = piece[taken:]
			continue
		}
		rest, done := p.read(piece)
		piece = rest
		if !done {
			return
		}
		whole(p.line)
		p.payload, p.broken = payloadAfter(p.line, p.fromServer)
		p.line = p.line[:0]
	}
}

func (p *protocolStream) filter(piece []byte, drop func() bool) []byte {
	var passed []byte
	for len(piece) > 0 {
		if p.broken != nil {
			return append(passed, piece...)
		}
		if p.payload > 0 {
			taken := min(p.payload, len(piece))
			passed = append(passed, piece[:taken]...)
			p.payload -= taken
			piece = piece[taken:]
			continue
		}
		rest, whole := p.read(piece)
		piece = rest
		if !whole {
			if p.broken != nil {
				passed = append(passed, p.line...)
				p.line = nil
			}
			return passed
		}
		switch op := operation(p.line); {
		case op == "PONG" && drop():
		case op == "INFO" && p.announce != "":
			line, err := announced(p.line, p.announce)
			if err != nil {
				p.broken = err
				line = p.line
			}
			passed = append(passed, line...)
		default:
			passed = append(passed, p.line...)
			p.payload, p.broken = payloadAfter(p.line, p.fromServer)
		}
		p.line = p.line[:0]
	}
	return passed
}

func announced(line []byte, version string) ([]byte, error) {
	body := bytes.TrimSpace(line)
	if len(body) < len("INFO") {
		return nil, fmt.Errorf("an INFO line holds no object: %q", line)
	}
	var info map[string]json.RawMessage
	if err := json.Unmarshal(bytes.TrimSpace(body[len("INFO"):]), &info); err != nil {
		return nil, fmt.Errorf("an INFO line's object does not decode: %w: %q", err, line)
	}
	quoted, err := json.Marshal(version)
	if err != nil {
		return nil, err
	}
	info["version"] = quoted
	object, err := json.Marshal(info)
	if err != nil {
		return nil, err
	}
	return append(append([]byte("INFO "), object...), "\r\n"...), nil
}

func (p *protocolStream) read(piece []byte) ([]byte, bool) {
	end := bytes.IndexByte(piece, '\n')
	if end < 0 {
		p.line = append(p.line, piece...)
		if len(p.line) > maxControlLine {
			p.broken = fmt.Errorf("a control line runs past %d bytes", maxControlLine)
		}
		return nil, false
	}
	p.line = append(p.line, piece[:end+1]...)
	return piece[end+1:], true
}

func operation(line []byte) string {
	fields := bytes.Fields(line)
	if len(fields) == 0 {
		return ""
	}
	return strings.ToUpper(string(fields[0]))
}

func payloadAfter(line []byte, fromServer bool) (int, error) {
	fields := bytes.Fields(line)
	if len(fields) == 0 {
		return 0, nil
	}
	arguments := len(fields) - 1
	switch op := strings.ToUpper(string(fields[0])); {
	case !fromServer && (op == "PUB" || op == "HPUB"):
		_, _, size, err := messageLine(line)
		if err != nil {
			return 0, err
		}
		return size + len("\r\n"), nil
	case fromServer && op == "MSG":
		if arguments != 3 && arguments != 4 {
			return 0, fmt.Errorf("a MSG line has %d arguments: %q", arguments, line)
		}
	case fromServer && op == "HMSG":
		if arguments != 4 && arguments != 5 {
			return 0, fmt.Errorf("an HMSG line has %d arguments: %q", arguments, line)
		}
	default:
		return 0, nil
	}
	size, ok := messageSize(fields[len(fields)-1])
	if !ok {
		return 0, fmt.Errorf("a message line's size is not a count of bytes: %q", line)
	}
	return size + len("\r\n"), nil
}

// routeHold makes a cluster's pools of route connections register late, after the members'
// statistics have reached each other, and a stream create that a client sent before then land
// right after that registration. It reads every connection a relay that serves no client port
// joins, and each stream create a client sends (createHold), and only while
// TESTNATS_ROUTE_HOLD=<span> is set.
//
// nats-server v2.15.1 pins the system account to a route connection of its own between two
// members, beside their pool (server/opts.go:6103-6125). The meta group, the STATSZ and the
// JetStream API cross that pinned connection, so a cluster whose pools are down still elects a meta
// leader, holds every member's statistics and answers JetStream; the global account's
// subscriptions cross the pool alone. The first pool connection a member registers with a peer
// resets its record of that peer to one without statistics (server/route.go:2371-2389), and its
// meta leader then refuses a stream it would place there, "no suitable peers for placement, peer
// offline", until the peer's next STATSZ (server/events.go:1122-1153). The hold:
//
//   - at the first append of the meta group's leader that crosses a route relay, closes every pool
//     connection, and from then on closes each new connection between two members that a pinned
//     connection joins before the soliciting member reads the other's INFO, so no member registers
//     a pool connection, and no record is reset, while it holds;
//   - lets the pools connect again once TESTNATS_ROUTE_HOLD has passed since that append and the
//     last STATSZ of every member has crossed a route relay within routeRound, right after a round
//     of STATSZ: the pools' registrations then reset each member's records of its peers until the
//     next round, which comes 10 s after a round once the members have run 16 s;
//   - lets them connect at routeHoldBound past TESTNATS_ROUTE_HOLD all the same;
//   - keeps each stream create a client sends until every pair of members that a pinned
//     connection joins has registered a pool connection after the release, and routeRegistered
//     more (letCreates), or until routeCreatesBound after the release.
//
// A connection whose server's first line is not a route's INFO, a gate's client among them, passes
// as it comes. TESTNATS_ROUTE_LOG=1 also prints each route connection the hold reads, what it does
// with it, and each STATSZ. Each line goes to stdout and starts "testnats route hold:", and the
// release's, "testnats route hold: released ...", is the fired line forced-run.sh reads.
type routeHold struct {
	span time.Duration
	log  bool
	// creates closes when the stream creates the hold keeps may pass (letCreates).
	creates chan struct{}
	letOnce sync.Once
	mu      sync.Mutex
	// began is when the hold read its first route connection, appended when the meta leader's
	// first append crossed a relay, zero until then, released whether the pools may connect, and
	// releasedAt when they could.
	began, appended, releasedAt time.Time
	released                    bool
	conns                       map[*routeConn]struct{}
	// pinned counts the open pinned connections of each pair of members.
	pinned map[[2]string]int
	// registered holds each pair of members that has registered a pool connection since the
	// release, and letting whether the creates' passing is set for routeRegistered later.
	registered map[[2]string]bool
	letting    bool
	// names are the members' server names, and statsz when each member's last STATSZ crossed a
	// relay, each by server ID.
	names  map[string]string
	statsz map[string]time.Time
	// dropped counts the pool connections closed at the first append, refused the connections
	// closed before the soliciting member read the other's INFO, and cut those closed at the
	// soliciting member's own INFO.
	dropped, refused, cut int
}

// routeRound is how close together the last STATSZ of every member must have crossed a relay for
// the hold to read them as one round: past the spread of the members' starts, which their cluster
// makes one after another, and well short of the 10 s between two rounds.
const routeRound = 3 * time.Second

// routeHoldBound is how long past TESTNATS_ROUTE_HOLD the hold waits for a round at most.
const routeHoldBound = 30 * time.Second

// routeRegistered is how long after the last pair's pool connection passes its soliciting member's
// INFO the creates wait: the member it reached registers that connection as it reads the INFO,
// long before a create the relay then passes reaches the meta leader.
const routeRegistered = 250 * time.Millisecond

// routeCreatesBound is how long after the release a create waits for the pools at most.
const routeCreatesBound = 10 * time.Second

type routeKind int

const (
	routeUnread routeKind = iota
	routePinned
	routePool
)

// routeConn is one route connection the hold reads: from solicited to, each a server ID, pair is
// the two in order, kind what the soliciting member's INFO made it, and end closes it.
type routeConn struct {
	from, to string
	pair     [2]string
	kind     routeKind
	end      func()
}

// routeServer is what an INFO on a route port names of the member that sent it. A route's INFO
// names its pool's size, which a client's never does.
type routeServer struct {
	ID      string `json:"server_id"`
	Name    string `json:"server_name"`
	Pool    int    `json:"route_pool_size"`
	Account string `json:"route_account"`
}

var (
	metaAppend   = []byte("$NRG.AE." + metaGroupName)
	statszPrefix = []byte("$SYS.SERVER.")
	statszSuffix = []byte(".STATSZ")
	// streamCreatePrefix starts the subject of every stream create, a bucket's among them.
	streamCreatePrefix = []byte("$JS.API.STREAM.CREATE.")
)

// routeHolding is the process's routeHold, read from the environment once, or nil while
// TESTNATS_ROUTE_HOLD is unset. A setting it cannot read panics, so a run meant to be forced never
// goes on unforced.
var routeHolding = sync.OnceValue(func() *routeHold {
	setting, set := os.LookupEnv("TESTNATS_ROUTE_HOLD")
	if !set {
		return nil
	}
	span, err := time.ParseDuration(setting)
	if err != nil || span < 0 {
		panic(fmt.Sprintf("TESTNATS_ROUTE_HOLD=%q is not a span of time: %v", setting, err))
	}
	return &routeHold{
		span: span, log: os.Getenv("TESTNATS_ROUTE_LOG") == "1", creates: make(chan struct{}),
		conns: map[*routeConn]struct{}{}, pinned: map[[2]string]int{}, registered: map[[2]string]bool{},
		names: map[string]string{}, statsz: map[string]time.Time{},
	}
})

// join joins client to upstream as relay.join does, reading a route connection as the hold says.
// The member that solicits a route sends its CONNECT at once, and its INFO only once it has read
// the INFO of the member it reached (server/route.go:1961-2106), so both first lines are read
// before either passes.
func (h *routeHold) join(r *relay, client, upstream net.Conn, port int, ended func()) {
	defer ended()
	info, afterInfo, err := firstLine(upstream)
	if err != nil {
		return
	}
	served, isRoute := routeInfo(info)
	var connect []byte
	var from string
	if isRoute {
		line, afterConnect, err := firstLine(client)
		if err != nil {
			return
		}
		connect = append(line, afterConnect...)
		from, isRoute = routeConnect(line)
	}
	if !isRoute {
		done := make(chan struct{})
		go func() {
			defer close(done)
			defer ended()
			h.pipe(r, upstream, client, port, connect, nil)
		}()
		h.pipe(r, client, upstream, port, append(info, afterInfo...), nil)
		ended()
		<-done
		return
	}
	c := &routeConn{from: from, to: served.ID, pair: [2]string{min(from, served.ID), max(from, served.ID)}, end: ended}
	if !h.open(c, served) {
		return
	}
	var fromSolicitor, fromServed routeStream
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer ended()
		h.pipe(r, upstream, client, port, connect, func(piece []byte) bool {
			return fromSolicitor.lines(piece, func(line []byte) bool { return h.solicitorLine(c, line) })
		})
	}()
	h.pipe(r, client, upstream, port, append(info, afterInfo...), func(piece []byte) bool {
		return fromServed.lines(piece, func(line []byte) bool {
			if op := operation(line); op == "RMSG" || op == "HMSG" {
				h.message(line)
			}
			return true
		})
	})
	ended()
	<-done
	h.close(c)
}

// pipe writes first to dst, then copies src into dst as relay.stream does, a frozen relay moving
// nothing. see, where given, reads each piece before it passes, and a piece it refuses ends the
// copy with the piece unwritten.
func (h *routeHold) pipe(r *relay, dst io.Writer, src io.Reader, port int, first []byte, see func(piece []byte) bool) {
	write := func(piece []byte) bool {
		if see != nil && !see(piece) {
			return false
		}
		r.passLink(port)
		_, err := dst.Write(piece)
		return err == nil
	}
	if len(first) > 0 && !write(first) {
		return
	}
	buffer := make([]byte, 32*1024)
	for {
		r.passLink(port)
		read, err := src.Read(buffer)
		if read > 0 && !write(buffer[:read]) {
			return
		}
		if err != nil {
			return
		}
	}
}

// open records c, or reports false for a connection the hold closes before its soliciting member
// reads served's INFO: a new one while the hold holds, between two members a pinned connection
// joins, which can only be a pool's or a second pinned one.
func (h *routeHold) open(c *routeConn, served routeServer) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.began.IsZero() {
		h.began = time.Now()
	}
	h.names[served.ID] = served.Name
	if h.holding() && h.pinned[c.pair] > 0 {
		h.refused++
		h.logf(c, "closed before its INFO")
		return false
	}
	h.conns[c] = struct{}{}
	h.logf(c, "open")
	return true
}

// close forgets c, which has ended.
func (h *routeHold) close(c *routeConn) {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.conns, c)
	if c.kind == routePinned {
		h.pinned[c.pair]--
	}
	h.logf(c, "ended")
}

// solicitorLine reads a control line the soliciting member sent on c, and reports false for one
// the hold closes c at.
func (h *routeHold) solicitorLine(c *routeConn, line []byte) bool {
	switch operation(line) {
	case "INFO":
		return h.classify(c, line)
	case "RMSG", "HMSG":
		h.message(line)
	}
	return true
}

// classify reads an INFO the soliciting member sent on c. The first makes c pinned when it names
// an account, and else one of the pool, which the hold closes here while it holds, before the
// member c reached registers it.
func (h *routeHold) classify(c *routeConn, line []byte) bool {
	var server routeServer
	if json.Unmarshal(argument(line), &server) != nil {
		return true
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if c.kind != routeUnread {
		return true
	}
	h.names[c.from] = server.Name
	if server.Account != "" {
		c.kind = routePinned
		h.pinned[c.pair]++
		h.logf(c, "pinned to %s", server.Account)
		return true
	}
	c.kind = routePool
	if h.holding() {
		h.cut++
		h.logf(c, "pool, closed at its INFO")
		return false
	}
	h.logf(c, "pool")
	if h.released {
		h.registered[c.pair] = true
		h.letCreatesOnceRegistered()
	}
	return true
}

// message reads a message line of a route stream for the meta leader's append and a member's
// STATSZ. Its subject is its first argument on a pinned connection, and its second, after the
// account, on a pool's.
func (h *routeHold) message(line []byte) {
	fields := bytes.Fields(line)
	for _, subject := range fields[1:min(3, len(fields))] {
		switch {
		case bytes.Equal(subject, metaAppend):
			h.hold()
		case bytes.HasPrefix(subject, statszPrefix) && bytes.HasSuffix(subject, statszSuffix) && len(subject) > len(statszPrefix)+len(statszSuffix):
			h.stats(string(subject[len(statszPrefix) : len(subject)-len(statszSuffix)]))
		}
	}
}

// hold starts the hold at the meta leader's first append, closing every pool connection.
func (h *routeHold) hold() {
	h.mu.Lock()
	if !h.appended.IsZero() {
		h.mu.Unlock()
		return
	}
	h.appended = time.Now()
	var pools []*routeConn
	for c := range h.conns {
		if c.kind == routePool {
			pools = append(pools, c)
		}
	}
	h.dropped = len(pools)
	pinned := 0
	for _, open := range h.pinned {
		pinned += open
	}
	fmt.Printf("testnats route hold: held the pools at the meta leader's first append, %s after the first route connection: closed %d pool connections, with %d pinned connections open\n",
		h.appended.Sub(h.began).Round(time.Millisecond), len(pools), pinned)
	h.mu.Unlock()
	time.AfterFunc(h.span+routeHoldBound, func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		h.release("at its bound, with no round of STATSZ")
	})
	for _, c := range pools {
		c.end()
	}
}

// stats records a STATSZ of the member whose server ID is id, and releases the hold at a round.
func (h *routeHold) stats(id string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	now := time.Now()
	h.statsz[id] = now
	if h.log {
		fmt.Printf("testnats route hold: log +%s statsz %s\n", now.Sub(h.began).Round(time.Millisecond), h.name(id))
	}
	if !h.holding() || now.Sub(h.appended) < h.span {
		return
	}
	for _, last := range h.statsz {
		if now.Sub(last) > routeRound {
			return
		}
	}
	h.release(fmt.Sprintf("at a round of STATSZ from %d members", len(h.statsz)))
}

// release lets the pools connect again, once; h.mu is held.
func (h *routeHold) release(reason string) {
	if h.released {
		return
	}
	h.released = true
	h.releasedAt = time.Now()
	fmt.Printf("testnats route hold: released the pools %s, %s after the meta leader's first append and %s after the first route connection; closed %d pool connections at the append, %d connections before their INFO and %d at their INFO\n",
		reason, h.releasedAt.Sub(h.appended).Round(time.Millisecond), h.releasedAt.Sub(h.began).Round(time.Millisecond), h.dropped, h.refused, h.cut)
	time.AfterFunc(routeCreatesBound, func() { h.letCreates("at its bound, before every pair of members registered a pool connection") })
}

// letCreatesOnceRegistered lets the creates pass routeRegistered after every pair of members that
// a pinned connection joins has registered a pool connection since the release; h.mu is held.
func (h *routeHold) letCreatesOnceRegistered() {
	if h.letting {
		return
	}
	for pair, open := range h.pinned {
		if open > 0 && pair[0] != pair[1] && !h.registered[pair] {
			return
		}
	}
	h.letting = true
	time.AfterFunc(routeRegistered, func() { h.letCreates("once every pair of members registered a pool connection again") })
}

// letCreates lets the creates the hold keeps pass, once, saying why.
func (h *routeHold) letCreates(reason string) {
	h.letOnce.Do(func() {
		h.mu.Lock()
		released := h.releasedAt
		h.mu.Unlock()
		fmt.Printf("testnats route hold: let the stream creates pass %s, %s after the release\n", reason, time.Since(released).Round(time.Millisecond))
		close(h.creates)
	})
}

// createsPass reports whether a stream create passes as it comes.
func (h *routeHold) createsPass() bool {
	select {
	case <-h.creates:
		return true
	default:
		return false
	}
}

// awaitCreates keeps the create on subject until the creates may pass, at most the hold's longest
// span, and reports false when r closes first.
func (h *routeHold) awaitCreates(r *relay, subject string) bool {
	held := time.Now()
	fmt.Printf("testnats route hold: keeping the stream create on %s until the pools have registered\n", subject)
	bound := time.NewTimer(h.span + routeHoldBound + routeCreatesBound)
	defer bound.Stop()
	select {
	case <-h.creates:
	case <-bound.C:
	case <-r.done:
		return false
	}
	fmt.Printf("testnats route hold: passed the stream create on %s after %s\n", subject, time.Since(held).Round(time.Millisecond))
	return true
}

// createHold is the route hold's reading of what one client sends: each stream create
// ($JS.API.STREAM.CREATE.<stream>) waits until the creates may pass (awaitCreates), and the bytes
// before it reach the server first. A create sent once the pools have registered again, as one
// sent after a readiness wait that waits for them, passes as it comes. While creates wait, the
// client's bytes pass in whole operations, so a create is kept from its first byte.
type createHold struct {
	hold    *routeHold
	pending []byte
	broken  bool
}

// newCreateHold is a client stream's createHold, or nil while TESTNATS_ROUTE_HOLD is unset.
func newCreateHold() *createHold {
	hold := routeHolding()
	if hold == nil {
		return nil
	}
	return &createHold{hold: hold}
}

// pass sends data, the client's next bytes, through send as createHold says, end saying the
// client's stream ends after them, and reports false once a send fails or r closes while a create
// waits. A stream it cannot read as NATS protocol passes as it comes from there on.
func (c *createHold) pass(r *relay, data []byte, end bool, send func([]byte) bool) bool {
	if c == nil || c.broken || (len(c.pending) == 0 && c.hold.createsPass()) {
		return send(data)
	}
	c.pending = append(c.pending, data...)
	sent, at := 0, 0
	for at < len(c.pending) {
		size, line, err := operationAt(c.pending[at:])
		if err != nil {
			c.broken = true
			break
		}
		if size == 0 {
			break
		}
		if subject, create := streamCreate(line); create && !c.hold.createsPass() {
			if !send(c.pending[sent:at]) {
				return false
			}
			sent = at
			if !c.hold.awaitCreates(r, subject) {
				return false
			}
		}
		at += size
	}
	if c.broken || end {
		at = len(c.pending)
	}
	if !send(c.pending[sent:at]) {
		return false
	}
	c.pending = append(c.pending[:0], c.pending[at:]...)
	return true
}

// operationAt is the size of the client's operation that b starts with, its control line and the
// payload after it (payloadAfter), and that line: a size of 0 while b holds only part of it.
func operationAt(b []byte) (int, []byte, error) {
	end := bytes.IndexByte(b, '\n')
	if end < 0 {
		if len(b) > maxControlLine {
			return 0, nil, fmt.Errorf("a control line runs past %d bytes", maxControlLine)
		}
		return 0, nil, nil
	}
	line := b[:end+1]
	payload, err := payloadAfter(line, false)
	if err != nil {
		return 0, nil, err
	}
	if len(b) < end+1+payload {
		return 0, nil, nil
	}
	return end + 1 + payload, line, nil
}

// streamCreate reports whether line is a client's publish of a stream create, and its subject.
func streamCreate(line []byte) (string, bool) {
	fields := bytes.Fields(line)
	if len(fields) < 2 {
		return "", false
	}
	if op := strings.ToUpper(string(fields[0])); op != "PUB" && op != "HPUB" {
		return "", false
	}
	return string(fields[1]), bytes.HasPrefix(fields[1], streamCreatePrefix)
}

// holding reports whether the pools are held; h.mu is held.
func (h *routeHold) holding() bool { return !h.appended.IsZero() && !h.released }

// name is the server name of the member whose server ID is id, or id while the hold has read
// none; h.mu is held.
func (h *routeHold) name(id string) string {
	if name := h.names[id]; name != "" {
		return name
	}
	return id
}

// logf prints what the hold did with c, under TESTNATS_ROUTE_LOG=1; h.mu is held.
func (h *routeHold) logf(c *routeConn, format string, args ...any) {
	if !h.log {
		return
	}
	fmt.Printf("testnats route hold: log +%s %s->%s %s\n", time.Since(h.began).Round(time.Millisecond), h.name(c.from), h.name(c.to), fmt.Sprintf(format, args...))
}

// firstLine reads conn up to its first LF, and returns that line, LF included, and what the same
// reads brought after it.
func firstLine(conn net.Conn) (line, rest []byte, err error) {
	var read []byte
	buffer := make([]byte, 4096)
	for {
		n, err := conn.Read(buffer)
		read = append(read, buffer[:n]...)
		if end := bytes.IndexByte(read, '\n'); end >= 0 {
			return read[:end+1], read[end+1:], nil
		}
		if err != nil {
			return nil, nil, err
		}
		if len(read) > maxControlLine {
			return nil, nil, fmt.Errorf("a first line runs past %d bytes", maxControlLine)
		}
	}
}

// argument is what follows a control line's operation: the JSON object of an INFO or a CONNECT.
func argument(line []byte) []byte {
	body := bytes.TrimSpace(line)
	end := bytes.IndexAny(body, " \t")
	if end < 0 {
		return nil
	}
	return bytes.TrimSpace(body[end:])
}

// routeInfo reads line as the INFO a member's route port sends first.
func routeInfo(line []byte) (routeServer, bool) {
	var server routeServer
	if operation(line) != "INFO" || json.Unmarshal(argument(line), &server) != nil {
		return server, false
	}
	return server, server.ID != "" && server.Pool > 0
}

// routeConnect reads line as a soliciting member's CONNECT, which names its server ID and, unlike
// a client's, no language (nats-server's processRouteConnect).
func routeConnect(line []byte) (string, bool) {
	var connect struct {
		Name string `json:"name"`
		Lang string `json:"lang"`
	}
	if operation(line) != "CONNECT" || json.Unmarshal(argument(line), &connect) != nil {
		return "", false
	}
	return connect.Name, connect.Name != "" && connect.Lang == ""
}

// routeStream reads one direction of a route connection as nats-server's parser does: a control
// line ends at its LF, and a message line is followed by as many bytes as routePayloadAfter says.
// A stream it cannot read it reads no further.
type routeStream struct {
	line    []byte
	payload int
	broken  bool
}

// lines reads piece, the stream's next bytes, handing each whole control line to see, and reports
// false as soon as see does.
func (s *routeStream) lines(piece []byte, see func(line []byte) bool) bool {
	for len(piece) > 0 && !s.broken {
		if s.payload > 0 {
			taken := min(s.payload, len(piece))
			s.payload -= taken
			piece = piece[taken:]
			continue
		}
		end := bytes.IndexByte(piece, '\n')
		if end < 0 {
			s.line = append(s.line, piece...)
			s.broken = len(s.line) > maxControlLine
			return true
		}
		s.line = append(s.line, piece[:end+1]...)
		piece = piece[end+1:]
		if !see(s.line) {
			return false
		}
		s.payload, s.broken = routePayloadAfter(s.line)
		s.line = s.line[:0]
	}
	return true
}

// routePayloadAfter is how many bytes follow line in a route stream before the next control line:
// after a message line (RMSG, HMSG with headers, LMSG from a leaf), its last field, the message's
// whole size, and a CRLF (msgHeaderForRouteOrLeaf, server/client.go:3669-3746); none after any
// other line. Its second result says a message line whose size cannot be read.
func routePayloadAfter(line []byte) (int, bool) {
	fields := bytes.Fields(line)
	if len(fields) < 2 {
		return 0, false
	}
	switch strings.ToUpper(string(fields[0])) {
	case "RMSG", "HMSG", "LMSG":
		size, ok := messageSize(fields[len(fields)-1])
		return size + len("\r\n"), !ok
	}
	return 0, false
}
