package humadoc

import (
	"go/build"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/testcheckout"
)

// A program that writes the document or calls an operation is built with all that the declarations reach. depguard sees
// a package's own imports alone, and this follows them from each declaration that stands here.
func TestTheDeclarationsReachNeitherTheServerNorAStore(t *testing.T) {
	t.Parallel()
	const module = "github.com/sjawhar/envoy/"
	root := strings.TrimSuffix(testcheckout.Dir(t), filepath.FromSlash("internal/dispatch/app/humadoc"))
	for _, declaration := range []string{"dispatchops/people"} {
		reached := map[string]bool{declaration: true}
		for waiting := []string{declaration}; len(waiting) > 0; waiting = waiting[1:] {
			at := waiting[0]
			read, err := build.ImportDir(filepath.Join(root, at), 0)
			if err != nil {
				t.Fatalf("%s: read the imports of %s: %v", declaration, at, err)
			}
			for _, path := range read.Imports {
				path, ours := strings.CutPrefix(path, module)
				if !ours || reached[path] {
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
}
