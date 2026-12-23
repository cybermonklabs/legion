package errorbody

import (
	"testing"

	"github.com/sjawhar/envoy/internal/lint/internal/linttest"
	"github.com/sjawhar/envoy/internal/lint/internal/report"
)

// Each package whose writers and literals the rule judges by name is a package of the module,
// packages/envoy, with a non-test Go file, so a package that was moved or deleted fails here: the
// rule would pass by matching nothing there. Which packages it reads, every production package of
// internal/dispatch and no test helper, its testdata holds.
func TestEveryPackageItReadsIsAPackageOfTheModule(t *testing.T) {
	t.Parallel()
	linttest.RequirePackages(t, report.APIPackage, report.APICodePackage, report.APIRefusalPackage, githubapiPackage)
}
