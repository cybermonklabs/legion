package testlimits

import (
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// MaxProcessesAtOnce is the most Dispatch server processes one test binary runs at once against
// one Postgres. The count is the binary's, not one test's: parallel root tests in the binary share
// its slots. It is not the server's: a lane can run other package binaries on the same server at
// once (a CI test leg can run cmd/dispatch's dispatch_basebuild_test and dispatch_twobuild_*
// targets, each a binary of its own outside the sandbox, on the job's one Postgres), and their
// connections take none of these process slots. A process counts from its start until it exits,
// which is what it holds connections for.
// Every start takes one of this many slots first (dispatchSlots,
// cmd/dispatch/process_slots_test.go, says how), and a test that asks for more at once is refused
// by name. It is also what cmd/dispatch's binary asks of the server's test connection budget
// beside its tests (storetest.RunProcesses), one budget slot per process (testdb.SlotConnections).
// A binary that takes fewer slots than it asks lowers its -test.parallel and no process count,
// since FewestProcesses is this number.
//
// A server needs 8 x 145 test process connections + 20 suite connections + 3 reserved
// superuser connections = 1183 to run all eight processes without shrinking their pools.
// Every CI Postgres service allows 1255 (.github/scripts/postgres-service-settings.sh).
//
// A test that comes to need more than MaxProcessesAtOnce is refused by name, and
// MaxProcessesAtOnce is raised to what it runs.
const MaxProcessesAtOnce = 8

const FewestProcesses = MaxProcessesAtOnce

// RequiredConnections is what MaxProcessesAtOnce Dispatch processes running all roles would open
// together at the default pool sizes, store.ConnectionsPerProcess each: without the test hooks'
// listener a process started with DISPATCH_TEST_HOOKS=1 holds besides
// (store.ConnectionsPerTestProcess).
const RequiredConnections = MaxProcessesAtOnce * store.ConnectionsPerProcess

const SuiteHeadroom = 20

// ServerConnections gives the ceiling check a sizing reference for older builds that do not read
// a pool budget: it leaves out the test hooks' listeners. The pod's legion-testpg allows it plus the
// superuser reserve, fewer than FullSizeServerConnections, so PoolBudget gives each process there its
// share, ConnectionsPerProcess.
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
		"From %d (testlimits.FullSizeServerConnections plus the reserve), "+
		"PoolBudget gives no budget",
		maxConnections, reserved, MaxProcessesAtOnce, max(budget, 0), SuiteHeadroom, store.MinBudget(),
		MinServerConnections()+reserved, FullSizeServerConnections+reserved)
}
