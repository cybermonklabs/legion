package hnswfreeze

import "github.com/sjawhar/envoy/oplimit"

var _ = oplimit.Declare(
	oplimit.Count("Connections", Connections, "Maximum number of direct per-pass HNSW freeze connections, separate from the lease and shared request pools and unscaled at every test budget."),
)
