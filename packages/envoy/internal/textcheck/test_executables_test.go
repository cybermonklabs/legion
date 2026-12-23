package textcheck

import (
	"testing"

	"github.com/sjawhar/envoy/testexec"
)

func TestEveryProgramFileIsWrittenUnderTheForkLock(t *testing.T) {
	t.Parallel()
	testexec.RequireGuarded(t, "../..")
}
