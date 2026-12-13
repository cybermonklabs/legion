//go:build unix

package testnats

import (
	"net"
	"testing"
)

// ReloadMember has member i of the cluster take its member lines (clusterConfig) and config as its
// whole configuration, as the hub's config reloader signals one server after the kubelet has
// refreshed that server's mounted configuration: the member keeps its connections, its routes and
// its store, and config takes the place of the config StartClusterConfig appended, so a test can
// change one member's authorization while the others keep theirs. It returns the member's refusal
// of the configuration, as Server.Reload does.
//
// serverOptions orders the routes before the server owns them, so nats-server's reload comparison
// does not reorder the live route slice while a route reconnect reads it (routeStillValid in
// v2.15.1).
//
// Server.Reload holds only the member's own clients and waits only for what the member serves for
// them (awaitServed), so under -race the member's reload can still race nats-server's unlocked
// reads of its options in two kinds of work it does for the cluster: a direct get another member
// routes to it, which the stream's own goroutine serves (getDirectRequest, stream.go:6365 in
// v2.15.1), and a stream create the meta group applies on the member
// (addStreamWithAssignmentAndMode, stream.go:1013). Neither the routes nor the other members'
// clients can be held for one member's reload. Moving this module's nats-server to v2.15.4, once
// that release is final, closes both.
func (c *Cluster) ReloadMember(t testing.TB, i int, config string) error {
	t.Helper()
	routes := make([]string, len(c.routes))
	for j, route := range c.routes {
		routes[j] = route.listener.Addr().String()
	}
	host := c.routes[i].listener.Addr().(*net.TCPAddr).IP.String()
	return c.Servers[i].Reload(t, clusterConfig(i, routes, host, c.fileStoreLimit)+config)
}
