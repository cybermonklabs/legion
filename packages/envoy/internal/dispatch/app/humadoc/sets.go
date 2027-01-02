package humadoc

import (
	"github.com/sjawhar/envoy/dispatchops/agents"
	"github.com/sjawhar/envoy/dispatchops/askcounts"
	"github.com/sjawhar/envoy/dispatchops/knownsessions"
	"github.com/sjawhar/envoy/dispatchops/priorities"
	"github.com/sjawhar/envoy/dispatchops/speccheckresults"
	"github.com/sjawhar/envoy/dispatchops/supersessions"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// Sets is the operation set of each module whose routes are Huma operations. The document states
// the operations of these sets, and the server refuses to start with one that no handler binds. A
// module adds its line here with its operation package.
func Sets() []*routing.Set {
	return []*routing.Set{agents.Operations, askcounts.Operations, knownsessions.Operations, priorities.Operations, speccheckresults.Operations, supersessions.Operations}
}
