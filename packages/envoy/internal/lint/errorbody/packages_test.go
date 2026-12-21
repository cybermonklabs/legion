package errorbody

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/lint/internal/linttest"
)

// Hold the scope rule to the module's actual package tree, including nested
// test helpers that contain ordinary Go source.
func TestEveryPackageItReadsIsAPackageOfTheModule(t *testing.T) {
	t.Parallel()
	moduleDispatch := strings.TrimSuffix(dispatchPrefix, "/")
	root, ok := linttest.PackageDir(t, moduleDispatch)
	if !ok {
		return
	}
	production, fixtures := 0, 0
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || !entry.IsDir() || path == root {
			return err
		}
		relative, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		importPath := dispatchPrefix + filepath.ToSlash(relative)
		excluded := false
		for _, dir := range strings.Split(relative, string(filepath.Separator)) {
			excluded = excluded || strings.HasSuffix(dir, "test")
		}
		if excluded {
			fixtures++
			if ReadsPackage(importPath) {
				t.Errorf("reads the test helper %s", importPath)
			}
			return nil
		}
		files, err := os.ReadDir(path)
		if err != nil {
			return err
		}
		for _, file := range files {
			// Not Type().IsRegular(): Bazel's runfiles hold each file as a symlink.
			if !file.IsDir() && strings.HasSuffix(file.Name(), ".go") && !strings.HasSuffix(file.Name(), "_test.go") {
				production++
				if !ReadsPackage(importPath) {
					t.Errorf("does not read the Dispatch package %s", importPath)
				}
				break
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if production == 0 || fixtures == 0 {
		t.Fatalf("walk found %d production packages and %d fixture directories", production, fixtures)
	}
}
