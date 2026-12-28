package middle // want package:"reaches github.com/sjawhar/envoy/internal/dispatch/store github.com/sjawhar/envoy/internal/dispatch/store/storetest"

import "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"

// Seed opens a store.
func Seed() any { return storetest.Open() }
