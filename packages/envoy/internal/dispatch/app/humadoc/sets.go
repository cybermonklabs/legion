package humadoc

import (
	"github.com/sjawhar/envoy/dispatchops/deliveryrank"
	"github.com/sjawhar/envoy/dispatchops/projectcalls"
	"github.com/sjawhar/envoy/dispatchops/repositories"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// Sets is the operation set of each module whose routes are Huma operations. The document states
// the operations of these sets, and the server refuses to start with one that no handler binds. A
// module adds its line here with its operation package.
func Sets() []*routing.Set {
	return []*routing.Set{
		projectcalls.Operations, repositories.Operations, deliveryrank.Operations,
	}
}
