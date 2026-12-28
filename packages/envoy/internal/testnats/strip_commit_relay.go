package testnats

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"net"
	"net/url"
	"sync"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testport"
)

// StripCommitRelay relays each connection to the NATS server at target, a client URL such as
// Start returns, on a loopback port of its own, until the test ends, and answers the URL of the
// same server through the relay. The server's first line to each client, its INFO, reaches the
// client with git_commit removed, as a build whose INFO names no commit sends it; every other byte
// passes unchanged. A test of the hub's check uses it to show a stamped server's build, read
// without its commit, refused while that build is listed.
func StripCommitRelay(t testing.TB, target string) string {
	t.Helper()
	server, err := url.Parse(target)
	if err != nil || server.Host == "" {
		t.Fatalf("read the NATS URL %q the relay forwards to: %v", target, err)
	}
	listener, err := testport.ListenLoopback()
	if err != nil {
		t.Fatalf("listen for the relay that strips git_commit: %v", err)
	}
	r := &stripRelay{target: server.Host, conns: map[net.Conn]struct{}{}}
	r.wg.Go(func() { r.serve(listener) })
	t.Cleanup(func() {
		_ = listener.Close()
		r.closeAll()
		r.wg.Wait()
	})
	relayed := *server
	relayed.Host = listener.Addr().String()
	return relayed.String()
}

type stripRelay struct {
	target string
	wg     sync.WaitGroup

	mu     sync.Mutex
	closed bool
	conns  map[net.Conn]struct{}
}

func (r *stripRelay) serve(listener net.Listener) {
	for {
		client, err := listener.Accept()
		if err != nil {
			return
		}
		r.wg.Go(func() { r.join(client) })
	}
}

// join dials the server for client and relays the two, the server's first line rewritten.
func (r *stripRelay) join(client net.Conn) {
	server, err := net.Dial("tcp", r.target)
	if err != nil {
		_ = client.Close()
		return
	}
	if !r.track(client, server) {
		return
	}
	defer r.untrack(client, server)
	reader := bufio.NewReader(server)
	line, err := reader.ReadBytes('\n')
	if err != nil {
		return
	}
	if _, err := client.Write(withoutCommit(line)); err != nil {
		return
	}
	var copies sync.WaitGroup
	copies.Go(func() {
		_, _ = io.Copy(client, reader)
		_ = client.Close()
	})
	_, _ = io.Copy(server, client)
	_ = server.Close()
	copies.Wait()
}

// withoutCommit is line, an INFO line, with its git_commit field removed. A line that is no INFO
// whose JSON this reads passes unchanged.
func withoutCommit(line []byte) []byte {
	body, found := bytes.CutPrefix(bytes.TrimRight(line, "\r\n"), []byte("INFO "))
	if !found {
		return line
	}
	var info map[string]json.RawMessage
	if err := json.Unmarshal(body, &info); err != nil {
		return line
	}
	delete(info, "git_commit")
	stripped, err := json.Marshal(info)
	if err != nil {
		return line
	}
	return append(append([]byte("INFO "), stripped...), '\r', '\n')
}

func (r *stripRelay) track(conns ...net.Conn) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		for _, c := range conns {
			_ = c.Close()
		}
		return false
	}
	for _, c := range conns {
		r.conns[c] = struct{}{}
	}
	return true
}

func (r *stripRelay) untrack(conns ...net.Conn) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, c := range conns {
		_ = c.Close()
		delete(r.conns, c)
	}
}

func (r *stripRelay) closeAll() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.closed = true
	for c := range r.conns {
		_ = c.Close()
	}
	clear(r.conns)
}
