// Command specgraphcheck opens a store, and as a main package, which nothing imports, exports no
// fact of the refused packages it reaches.
package main // allowed: a main package exports no fact

import "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"

func main() { _ = storetest.Open() }
