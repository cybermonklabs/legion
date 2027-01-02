package humadoc

<<<<<<< add6ffa9a1cb7062b96f32bae714168e48bde5b7
import "github.com/sjawhar/envoy/internal/dispatch/platform/routing"
=======
import (
	"github.com/sjawhar/envoy/dispatchops/issueacts"
	"github.com/sjawhar/envoy/dispatchops/priorities"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)
>>>>>>> 01c8364047e2c069a65cf9a0fbb71e760bce0251

// Sets is the operation set of each module whose routes are Huma operations. The document states
// the operations of these sets, and the server refuses to start with one that no handler binds. A
// module adds its line here with its operation package.
<<<<<<< add6ffa9a1cb7062b96f32bae714168e48bde5b7
func Sets() []*routing.Set { return nil }
=======
func Sets() []*routing.Set { return []*routing.Set{issueacts.Operations, priorities.Operations} }
>>>>>>> 01c8364047e2c069a65cf9a0fbb71e760bce0251
