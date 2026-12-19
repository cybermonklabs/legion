package lib_test // want `roots: root holding internal/lib`

import (
	"testing"

	"github.com/sjawhar/envoy/internal/lib"
)

func TestAppendOutside(t *testing.T) { lib.Append() }
