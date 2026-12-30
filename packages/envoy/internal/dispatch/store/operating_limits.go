package store

import "github.com/sjawhar/envoy/oplimit"

var _ = oplimit.Declare(
	oplimit.Count("sharedPoolSize", sharedPoolSize, "Default maximum number of connections one Dispatch process opens in the shared Postgres pool that serves requests (DISPATCH_POOL_SIZE_SHARED)."),
	oplimit.Count("2 * githubGraphQLLanePoolSize", 2*githubGraphQLLanePoolSize, "Combined number of Postgres connections reserved for GitHub GraphQL slots. Bulk and targeted reads have separate pools of equal size."),
	oplimit.Count("RoomsPoolSize", RoomsPoolSize, "Default maximum number of connections in the pool that loads documents into rooms (DISPATCH_POOL_SIZE_ROOMS)."),
	oplimit.Count("DocumentChecksPoolSize", DocumentChecksPoolSize, "Number of connections in the document checks' pool, a fixed pool of each process, on which a read of a document asks for its stored head and fetches the stored edits that an open document lacks. No load of a whole document uses it. As many reads that fetch such edits decode them at one time."),
	oplimit.Count("roomAppendsPoolSize", roomAppendsPoolSize, "Default maximum number of connections in the pool that saves document edits from browsers (DISPATCH_POOL_SIZE_ROOM_APPENDS)."),
	oplimit.Count("healthPoolSize", healthPoolSize, "Maximum number of active connections in the pool for the boot, /readyz, /healthz and shutdown probes (application_name=dispatch-health), which check whether Postgres answers and which schema it has."),
	oplimit.Count("healthRetirementAllowance", healthRetirementAllowance, "Maximum number of retired health connections allowed to finish closing on Postgres while the health pool opens a replacement."),
	oplimit.Count("LeasePoolSize", LeasePoolSize, "Number of connections in the pool for work that must run on only one server at a time, in a process running all roles at the default size (DISPATCH_POOL_SIZE_LEASES, at least the lease callers the process's roles declare). Each named lease caller and each concurrent caller for an intake, keyword fill, search upkeep or embedding queue hold reserves its own connection. The keyword fill also writes its batches through this pool."),
	oplimit.Count("outboxPoolSize", outboxPoolSize, "Default maximum number of connections in the events outbox pool (DISPATCH_POOL_SIZE_OUTBOX). The outbox uses the pool to read and record events, publish notifications, and take and renew its publisher hold."),
	oplimit.Count("relayPoolSize", relayPoolSize, "Number of connections in the delivery relay's pool, a fixed pool of each process whose roles include worker, which the relay of delivery intents reads, claims and settles through, with the outbox's intent pass and claim renewal that drive it."),
	oplimit.Count("compactionPoolSize", compactionPoolSize, "Default maximum number of connections in the pool that reads and writes documents during compaction (DISPATCH_POOL_SIZE_COMPACTION)."),
	oplimit.Count("textTreePoolSize", textTreePoolSize, "Default maximum number of connections in the pool that reads stored texts and writes their display trees during the background fill (DISPATCH_POOL_SIZE_TEXT_TREES)."),
	oplimit.Count("registryPoolSize", registryPoolSize, "Maximum number of connections in the pool a process uses to register and stamp its row in the registry of live server processes."),
	oplimit.Count("horizonPoolSize", horizonPoolSize, "Default maximum number of connections in the pool that reads, diagnoses stalls in, and records the event log's safe horizon (DISPATCH_POOL_SIZE_EVENT_HORIZON)."),
	oplimit.Count("eventWakesPoolSize", eventWakesPoolSize, "Number of connections in each process's fixed pool through which it reads how far the event log has come and wakes its readers."),
	oplimit.Count("ListenerConnections", ListenerConnections, "Maximum number of listener connections one Dispatch process running all roles can hold at once outside the shared Postgres pool in production. The event stream relay holds its connection only while it has subscribers."),
	oplimit.Count("HNSWFreezeConnections", HNSWFreezeConnections, "Maximum number of direct per-pass HNSW freeze connections, separate from the lease and shared request pools and unscaled at every test budget. Only a process whose roles include worker opens it."),
	oplimit.Count("ConnectionsPerProcess", ConnectionsPerProcess, "Maximum number of Postgres backends one Dispatch process running all roles opens at the default pool sizes. The total includes every pool, the health retirement allowance, the direct HNSW freeze connection and the most listener connections the process can hold at once."),
	oplimit.Count("2 * ConnectionsPerProcess", 2*ConnectionsPerProcess, "Combined number of Postgres connections when two Dispatch processes running all roles at the default pool sizes each reach their connection ceiling."),
	oplimit.Duration("IdleTransactionTimeout", IdleTransactionTimeout, "Maximum time a Postgres session of Dispatch can sit idle inside a transaction before Postgres ends the session, which rolls the transaction back and frees its locks. A transaction that waits longer for something outside Postgres sets its own limit."),
	oplimit.Count("ListenerConnections - 1", ListenerConnections-1, "Maximum number of connections that can wait for Postgres notifications at once. The total excludes the connection that sends cursor notifications."),
)
