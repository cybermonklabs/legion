package testcheckout

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/testwait"
)

func Main(m *testing.M, file string) {
	self, err := filepath.EvalSymlinks(file)
	if err == nil {
		err = os.Chdir(filepath.Dir(self))
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "run in the checkout's directory of the package:", err)
		os.Exit(1)
	}
	os.Exit(testwait.Run(m))
}
