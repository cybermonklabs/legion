//go:build unix

package testnats

import (
	"fmt"
	"net"
	"testing"
)

// ReloadMember gives member i a new configuration while it runs. What every client of the member sends
// is held until the reload ends, so a sign-in that is under way there, and waits for an auth service's
// answer, can time out.
func (c *Cluster) ReloadMember(t testing.TB, i int, config string) error {
	t.Helper()
	if c.probe == nil && c.system != nil && ownsAuthorization.MatchString(config) {
		return fmt.Errorf("member %s's new config sets up accounts, an operator or an auth callout of its own, so it cannot keep the system user %s that the cluster's start asks as", c.Name(i), c.system.name)
	}
	return c.Servers[i].Reload(t, c.memberConfig(i, config))
}

// RestartMember stops member i and starts it again on config. The cluster is not ready when it returns.
func (c *Cluster) RestartMember(t testing.TB, i int, config string) {
	t.Helper()
	c.Servers[i].Restart(t, c.memberConfig(i, config))
}

func (c *Cluster) memberConfig(i int, config string) string {
	system := c.system
	if c.probe == nil && ownsAuthorization.MatchString(config) {
		system = nil
	}
	routes := make([]string, len(c.routes))
	for j, route := range c.routes {
		routes[j] = route.listener.Addr().String()
	}
	host := c.routes[i].listener.Addr().(*net.TCPAddr).IP.String()
	return clusterConfig(c.name, c.Name(i), i, routes, host, c.fileStoreLimit) + system.config() + config
}
