//go:build unix

package testnats

import (
	"bufio"
	"encoding/json"
	"net"
	"net/url"
	"strings"
	"testing"
)

// dialProxy opens a connection to the proxy that reads nothing yet, closed when the test ends.
func dialProxy(t *testing.T, proxy *Proxy) net.Conn {
	t.Helper()
	address, err := url.Parse(proxy.URL())
	if err != nil {
		t.Fatalf("read the proxy's URL %q: %v", proxy.URL(), err)
	}
	conn, err := (&net.Dialer{}).DialContext(Context(t), "tcp", address.Host)
	if err != nil {
		t.Fatalf("dial the proxy: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	if deadline, ok := Context(t).Deadline(); ok {
		_ = conn.SetReadDeadline(deadline)
	}
	return conn
}

// firstINFO is the first line conn reads, its server's INFO, as its fields, each still as JSON.
func firstINFO(t *testing.T, conn net.Conn) map[string]json.RawMessage {
	t.Helper()
	line, err := bufio.NewReader(conn).ReadString('\n')
	if err != nil {
		t.Fatalf("read the first line through the proxy: %v", err)
	}
	body, ok := strings.CutPrefix(strings.TrimRight(line, "\r\n"), "INFO ")
	if !ok {
		t.Fatalf("the first line through the proxy is %q, want an INFO", line)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal([]byte(body), &fields); err != nil {
		t.Fatalf("decode the INFO %q: %v", body, err)
	}
	return fields
}

// A connection that opens after AnnounceBuild reads the version and git_commit it was given in its
// server's first INFO, and neither of them where it was given empty, and nats.go connects through
// it. A connection opened before the call reads the server's own.
func TestAProxyAnnouncesTheBuildItIsGiven(t *testing.T) {
	t.Parallel()
	server, _ := Start(t)
	proxy := StartProxy(t, server.URL())
	ownVersion := Connect(t, server.URL()).ConnectedServerVersion()
	if got := string(firstINFO(t, dialProxy(t, proxy))["version"]); got != `"`+ownVersion+`"` {
		t.Errorf("a connection through the proxy before AnnounceBuild reads version %s, want the server's own %q", got, ownVersion)
	}

	proxy.AnnounceBuild("2.15.4-envoy.1", "abc1234")
	info := firstINFO(t, dialProxy(t, proxy))
	if got := string(info["version"]); got != `"2.15.4-envoy.1"` {
		t.Errorf("the INFO after AnnounceBuild names version %s, want \"2.15.4-envoy.1\"", got)
	}
	if got := string(info["git_commit"]); got != `"abc1234"` {
		t.Errorf("the INFO after AnnounceBuild names git_commit %s, want \"abc1234\"", got)
	}
	if err := Connect(t, proxy.URL()).FlushWithContext(Context(t)); err != nil {
		t.Errorf("flush a client through the proxy: %v", err)
	}

	proxy.AnnounceBuild("", "")
	info = firstINFO(t, dialProxy(t, proxy))
	for _, field := range []string{"version", "git_commit"} {
		if got, ok := info[field]; ok {
			t.Errorf("the INFO after an empty AnnounceBuild names %s %s, want none", field, got)
		}
	}
	if err := Connect(t, proxy.URL()).FlushWithContext(Context(t)); err != nil {
		t.Errorf("flush a client through the proxy: %v", err)
	}
}
