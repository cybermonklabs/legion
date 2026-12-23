package store

import "github.com/sjawhar/envoy/oplimit"

var _ = oplimit.Declare(
	oplimit.Count("HealthRetirementAllowance", HealthRetirementAllowance, "Maximum number of retired health connections allowed to finish closing on Postgres while the health pool opens a replacement."),
	oplimit.Count("SharedPoolSize", SharedPoolSize, "Maximum number of connections one Dispatch process opens in the shared Postgres pool that serves requests."),
)
