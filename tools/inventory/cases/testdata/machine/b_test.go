package machine

import (
	"testing"

	machine "github.com/sjawhar/envoy/testmachine"
)

func TestRenamedImport(t *testing.T) {
	machine.Skip(t, "root", "renamed")
}
