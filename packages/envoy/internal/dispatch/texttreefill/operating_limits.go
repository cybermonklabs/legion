package texttreefill

import "github.com/sjawhar/envoy/oplimit"

var _ = oplimit.Declare(
	oplimit.Count("PoolSize", PoolSize, "Maximum number of connections in the pool that reads stored texts and writes their display trees during the background fill."),
)
