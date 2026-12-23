package outbox

import "github.com/sjawhar/envoy/oplimit"

var _ = oplimit.Declare(
	oplimit.Count("PoolSize", PoolSize, "Maximum number of connections in the events outbox pool. The outbox uses the pool to read and record events, publish notifications, and take and renew its publisher hold."),
	oplimit.Count("RelayPoolSize", RelayPoolSize, "Maximum number of connections in the delivery relay's pool, which the relay of delivery intents reads, claims and settles through, with the outbox's intent pass and claim renewal that drive it."),
)
