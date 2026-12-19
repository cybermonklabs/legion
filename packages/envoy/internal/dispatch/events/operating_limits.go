package events

import "github.com/sjawhar/envoy/oplimit"

var _ = oplimit.Declare(
	oplimit.Count("HorizonPoolSize", HorizonPoolSize, "Maximum number of connections in the pool that reads, diagnoses stalls in, and records the event log's safe horizon."),
)
