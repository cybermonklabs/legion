package store

import "github.com/sjawhar/envoy/oplimit"

var _ = oplimit.Declare(
	oplimit.Count("SharedPoolSize", SharedPoolSize, "Maximum number of connections one Dispatch process opens in the request pool (application_name=dispatch-requests) that serves requests."),
	oplimit.Count("backgroundPoolSize", backgroundPoolSize, "Maximum number of connections in the pool for background loops and the work a request leaves running after its answer (application_name=dispatch-background)."),
	oplimit.Count("livePoolSize", livePoolSize, "Maximum number of connections in the pool for the live-update readers: the event relay and the delivery hub (application_name=dispatch-live)."),
	oplimit.Count("settlementsPoolSize", settlementsPoolSize, "Maximum number of connections in the pool set aside for document settlements (application_name=dispatch-settlements)."),
	oplimit.Count("RoomsPoolSize", RoomsPoolSize, "Maximum number of connections in the pool that loads documents into rooms."),
	oplimit.Count("roomAppendsPoolSize", roomAppendsPoolSize, "Maximum number of connections in the pool that saves document edits from browsers."),
	oplimit.Count("healthPoolSize", healthPoolSize, "Maximum number of connections in the pool for the boot and /healthz probes (application_name=dispatch-health), which check whether Postgres answers and which schema it has."),
	oplimit.Count("LeasePoolSize", LeasePoolSize, "Number of connections in the pool for work that must run on only one server at a time. Each named lease caller and each concurrent caller for an intake or keyword fill hold reserves its own connection. The keyword fill also writes its batches through this pool."),
	oplimit.Count("outboxPoolSize", outboxPoolSize, "Maximum number of connections in the events outbox pool. The outbox uses the pool to read and record events, publish notifications, and take and renew its publisher hold."),
	oplimit.Count("compactionPoolSize", compactionPoolSize, "Maximum number of connections in the pool that reads and writes documents during compaction."),
	oplimit.Count("textTreePoolSize", textTreePoolSize, "Maximum number of connections in the pool that reads stored texts and writes their display trees during the background fill."),
	oplimit.Count("registryPoolSize", registryPoolSize, "Maximum number of connections in the pool a process uses to register and stamp its row in the registry of live server processes."),
	oplimit.Count("horizonPoolSize", horizonPoolSize, "Maximum number of connections in the pool that reads, diagnoses stalls in, and records the event log's safe horizon."),
	oplimit.Count("listenerConnections", listenerConnections, "Maximum number of listener connections one Dispatch process can hold at once outside the shared Postgres pool in production. The delivery hub and event stream relay hold connections only while they have subscribers."),
	oplimit.Count("HNSWFreezeConnections", HNSWFreezeConnections, "Maximum number of direct per-pass HNSW freeze connections, separate from the lease and shared request pools and unscaled at every test budget."),
	oplimit.Count("ConnectionsPerProcess", ConnectionsPerProcess, "Maximum number of Postgres connections one Dispatch process opens. The total includes every pool, the direct HNSW freeze connection and the most listener connections the process can hold at once."),
	oplimit.Count("2 * ConnectionsPerProcess", 2*ConnectionsPerProcess, "Combined number of Postgres connections when two Dispatch processes each reach their connection ceiling."),
	oplimit.Count("listenerConnections - 1", listenerConnections-1, "Maximum number of connections that can wait for Postgres notifications at once. The total excludes the connection that sends cursor notifications."),
)
