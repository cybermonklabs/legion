package fixtureimports

import (
	"testing"

	"github.com/sjawhar/envoy/internal/lint/internal/linttest"
)

// The server whose pass judges the rule is a package of the module: were it moved, the rule
// would judge nothing and pass.
func TestEveryPackageItReadsIsAPackageOfTheModule(t *testing.T) {
	t.Parallel()
	linttest.RequirePackages(t, serverPackage)
}
