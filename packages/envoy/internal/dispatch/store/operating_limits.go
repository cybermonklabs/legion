package store

import "github.com/sjawhar/envoy/oplimit"

var _ = oplimit.Declare(
	oplimit.Count("sharedPoolSize", sharedPoolSize, "Maximum number of connections one Dispatch process opens in the shared Postgres pool that serves requests."),
	oplimit.Count("2 * githubGraphQLLanePoolSize", 2*githubGraphQLLanePoolSize, "Combined number of Postgres connections reserved for GitHub GraphQL slots. Bulk and targeted reads have separate pools of equal size."),
	oplimit.Count("RoomsPoolSize", RoomsPoolSize, "Maximum number of connections in the pool that loads documents into rooms."),
	oplimit.Count("roomAppendsPoolSize", roomAppendsPoolSize, "Maximum number of connections in the pool that saves document edits from browsers."),
	oplimit.Count("healthPoolSize", healthPoolSize, "Maximum number of active connections in the pool for the boot, /readyz, /healthz and shutdown probes (application_name=dispatch-health), which check whether Postgres answers and which schema it has."),
	oplimit.Count("healthRetirementAllowance", healthRetirementAllowance, "Maximum number of retired health connections allowed to finish closing on Postgres while the health pool opens a replacement."),
	oplimit.Count("LeasePoolSize", LeasePoolSize, "Number of connections in the pool for work that must run on only one server at a time. Each named lease caller and each concurrent caller for an intake or keyword fill hold reserves its own connection. The keyword fill also writes its batches through this pool."),
	oplimit.Count("outboxPoolSize", outboxPoolSize, "Maximum number of connections in the events outbox pool. The outbox uses the pool to read and record events, publish notifications, and take and renew its publisher hold."),
	oplimit.Count("relayPoolSize", relayPoolSize, "Maximum number of connections in the delivery relay's pool, which the relay of delivery intents reads, claims and settles through, with the outbox's intent pass and claim renewal that drive it."),
	oplimit.Count("compactionPoolSize", compactionPoolSize, "Maximum number of connections in the pool that reads and writes documents during compaction."),
	oplimit.Count("textTreePoolSize", textTreePoolSize, "Maximum number of connections in the pool that reads stored texts and writes their display trees during the background fill."),
	oplimit.Count("registryPoolSize", registryPoolSize, "Maximum number of connections in the pool a process uses to register and stamp its row in the registry of live server processes."),
	oplimit.Count("horizonPoolSize", horizonPoolSize, "Maximum number of connections in the pool that reads, diagnoses stalls in, and records the event log's safe horizon."),
	oplimit.Count("ListenerConnections", ListenerConnections, "Maximum number of listener connections one Dispatch process can hold at once outside the shared Postgres pool in production. The delivery hub and event stream relay hold connections only while they have subscribers."),
	oplimit.Count("HNSWFreezeConnections", HNSWFreezeConnections, "Maximum number of direct per-pass HNSW freeze connections, separate from the lease and shared request pools and unscaled at every test budget."),
	oplimit.Count("ConnectionsPerProcess", ConnectionsPerProcess, "Maximum number of Postgres backends one Dispatch process opens. The total includes every pool, the health retirement allowance, the direct HNSW freeze connection and the most listener connections the process can hold at once. It leaves out three kinds of connection: the migration run key's and the lock watch's, which a process holds only while it migrates a pending version, before it serves, and the backend of a concurrent index build that a stopping process leaves running, at most one for each of the search, meaning-vector and owed index builds."),
	oplimit.Count("2 * ConnectionsPerProcess", 2*ConnectionsPerProcess, "Combined number of Postgres connections when two Dispatch processes each reach their connection ceiling."),
	oplimit.Count("ListenerConnections - 1", ListenerConnections-1, "Maximum number of connections that can wait for Postgres notifications at once. The total excludes the connection that sends cursor notifications."),
	oplimit.Count("LargeTableBytes", int(LargeTableBytes), "Largest table, in bytes of pg_total_relation_size summed over a partitioned table's partitions, on which a migration run builds a marked index build in the release path and the boot builds the search indexes before it serves. A larger table's marked build is recorded as owed and built by the background job; its search indexes are built by a background task while the process serves."),
	oplimit.Duration("SmallIndexBuildBudget", SmallIndexBuildBudget, "Wall time that one migration run of a store opened with the index build budget gives all its marked index builds of tables at or below LargeTableBytes. A small build still running at its end is cancelled and recorded as owed, and each later small build of the run is recorded as owed at once; the background job builds each."),
)
