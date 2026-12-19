package duty

import "github.com/sjawhar/envoy/oplimit"

var _ = oplimit.Declare(
	oplimit.Count("LeasePoolSize", LeasePoolSize, "Number of connections in the pool for work that must run on only one server at a time. Each named lease caller and each concurrent caller for an intake or keyword fill hold reserves its own connection. The keyword fill also writes its batches through this pool."),
)
