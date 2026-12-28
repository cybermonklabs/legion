//go:build unix

package testnats

import (
	"net"
	"testing"
)

func (c *Cluster) ReloadMember(t testing.TB, i int, config string) error {
	t.Helper()
	routes := make([]string, len(c.routes))
	for j, route := range c.routes {
		routes[j] = route.listener.Addr().String()
	}
	host := c.routes[i].listener.Addr().(*net.TCPAddr).IP.String()
	return c.Servers[i].Reload(t, clusterConfig(i, routes, host, c.fileStoreLimit, c.auth)+config)
}
