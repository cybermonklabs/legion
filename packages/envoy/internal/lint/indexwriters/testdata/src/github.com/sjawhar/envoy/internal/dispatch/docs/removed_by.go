package docs

import "github.com/sjawhar/envoy/internal/dispatch/graphstore"

// queueRemovals is a listed pass that writes through the store's writer.
func queueRemovals() {
	graphstore.QueueCaused() // allowed: a listed pass
}
