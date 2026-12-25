//go:build natslive

package markcheck

import (
	"os"
	"testing"

	"github.com/sjawhar/envoy/internal/cmdtest"
)

// TestMain runs the cases through cmdtest, which makes the directory the programs a case builds
// from source (cmdtest.BuildCommand) are written into, and removes it once they end.
func TestMain(m *testing.M) { os.Exit(cmdtest.Main(m)) }
