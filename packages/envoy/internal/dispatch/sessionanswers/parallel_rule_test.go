package sessionanswers

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/testparallel"
)

func TestEveryTestCallsParallelOrSaysWhyNot(t *testing.T) {
	t.Parallel()
	testparallel.Require(t, ".")
}
