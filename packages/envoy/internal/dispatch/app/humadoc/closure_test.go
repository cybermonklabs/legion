package humadoc

import (
	"go/build"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/testcheckout"
)

// A program that writes the document or calls an operation is built with all that the declarations reach. depguard sees
// a package's own imports alone, and this follows them from each declaration that this package imports for Sets.
func TestTheDeclarationsReachNeitherTheServerNorAStore(t *testing.T) {
	t.Parallel()
	const module, here = "github.com/sjawhar/envoy/", "internal/dispatch/app/humadoc"
	root := strings.TrimSuffix(testcheckout.Dir(t), filepath.FromSlash(here))
	importsOf := func(folder string) []string {
		t.Helper()
		read, err := build.ImportDir(filepath.Join(root, folder), 0)
		if err != nil {
			t.Fatalf("read the imports of %s: %v", folder, err)
		}
		var imports []string
		for _, path := range read.Imports {
			if path, ours := strings.CutPrefix(path, module); ours {
				imports = append(imports, path)
			}
		}
		return imports
	}
	followed := 0
	for _, declaration := range importsOf(here) {
		if !strings.HasPrefix(declaration, "dispatchops/") {
			continue
		}
		followed++
		reached := map[string]bool{declaration: true}
		for waiting := []string{declaration}; len(waiting) > 0; waiting = waiting[1:] {
			at := waiting[0]
			for _, path := range importsOf(at) {
				if reached[path] {
					continue
				}
				reached[path] = true
				waiting = append(waiting, path)
				switch {
				case path == "internal/dispatch/store", strings.HasPrefix(path, "internal/dispatch/store/"),
					path == "internal/dispatch/api", strings.HasPrefix(path, "internal/dispatch/api/") && path != "internal/dispatch/api/apicode":
					t.Errorf("%s reaches %s, which %s imports", declaration, path, at)
				}
			}
		}
		if !reached["internal/dispatch/platform/routing"] {
			t.Errorf("UNKNOWN: %s declares its operations with platform/routing, and none of the %d packages read imports it", declaration, len(reached))
		}
	}
	if followed == 0 {
		t.Errorf("UNKNOWN: %s imports no declaration, so the imports of none were followed", here)
	}
}
