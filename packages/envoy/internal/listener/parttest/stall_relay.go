package parttest

import (
	"bufio"
	"io"
	"net"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
)

// StallRelay is a relay to a NATS server that can keep the publishes on some subjects from it.
type StallRelay struct {
	listener net.Listener
	target   string
	// Relayed is the address of the server through the relay.
	Relayed string

	// Swallowed has the subject of each publish that the relay kept.
	Swallowed testwait.Stream[string]

	mu       sync.Mutex
	prefixes []string
	conns    []net.Conn
}

// StartStallRelay relays to uri until the test ends, and keeps nothing until Stall.
func StartStallRelay(t *testing.T, uri string) *StallRelay {
	t.Helper()
	server, err := url.Parse(uri)
	if err != nil {
		t.Fatalf("parse NATS URL %q: %v", uri, err)
	}
	listener, err := testport.ListenLoopback()
	if err != nil {
		t.Fatalf("listen for relay: %v", err)
	}
	relayed := *server
	relayed.Host = listener.Addr().String()
	relay := &StallRelay{listener: listener, target: server.Host, Relayed: relayed.String()}
	t.Cleanup(relay.close)
	go relay.serve()
	return relay
}

func (r *StallRelay) serve() {
	for {
		client, err := r.listener.Accept()
		if err != nil {
			return
		}
		go r.relay(client)
	}
}

func (r *StallRelay) relay(client net.Conn) {
	server, err := net.Dial("tcp", r.target)
	if err != nil {
		_ = client.Close()
		return
	}
	r.mu.Lock()
	r.conns = append(r.conns, client, server)
	r.mu.Unlock()
	defer func() { _ = server.Close() }()
	go func() {
		_, _ = io.Copy(client, server)
		_ = client.Close()
	}()
	lines := bufio.NewReader(client)
	for {
		line, err := lines.ReadBytes('\n')
		if err != nil {
			return
		}
		fields := strings.Fields(string(line))
		var payload []byte
		if len(fields) >= 3 && (strings.EqualFold(fields[0], "PUB") || strings.EqualFold(fields[0], "HPUB")) {
			size, err := strconv.Atoi(fields[len(fields)-1])
			if err != nil {
				return
			}
			payload = make([]byte, size+len("\r\n"))
			if _, err := io.ReadFull(lines, payload); err != nil {
				return
			}
			if r.stalls(fields[1]) {
				r.Swallowed.Add(fields[1])
				continue
			}
		}
		if _, err := server.Write(append(line, payload...)); err != nil {
			return
		}
	}
}

func (r *StallRelay) stalls(subject string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.ContainsFunc(r.prefixes, func(prefix string) bool { return strings.HasPrefix(subject, prefix) })
}

// Stall keeps each publish whose subject begins with one of prefixes, in place of those of the last call.
func (r *StallRelay) Stall(prefixes ...string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.prefixes = prefixes
}

func (r *StallRelay) close() {
	_ = r.listener.Close()
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, conn := range r.conns {
		_ = conn.Close()
	}
}
