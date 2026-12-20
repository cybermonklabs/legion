// Package outside calls a writer from outside internal/dispatch and cmd, which the rule does not
// read.
package outside

import "github.com/sjawhar/envoy/internal/dispatch/docs"

// write calls a writer outside the trees the rule reads.
func write(store docs.VersionedStore) error {
	return store.RebuildTx() // allowed: a package outside internal/dispatch and cmd
}
