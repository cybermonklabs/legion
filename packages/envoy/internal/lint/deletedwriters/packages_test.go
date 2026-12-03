package deletedwriters

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// Each package the rule reads, docs and pmdoc, is a package of the module, packages/envoy, with a
// non-test Go file, so a package that was moved or deleted fails here: the rule returns for any
// other package, and would pass by reading nothing.
func TestEveryPackageItReadsIsAPackageOfTheModule(t *testing.T) {
	t.Parallel()
	for _, path := range []string{docsPackage, pmdocPackage} {
		within, ok := strings.CutPrefix(path, "github.com/sjawhar/envoy/")
		if !ok {
			t.Errorf("the rule reads %s, which is no package of the module", path)
			continue
		}
		entries, err := os.ReadDir(filepath.Join("..", "..", "..", filepath.FromSlash(within)))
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
}
