// Package testlimits states, once, how many connections a Dispatch test suite needs from the
// Postgres it runs against, so that no CI lane, no pod's test server and no test holds a number of
// its own.
package testlimits

import (
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// MaxProcessesAtOnce is the most Dispatch server processes one test binary runs at once against
// one Postgres. The count is the binary's, not one test's: parallel root tests in the binary share
// its slots. It is not the server's: a lane can run other package binaries on the same server at
// once (envoy-go's unit step runs cmd/dispatch's untagged tests beside the module's other
// packages), and their connections take none of these slots. A process counts from its start
// until it exits, which is what it holds connections for. Every start takes one of at most this
// many slots first (dispatchSlots, cmd/dispatch/process_slots_test.go, says how), and a test that
// asks for more at once is refused by name. It is also what cmd/dispatch's binary asks of the
// server's cross-binary test connection budget beside its tests (storetest.RunProcesses), one
// budget slot per process (testdb.SlotConnections); where the binary takes fewer slots than it
// asks, it runs fewer processes at once, and no fewer than FewestProcesses.
//
// The server cost is connections: 8 x store.ConnectionsPerTestProcess + SuiteHeadroom + 3
// reserved = 1023 (FullSizeServerConnections plus the reserve), under the 1030 every CI Postgres
// service allows (.github/scripts/postgres-service-settings.sh).
//
// TestEveryProcessOnTheSmallestServerASuiteRunsOnStaysWithinItsBudget
// (cmd/dispatch/connection_budget_test.go, untagged, so in every build of cmd/dispatch) runs all
// MaxProcessesAtOnce (8) processes at once on purpose. FewestProcesses covers this peak, which is
// above twobuild's 4 in TestTwoBuildsKeepThePriorityMembersEqualToTheWalk (one process of the
// previous build and three of this tree in a serial test) and multiprocess's 3 in the admission,
// key-set, and runAcknowledgedEdits rows. A test that comes to need more than MaxProcessesAtOnce is
// refused by name, and MaxProcessesAtOnce is raised to what it runs.
const MaxProcessesAtOnce = 8

// FewestProcesses is the fewest Dispatch processes at once at which every test of cmd/dispatch, in
// any of its builds, can run: the floor below which the binary's take of the test connection
// budget never lowers MaxProcessesAtOnce (storetest.RunProcesses, testdb.TakeSlots's fewest).
// No test holds a process across t.Parallel, and
// TestEveryProcessOnTheSmallestServerASuiteRunsOnStaysWithinItsBudget (untagged) starts
// MaxProcessesAtOnce processes at once in a serial test, so the floor is MaxProcessesAtOnce.
// PoolBudget scales each process's pools down to store.MinBudget() (20 connections) on smaller
// servers so all MaxProcessesAtOnce processes still fit. A reservation a lowered pool could not
// give names this constant; one above MaxProcessesAtOnce names that ceiling instead
// (processSlots.reserve). A serial test's start beside its own running processes, when no slot is
// free, names both (processSlots.poolSlot).
const FewestProcesses = MaxProcessesAtOnce

// RequiredConnections is what MaxProcessesAtOnce Dispatch processes would open together at
// production's pool sizes as a deployment runs them, store.ConnectionsPerProcess each: without the
// test hooks' listener a process started with DISPATCH_TEST_HOOKS=1 holds besides
// (store.ConnectionsPerTestProcess).
const RequiredConnections = MaxProcessesAtOnce * store.ConnectionsPerProcess

// SuiteHeadroom is the connections a test suite opens outside any Dispatch process: each
// package's own pool and the harness's reads. Among those reads, each storetest test binary, a
// copy of itself that a test starts included, holds one connection for its whole run: its
// template connection, on which it keeps its hold on the server's template (storetest's
// templateConn). Nothing counts these against ServerConnections at run time; the test connection
// budget (testdb.TakeSlots) counts them only as each binary's one harness slot. A lane whose
// Postgres log shows a 53300 refusal that no guard refused first needs more.
const SuiteHeadroom = 20

// ServerConnections is RequiredConnections beside SuiteHeadroom, the test hooks' listeners left
// out: the size of a pod's test server beyond its superuser reserve
// (packages/daemon/docker/legion-testpg, whose literal testlimits_test.go holds to it plus
// Postgres's default reserve). It is FullSizeServerConnections less one connection per process,
// so PoolBudget answers one connection under store.ConnectionsPerTestProcess there. PoolBudget
// sizes the pools inside each test Dispatch process on smaller servers, while testdb.TakeSlots
// holds the cross-binary slot budget shared by Dispatch test binaries using one Postgres server and
// one slot directory.
const ServerConnections = RequiredConnections + SuiteHeadroom

// FullSizeServerConnections is the fewest connections beyond its superuser reserve
// (superuser_reserved_connections) at which a test server gets no budget from PoolBudget:
// MaxProcessesAtOnce processes of store.ConnectionsPerTestProcess each, the test hooks' listener
// counted, beside SuiteHeadroom. Every CI Postgres service allows it
// (.github/scripts/postgres-service-settings.sh), and .github/scripts/pg-connection-ceiling.sh
// checks it.
const FullSizeServerConnections = MaxProcessesAtOnce*store.ConnectionsPerTestProcess + SuiteHeadroom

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
		"From %d (testlimits.FullSizeServerConnections plus the reserve), as every CI lane's server allows "+
		"(.github/scripts/postgres-service-settings.sh, which .github/scripts/pg-connection-ceiling.sh checks), "+
		"PoolBudget gives no budget",
		maxConnections, reserved, MaxProcessesAtOnce, max(budget, 0), SuiteHeadroom, store.MinBudget(),
		MinServerConnections()+reserved, FullSizeServerConnections+reserved)
}
