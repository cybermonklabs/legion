package gatenames

import (
	"testing"

	"github.com/sjawhar/envoy/internal/lint/internal/linttest"
)

// The package whose comments the rule reads and the server whose pass judges them are packages of
// the module: were one moved, the rule would judge nothing and pass.
func TestEveryPackageItReadsIsAPackageOfTheModule(t *testing.T) {
	t.Parallel()
	linttest.RequirePackages(t, apiPackage, rootPackage)
}
