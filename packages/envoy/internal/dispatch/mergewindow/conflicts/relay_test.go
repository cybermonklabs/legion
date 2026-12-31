package conflicts_test

import (
	"context"
	"crypto/tls"
	"encoding/binary"
	"encoding/pem"
	"fmt"
	"io"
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
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const relayTestBound = 2 * time.Second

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

func startRelay(t *testing.T, origin string) *conflicts.Relay {
	t.Helper()
	relay, err := conflicts.StartRelayWithin(origin, relayTestBound)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = relay.Close() })
	return relay
}

func through(t *testing.T, server *httptest.Server, proxy string) *http.Client {
	t.Helper()
	transport := server.Client().Transport.(*http.Transport).Clone()
	if proxy != "" {
		parsed, err := url.Parse(proxy)
		if err != nil {
			t.Fatal(err)
		}
		transport.Proxy = http.ProxyURL(parsed)
	}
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
		silent, unanswered int
		answered           bool
	}{
		"none silent":  {0, 0, true},
		"one silent":   {1, 1, true},
		"three silent": {3, 3, false},
		"every silent": {100, 3, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			server, listener := serveSilentFirst(t, c.silent, answers)
			response, err := through(t, server, startRelay(t, server.URL).URL).Get(server.URL)
			if err == nil {
				defer response.Body.Close()
			}
			if answered := err == nil && response.StatusCode == http.StatusNoContent; answered != c.answered {
				t.Fatalf("answered %t (%v), want %t", answered, err, c.answered)
			}
			if got := listener.unanswered(); got != c.unanswered {
				t.Fatalf("the origin left %d connections unanswered, want %d", got, c.unanswered)
			}
		})
	}
	t.Run("without the relay", func(t *testing.T) {
		t.Parallel()
		server, _ := serveSilentFirst(t, 1, answers)
		client := through(t, server, "")
		client.Timeout = 2 * relayTestBound
		if response, err := client.Get(server.URL); err == nil {
			_ = response.Body.Close()
			t.Fatal("the client was answered on a connection the origin left silent")
		}
	})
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
	conn, err := net.Dial("tcp", strings.TrimPrefix(startRelay(t, server.URL).URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	origin := strings.TrimPrefix(server.URL, "https://")
	if _, err := fmt.Fprintf(conn, "CONNECT %s HTTP/1.1\r\nHost: %s\r\n\r\n", origin, origin); err != nil {
		t.Fatal(err)
	}
	const opened = "HTTP/1.1 200 Connection established\r\n\r\n"
	answer := make([]byte, len(opened))
	if _, err := io.ReadFull(conn, answer); err != nil || string(answer) != opened {
		t.Fatalf("the relay answered %q (%v), want %q", answer, err, opened)
	}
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
	response, err := through(t, server, startRelay(t, server.URL).URL).Get(other.URL)
	if err == nil {
		_ = response.Body.Close()
	}
	if err == nil || !strings.Contains(err.Error(), "Forbidden") {
		t.Fatalf("a connection to another host than the origin: %v, want the relay's refusal", err)
	}
	for _, origin := range []string{"http://127.0.0.1:80", "file:///srv", "https://"} {
		if relay, err := conflicts.StartRelay(origin); err == nil {
			_ = relay.Close()
			t.Errorf("a relay to %s started, want a refusal", origin)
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
	out, err := conflicts.GitCommand{Dir: t.TempDir(), Env: []string{"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null",
		"HOME=" + t.TempDir(), "GIT_TERMINAL_PROMPT=0", "GIT_SSL_CAINFO=" + authority, "HTTPS_PROXY=" + startRelay(t, server.URL).URL}}.
		Run(ctx, "ls-remote", server.URL+"/o/r.git", "refs/fixture/"+head)
	if err != nil || !strings.HasPrefix(string(out), head) {
		t.Fatalf("git ls-remote answered %q (%v), want the origin's ref at %s", out, err, head)
	}
	if got := listener.unanswered(); got != 1 {
		t.Fatalf("the origin left %d connections unanswered, want 1", got)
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

// TestTheWorkersGitGoesThroughTheRelay: the worker's fetches reach its https origin through the
// proxy ReachOriginThrough names, but a request that names a proxy of its own goes through that one.
func TestTheWorkersGitGoesThroughTheRelay(t *testing.T) {
	t.Parallel()
	const origin, base, head = "origin.invalid:443", "1111111111111111111111111111111111111111", "2222222222222222222222222222222222222222"
	var relay, own connectRecorder
	relayServer, ownServer := httptest.NewServer(&relay), httptest.NewServer(&own)
	t.Cleanup(relayServer.Close)
	t.Cleanup(ownServer.Close)
	h := conflicts.NewHandler(t.TempDir(), "https://origin.invalid", 1)
	if err := conflicts.ReachOriginThrough(h, relayServer.URL); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(h)
	t.Cleanup(server.Close)
	client := conflicts.NewClient(server.URL, server.Client())
	res, err := client.Conflicts(t.Context(), conflicts.Request{Repo: "o/r", Base: base, Questions: []conflicts.Question{{Head: head, Protected: base}}})
	if err != nil || res.Answers[0].Verdict != conflicts.VerdictError {
		t.Fatalf("a question behind a proxy that refuses: %+v (%v), want an error answer", res.Answers, err)
	}
	if want := "CONNECT " + origin; !strings.HasPrefix(relay.seen(), want) {
		t.Fatalf("the relay saw %q, want %q", relay.seen(), want)
	}
	before := relay.seen()
	authority := httptest.NewTLSServer(http.NotFoundHandler())
	t.Cleanup(authority.Close)
	proxy := &conflicts.Proxy{URL: strings.Replace(ownServer.URL, "http://", "http://user:password@", 1),
		CA: string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: authority.Certificate().Raw}))}
	if _, err := client.ForwardMerges(t.Context(), conflicts.ForwardMergeRequest{Repo: "o/r", Base: base, Pairs: []conflicts.ForwardMergePair{{From: base, To: head}}, Proxy: proxy}); err != nil {
		t.Fatal(err)
	}
	if want := "CONNECT " + origin; !strings.HasPrefix(own.seen(), want) || relay.seen() != before {
		t.Fatalf("a request with its own proxy: that proxy saw %q and the relay went from %q to %q, want its own proxy alone", own.seen(), before, relay.seen())
	}
}
