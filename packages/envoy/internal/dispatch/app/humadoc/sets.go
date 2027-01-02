package humadoc

import (
	"github.com/sjawhar/envoy/dispatchops/broadcasts"
	"github.com/sjawhar/envoy/dispatchops/references"
	"github.com/sjawhar/envoy/dispatchops/relatedsearches"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// Sets is the operation set of each module whose routes are Huma operations. The document states
// the operations of these sets, and the server refuses to start with one that no handler binds. A
// module adds its line here with its operation package.
func Sets() []*routing.Set {
	return []*routing.Set{references.Operations, broadcasts.Operations, relatedsearches.Operations}
}
