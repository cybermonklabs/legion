package errortext

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/lint/errorbody"
	"github.com/sjawhar/envoy/internal/lint/internal/linttest"
)

func TestEveryPackageItReadsIsAPackageOfTheModule(t *testing.T) {
	t.Parallel()
	root, ok := linttest.PackageDir(t, strings.TrimSuffix(dispatchPrefix, "/"))
	if !ok {
		return
	}
	var production, fixture bool
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || !d.IsDir() || path == root {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		pkg := dispatchPrefix + filepath.ToSlash(rel)
		if strings.HasSuffix(d.Name(), "test") {
			fixture = true
			if errorbody.ReadsPackage(pkg) || errorbody.ReadsPackage(pkg+"/child") {
				t.Errorf("reads test helper %s or its descendant", pkg)
			}
			return fs.SkipDir
		}
		entries, err := os.ReadDir(path)
		if err != nil {
			return err
		}
		for _, e := range entries {
			// Not Type().IsRegular(): Bazel's runfiles hold each file as a symlink.
			if !e.IsDir() && strings.HasSuffix(e.Name(), ".go") && !strings.HasSuffix(e.Name(), "_test.go") {
				production = true
				if !errorbody.ReadsPackage(pkg) {
					t.Errorf("does not read Dispatch package %s", pkg)
				}
				break
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if !production || !fixture {
		t.Fatalf("walk found production packages: %v, test helpers: %v", production, fixture)
	}
}
