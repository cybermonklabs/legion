package docs

import "github.com/sjawhar/envoy/internal/dispatch/graphstore"

// writeVersion is a listed pass that writes through the store's writer.
func writeVersion() {
	graphstore.QueueCaused() // allowed: a listed pass
}

// writeFacts is a listed pass that writes through the store's writer.
func writeFacts() {
	graphstore.Write() // allowed: a listed pass
}
