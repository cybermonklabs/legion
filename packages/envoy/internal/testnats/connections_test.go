//go:build unix

package testnats

import (
	"fmt"
	"net"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
)

// Connections names each connection the server took once, the ones its clients have closed among
// them: five clients connect in turn, the first three closing as soon as they have connected, and
// the listing read once the fifth has connected names each of the five once. The server finishes
// those closes while the later clients connect, and a single read of its Connz then can leave a
// closed one out, or name it twice (Connections says why).
//
// Each client makes one connect, which waits for the server's answer to the end of the test's waits
// (left): a one-second bound, ConnectSeed's, can end a connect on a loaded machine with "i/o
// timeout" before the server's answer comes, and connecting again after a try that timed out
// (AwaitConnectSeed) would leave the server one connection more to list whenever that try had
// reached it. nats.go spends its Timeout once on the dial and again on the handshake (nats.go
// v1.55.0 nats.go:2017-2020, 2944), so each takes half of what is left, and the connect ends by
// that end.
func TestConnectionsNamesEachConnectionTheServerTookOnce(t *testing.T) {
	t.Parallel()
	server, uri := Start(t)
	const clients, closed = 5, 3
	for i := range clients {
		conn, err := ConnectSeed(t, uri, "", natsgo.Name(fmt.Sprintf("client-%d", i)), natsgo.Timeout(left(t)/2))
		if err != nil {
			t.Fatalf("connect client-%d: %v", i, err)
		}
		if i < closed {
			conn.Close()
		} else {
			t.Cleanup(conn.Close)
		}
	}
	conns := server.Connections(t)
	named := map[string]int{}
	for _, conn := range conns {
		named[conn.Name]++
	}
	if len(conns) != clients {
		t.Errorf("the server lists %d connections, want %d: %v", len(conns), clients, named)
	}
	for i := range clients {
		if n := named[fmt.Sprintf("client-%d", i)]; n != 1 {
			t.Errorf("the server's connections name client-%d %d times, want once: %v", i, n, named)
		}
	}
}

// Connz lists a server's leaf nodes, which its count of the client connections it took
// (total_connections) leaves out, so the listing is read for client connections alone: a hub
// whose one connection is a leaf node lists no client connection, settled, where one that counted
// the leaf would never settle. The hub's leaf listener is at a loopback address of its own
// (testport.LoopbackIP), as every listener of a server this package starts is.
func TestConnectionsLeavesALeafNodeOut(t *testing.T) {
	t.Parallel()
	hub := start(t, fmt.Sprintf("leafnodes { listen: %q }\n", net.JoinHostPort(testport.LoopbackIP().String(), "-1")), nil)
	srv := hub.natsServer()
	varz, err := srv.Varz(nil)
	if err != nil {
		t.Fatalf("read the hub's varz: %v", err)
	}
	start(t, fmt.Sprintf("leafnodes { remotes: [{ url: \"nats-leaf://%s:%d\" }] }\n", varz.LeafNode.Host, varz.LeafNode.Port), nil)
	testwait.Until(t, "the leaf node to connect to the hub", func() (int, bool) {
		leaves := srv.NumLeafNodes()
		return leaves, leaves > 0
	})
	if conns := hub.Connections(t); len(conns) != 0 {
		t.Fatalf("a hub whose one connection is a leaf node lists %d client connections, want none: %+v", len(conns), conns)
	}
}
