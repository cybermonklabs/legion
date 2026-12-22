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
