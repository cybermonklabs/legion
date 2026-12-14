package store

import "github.com/sjawhar/envoy/oplimit"

var _ = oplimit.Declare(
	oplimit.Count("SharedPoolSize", SharedPoolSize, "Maximum number of connections one Dispatch process opens in the shared Postgres pool that serves requests."),
)
