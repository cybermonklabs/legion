package docs

import store "github.com/sjawhar/envoy/internal/dispatch/graphstore"

// viaAnotherName writes through the store's writer under another name of its package.
func viaAnotherName() {
	store.QueueCaused() // want `^indexwriters: docs/renamed\.go#viaAnotherName writes "graphstore\.QueueCaused" and is in no register of the index passes \(indexwriters\.IndexPasses\); it reads neither side of a projection: say what it reads, so a reader can tell a writer from a repair$`
}
