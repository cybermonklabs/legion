// Package testcheckout runs a package's tests in the checkout's directory of that package.
package testcheckout

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/sjawhar/envoy/testwait"
)

// Main runs m in the directory that file, a file of the test's own package, resolves to, and
// exits with m's result; a TestMain calls it. Under go test that is the directory the test starts
// in. Under Bazel a test starts in its runfiles tree, a tree of links to its target's files, and
// file's link resolves to the checkout's copy of the package.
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
