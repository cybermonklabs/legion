package processes

import "github.com/sjawhar/envoy/oplimit"

var _ = oplimit.Declare(
	oplimit.Count("HealthPoolSize", HealthPoolSize, "Maximum number of connections in the pool for the boot and /healthz probes (application_name=dispatch-health), which check whether Postgres answers and which schema it has."),
	oplimit.Count("RegistryPoolSize", RegistryPoolSize, "Maximum number of connections in the pool a process uses to register and stamp its row in the registry of live server processes."),
	oplimit.Duration("HeartbeatInterval", HeartbeatInterval, "Default interval at which a process stamps its registry row, even while it refuses a restart. A test boot with DISPATCH_TEST_PROCESS_HEARTBEAT uses that setting instead of this interval. A process waiting for admission retries at the same interval."),
	oplimit.Duration("LiveWindow", LiveWindow, "Default maximum age of a heartbeat, measured by the database clock, for a registry row to count as live. This includes rows left by killed processes and the liveness check for CI passes. The starting process allows this window for a refusing row to lapse. It can retry for a further heartbeat interval before it exits. The server also checks its writable document sockets at this interval. A test boot with DISPATCH_TEST_PROCESS_HEARTBEAT sets this window to three times the configured heartbeat interval."),
	oplimit.Duration("LiveWindow + HeartbeatInterval", LiveWindow+HeartbeatInterval, "Default maximum wait to register after the registry refuses a restart, such as after a kill. The new process allows the live window for the old row to lapse and a further heartbeat interval to retry. If the refusing process stays live, the new process returns the refusal."),
)
