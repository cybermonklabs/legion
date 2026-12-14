package mergebotstore_test

import (
	"testing"

	"github.com/sjawhar/envoy/testparallel"
)

func TestEveryTestCallsParallelOrSaysWhyNot(t *testing.T) {
	t.Parallel()
	testparallel.Require(t, ".")
}
