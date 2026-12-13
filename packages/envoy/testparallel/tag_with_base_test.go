package testparallel

import (
	"strings"
	"testing"
)

// RequireTag reads a file whose constraint joins the tag with testhooks, the envoy module's base
// tag, in either order, as a file of the tag, since the configured planner's tag filter
// (configurations.TaggedFilter in tools/bazelci) selects
// `//go:build <tag> && testhooks` and `//go:build testhooks && <tag>` beside `//go:build <tag>`:
// every go test of the module passes -tags testhooks beside its own tag. It names each test of such
// a file that breaks the rule, and passes such a file whose every test keeps it.
func TestRequireTagReadsTheTagJoinedWithTheBaseTag(t *testing.T) {
	t.Parallel()
	for _, shape := range []string{"twobuild && testhooks", "testhooks && twobuild"} {
		broken := &failures{TB: t}
		RequireTag(broken, plant(t, map[string]string{
			"twobuild_test.go": "//go:build " + shape + "\n\npackage tagged\n\nimport \"testing\"\n\nfunc TestJoinedSerial(t *testing.T) {}\n\nfunc TestJoinedKeepsParallel(t *testing.T) {\n\tt.Parallel()\n}\n",
		}), "twobuild")
		if len(broken.reported) != 1 || !strings.Contains(broken.reported[0], "twobuild_test.go:7 TestJoinedSerial") || strings.Contains(broken.reported[0], "Keeps") {
			t.Errorf("RequireTag on a file under //go:build %s with one serial test reported %q, want one failure naming twobuild_test.go:7 TestJoinedSerial alone", shape, broken.reported)
		}

		kept := &failures{TB: t}
		RequireTag(kept, plant(t, map[string]string{
			"twobuild_test.go": "//go:build " + shape + "\n\npackage tagged\n\nimport \"testing\"\n\nfunc TestJoinedKeepsParallel(t *testing.T) {\n\tt.Parallel()\n}\n",
		}), "twobuild")
		if len(kept.reported) != 0 {
			t.Errorf("RequireTag on a file under //go:build %s whose every test keeps the rule reported %q, want nothing", shape, kept.reported)
		}
	}
}
