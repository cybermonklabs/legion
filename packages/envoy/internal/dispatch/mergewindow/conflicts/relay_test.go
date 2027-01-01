package conflicts_test

import (
	"context"
	"crypto/tls"
	"encoding/binary"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const relayTestBound = 2 * time.Second

const relayTestLong = time.Minute

const (
	relayUnreached  = "merge window: the relay could not open a connection to the origin"
	relayUnanswered = "merge window: the origin left a new connection without an answer"
	relayClosed     = "merge window: the origin closed a new connection without an answer"
)

type silentListener struct {
	net.Listener

	mu     sync.Mutex
	silent int
	held   []net.Conn
}

func (l *silentListener) Accept() (net.Conn, error) {
	for {
		conn, err := l.Listener.Accept()
		if err != nil || !l.hold(conn) {
			return conn, err
		}
	}
}

func (l *silentListener) hold(conn net.Conn) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.held) == l.silent {
		return false
	}
	l.held = append(l.held, conn)
	return true
}

func (l *silentListener) unanswered() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.held)
}

func serveSilentFirst(t *testing.T, silent int, handler http.Handler) (*httptest.Server, *silentListener) {
	t.Helper()
	server := httptest.NewUnstartedServer(handler)
	listener := &silentListener{Listener: server.Listener, silent: silent}
	server.Listener = listener
	server.StartTLS()
	t.Cleanup(func() {
		server.Close()
		for _, conn := range listener.held {
			_ = conn.Close()
		}
	})
	return server, listener
}

func serveRaw(t *testing.T, serve func(conn net.Conn)) (string, *atomic.Int32) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	var accepted atomic.Int32
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			accepted.Add(1)
			go func() {
				defer conn.Close()
				serve(conn)
			}()
		}
	}()
	return listener.Addr().String(), &accepted
}

func readAll(conn net.Conn) { _, _ = io.Copy(io.Discard, conn) }

func relayTestSettings(log *logtest.Recorder) conflicts.RelaySettings {
	return conflicts.RelaySettings{Hello: relayTestLong, Connect: relayTestBound, Answer: relayTestBound, Log: slog.New(log)}
}

func startRelay(t *testing.T, origin string, settings conflicts.RelaySettings) conflicts.TestRelay {
	t.Helper()
	relay, err := conflicts.StartRelayWithin(origin, settings)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = relay.Close() })
	return relay
}

func messages(log *logtest.Recorder) []string {
	var said []string
	for _, record := range log.Records() {
		said = append(said, record.Message)
	}
	return said
}

func connectThrough(t *testing.T, relay, origin string) *net.TCPConn {
	t.Helper()
	conn, err := net.Dial("tcp", strings.TrimPrefix(relay, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	if _, err := fmt.Fprintf(conn, "CONNECT %s HTTP/1.1\r\nHost: %s\r\n\r\n", origin, origin); err != nil {
		t.Fatal(err)
	}
	const opened = "HTTP/1.1 200 Connection established\r\n\r\n"
	answer := make([]byte, len(opened))
	if _, err := io.ReadFull(conn, answer); err != nil || string(answer) != opened {
		t.Fatalf("the relay answered %q (%v), want %q", answer, err, opened)
	}
	return conn.(*net.TCPConn)
}

func tlsHello() []byte {
	const body = "a hello"
	return append([]byte{22, 3, 1, 0, byte(4 + len(body)), 1, 0, 0, byte(len(body))}, body...)
}

func readUntil(t *testing.T, conn net.Conn, within time.Duration) {
	t.Helper()
	end := time.Now().Add(within)
	if giveUp, bounded := testwait.GiveUpAt(t); bounded && giveUp.Before(end) {
		end = giveUp
	}
	if err := conn.SetReadDeadline(end); err != nil {
		t.Fatal(err)
	}
}

func endOf(t *testing.T, conn net.Conn, within time.Duration) error {
	t.Helper()
	readUntil(t, conn, within)
	_, err := io.Copy(io.Discard, conn)
	return err
}

func through(t *testing.T, server *httptest.Server, proxy string) *http.Client {
	t.Helper()
	transport := server.Client().Transport.(*http.Transport).Clone()
	parsed, err := url.Parse(proxy)
	if err != nil {
		t.Fatal(err)
	}
	transport.Proxy = http.ProxyURL(parsed)
	t.Cleanup(transport.CloseIdleConnections)
	return &http.Client{Transport: transport, Timeout: 30 * time.Second}
}

// TestTheRelayOpensANewConnectionWhereTheOriginAnswersNothing: a client behind the relay gets its
// answer where the origin leaves its first connection silent, and an error after three. Each case
// that wants an answer has an attempt to spare, for a machine that serves one of them late.
func TestTheRelayOpensANewConnectionWhereTheOriginAnswersNothing(t *testing.T) {
	t.Parallel()
	answers := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	for name, c := range map[string]struct {
		silent   int
		answered bool
	}{
		"none silent":  {0, true},
		"one silent":   {1, true},
		"three silent": {3, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			server, listener := serveSilentFirst(t, c.silent, answers)
			response, err := through(t, server, startRelay(t, server.URL, relayTestSettings(new(logtest.Recorder))).URL).Get(server.URL)
			if err == nil {
				defer response.Body.Close()
			}
			if answered := err == nil && response.StatusCode == http.StatusNoContent; answered != c.answered {
				t.Fatalf("answered %t (%v), want %t", answered, err, c.answered)
			}
			if got := listener.unanswered(); got != c.silent {
				t.Fatalf("the origin left %d connections unanswered, want %d", got, c.silent)
			}
		})
	}
}

// TestTheRelaySaysWhyItGaveEachConnectionUp: each connection that the relay gives up logs the line
// of what happened to it. A count of the silent origin's line counts each connection that the origin
// left without an answer within its bound, whether the origin took it or not, and no failed lookup,
// no refused connection and no connection the origin closed. A connection that takes longer than its
// bound counts whichever of its two timeout errors the dialer returns: the context's, or that of its
// own deadline, which can wake the dialer first.
func TestTheRelaySaysWhyItGaveEachConnectionUp(t *testing.T) {
	t.Parallel()
	unresolved := func(context.Context, string, string) (net.Conn, error) {
		return nil, &net.OpError{Op: "dial", Net: "tcp", Err: &net.DNSError{Err: "no such host", Name: "origin.invalid", IsNotFound: true}}
	}
	slowLookup := func(ctx context.Context, _, _ string) (net.Conn, error) {
		<-ctx.Done()
		return nil, &net.OpError{Op: "dial", Net: "tcp", Err: &net.DNSError{Err: "i/o timeout", Name: "origin.invalid", IsTimeout: true, UnwrapErr: ctx.Err()}}
	}
	closed, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	refusing := closed.Addr().String()
	if err := closed.Close(); err != nil {
		t.Fatal(err)
	}
	refused := func(ctx context.Context, network, _ string) (net.Conn, error) {
		return new(net.Dialer).DialContext(ctx, network, refusing)
	}
	unconnected := func(ctx context.Context, network, address string) (net.Conn, error) {
		<-ctx.Done()
		return new(net.Dialer).DialContext(ctx, network, address)
	}
	ownDeadline := func(context.Context, string, string) (net.Conn, error) {
		return nil, &net.OpError{Op: "dial", Net: "tcp", Err: os.ErrDeadlineExceeded}
	}
	for name, c := range map[string]struct {
		dial   func(ctx context.Context, network, address string) (net.Conn, error)
		serve  func(conn net.Conn)
		answer time.Duration
		want   string
	}{
		"the name lookup fails":                       {dial: unresolved, serve: readAll, answer: relayTestLong, want: relayUnreached},
		"the name lookup takes longer than its bound": {dial: slowLookup, serve: readAll, answer: relayTestLong, want: relayUnreached},
		"the origin refuses the connection":           {dial: refused, serve: readAll, answer: relayTestLong, want: relayUnreached},
		"the connection takes longer than its bound":  {dial: unconnected, serve: readAll, answer: relayTestLong, want: relayUnanswered},
		"the dialer's own deadline comes first":       {dial: ownDeadline, serve: readAll, answer: relayTestLong, want: relayUnanswered},
		"the origin sends nothing":                    {serve: readAll, answer: relayTestBound, want: relayUnanswered},
		"the origin closes the connection":            {serve: func(net.Conn) {}, answer: relayTestLong, want: relayClosed},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			address, _ := serveRaw(t, c.serve)
			var log logtest.Recorder
			settings := relayTestSettings(&log)
			settings.Dial, settings.Answer = c.dial, c.answer
			conn := connectThrough(t, startRelay(t, "https://"+address, settings).URL, address)
			if _, err := conn.Write(tlsHello()); err != nil {
				t.Fatal(err)
			}
			if err := endOf(t, conn, time.Hour); errors.Is(err, os.ErrDeadlineExceeded) {
				t.Fatalf("the relay held its client until the test gave up; it logged %q", messages(&log))
			}
			if got, want := messages(&log), slices.Repeat([]string{c.want}, 3); !slices.Equal(got, want) {
				t.Fatalf("the relay logged %q, want %q", got, want)
			}
		})
	}
}

// TestTheFirstAnswerHasABoundOfItsOwn: the name lookup and the connection have their bound, and the
// origin's first answer its own from the sent hello, so the relay keeps a slow connection to an
// origin that answers slowly where each part stays within its bound.
func TestTheFirstAnswerHasABoundOfItsOwn(t *testing.T) {
	t.Parallel()
	const bound = 2 * relayTestBound
	const slow = bound * 3 / 5
	address, _ := serveRaw(t, func(conn net.Conn) {
		if _, err := conn.Read(make([]byte, 64)); err != nil {
			return
		}
		testwait.Span(t, slow, "the span is the load, an origin that answers slowly")
		if _, err := io.WriteString(conn, "answer"); err == nil {
			readAll(conn)
		}
	})
	var log logtest.Recorder
	settings := relayTestSettings(&log)
	settings.Connect, settings.Answer = bound, bound
	settings.Dial = func(ctx context.Context, network, address string) (net.Conn, error) {
		if _, ended := testwait.Within(ctx.Done(), slow); ended {
			return nil, ctx.Err()
		}
		return new(net.Dialer).DialContext(ctx, network, address)
	}
	conn := connectThrough(t, startRelay(t, "https://"+address, settings).URL, address)
	if _, err := conn.Write(tlsHello()); err != nil {
		t.Fatal(err)
	}
	readUntil(t, conn, time.Hour)
	answer := make([]byte, len("answer"))
	if _, err := io.ReadFull(conn, answer); err != nil || string(answer) != "answer" {
		t.Fatalf("the client read %q (%v) where the connection and the answer each took %s of their %s, want the answer; the relay logged %q",
			answer, err, slow, bound, messages(&log))
	}
}

// TestTheRelayOpensNoConnectionOnceItsClientHasGone: a client that goes while the relay waits for
// the origin's first answer ends that wait, and the relay opens no further connection and logs none.
func TestTheRelayOpensNoConnectionOnceItsClientHasGone(t *testing.T) {
	t.Parallel()
	address, accepted := serveRaw(t, readAll)
	var log logtest.Recorder
	settings := relayTestSettings(&log)
	settings.Answer = relayTestLong
	conn := connectThrough(t, startRelay(t, "https://"+address, settings).URL, address)
	if _, err := conn.Write(tlsHello()); err != nil {
		t.Fatal(err)
	}
	testwait.Until(t, "the relay's first connection to the origin", func() (int32, bool) {
		n := accepted.Load()
		return n, n > 0
	})
	if err := conn.CloseWrite(); err != nil {
		t.Fatal(err)
	}
	if err := endOf(t, conn, time.Hour); errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatal("the relay held a client that had gone until the test gave up")
	}
	if got := accepted.Load(); got != 1 {
		t.Fatalf("the relay opened %d connections to the origin, want 1: it went on once its client had gone", got)
	}
	if got := messages(&log); len(got) > 0 {
		t.Fatalf("the relay logged %q for a client that had gone, want nothing", got)
	}
}

// TestTheRelayEndsAClientThatSendsNoHello: a client that opens a tunnel and sends nothing is ended
// once the hello's bound has passed, and the relay opens no connection for it.
func TestTheRelayEndsAClientThatSendsNoHello(t *testing.T) {
	t.Parallel()
	address, accepted := serveRaw(t, readAll)
	var log logtest.Recorder
	settings := relayTestSettings(&log)
	settings.Hello = relayTestBound
	conn := connectThrough(t, startRelay(t, "https://"+address, settings).URL, address)
	if err := endOf(t, conn, 5*relayTestBound); errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("the relay held a client that sent no TLS hello for %s, past its bound of %s", 5*relayTestBound, relayTestBound)
	}
	if got := accepted.Load(); got != 0 {
		t.Fatalf("the relay opened %d connections to the origin for a client that sent no hello, want none", got)
	}
	if got, want := messages(&log), []string{"merge window: the relay read no TLS hello from its client"}; !slices.Equal(got, want) {
		t.Fatalf("the relay logged %q, want %q", got, want)
	}
}

// TestClosingTheRelayEndsItsTunnels: Close ends a tunnel through which the client and the origin
// already talk, and not only the relay's listener.
func TestClosingTheRelayEndsItsTunnels(t *testing.T) {
	t.Parallel()
	server, _ := serveSilentFirst(t, 0, http.NotFoundHandler())
	relay := startRelay(t, server.URL, relayTestSettings(new(logtest.Recorder)))
	conn := connectThrough(t, relay.URL, strings.TrimPrefix(server.URL, "https://"))
	config := server.Client().Transport.(*http.Transport).TLSClientConfig.Clone()
	config.ServerName = "example.com"
	tunnel := tls.Client(conn, config)
	if err := tunnel.HandshakeContext(testwait.Context(t)); err != nil {
		t.Fatalf("a handshake through the relay: %v", err)
	}
	if err := relay.Close(); err != nil {
		t.Fatal(err)
	}
	readUntil(t, conn, 5*relayTestBound)
	if _, err := tunnel.Read(make([]byte, 1)); errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("the tunnel was still open %s after Close", 5*relayTestBound)
	}
}

type unreadOrigin struct {
	net.Conn
	writes  atomic.Int32
	writing chan struct{}
	closed  chan struct{}
	once    sync.Once
}

func (o *unreadOrigin) dial(ctx context.Context, network, address string) (net.Conn, error) {
	conn, err := new(net.Dialer).DialContext(ctx, network, address)
	if err != nil {
		return nil, err
	}
	o.Conn = conn
	return o, nil
}

func (o *unreadOrigin) Write(b []byte) (int, error) {
	if o.writes.Add(1) == 1 {
		return o.Conn.Write(b)
	}
	select {
	case o.writing <- struct{}{}:
	default:
	}
	<-o.closed
	return 0, net.ErrClosed
}

func (o *unreadOrigin) Close() error {
	o.once.Do(func() { close(o.closed) })
	return o.Conn.Close()
}

// TestClosingTheRelayEndsItsConnectionToTheOrigin: Close ends the relay's connection to the origin
// too, where the relay's copy waits on an origin that reads nothing more, which no end of the client's
// side would wake.
func TestClosingTheRelayEndsItsConnectionToTheOrigin(t *testing.T) {
	t.Parallel()
	address, _ := serveRaw(t, func(conn net.Conn) {
		if _, err := conn.Read(make([]byte, 64)); err != nil {
			return
		}
		if _, err := io.WriteString(conn, "answer"); err == nil {
			readAll(conn)
		}
	})
	origin := &unreadOrigin{writing: make(chan struct{}, 1), closed: make(chan struct{})}
	settings := relayTestSettings(new(logtest.Recorder))
	settings.Dial = origin.dial
	relay := startRelay(t, "https://"+address, settings)
	conn := connectThrough(t, relay.URL, address)
	if _, err := conn.Write(tlsHello()); err != nil {
		t.Fatal(err)
	}
	readUntil(t, conn, time.Hour)
	if _, err := io.ReadFull(conn, make([]byte, len("answer"))); err != nil {
		t.Fatalf("the origin's answer through the relay: %v", err)
	}
	if _, err := io.WriteString(conn, "more"); err != nil {
		t.Fatal(err)
	}
	testwait.Receive(t, "the relay's write to an origin that reads nothing more", origin.writing)
	if err := relay.Close(); err != nil {
		t.Fatal(err)
	}
	if _, closed := testwait.Within(origin.closed, 5*relayTestBound); !closed {
		t.Fatalf("the relay's connection to the origin was still open %s after Close", 5*relayTestBound)
	}
}

// TestTheRelayReportsTheEndOfItsServer: a relay whose server ends other than by Close sends why on
// Stopped, since every fetch through it would fail.
func TestTheRelayReportsTheEndOfItsServer(t *testing.T) {
	t.Parallel()
	relay := startRelay(t, "https://origin.invalid", relayTestSettings(new(logtest.Recorder)))
	if err := relay.Break(); err != nil {
		t.Fatal(err)
	}
	err, stopped := testwait.Within(relay.Stopped, 5*relayTestBound)
	if !stopped || err == nil || !strings.Contains(err.Error(), "the relay to the origin origin.invalid:443 stopped") {
		t.Fatalf("Stopped received %v (%t) after the relay's listener closed, want the relay's end", err, stopped)
	}
}

type splitHello struct {
	net.Conn
	split bool
}

func (c *splitHello) Write(record []byte) (int, error) {
	if c.split {
		return c.Conn.Write(record)
	}
	c.split = true
	const header, first = 5, 40
	part := func(body []byte) []byte {
		return append(binary.BigEndian.AppendUint16(slices.Clone(record[:3]), uint16(len(body))), body...)
	}
	if _, err := c.Conn.Write(append(part(record[header:header+first]), part(record[header+first:])...)); err != nil {
		return 0, err
	}
	return len(record), nil
}

// TestTheRelaySendsAHelloOfTwoRecordsWhole: the origin answers only once it has the whole hello, so a
// relay that sent the first record alone would wait for that answer on each of its connections.
func TestTheRelaySendsAHelloOfTwoRecordsWhole(t *testing.T) {
	t.Parallel()
	server, listener := serveSilentFirst(t, 1, http.NotFoundHandler())
	conn := connectThrough(t, startRelay(t, server.URL, relayTestSettings(new(logtest.Recorder))).URL, strings.TrimPrefix(server.URL, "https://"))
	config := server.Client().Transport.(*http.Transport).TLSClientConfig.Clone()
	config.ServerName = "example.com"
	if err := tls.Client(&splitHello{Conn: conn}, config).HandshakeContext(testwait.Context(t)); err != nil {
		t.Fatalf("a handshake whose hello is two records: %v", err)
	}
	if got := listener.unanswered(); got != 1 {
		t.Fatalf("the origin left %d connections unanswered, want 1", got)
	}
}

func TestTheRelayConnectsToItsOriginAlone(t *testing.T) {
	t.Parallel()
	server, _ := serveSilentFirst(t, 0, http.NotFoundHandler())
	other, _ := serveSilentFirst(t, 0, http.NotFoundHandler())
	response, err := through(t, server, startRelay(t, server.URL, relayTestSettings(new(logtest.Recorder))).URL).Get(other.URL)
	if err == nil {
		_ = response.Body.Close()
	}
	if err == nil || !strings.Contains(err.Error(), "Forbidden") {
		t.Fatalf("a connection to another host than the origin: %v, want the relay's refusal", err)
	}
}

// TestARelayStartsForAnHTTPSOriginAlone: ReachOriginThroughRelay starts nothing for an origin that
// is not https, and refuses an origin that does not parse, an https origin with no host, and one with
// an address in a form that curl rewrites, whose CONNECT the relay would refuse.
func TestARelayStartsForAnHTTPSOriginAlone(t *testing.T) {
	t.Parallel()
	settings := relayTestSettings(new(logtest.Recorder))
	for _, origin := range []string{"http://127.0.0.1:80", "file:///srv"} {
		stop, stopped, err := conflicts.ReachOriginThroughRelayWithin(conflicts.NewHandler(t.TempDir(), origin, 1), settings)
		if err != nil || stopped != nil {
			t.Errorf("origin %s: a relay started (%v), want none", origin, err)
		}
		if stop != nil {
			_ = stop()
		}
	}
	for _, origin := range []string{"https://github.com:bad", "https://github.com\n", "https://", "https://[2001:0db8::1]"} {
		if stop, _, err := conflicts.ReachOriginThroughRelayWithin(conflicts.NewHandler(t.TempDir(), origin, 1), settings); err == nil {
			_ = stop()
			t.Errorf("a relay to %q started, want a refusal", origin)
		}
	}
}

// TestGitGetsItsAnswerPastASilentConnection: git's own https connection goes through the relay to
// an origin that leaves the first one silent, and git reads the origin's refs.
func TestGitGetsItsAnswerPastASilentConnection(t *testing.T) {
	t.Parallel()
	o := mergewindowtest.NewOrigin(t)
	head := o.Commit(t, o.Clone(t), o.SHA("main"), "add a", map[string]string{"a.txt": "a\n"})
	backend, err := url.Parse(o.ServeStalling(t).URL)
	if err != nil {
		t.Fatal(err)
	}
	server, listener := serveSilentFirst(t, 1, httputil.NewSingleHostReverseProxy(backend))
	authority := filepath.Join(t.TempDir(), "authority.pem")
	if err := os.WriteFile(authority, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	relay := startRelay(t, server.URL, relayTestSettings(new(logtest.Recorder)))
	out, err := conflicts.GitCommand{Dir: t.TempDir(), Env: []string{"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null",
		"HOME=" + t.TempDir(), "GIT_TERMINAL_PROMPT=0", "GIT_SSL_CAINFO=" + authority, "HTTPS_PROXY=" + relay.URL}}.
		Run(ctx, "ls-remote", server.URL+"/o/r.git", "refs/fixture/"+head)
	if err != nil || !strings.HasPrefix(string(out), head) {
		t.Fatalf("git ls-remote answered %q (%v), want the origin's ref at %s", out, err, head)
	}
	if got := listener.unanswered(); got != 1 {
		t.Fatalf("the origin left %d connections unanswered, want 1", got)
	}
}

func processesNaming(word string) ([]string, error) {
	entries, err := os.ReadDir("/proc")
	var named []string
	for _, entry := range entries {
		if line, err := os.ReadFile(filepath.Join("/proc", entry.Name(), "cmdline")); err == nil && strings.Contains(string(line), word) {
			named = append(named, strings.TrimSpace(strings.ReplaceAll(string(line), "\x00", " ")))
		}
	}
	return named, err
}

// TestACanceledGitLeavesNoProcessToHoldItsConnection: GitCommand.Run ends git's whole process group
// with its context, so the https helper of a canceled git, which holds the connection through the
// relay, ends with it: no process of that git is left, and the relay opens no further connection to
// an origin that leaves the first one without an answer.
func TestACanceledGitLeavesNoProcessToHoldItsConnection(t *testing.T) {
	t.Parallel()
	if _, err := os.Stat("/proc/self/cmdline"); err != nil {
		t.Skipf("this test requires Linux process information in /proc: %v", err)
	}
	ended := make(chan struct{}, 3)
	address, accepted := serveRaw(t, func(conn net.Conn) {
		readAll(conn)
		ended <- struct{}{}
	})
	var log logtest.Recorder
	settings := relayTestSettings(&log)
	settings.Answer = relayTestLong
	relay := startRelay(t, "https://"+address, settings)
	repo := fmt.Sprintf("https://%s/o/r-%d.git", address, time.Now().UnixNano())
	git := conflicts.GitCommand{Dir: t.TempDir(), Env: []string{"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null",
		"HOME=" + t.TempDir(), "GIT_TERMINAL_PROMPT=0", "HTTPS_PROXY=" + relay.URL}}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	ran := make(chan error, 1)
	go func() {
		_, err := git.Run(ctx, "ls-remote", repo)
		ran <- err
	}()
	testwait.Until(t, "git's https helper, which holds its connection through the relay", func() ([]string, bool) {
		running, _ := processesNaming(repo)
		return running, accepted.Load() > 0 && slices.ContainsFunc(running, func(p string) bool { return strings.Contains(p, "remote-https") })
	})
	cancel()
	if err := testwait.Receive(t, "the canceled git command's end", ran); !errors.Is(err, context.Canceled) {
		t.Fatalf("the canceled git command answered %v, want its context's end", err)
	}
	left, err := processesNaming(repo)
	if err != nil {
		t.Fatal(err)
	}
	if len(left) > 0 {
		t.Fatalf("a process of the canceled git is left: %q", left)
	}
	testwait.Receive(t, "the end of the relay's connection to the origin", ended)
	if got := accepted.Load(); got != 1 {
		t.Fatalf("the relay opened %d connections to the origin, want 1: it went on once git had gone", got)
	}
	if got := messages(&log); len(got) > 0 {
		t.Fatalf("the relay logged %q for a git that had gone, want nothing", got)
	}
}

type connectRecorder struct {
	mu    sync.Mutex
	hosts []string
}

func (c *connectRecorder) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.hosts = append(c.hosts, r.Method+" "+r.Host)
	w.WriteHeader(http.StatusBadGateway)
}

func (c *connectRecorder) seen() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return strings.Join(c.hosts, ", ")
}

// TestTheWorkersGitGoesThroughTheRelay: ReachOriginThroughRelay makes the worker's fetches reach its
// https origin through the relay, whose lines show it gave up the connections that the origin closed,
// but a request that names a proxy of its own goes through that one.
func TestTheWorkersGitGoesThroughTheRelay(t *testing.T) {
	t.Parallel()
	const base, head = "1111111111111111111111111111111111111111", "2222222222222222222222222222222222222222"
	origin, accepted := serveRaw(t, func(net.Conn) {})
	var log logtest.Recorder
	h := conflicts.NewHandler(t.TempDir(), "https://"+origin, 1)
	stop, stopped, err := conflicts.ReachOriginThroughRelayWithin(h, relayTestSettings(&log))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = stop() })
	if stopped == nil {
		t.Fatal("a relay to an https origin started with no channel for its end, want one that reports it")
	}
	server := httptest.NewServer(h)
	t.Cleanup(server.Close)
	client := conflicts.NewClient(server.URL, server.Client())
	res, err := client.Conflicts(t.Context(), conflicts.Request{Repo: "o/r", Base: base, Questions: []conflicts.Question{{Head: head, Protected: base}}})
	if err != nil || res.Answers[0].Verdict != conflicts.VerdictError {
		t.Fatalf("a question to an origin that closes each connection: %+v (%v), want an error answer", res.Answers, err)
	}
	logged := len(log.Records())
	if logged == 0 {
		t.Fatalf("the relay logged nothing, want the connections it gave up; the origin took %d connections", accepted.Load())
	}
	var own connectRecorder
	ownServer := httptest.NewServer(&own)
	t.Cleanup(ownServer.Close)
	authority := httptest.NewTLSServer(http.NotFoundHandler())
	t.Cleanup(authority.Close)
	proxy := &conflicts.Proxy{URL: strings.Replace(ownServer.URL, "http://", "http://user:password@", 1),
		CA: string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: authority.Certificate().Raw}))}
	if _, err := client.ForwardMerges(t.Context(), conflicts.ForwardMergeRequest{Repo: "o/r", Base: base, Pairs: []conflicts.ForwardMergePair{{From: base, To: head}}, Proxy: proxy}); err != nil {
		t.Fatal(err)
	}
	if want := "CONNECT " + origin; !strings.HasPrefix(own.seen(), want) || len(log.Records()) != logged {
		t.Fatalf("a request with its own proxy: that proxy saw %q and the relay logged %q, want its own proxy alone", own.seen(), messages(&log)[logged:])
	}
}
