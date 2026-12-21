package deletedwriters

import (
	"testing"

	"github.com/sjawhar/envoy/internal/lint/internal/linttest"
)

// Each package the rule reads, docs and pmdoc, is a package of the module, packages/envoy, with a
// non-test Go file, so a package that was moved or deleted fails here: the rule returns for any
// other package, and would pass by reading nothing.
func TestEveryPackageItReadsIsAPackageOfTheModule(t *testing.T) {
	t.Parallel()
	linttest.RequirePackages(t, docsPackage, pmdocPackage)
}
