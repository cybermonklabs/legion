//go:build natslive

package natsdial_test

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsconn"
	"github.com/sjawhar/envoy/natsdial"
)

// start is where every test's fake clock begins.
var start = time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)

// hourly is a plan of one dial a pass: a bound and a budget no test's real time comes near, so
// nothing but a move of the fake ends a dial, and a wait as long as the budget, so a failure that
// dialling again can cure still ends the pass with no wait.
var hourly = natsdial.Plan{DialBound: time.Hour, PassBudget: time.Hour, RedialWait: time.Hour}

// nats.go recognizes a refused TCP connection by matching this system error's text.
var refused = &net.OpError{Op: "dial", Net: "tcp", Err: os.NewSyscallError("connect", syscall.ECONNREFUSED)}

// answer is what one Connect returned.
type answer struct {
	conn *nats.Conn
	err  error
}

// connect runs Connect on a goroutine of its own and returns the channel its answer comes on, so a
// test can move the fake clock while the pass runs.
func connect(ctx context.Context, servers []string, plan natsdial.Plan, opts natsdial.Options) <-chan answer {
	answers := make(chan answer, 1)
	go func() {
		conn, err := natsdial.Connect(ctx, servers, plan, opts)
		answers <- answer{conn: conn, err: err}
	}()
	return answers
}

// failed waits for Connect's answer, what, and returns its error; a connection fails t.
func failed(t *testing.T, what string, answers <-chan answer) error {
	t.Helper()
	got := testwait.Receive(t, what, answers)
	if got.err == nil {
		got.conn.Close()
		t.Fatalf("%s: Connect connected, want it to fail", what)
	}
	return got.err
}

// connected waits for Connect's answer, what, and returns its connection, closed when the test
// ends; an error fails t.
func connected(t *testing.T, what string, answers <-chan answer) *nats.Conn {
	t.Helper()
	got := testwait.Receive(t, what, answers)
	if got.err != nil {
		t.Fatalf("%s: %v", what, got.err)
	}
	t.Cleanup(got.conn.Close)
	return got.conn
}

// wantFailure fails t unless err is the pass's error for a failure with cause beneath it: it names
// NATS and the servers by their count, servers ("the server", "the 2 servers"), and ends with the
// class of cause, natsconn.ConnectionClass's, or ErrBound's own words for a dial that passed its
// bound, in any case.
func wantFailure(t *testing.T, err error, servers int, cause error) {
	t.Helper()
	if !errors.Is(err, cause) {
		t.Errorf("Connect's error is %v, want %v beneath it", err, cause)
	}
	at := "the server"
	if servers > 1 {
		at = fmt.Sprintf("the %d servers", servers)
	}
	for _, part := range []string{"NATS", at} {
		if !strings.Contains(err.Error(), part) {
			t.Errorf("Connect's error %q does not name %q", err, part)
		}
	}
	class := natsconn.ConnectionClass(cause)
	if errors.Is(cause, natsdial.ErrBound) {
		class = natsdial.ErrBound.Error()
	}
	if !strings.HasSuffix(strings.ToLower(err.Error()), strings.ToLower(": "+class)) {
		t.Errorf("Connect's error %q does not end with its class, %q", err, class)
	}
}

// dialCall is one dial of a heldDialer, which the test answers.
type dialCall struct {
	ctx     context.Context
	address string
	answer  chan dialAnswer
}

// dialAnswer is what the test answers a dialCall with.
type dialAnswer struct {
	conn net.Conn
	err  error
}

// heldDialer hands each dial to the test, on calls, and returns what the test answers it with. A
// dial the test has not answered ends with its context, with that context's error, unless the
// dialer ignores its end, as a dialer that misbehaves does. count is how many dials it was asked
// for.
type heldDialer struct {
	calls     chan dialCall
	ignoreEnd bool
	count     atomic.Int32
}

func newHeldDialer(ignoreEnd bool) *heldDialer {
	return &heldDialer{calls: make(chan dialCall, 16), ignoreEnd: ignoreEnd}
}

func (d *heldDialer) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	d.count.Add(1)
	call := dialCall{ctx: ctx, address: address, answer: make(chan dialAnswer, 1)}
	d.calls <- call
	if d.ignoreEnd {
		got := <-call.answer
		return got.conn, got.err
	}
	select {
	case got := <-call.answer:
		return got.conn, got.err
	case <-ctx.Done():
		return nil, &net.OpError{Op: "dial", Net: network, Err: ctx.Err()}
	}
}

// countingDialer dials as a zero net.Dialer does and counts its dials.
type countingDialer struct {
	count atomic.Int32
}

func (d *countingDialer) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	d.count.Add(1)
	var dialer net.Dialer
	return dialer.DialContext(ctx, network, address)
}

// addresses is a resolver whose every host resolves to its addresses.
type addresses []string

func (a addresses) LookupHost(context.Context, string) ([]string, error) { return a, nil }

// lookupCall is one lookup of a heldResolver, which the test answers.
type lookupCall struct {
	ctx    context.Context
	host   string
	answer chan error
}

// heldResolver hands each lookup to the test, on calls, and fails it with the error the test
// answers; a lookup the test has not answered ends with its context.
type heldResolver struct {
	calls chan lookupCall
}

func newHeldResolver() heldResolver { return heldResolver{calls: make(chan lookupCall, 16)} }

func (r heldResolver) LookupHost(ctx context.Context, host string) ([]string, error) {
	call := lookupCall{ctx: ctx, host: host, answer: make(chan error, 1)}
	r.calls <- call
	select {
	case err := <-call.answer:
		return nil, err
	case <-ctx.Done():
		return nil, &net.DNSError{Err: ctx.Err().Error(), Name: host}
	}
}

// closeRecorder is a connection that tells, on closed, that it was closed.
type closeRecorder struct {
	net.Conn
	once   sync.Once
	closed chan struct{}
}

func (c *closeRecorder) Close() error {
	c.once.Do(func() { close(c.closed) })
	return c.Conn.Close()
}

type deadlines struct {
	mu  sync.Mutex
	set []string
}

func (d *deadlines) record(call string, at time.Time) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.set = append(d.set, fmt.Sprintf("%s(%s)", call, at.Format(time.RFC3339Nano)))
}

func (d *deadlines) list() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.set)
}

type readingDialer struct {
	reading   chan struct{}
	deadlines *deadlines
}

func (d readingDialer) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	var dialer net.Dialer
	conn, err := dialer.DialContext(ctx, network, address)
	if err != nil {
		return nil, err
	}
	return &readingConn{Conn: conn, reading: d.reading, deadlines: d.deadlines}, nil
}

type readingConn struct {
	net.Conn
	once      sync.Once
	reading   chan struct{}
	deadlines *deadlines
}

func (c *readingConn) Read(p []byte) (int, error) {
	c.once.Do(func() { close(c.reading) })
	return c.Conn.Read(p)
}

func (c *readingConn) SetDeadline(at time.Time) error {
	c.deadlines.record("SetDeadline", at)
	return c.Conn.SetDeadline(at)
}

func (c *readingConn) SetReadDeadline(at time.Time) error {
	c.deadlines.record("SetReadDeadline", at)
	return c.Conn.SetReadDeadline(at)
}

func (c *readingConn) SetWriteDeadline(at time.Time) error {
	c.deadlines.record("SetWriteDeadline", at)
	return c.Conn.SetWriteDeadline(at)
}

type recordingDialer struct {
	calls     chan *closeRecorder
	priorOpen chan bool
	last      *lastDial
}

type lastDial struct {
	mu   sync.Mutex
	conn *closeRecorder
}

func newRecordingDialer(dials int) recordingDialer {
	return recordingDialer{calls: make(chan *closeRecorder, dials), priorOpen: make(chan bool, dials), last: &lastDial{}}
}

func (d recordingDialer) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	d.last.mu.Lock()
	if previous := d.last.conn; previous != nil {
		select {
		case <-previous.closed:
			d.priorOpen <- false
		default:
			d.priorOpen <- true
		}
	}
	d.last.mu.Unlock()
	var dialer net.Dialer
	conn, err := dialer.DialContext(ctx, network, address)
	if err != nil {
		return nil, err
	}
	recorded := &closeRecorder{Conn: conn, closed: make(chan struct{})}
	d.last.mu.Lock()
	d.last.conn = recorded
	d.last.mu.Unlock()
	d.calls <- recorded
	return recorded, nil
}

type redirectDialer struct {
	target    atomic.Pointer[string]
	reading   chan struct{}
	deadlines *deadlines
}

func (d *redirectDialer) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	if target := d.target.Load(); target != nil {
		return (readingDialer{reading: d.reading, deadlines: d.deadlines}).DialContext(ctx, network, *target)
	}
	var dialer net.Dialer
	return dialer.DialContext(ctx, network, address)
}

func reconnectEndpoint(t *testing.T, scheme string) string {
	t.Helper()
	if scheme == "nats" {
		_, url := testnats.StartConfig(t, "", nil, true)
		return url
	}
	host, ports, err := testport.LoopbackPorts(1)
	if err != nil {
		t.Fatal(err)
	}
	address := net.JoinHostPort(host, fmt.Sprint(ports[0]))
	testnats.StartConfig(t, fmt.Sprintf("websocket { listen: %q, no_tls: true }\n", address), nil, true)
	return "ws://" + address
}

// infoLine is the INFO a NATS server opens a connection with, with the fields nats.go reads in its
// handshake.
const infoLine = `INFO {"server_id":"NATSDIALTEST","server_name":"natsdial-test","version":"2.15.1","proto":1,"headers":true,"max_payload":1048576}` + "\r\n"

// startEarlyCloser listens on loopback as a NATS server that closes each connection it accepts
// after its INFO: once the client's CONNECT and PING have come, all the client sends, and before
// any PONG, so the client's read of the PONG ends in EOF. It returns the server's URL and a channel
// that receives once for each connection it closed.
func startEarlyCloser(t *testing.T) (string, <-chan struct{}) {
	t.Helper()
	listener, err := testport.ListenLoopback()
	if err != nil {
		t.Fatalf("listen for the early closer: %v", err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	closed := make(chan struct{}, 16)
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				defer func() {
					_ = conn.Close()
					closed <- struct{}{}
				}()
				if _, err := io.WriteString(conn, infoLine); err != nil {
					return
				}
				reader := bufio.NewReader(conn)
				for {
					line, err := reader.ReadString('\n')
					if err != nil || line == "PING\r\n" {
						return
					}
				}
			}()
		}
	}()
	return "nats://" + listener.Addr().String(), closed
}

// silentServer is a server whose handshake never comes: it accepts each connection, sends each one
// on accepted, says nothing on it and reads it until it ends, then sends the error its read ended
// with on ended. A connection still open when the test ends is closed.
type silentServer struct {
	url      string
	accepted <-chan net.Conn
	ended    <-chan error
}

func startSilentServer(t *testing.T) silentServer {
	t.Helper()
	listener, err := testport.ListenLoopback()
	if err != nil {
		t.Fatalf("listen for the silent server: %v", err)
	}
	accepted := make(chan net.Conn, 16)
	ended := make(chan error, 16)
	var mu sync.Mutex
	var open []net.Conn
	t.Cleanup(func() {
		_ = listener.Close()
		mu.Lock()
		defer mu.Unlock()
		for _, conn := range open {
			_ = conn.Close()
		}
	})
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			mu.Lock()
			open = append(open, conn)
			mu.Unlock()
			accepted <- conn
			go func() {
				buf := make([]byte, 512)
				for {
					if _, err := conn.Read(buf); err != nil {
						ended <- err
						return
					}
				}
			}()
		}
	}()
	return silentServer{url: "nats://" + listener.Addr().String(), accepted: accepted, ended: ended}
}

// The bound on the injected clock alone ends a handshake that never ends, the NATS and the
// websocket one alike: no deadline nats.go sets during the handshake reaches the socket, so while
// the clock is held nothing ends the dial, and the clock's move to the bound ends it with ErrBound
// and closes the socket. A socket that took nats.go's wall-clock deadlines records them.
func TestDialDeadlineFollowsTheInjectedClockDuringHandshakes(t *testing.T) {
	t.Parallel()
	for _, scheme := range []string{"nats", "ws"} {
		t.Run(scheme, func(t *testing.T) {
			t.Parallel()
			server := startSilentServer(t)
			fake := clocktest.New(start)
			url := strings.Replace(server.url, "nats://", scheme+"://", 1)
			reading := make(chan struct{})
			socket := &deadlines{}
			answers := connect(t.Context(), []string{url}, hourly, natsdial.Options{Clock: fake, Dialer: readingDialer{reading: reading, deadlines: socket}})
			testwait.Receive(t, "the silent server's connection", server.accepted)
			fake.AwaitArmedAt(t, "the handshake's bound", start.Add(hourly.DialBound))
			testwait.Receive(t, "the handshake's first read, once nats.go has set its deadlines", reading)
			if set := socket.list(); len(set) != 0 {
				t.Errorf("deadlines reached the socket during the handshake: %v; want none, so that only the injected clock ends it", set)
			}
			fake.Advance(hourly.DialBound)
			wantFailure(t, failed(t, "Connect at the injected handshake bound", answers), 1, natsdial.ErrBound)
			if err := testwait.Receive(t, "the bounded handshake's socket close", server.ended); !errors.Is(err, io.EOF) {
				t.Errorf("the server read ended with %v, want EOF", err)
			}
		})
	}
}

func TestCell15ASupersededWebsocketClosesWithoutClosingTheSelectedConnection(t *testing.T) {
	t.Parallel()
	listener, err := testport.ListenLoopback()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	rejected := make(chan net.Conn, 1)
	ended := make(chan error, 1)
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		rejected <- conn
		reader := bufio.NewReader(conn)
		if _, err = http.ReadRequest(reader); err == nil {
			_, err = io.WriteString(conn, "HTTP/1.1 403 Forbidden\r\nContent-Length: 0\r\nConnection: keep-alive\r\n\r\n")
		}
		if err == nil {
			_, err = io.Copy(io.Discard, reader)
		}
		ended <- err
	}()
	host, ports, err := testport.LoopbackPorts(1)
	if err != nil {
		t.Fatal(err)
	}
	selected := fmt.Sprintf("ws://%s:%d", host, ports[0])
	testnats.StartConfig(t, fmt.Sprintf("websocket { listen: %q, no_tls: true }\n", net.JoinHostPort(host, fmt.Sprint(ports[0]))), nil, true)
	dialer := newRecordingDialer(2)
	answers := connect(t.Context(), []string{"ws://" + listener.Addr().String(), selected}, hourly,
		natsdial.Options{Clock: clocktest.New(start), Dialer: dialer, NATS: []nats.Option{nats.DontRandomize()}})
	first := testwait.Receive(t, "the rejected websocket's socket", rejected)
	t.Cleanup(func() { _ = first.Close() })
	conn := connected(t, "Connect after the first websocket rejected its handshake", answers)
	if got := conn.ConnectedUrl(); got != selected {
		t.Fatalf("Connect selected %q, want %q", got, selected)
	}
	firstDial := testwait.Receive(t, "the first websocket dial", dialer.calls)
	selectedDial := testwait.Receive(t, "the selected websocket dial", dialer.calls)
	t.Cleanup(func() { _ = firstDial.Close() })
	t.Cleanup(func() { _ = selectedDial.Close() })
	if open := testwait.Receive(t, "whether the superseded socket was open when the selected server's dial began", dialer.priorOpen); open {
		t.Fatal("the superseded websocket socket was still open when the selected server's dial began")
	}
	select {
	case <-selectedDial.closed:
		t.Fatal("Connect closed the selected websocket socket")
	default:
	}
	if err := testwait.Receive(t, "the superseded websocket's socket close", ended); err != nil {
		t.Fatalf("reading the rejected socket: %v", err)
	}
	if err := conn.FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatalf("the selected connection no longer answers: %v", err)
	}
}

// A server that closes the connection after its INFO, before its PONG, fails the dial at once: the
// fake clock never moves, so neither the dial's bound nor anything else on it ended the dial, and
// Connect still answers, with an error that names NATS, the one server and the read's EOF, which
// stays beneath it. A dial that waited for its bound after the close would never answer.
func TestAServerThatClosesAfterItsInfoFailsTheDialAtOnce(t *testing.T) {
	t.Parallel()
	server, _ := startEarlyCloser(t)
	fake := clocktest.New(start)
	err := failed(t, "Connect's answer to a server that closed after its INFO",
		connect(t.Context(), []string{server}, hourly, natsdial.Options{Clock: fake}))
	wantFailure(t, err, 1, io.EOF)
	if armed := fake.Armed(); len(armed) != 0 {
		t.Errorf("deadlines still armed once Connect answered: %v", armed)
	}
}

// An early close fails that server alone: the dial moves on to the next server and connects to it
// in the same dial, with the fake clock never moved. nats.DontRandomize keeps the closer first.
func TestAnEarlyCloseMovesTheDialOnToTheNextServer(t *testing.T) {
	t.Parallel()
	closer, closed := startEarlyCloser(t)
	_, live := testnats.StartConfig(t, "", nil, true)
	fake := clocktest.New(start)
	conn := connected(t, "Connect's answer past a server that closed after its INFO",
		connect(t.Context(), []string{closer, live}, hourly, natsdial.Options{Clock: fake, NATS: []nats.Option{nats.DontRandomize()}}))
	testwait.Receive(t, "the early closer's close of the dial's first connection", closed)
	if got := conn.ConnectedUrl(); got != live {
		t.Errorf("the connection reached %q, want the second server, %q", got, live)
	}
}

// firstStep is how long, on the fake, the first step of each dial of
// TestOneBoundCoversTheLookupEveryAddressAndEveryServer takes before it fails and the dial moves on.
const firstStep = 20 * time.Minute

// One bound covers a dial whole, from its start: every server's lookup, every address a host
// resolves to and every server's handshake together. In each row the dial's first step fails
// 20 minutes into the dial and the dial moves on to the next lookup, address or server, which never
// answers. The row moves the fake to a nanosecond before the bound, where that step is still in
// flight, and then to the bound, an hour from the dial's start: Connect answers ErrBound at once,
// and the step in flight ends with it. A bound armed again for each lookup, address or server
// would leave that step running for another 20 minutes, and Connect without an answer, or
// answering with the step still in flight; a bound on the wall clock would not be armed on the
// fake at all.
func TestOneBoundCoversTheLookupEveryAddressAndEveryServer(t *testing.T) {
	t.Parallel()

	// The first server's lookup fails after 20 minutes, and the second server's never answers.
	t.Run("the lookup of every server", func(t *testing.T) {
		t.Parallel()
		resolver := newHeldResolver()
		fake := clocktest.New(start)
		answers := connect(t.Context(), []string{"nats://a.natsdial.test:4222", "nats://b.natsdial.test:4222"}, hourly,
			natsdial.Options{Clock: fake, Resolver: resolver, Dialer: newHeldDialer(false), NATS: []nats.Option{nats.DontRandomize()}})
		first := testwait.Receive(t, "the lookup of the first server's host", resolver.calls)
		fake.AwaitArmedAt(t, "the dial's bound", start.Add(hourly.DialBound))
		fake.Advance(firstStep)
		first.answer <- &net.DNSError{Err: "server misbehaving", Name: first.host, IsTemporary: true}
		second := testwait.Receive(t, "the lookup of the second server's host", resolver.calls)
		if second.host == first.host {
			t.Fatalf("the dial looked %q up twice, want the second server's host next", second.host)
		}
		fake.Advance(hourly.DialBound - firstStep - time.Nanosecond)
		if err := second.ctx.Err(); err != nil {
			t.Fatalf("the second server's lookup ended a nanosecond before the bound: %v", err)
		}
		fake.Advance(time.Nanosecond)
		wantFailure(t, failed(t, "Connect's answer at the bound", answers), 2, natsdial.ErrBound)
		if second.ctx.Err() == nil {
			t.Error("the second server's lookup was not cancelled at the bound")
		}
	})

	// The host resolves to two addresses: the first one's dial is refused after 20 minutes, and
	// the second one's never answers.
	t.Run("every address of a host", func(t *testing.T) {
		t.Parallel()
		dialer := newHeldDialer(false)
		fake := clocktest.New(start)
		answers := connect(t.Context(), []string{"nats://nats.natsdial.test:4222"}, hourly,
			natsdial.Options{Clock: fake, Resolver: addresses{"192.0.2.1", "192.0.2.2"}, Dialer: dialer})
		first := testwait.Receive(t, "the dial of the host's first address", dialer.calls)
		fake.AwaitArmedAt(t, "the dial's bound", start.Add(hourly.DialBound))
		fake.Advance(firstStep)
		first.answer <- dialAnswer{err: refused}
		second := testwait.Receive(t, "the dial of the host's second address", dialer.calls)
		if second.address == first.address {
			t.Fatalf("the dial dialled %q twice, want the host's other address next", second.address)
		}
		fake.Advance(hourly.DialBound - firstStep - time.Nanosecond)
		if err := second.ctx.Err(); err != nil {
			t.Fatalf("the second address's dial ended a nanosecond before the bound: %v", err)
		}
		fake.Advance(time.Nanosecond)
		wantFailure(t, failed(t, "Connect's answer at the bound", answers), 1, natsdial.ErrBound)
		if second.ctx.Err() == nil {
			t.Error("the second address's dial was not cancelled at the bound")
		}
	})

	// The first server closes the connection before its INFO after 20 minutes, and the second
	// accepts it and never sends its INFO. At the bound Connect closes the socket nats.go reads the
	// second handshake on, so that server sees the client go then.
	t.Run("every server's handshake", func(t *testing.T) {
		t.Parallel()
		first, second := startSilentServer(t), startSilentServer(t)
		fake := clocktest.New(start)
		answers := connect(t.Context(), []string{first.url, second.url}, hourly,
			natsdial.Options{Clock: fake, NATS: []nats.Option{nats.DontRandomize()}})
		conn := testwait.Receive(t, "the first server's connection", first.accepted)
		fake.AwaitArmedAt(t, "the dial's bound", start.Add(hourly.DialBound))
		fake.Advance(firstStep)
		_ = conn.Close()
		testwait.Receive(t, "the second server's connection", second.accepted)
		fake.Advance(hourly.DialBound - firstStep - time.Nanosecond)
		select {
		case err := <-second.ended:
			t.Fatalf("the second server's connection ended a nanosecond before the bound: %v", err)
		default:
		}
		fake.Advance(time.Nanosecond)
		wantFailure(t, failed(t, "Connect's answer at the bound", answers), 2, natsdial.ErrBound)
		if err := testwait.Receive(t, "the end of the second server's connection", second.ended); !errors.Is(err, io.EOF) {
			t.Errorf("the second server's read ended with %v, want io.EOF, the client's close", err)
		}
	})
}

// A pass dials a server that refuses again and again, waiting RedialWait on the clock between two
// dials, while its budget leaves room for a dial: with a bound of 4 min, a wait of 3 min and a
// budget of 10 min it dials at 0, 3, 6 and 9 min, each dial's bound the lower of 4 min and the
// budget left, so the last one's ends with the budget at 10 min and not 4 min past its start, at 13.
// After the fourth refusal 1 min is left, too little for the wait, so the pass ends with no fifth
// dial and fails naming NATS and the refusal, which stays beneath its error. Each dial is held
// until the test has read its bound, then refused.
func TestAPassRedialsWithinItsBudget(t *testing.T) {
	t.Parallel()
	dialer := newHeldDialer(false)
	fake := clocktest.New(start)
	plan := natsdial.Plan{DialBound: 4 * time.Minute, PassBudget: 10 * time.Minute, RedialWait: 3 * time.Minute}
	answers := connect(t.Context(), []string{"nats://192.0.2.1:4222"}, plan, natsdial.Options{Clock: fake, Dialer: dialer})
	bounds := []time.Duration{4 * time.Minute, 7 * time.Minute, 10 * time.Minute, 10 * time.Minute}
	for i, bound := range bounds {
		call := testwait.Receive(t, fmt.Sprintf("dial %d", i+1), dialer.calls)
		armed := fake.AwaitArmedAt(t, fmt.Sprintf("dial %d's bound", i+1), start.Add(bound))
		if len(armed) != 1 {
			t.Fatalf("dial %d: armed %v, want its bound alone, at %v", i+1, armed, start.Add(bound))
		}
		call.answer <- dialAnswer{err: refused}
		if i == len(bounds)-1 {
			break
		}
		fake.AwaitArmedAt(t, fmt.Sprintf("the wait after dial %d", i+1), start.Add(time.Duration(i+1)*plan.RedialWait))
		fake.Advance(plan.RedialWait)
	}
	err := failed(t, "Connect's answer once its budget leaves no room for another dial", answers)
	wantFailure(t, err, 1, syscall.ECONNREFUSED)
	if got := dialer.count.Load(); got != int32(len(bounds)) {
		t.Errorf("the pass dialled %d times, want %d", got, len(bounds))
	}
}

// A refusal of the credential ends the pass after its one dial: the server's authorization
// violation is a failure dialling again cannot cure, so the pass neither waits nor dials again
// (its wait would hold Connect for good, since the clock never moves), and its error relays the
// server's refusal under NATS's name, with nats.ErrAuthorization beneath it. The wrong password
// reaches the server through the caller's nats.UserInfo, so the caller's options are applied.
func TestARefusedCredentialEndsThePassAfterOneDial(t *testing.T) {
	t.Parallel()
	_, server := testnats.StartConfig(t, "authorization {\n  user: natsdial\n  password: right\n}\n", nil, false)
	dialer := &countingDialer{}
	fake := clocktest.New(start)
	plan := natsdial.Plan{DialBound: time.Hour, PassBudget: time.Hour, RedialWait: time.Minute}
	err := failed(t, "Connect's answer to a refused credential",
		connect(t.Context(), []string{server}, plan, natsdial.Options{Clock: fake, Dialer: dialer, NATS: []nats.Option{nats.UserInfo("natsdial", "wrong")}}))
	wantFailure(t, err, 1, nats.ErrAuthorization)
	if got := dialer.count.Load(); got != 1 {
		t.Errorf("the pass dialled %d times, want 1", got)
	}
}

// A connection that a dial makes after it was abandoned is closed, never handed on: the dialer
// here ignores the end of its context and returns a connection only once Connect has answered
// ErrBound, and that connection is closed.
func TestAConnectionMadeAfterTheBoundIsClosed(t *testing.T) {
	t.Parallel()
	dialer := newHeldDialer(true)
	fake := clocktest.New(start)
	answers := connect(t.Context(), []string{"nats://192.0.2.1:4222"}, hourly, natsdial.Options{Clock: fake, Dialer: dialer})
	call := testwait.Receive(t, "the dial", dialer.calls)
	fake.AwaitArmedAt(t, "the dial's bound", start.Add(hourly.DialBound))
	fake.Advance(hourly.DialBound)
	wantFailure(t, failed(t, "Connect's answer at the bound", answers), 1, natsdial.ErrBound)
	client, server := net.Pipe()
	t.Cleanup(func() { _ = server.Close() })
	late := &closeRecorder{Conn: client, closed: make(chan struct{})}
	call.answer <- dialAnswer{conn: late}
	testwait.Receive(t, "the close of the connection the dial made after its bound", late.closed)
}

// The end of the caller's context ends the pass at once, during a dial or during the wait between
// two, with the fake clock never moved: the error names NATS and context.Canceled stays beneath it.
func TestTheCallersContextEndsThePassAtOnce(t *testing.T) {
	t.Parallel()

	// The dial in flight is cancelled with the pass.
	t.Run("during a dial", func(t *testing.T) {
		t.Parallel()
		dialer := newHeldDialer(false)
		ctx, cancel := context.WithCancel(t.Context())
		answers := connect(ctx, []string{"nats://192.0.2.1:4222"}, hourly, natsdial.Options{Clock: clocktest.New(start), Dialer: dialer})
		call := testwait.Receive(t, "the dial", dialer.calls)
		cancel()
		err := failed(t, "Connect's answer once its context ended", answers)
		wantFailure(t, err, 1, context.Canceled)
		if call.ctx.Err() == nil {
			t.Error("the dial in flight was not cancelled with the pass")
		}
	})

	// The wait after a refused dial ends with the context, and no dial follows it.
	t.Run("during the wait", func(t *testing.T) {
		t.Parallel()
		dialer := newHeldDialer(false)
		fake := clocktest.New(start)
		plan := natsdial.Plan{DialBound: time.Hour, PassBudget: time.Hour, RedialWait: time.Minute}
		ctx, cancel := context.WithCancel(t.Context())
		answers := connect(ctx, []string{"nats://192.0.2.1:4222"}, plan, natsdial.Options{Clock: fake, Dialer: dialer})
		testwait.Receive(t, "the dial", dialer.calls).answer <- dialAnswer{err: refused}
		fake.AwaitArmedAt(t, "the wait after the refused dial", start.Add(plan.RedialWait))
		cancel()
		err := failed(t, "Connect's answer once its context ended", answers)
		wantFailure(t, err, 1, context.Canceled)
		if got := dialer.count.Load(); got != 1 {
			t.Errorf("the pass dialled %d times, want 1", got)
		}
	})
}

// A dial that reaches a NATS server returns the connection connected, with the caller's option
// applied (its name) and its bound released, with the fake clock never moved; the connection does
// not reconnect by itself.
func TestConnectReturnsAConnectionWithTheCallersOptions(t *testing.T) {
	t.Parallel()
	_, server := testnats.StartConfig(t, "", nil, true)
	fake := clocktest.New(start)
	conn := connected(t, "Connect's answer from a live server",
		connect(t.Context(), []string{server}, hourly, natsdial.Options{Clock: fake, NATS: []nats.Option{nats.Name("natsdial-test")}}))
	if !conn.IsConnected() {
		t.Errorf("the connection's status is %v, want connected", conn.Status())
	}
	if conn.Opts.Name != "natsdial-test" {
		t.Errorf("the connection is named %q, want the caller's %q", conn.Opts.Name, "natsdial-test")
	}
	if conn.Opts.AllowReconnect {
		t.Error("the connection reconnects by itself; a caller that set no reconnect wants none")
	}
	if armed := fake.Armed(); len(armed) != 0 {
		t.Errorf("deadlines still armed once Connect answered: %v", armed)
	}
}

// A caller option that allows reconnects decides: the connection reconnects, and its dialer, this
// package's, still dials the server once the dial that made the connection has ended, as each
// reconnect asks it to.
func TestACallerOptionThatAllowsReconnectsKeepsTheDialerDialling(t *testing.T) {
	t.Parallel()
	_, server := testnats.StartConfig(t, "", nil, true)
	allowReconnect := func(o *nats.Options) error {
		o.AllowReconnect = true
		return nil
	}
	conn := connected(t, "Connect's answer from a live server",
		connect(t.Context(), []string{server}, hourly, natsdial.Options{Clock: clocktest.New(start), NATS: []nats.Option{allowReconnect}}))
	if !conn.Opts.AllowReconnect {
		t.Fatal("the connection does not reconnect, though the caller's option allowed it")
	}
	again, err := conn.Opts.CustomDialer.Dial("tcp", strings.TrimPrefix(server, "nats://"))
	if err != nil {
		t.Fatalf("a reconnect's dial through the connection's dialer: %v", err)
	}
	_ = again.Close()
	if err := conn.FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatalf("a reconnect dial closed the selected live connection: %v", err)
	}
}

func wantNoWallDeadline(t *testing.T, conn *nats.Conn) {
	t.Helper()
	if got := conn.Opts.Timeout; got != math.MaxInt64 {
		t.Errorf("nats.go arms each handshake deadline %v ahead on the wall clock, want the longest Duration", got)
	}
}

// A reconnect's handshake is bounded on the injected clock alone, as the initial dial's is:
// nats.go arms its deadlines past any bound, none of them reaches the reconnect's socket, and the
// clock's move to the bound ends the reconnect with ErrBound and closes the socket.
func TestReconnectHandshakeDeadlineFollowsTheInjectedClock(t *testing.T) {
	t.Parallel()
	for _, scheme := range []string{"nats", "ws"} {
		t.Run(scheme, func(t *testing.T) {
			t.Parallel()
			url := reconnectEndpoint(t, scheme)
			silent := startSilentServer(t)
			fake := clocktest.New(start)
			socket := &deadlines{}
			dialer := &redirectDialer{reading: make(chan struct{}), deadlines: socket}
			errs := make(chan error, 16)
			conn := connected(t, "the initial connection", connect(t.Context(), []string{url}, hourly,
				natsdial.Options{Clock: fake, Dialer: dialer, NATS: []nats.Option{
					func(o *nats.Options) error { o.AllowReconnect = true; return nil },
					nats.ReconnectWait(time.Hour), nats.ReconnectJitter(0, 0),
					nats.ReconnectErrHandler(func(_ *nats.Conn, err error) { errs <- err }),
				}}))
			wantNoWallDeadline(t, conn)
			target := strings.TrimPrefix(silent.url, "nats://")
			dialer.target.Store(&target)
			if err := conn.ForceReconnect(); err != nil {
				t.Fatal(err)
			}
			testwait.Receive(t, "the reconnect socket", silent.accepted)
			testwait.Receive(t, "the reconnect handshake's first read, once nats.go has set its deadlines", dialer.reading)
			if set := socket.list(); len(set) != 0 {
				t.Errorf("deadlines reached the reconnect's socket during its handshake: %v; want none, so that only the injected clock ends it", set)
			}
			fake.AwaitArmedAt(t, "the reconnect handshake bound", start.Add(hourly.DialBound))
			fake.Advance(hourly.DialBound)
			if err := testwait.Receive(t, "the reconnect's injected bound error", errs); !errors.Is(err, natsdial.ErrBound) {
				t.Fatalf("reconnect returned %v, want ErrBound", err)
			}
			if err := testwait.Receive(t, "the reconnect socket close", silent.ended); !errors.Is(err, io.EOF) {
				t.Fatalf("silent server read %v, want EOF", err)
			}
		})
	}
}

// A reconnect forced from the connected callback, while Connect's own dial is still ending, is
// bounded on the injected clock alone, as TestReconnectHandshakeDeadlineFollowsTheInjectedClock's.
func TestConnectedCallbackForceReconnectThroughConnectFollowsInjectedClock(t *testing.T) {
	t.Parallel()
	for _, scheme := range []string{"nats", "ws"} {
		t.Run(scheme, func(t *testing.T) {
			t.Parallel()
			url := reconnectEndpoint(t, scheme)
			silent := startSilentServer(t)
			fake := clocktest.New(start)
			socket := &deadlines{}
			dialer := &redirectDialer{reading: make(chan struct{}), deadlines: socket}
			target := strings.TrimPrefix(silent.url, "nats://")
			errs := make(chan error, 16)
			callbackDone := make(chan error, 1)
			conn := connected(t, "Connect with a ForceReconnect ConnectedCB", connect(t.Context(), []string{url}, hourly,
				natsdial.Options{Clock: fake, Dialer: dialer, NATS: []nats.Option{
					func(o *nats.Options) error { o.AllowReconnect = true; return nil },
					nats.ReconnectWait(time.Hour), nats.ReconnectJitter(0, 0),
					nats.ReconnectErrHandler(func(_ *nats.Conn, err error) { errs <- err }),
					nats.ConnectHandler(func(nc *nats.Conn) {
						dialer.target.Store(&target)
						callbackDone <- nc.ForceReconnect()
					}),
				}}))
			wantNoWallDeadline(t, conn)
			if err := testwait.Receive(t, "ForceReconnect inside ConnectedCB", callbackDone); err != nil {
				t.Fatalf("ForceReconnect failed: %v", err)
			}
			testwait.Receive(t, "the callback reconnect socket", silent.accepted)
			testwait.Receive(t, "the callback reconnect handshake's first read, once nats.go has set its deadlines", dialer.reading)
			if set := socket.list(); len(set) != 0 {
				t.Errorf("deadlines reached the callback reconnect's socket during its handshake: %v; want none, so that only the injected clock ends it", set)
			}
			fake.AwaitArmedAt(t, "the callback reconnect handshake bound", start.Add(hourly.DialBound))
			fake.Advance(hourly.DialBound)
			if err := testwait.Receive(t, "the callback reconnect's injected bound error", errs); !errors.Is(err, natsdial.ErrBound) {
				t.Fatalf("callback reconnect returned %v, want ErrBound", err)
			}
			if err := testwait.Receive(t, "the callback reconnect socket close", silent.ended); !errors.Is(err, io.EOF) {
				t.Fatalf("silent server read %v, want EOF", err)
			}
		})
	}
}

// The pass's error names NATS and how many servers it dialled, and no part of any URL: each URL
// here holds a credential in its userinfo, and its host and port are no less a part of it.
func TestTheErrorNamesNATSAndTheServersByTheirCountAlone(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		servers []string
	}{
		{"one server", []string{"nats://user:secret@127.0.0.1:1"}},
		{"two servers", []string{"nats://user:secret@127.0.0.1:1", "nats://user:secret@127.0.0.1:2"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dialer := newHeldDialer(false)
			answers := connect(t.Context(), tc.servers, hourly, natsdial.Options{Clock: clocktest.New(start), Dialer: dialer})
			for range tc.servers {
				call := testwait.Receive(t, "a server's dial", dialer.calls)
				if !strings.HasPrefix(call.address, "127.0.0.1:") {
					t.Errorf("dialled %q, want an address of the URLs'", call.address)
				}
				call.answer <- dialAnswer{err: refused}
			}
			err := failed(t, "Connect's answer once every server refused", answers)
			for _, part := range []string{"nats://", "user", "secret", "127.0.0.1", ":1", ":2"} {
				if strings.Contains(err.Error(), part) {
					t.Errorf("Connect's error %q holds %q, a part of a URL", err, part)
				}
			}
			wantFailure(t, err, len(tc.servers), syscall.ECONNREFUSED)
		})
	}
}

// Connect refuses, before it dials, a plan whose bounds it cannot keep and a server list it cannot
// dial, naming a URL by its position alone.
func TestConnectRefusesAPlanOrAListItCannotDial(t *testing.T) {
	t.Parallel()
	servers := []string{"nats://192.0.2.1:4222"}
	for _, tc := range []struct {
		name    string
		plan    natsdial.Plan
		servers []string
		want    string
	}{
		{"no dial bound", natsdial.Plan{PassBudget: time.Hour, RedialWait: time.Minute}, servers, "DialBound"},
		{"a budget shorter than a dial's bound", natsdial.Plan{DialBound: time.Hour, PassBudget: time.Minute, RedialWait: time.Minute}, servers, "PassBudget"},
		{"no wait between dials", natsdial.Plan{DialBound: time.Hour, PassBudget: time.Hour}, servers, "RedialWait"},
		{"no server", hourly, nil, "no NATS server URL"},
		{"blank servers", hourly, []string{"", " "}, "no NATS server URL"},
		{"a URL nats.go reads other than as written", hourly, []string{"nats://user:pa/ss@192.0.2.1:4222"}, "NATS server URL 1 of 1 cannot be read"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dialer := newHeldDialer(false)
			conn, err := natsdial.Connect(t.Context(), tc.servers, tc.plan, natsdial.Options{Clock: clocktest.New(start), Dialer: dialer})
			if err == nil {
				conn.Close()
				t.Fatal("Connect connected, want it to refuse")
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("Connect's refusal reads %q, want it to name %q", err, tc.want)
			}
			if strings.Contains(err.Error(), "pa/ss") || strings.Contains(err.Error(), "user") {
				t.Errorf("Connect's refusal %q holds a part of a URL", err)
			}
			if got := dialer.count.Load(); got != 0 {
				t.Errorf("Connect dialled %d times before it refused, want 0", got)
			}
		})
	}
}
