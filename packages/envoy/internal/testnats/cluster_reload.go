//go:build unix

package testnats

import (
	"fmt"
	"net"
	"testing"
)

func (c *Cluster) ReloadMember(t testing.TB, i int, config string) error {
	t.Helper()
	if c.system != nil && ownsAuthorization.MatchString(config) {
		return fmt.Errorf("member %s's new config sets up accounts, an operator or an auth callout of its own, so it cannot keep the system user %s that the cluster's start asks as", c.Name(i), c.system.name)
	}
	routes := make([]string, len(c.routes))
	for j, route := range c.routes {
		routes[j] = route.listener.Addr().String()
	}
	host := c.routes[i].listener.Addr().(*net.TCPAddr).IP.String()
	return c.Servers[i].Reload(t, clusterConfig(i, routes, host, c.fileStoreLimit)+c.system.config()+config)
}
