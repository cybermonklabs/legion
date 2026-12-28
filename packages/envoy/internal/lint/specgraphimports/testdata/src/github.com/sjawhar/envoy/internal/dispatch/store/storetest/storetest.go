package storetest // want package:"reaches github.com/sjawhar/envoy/internal/dispatch/store github.com/sjawhar/envoy/internal/dispatch/store/storetest"

import "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"

// Open opens a store.
func Open() *store.Store { return nil }
