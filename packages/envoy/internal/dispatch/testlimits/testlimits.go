package testlimits

import (
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const MaxProcessesAtOnce = 8

const FewestProcesses = MaxProcessesAtOnce

const RequiredConnections = MaxProcessesAtOnce * store.ConnectionsPerProcess

const SuiteHeadroom = 20

const ServerConnections = RequiredConnections + SuiteHeadroom

const FullSizeServerConnections = MaxProcessesAtOnce*store.ConnectionsPerTestProcess + SuiteHeadroom

func MinServerConnections() int { return MaxProcessesAtOnce*store.MinBudget() + SuiteHeadroom }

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
		"From %d (testlimits.FullSizeServerConnections plus the reserve), as every CI lane's server allows "+
		"(.github/scripts/postgres-service-settings.sh, which .github/scripts/pg-connection-ceiling.sh checks), "+
		"PoolBudget gives no budget",
		maxConnections, reserved, MaxProcessesAtOnce, max(budget, 0), SuiteHeadroom, store.MinBudget(),
		MinServerConnections()+reserved, FullSizeServerConnections+reserved)
}
