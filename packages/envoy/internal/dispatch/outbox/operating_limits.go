package outbox

import "github.com/sjawhar/envoy/oplimit"

var _ = oplimit.Declare(
	oplimit.Count("PoolSize", PoolSize, "Maximum number of connections in the events outbox pool. The outbox uses the pool to read and record events, publish notifications, and take and renew its publisher hold."),
)
