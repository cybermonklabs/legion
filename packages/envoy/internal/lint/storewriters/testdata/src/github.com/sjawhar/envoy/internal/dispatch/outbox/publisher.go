// Package outbox publishes the events and records what each delivery copied.
package outbox

import gs "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"

// recordBatch records a batch's copies through the store's writer.
func recordBatch(batch any) error {
	return gs.QueueCaused(batch) // allowed: a listed site, its writer named through another name of the package
}
