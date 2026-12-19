package eventtypes

import (
	"testing"

	"github.com/sjawhar/envoy/internal/lint/internal/linttest"
)

// Each package the rule reads is a package of the module: the server whose pass judges it, the
// package that declares model.Event, and the one that declares DispatchEventTypes. Were one moved,
// the rule would judge nothing and pass.
func TestEveryPackageItReadsIsAPackageOfTheModule(t *testing.T) {
	t.Parallel()
	linttest.RequirePackages(t, rootPackage, modelPackage, contractsPackage)
}
