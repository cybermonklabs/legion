//go:build unix

package testnats

import "testing"

// ClearStatisticsEverywhere takes member's statistics out of every running member's record of it
// (clearStatistics), the forced window for the callout row. Overlay only.
func ClearStatisticsEverywhere(t testing.TB, c *Cluster, member string) {
	t.Helper()
	for _, server := range c.Servers {
		if srv := server.natsServer(); srv != nil {
			clearStatistics(t, srv, member)
		}
	}
}
