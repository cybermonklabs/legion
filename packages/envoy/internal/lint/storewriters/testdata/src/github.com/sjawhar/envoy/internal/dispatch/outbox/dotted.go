package outbox

import . "github.com/sjawhar/envoy/internal/dispatch/graphstore"

// dotted names a writer bare through a dot import.
func dotted(batch any) error {
	return QueueWrite(batch) // want `^storewriters: outbox/dotted\.go#dotted writes the store \(graphstore\.QueueWrite at `
}
