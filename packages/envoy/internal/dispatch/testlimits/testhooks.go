//go:build testhooks

package testlimits

import (
	"fmt"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

// MinServerConnections is the fewest connections a test server must allow beyond its superuser
// reserve for a suite to run at all: MaxProcessesAtOnce processes with every pool at its smallest
// (store.MinBudget), beside SuiteHeadroom.
func MinServerConnections() int { return MaxProcessesAtOnce*store.MinBudget() + SuiteHeadroom }

// PoolBudget is how many connections each of MaxProcessesAtOnce Dispatch processes may open, beside
// SuiteHeadroom, on a server that allows maxConnections with reserved of them kept for superusers:
// that server's share, rounded down. It answers zero, no budget, on a server that allows
// FullSizeServerConnections beyond its reserve. A share below store.MinBudget is refused, and the
// error names the max_connections the server needs.
func PoolBudget(maxConnections, reserved int) (int, error) {
	if maxConnections-reserved >= FullSizeServerConnections {
		return 0, nil
	}
	budget := (maxConnections - reserved - SuiteHeadroom) / MaxProcessesAtOnce
	if budget >= store.MinBudget() {
		return budget, nil
	}
	return 0, fmt.Errorf("a Postgres that allows %d connections with %d of them reserved for superusers leaves each "+
		"of testlimits.MaxProcessesAtOnce=%d Dispatch processes %d beside the %d the suite opens itself "+
		"(testlimits.SuiteHeadroom), and one process needs %d with every pool at its smallest (store.MinBudget). "+
		"Restart the server with -c max_connections=%d or more (testlimits.MinServerConnections plus the reserve). "+
		"From %d (testlimits.FullSizeServerConnections plus the reserve), "+
		"PoolBudget gives no budget",
		maxConnections, reserved, MaxProcessesAtOnce, max(budget, 0), SuiteHeadroom, store.MinBudget(),
		MinServerConnections()+reserved, FullSizeServerConnections+reserved)
}
