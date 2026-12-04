package evalsimports

import (
	"os"
	"testing"

	"github.com/sjawhar/envoy/internal/lint/internal/linttest"
)

// The reading and its command are packages of the module, packages/envoy, each with a non-test Go
// file, and each computation the reading is compared with, a package with the packages below it,
// is a directory of the module, so a package that was moved or deleted fails here: the rule
// returns for any package but the reading and its command, and would pass by reading nothing.
func TestEveryPackageItReadsIsAPackageOfTheModule(t *testing.T) {
	t.Parallel()
	linttest.RequirePackages(t, reading, command)
	for _, path := range computations {
		at, ok := linttest.PackageDir(t, path)
		if !ok {
			continue
		}
		if info, err := os.Stat(at); err != nil || !info.IsDir() {
			t.Errorf("the rule names %s as a computation the reading is compared with, which is no directory of the module: %v", path, err)
		}
	}
}
