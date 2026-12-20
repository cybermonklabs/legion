// Package outbox publishes the events and records what each delivery copied.
package outbox

import "github.com/sjawhar/envoy/internal/dispatch/graphstore"

// recordBatch records a batch's copies through the store's writer.
func recordBatch(batch any) error { return graphstore.QueueCaused(batch) } // allowed: a listed site
