package errorbody

import (
	"testing"

	"github.com/sjawhar/envoy/internal/lint/internal/linttest"
)

// Each package the rule names, whose writers and literals it judges by name (api's WriteJSON and
// writeBody, apicode's types, apirefusal's writer and githubapi's proxy), is a package of the
// module, packages/envoy, with a non-test Go file, so a package that was moved or deleted fails
// here: the rule would pass by matching nothing there. Which packages it reads, every production
// package of internal/dispatch and no test helper, its testdata holds.
func TestEveryPackageItReadsIsAPackageOfTheModule(t *testing.T) {
	t.Parallel()
	linttest.RequirePackages(t, apiPackage, apicodePackage, apirefusalPackage, githubapiPackage)
}
