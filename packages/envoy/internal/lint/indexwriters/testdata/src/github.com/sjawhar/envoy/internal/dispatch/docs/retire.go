package docs

import "github.com/sjawhar/envoy/internal/dispatch/graphstore"

// retireDocument is a listed pass that writes through the store's writer.
func retireDocument() {
	graphstore.QueueCaused() // allowed: a listed pass
}

// writeRetiredNode is a listed pass that writes through the store's writer.
func writeRetiredNode() {
	graphstore.Write() // allowed: a listed pass
}
