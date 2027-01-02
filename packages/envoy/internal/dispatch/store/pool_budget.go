package store

// ListenerConnections counts the production listener rows for all roles: the shared hub and the
// outbox LISTEN. The test hooks' fan-out is not included because only dispatchd-test holds one.
const ListenerConnections = int(poolKindCount - hubListener)

// HNSWFreezeConnections counts the one direct per-pass connection on which hnswfreeze
// reads the catalog and vacuums heaps. It is separate from both the lease and request pools,
// and remains one connection at every test budget. Only a process whose roles run the HNSW freeze
// opens it (the pool table's row "HNSW freeze").
const HNSWFreezeConnections = 1

// IndexBuildConnections is the pool the background index builds of a process whose roles include
// worker take their connections from (the pool table's row "background index builds"): the owed
// index build (BuildOwedIndexes) and the search index build (BuildSearchIndexes) each hold two
// through a build, the session that holds its key and the lock watch that reads what that session
// waits for, and the meaning graph pass (BuildMeaningVectorIndexes) holds one, the session that
// holds its key and starts its builds, so all three can hold theirs at once. The graph builds that
// the pass starts, up to twice DISPATCH_MEANING_GRAPH_BUILD_CPUS, and their lock watches are more
// than a pool of a fixed size can hold, so they run on the shared pool (graphPassReserve). In
// such a process the shared pool's setting counts these, set or not, so the shared pool is the
// setting less these (PoolRow.indexBuildsShare), and like the HNSW freeze's connection the pool is the
// same at every test budget. A store whose roles do not include worker opens no such pool: its
// builds take their session and their lock watch from the shared pool, as the index retirement
// (RetireIndexes) does in every process.
const IndexBuildConnections = 6

// HealthRetirementConnections is the health retirement allowance (healthRetirementAllowance) as
// ConnectionsPerProcess counts it: backends of failed health connections still closing beside the
// health pool's own, which no pool's size holds, so no pool's gauge carries them.
const HealthRetirementConnections = healthRetirementAllowance

// ConnectionsPerProcess is the connection budget for a process running all roles at their default
// sizes, ConnectionsFor of all roles: every pool's size - the shared pool, its setting's default
// less the background index builds' pool, the rooms, document checks, room-appends, health, lease,
// outbox, delivery relay, compaction, display-tree-fill and GitHub GraphQL pools, the background
// index builds' pool (IndexBuildConnections), the registry's own pool (processes.Register), the
// event horizon's (Horizon) and the event wakes' (EventWakes) - the one-backend health retirement
// allowance (healthRetirementAllowance) for a retiring health backend overlapping a replacement, the listener connections it may hold at once
// (ListenerConnections), which the listener pool dials and hands off rather than holds, and the
// HNSW freeze's direct connection (HNSWFreezeConnections). Transient PostgreSQL cancel sockets are
// not server backends and are outside this count. A process given larger sizes opens more;
// ConnectionsFor gives the demand of other role sets and sizes. A test process given
// DISPATCH_TEST_POOL_BUDGET opens at most that budget instead (ScaledPoolSizes). The server's
// start check multiplies ConnectionsFor of its roles at its pool sizes by
// DISPATCH_CONNECTION_PROCESSES and refuses to start when the product passes
// DISPATCH_CONNECTION_BUDGET (cmd/dispatchd, collectConnectionBudget). Five kinds of connection are
// not in it. One whose statement still runs 15 s after its connection closes leaves its pool then,
// so the pool can open another. A connection whose session-level advisory lock could not be
// released (duty.FreeSessionUnlock, duty.FreeSessionUnlockThenReset), or whose room append could
// not be rolled back, leaves its pool and is closed within 15 s, and until then the pool can open
// another. While a migration runs, the migration runner's lock watch (pgmigrate's
// Locking.watchExec) dials a connection of its own beside the migration's, to read what the
// migration's backend waits for, and closes it when the migration's statement returns. A concurrent
// index build that a stopping worker process leaves running keeps its backend past the process
// (buildOutlivingContext): one for each of the search and owed index builds, each kept to one at a
// time by the key the backend holds, and up to twice DISPATCH_MEANING_GRAPH_BUILD_CPUS for the
// meaning graphs, which MeaningGraphBuildsKey keeps to the builds of one pass. And each migration
// run holds one session of the runs' shared key through its retry pauses (MigrationRunLockKey). So
// a deployment declares the last three to the infra component's connection budget as process kinds
// of their own (otherProcesses): the lock watch once, since one migration runs at a time, the
// outlived builds four times at the default of one graph build CPU, and the shared key's session
// once for each run that can go at one time.
const ConnectionsPerProcess = workerSharedPoolSize + RoomsPoolSize + DocumentChecksPoolSize + roomAppendsPoolSize + healthPoolSize + healthRetirementAllowance + LeasePoolSize + outboxPoolSize + relayPoolSize + compactionPoolSize + textTreePoolSize + registryPoolSize + horizonPoolSize + eventWakesPoolSize + ListenerConnections + HNSWFreezeConnections + IndexBuildConnections + 2*githubGraphQLLanePoolSize

// PoolLimits is how many connections each of a Dispatch process's own pools may hold: the shared
// pool and the separate pools Pool opens on demand (Pool.Sizes). Only a test process given a
// connection budget holds them below what its roles and pool-size settings give (WithPoolBudget,
// ScaledPoolSizes), so that the Dispatch processes a test suite starts fit a test server too small
// for production's. The health probe's pool and retirement allowance, the registry's pool, the
// event wakes' pool, the HNSW freeze's direct connection, the background index builds' pool and the
// listener connections are the same whatever the budget (unscaledConnections), so none of them is
// here.
type PoolLimits struct {
	Shared                int32
	Rooms                 int32
	DocumentChecks        int32
	RoomAppends           int32
	Leases                int32
	Outbox                int32
	Relay                 int32
	Compaction            int32
	TextTrees             int32
	Horizon               int32
	GitHubGraphQLBulk     int32
	GitHubGraphQLTargeted int32
}

// testHooksListenerConnections is the listener connection a process holds beyond
// ListenerConnections in dispatchd-test: the test hooks' fan-out (api/test_hooks_fanout.go). No
// deployment runs dispatchd-test, so ConnectionsPerProcess leaves it out; DISPATCH_TEST_POOL_BUDGET
// applies only to a test process, which runs dispatchd-test, so its budget counts this connection.
const testHooksListenerConnections = 1

// ConnectionsPerTestProcess is the most connections one Dispatch process a test starts opens at
// production's pool sizes: ConnectionsPerProcess and the test hooks' listener
// (testHooksListenerConnections), which dispatchd-test holds. For a production build a test starts
// it is one more than that build opens, an upper bound. It is the smallest connection budget that
// keeps production's sizes (ScaledPoolSizes).
const ConnectionsPerTestProcess = ConnectionsPerProcess + testHooksListenerConnections

// limitKinds is the row of the pool table of each size fields gives, in the same order.
var limitKinds = [...]poolKind{sharedPool, roomsPool, documentChecksPool, roomAppendsPool, leasesPool, outboxPool, relayPool, compactionPool, textTreesPool, horizonPool, githubGraphQLBulkPool, githubGraphQLTargetedPool}

// fields is every size in s, in the order PoolLimits declares them.
func (s *PoolLimits) fields() []*int32 {
	return []*int32{&s.Shared, &s.Rooms, &s.DocumentChecks, &s.RoomAppends, &s.Leases, &s.Outbox, &s.Relay, &s.Compaction, &s.TextTrees, &s.Horizon, &s.GitHubGraphQLBulk, &s.GitHubGraphQLTargeted}
}

func (s effectivePoolSizes) limits() PoolLimits {
	var limits PoolLimits
	for i, size := range limits.fields() {
		*size = int32(s[limitKinds[i]])
	}
	return limits
}
