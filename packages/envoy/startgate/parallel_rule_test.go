<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
package startgate

import (
	"testing"

	"github.com/sjawhar/envoy/testparallel"
)

// TestEveryTestCallsParallelOrSaysWhyNot holds the package's tests to the rule of a package whose
// tests run beside each other (testparallel.Require; docs/testing/a-test-in-a-package-whose-tests-run-beside-each-other.md, "A test in a package whose
// tests run beside each other"). It reads every test file of this directory, the natslive one too.
func TestEveryTestCallsParallelOrSaysWhyNot(t *testing.T) {
	t.Parallel()
	testparallel.Require(t, ".")
}
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
=======
package startgate

import (
	"testing"

	"github.com/sjawhar/envoy/testparallel"
)

// TestEveryTestCallsParallelOrSaysWhyNot holds the package's tests to the rule of a package whose
// tests run beside each other (testparallel.Require; docs/testing.md, "A test in a package whose
// tests run beside each other"). It reads every test file of this directory, the natslive one too.
func TestEveryTestCallsParallelOrSaysWhyNot(t *testing.T) {
	t.Parallel()
	testparallel.Require(t, ".")
}
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
