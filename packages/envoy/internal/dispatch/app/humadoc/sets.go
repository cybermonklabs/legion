package humadoc

import (
	"github.com/sjawhar/envoy/dispatchops/references"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// Sets is the operation set of each module whose routes are Huma operations.
func Sets() []*routing.Set { return []*routing.Set{references.Operations} }
