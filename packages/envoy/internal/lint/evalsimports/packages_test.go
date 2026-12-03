package evalsimports

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// The reading and its command are packages of the module, packages/envoy, each with a non-test Go
// file, and each computation the reading is compared with, a package with the packages below it,
// is a directory of the module, so a package that was moved or deleted fails here: the rule
// returns for any package but the reading and its command, and would pass by reading nothing.
func TestEveryPackageItReadsIsAPackageOfTheModule(t *testing.T) {
	t.Parallel()
	dir := func(path string) (string, bool) {
		within, ok := strings.CutPrefix(path, module)
		if !ok {
			t.Errorf("the rule names %s, which is no package of the module", path)
		}
		return filepath.Join("..", "..", "..", filepath.FromSlash(within)), ok
	}
	for _, path := range []string{reading, command} {
		at, ok := dir(path)
		if !ok {
			continue
		}
		entries, err := os.ReadDir(at)
		if err != nil {
			t.Errorf("the rule reads %s, which is no directory of the module: %v", path, err)
			continue
		}
		if !slices.ContainsFunc(entries, func(entry os.DirEntry) bool {
			return entry.Type().IsRegular() && strings.HasSuffix(entry.Name(), ".go") && !strings.HasSuffix(entry.Name(), "_test.go")
		}) {
			t.Errorf("the rule reads %s, whose directory holds no non-test Go file", path)
		}
	}
	for _, path := range computations {
		at, ok := dir(path)
		if !ok {
			continue
		}
		if info, err := os.Stat(at); err != nil || !info.IsDir() {
			t.Errorf("the rule names %s as a computation the reading is compared with, which is no directory of the module: %v", path, err)
		}
	}
}
