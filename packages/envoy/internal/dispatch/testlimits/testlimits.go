// Package testlimits states, once, how many connections a Dispatch test suite needs from the
// Postgres it runs against, so that no CI lane, no pod's test server and no test holds a number of
// its own.
package testlimits

import "fmt"

// ConnectionsPerProcess is the most connections one Dispatch server process opens to Postgres at
// production's pool sizes, which every deployment runs: the shared pool's size, every purpose
// pool's as the package that uses it declares it, the health probe's retirement allowance, the
// registry's own pool, the HNSW freeze's direct connection and one connection per listener the
// process may hold at once. envoy-dispatch sums
// them where it declares its pools (cmd/dispatch's connectionsPerProcess), and this package may be
// imported by no package of the server, so this is that sum written out:
// TestDeclaredPurposePoolsSumToConnectionsPerProcess (cmd/dispatch) holds the two equal, so a pool
// raised there fails until this is raised with it. A test process given a connection budget opens
// at most that budget instead (store.NewBudget).
const ConnectionsPerProcess = 136

// ConnectionsPerTestProcess is the most connections one Dispatch process a test starts opens at
// production's pool sizes: ConnectionsPerProcess and the test hooks' listener
// (cmd/dispatch's testHooksListenerConnections), which a process started with DISPATCH_TEST_HOOKS=1
// holds. For a process started without the hooks it is one more than it opens, an upper bound. It
// is the smallest connection budget that keeps production's sizes (store.NewBudget). cmd/dispatch's
// TestDeclaredPurposePoolsSumToConnectionsPerProcess holds it to the server's own count.
const ConnectionsPerTestProcess = 137

// MinBudget is the fewest connections a test process can be given (DISPATCH_TEST_POOL_BUDGET):
// every pool a budget scales at its floor (store.Purpose.MinSize), beside the connections no
// budget scales, the test hooks' listener included. cmd/dispatch's minBudget computes it from the
// pools' declarations, and TestDeclaredPurposePoolsSumToConnectionsPerProcess holds the two equal.
const MinBudget = 25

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
// A server needs 8 x 137 test process connections + 20 suite connections + 3 reserved
// superuser connections = 1119 to run all eight processes without shrinking their pools.
// Every CI Postgres service allows 1255 (.github/scripts/postgres-service-settings.sh).
//
// A test that comes to need more than MaxProcessesAtOnce is refused by name, and
// MaxProcessesAtOnce is raised to what it runs.
const MaxProcessesAtOnce = 8

// FewestProcesses is the fewest Dispatch processes at once at which every test of cmd/dispatch, in
// any of its builds, can run: the floor below which the binary's take of the test connection
// budget never lowers MaxProcessesAtOnce (storetest.RunProcesses, testdb.TakeSlots's fewest).
// TestEveryProcessOnTheSmallestServerASuiteRunsOnStaysWithinItsBudget
// (cmd/dispatch/connection_budget_test.go, untagged, so in every build of cmd/dispatch) starts
// MaxProcessesAtOnce processes at once in a serial test, so the floor is MaxProcessesAtOnce and no
// take lowers the processes: twobuild's priority-members row needs 4 and multiprocess's rows 3, and
// no test holds a process across t.Parallel. PoolBudget gives each process its share of a smaller
// server, as little as MinBudget on the smallest a suite runs on, so all MaxProcessesAtOnce
// processes still fit. A reservation above MaxProcessesAtOnce names that ceiling
// (processSlots.reserve), and a serial test's start beside its own running processes, when no slot
// is free, is refused by name (processSlots.poolSlot).
const FewestProcesses = MaxProcessesAtOnce

// RequiredConnections is what MaxProcessesAtOnce Dispatch processes would open together at
// production's pool sizes as a deployment runs them, ConnectionsPerProcess each: without the
// test hooks' listener a process started with DISPATCH_TEST_HOOKS=1 holds besides
// (ConnectionsPerTestProcess).
const RequiredConnections = MaxProcessesAtOnce * ConnectionsPerProcess

// SuiteHeadroom is the connections a test suite opens outside any Dispatch process: each
// package's own pool and the harness's reads. Among those reads, each storetest test binary, a
// copy of itself that a test starts included, holds two connections for its whole run: its
// template connection, on which it keeps its hold on the server's template (storetest's
// templateConn), and its owner connection, on which it holds its run's lock (storetest's
// claimRun); and one more, its sweep connection, until its sweep of the databases that ended runs
// left ends (storetest's startSweep). Nothing measures these at run time: PoolBudget reserves them
// by this constant, and the test connection budget (testdb.TakeSlots) counts them only as each
// binary's one harness slot. A lane whose Postgres log shows a 53300 refusal that no guard refused
// first needs more.
const SuiteHeadroom = 20

// ServerConnections gives the ceiling check a sizing reference for older builds that do not read
// a pool budget: it leaves out the test hooks' listeners. The pod's legion-testpg allows
// FullSizeServerConnections plus the superuser reserve, so PoolBudget does not scale down its pools.
const ServerConnections = RequiredConnections + SuiteHeadroom

// FullSizeServerConnections is the fewest connections beyond its superuser reserve
// (superuser_reserved_connections) at which a test server gets no budget from PoolBudget:
// MaxProcessesAtOnce processes of ConnectionsPerTestProcess each, the test hooks' listener
// counted, beside SuiteHeadroom. Every CI Postgres service allows it, with room above it
// (.github/scripts/postgres-service-settings.sh), and .github/scripts/pg-connection-ceiling.sh
// checks it.
const FullSizeServerConnections = MaxProcessesAtOnce*ConnectionsPerTestProcess + SuiteHeadroom

// MinServerConnections is the fewest connections a test server must allow beyond its superuser
// reserve for a suite to run at all: MaxProcessesAtOnce processes with every pool at its smallest
// (MinBudget), beside SuiteHeadroom.
func MinServerConnections() int { return MaxProcessesAtOnce*MinBudget + SuiteHeadroom }

// PoolBudget is how many connections each of MaxProcessesAtOnce Dispatch processes may open, beside
// SuiteHeadroom, on a server that allows maxConnections with reserved of them kept for superusers:
// that server's share, rounded down. It answers zero, no budget, on a server that allows
// FullSizeServerConnections beyond its reserve. A share below MinBudget is refused, and the
// error names the max_connections the server needs.
func PoolBudget(maxConnections, reserved int) (int, error) {
	if maxConnections-reserved >= FullSizeServerConnections {
		return 0, nil
	}
	budget := (maxConnections - reserved - SuiteHeadroom) / MaxProcessesAtOnce
	if budget >= MinBudget {
		return budget, nil
	}
	return 0, fmt.Errorf("a Postgres that allows %d connections with %d of them reserved for superusers leaves each "+
		"of testlimits.MaxProcessesAtOnce=%d Dispatch processes %d beside the %d the suite opens itself "+
		"(testlimits.SuiteHeadroom), and one process needs %d with every pool at its smallest (testlimits.MinBudget). "+
		"Restart the server with -c max_connections=%d or more (testlimits.MinServerConnections plus the reserve). "+
		"From %d (testlimits.FullSizeServerConnections plus the reserve), as every CI lane's server allows "+
		"(.github/scripts/postgres-service-settings.sh, which .github/scripts/pg-connection-ceiling.sh checks), "+
		"PoolBudget gives no budget",
		maxConnections, reserved, MaxProcessesAtOnce, max(budget, 0), SuiteHeadroom, MinBudget,
		MinServerConnections()+reserved, FullSizeServerConnections+reserved)
}
