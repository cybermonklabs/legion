package results_test

import (
	"testing"

	"github.com/sjawhar/legion/tools/internal/testcheckout"
)

// TestMain runs the tests in the checkout's directory of this package, where ../testdata holds the
// captured shapes as regular files; under Bazel a test starts in its runfiles tree of links.
func TestMain(m *testing.M) {
	testcheckout.Main(m, "main_test.go")
}
