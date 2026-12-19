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
// v2.15.1 through v2.15.4, which this module links).
//
// Server.Reload holds only the member's own clients and waits only for what the member serves for
// them (awaitServed). Before v2.15.4 the member's reload could still race, under -race, nats-server's
// unlocked reads of its options in two kinds of work it does for the cluster, which neither the
// routes nor the other members' clients can be held for: a direct get another member routes to it
// (getDirectRequest, stream.go:6365 in v2.15.1) and a stream create the meta group applies on the
// member (addStreamWithAssignmentAndMode, stream.go:1013). v2.15.4, which this module links, reads
// those options safely beside a reload (nats-io/nats-server#8927).
func (c *Cluster) ReloadMember(t testing.TB, i int, config string) error {
	t.Helper()
	routes := make([]string, len(c.routes))
	for j, route := range c.routes {
		routes[j] = route.listener.Addr().String()
	}
	host := c.routes[i].listener.Addr().(*net.TCPAddr).IP.String()
	return c.Servers[i].Reload(t, clusterConfig(i, routes, host, c.fileStoreLimit, c.auth)+config)
}
