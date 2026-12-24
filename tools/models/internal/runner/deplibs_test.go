package runner

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func dependentLibrarySections(t testing.TB, path string) int {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	_, n, err := withoutDependentLibraries(data)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func TestTheGoLinkGetsArchivesWithoutDependentLibraries(t *testing.T) {
	root := t.TempDir()
	lake, toolchain := filepath.Join(root, "lean", ".lake", "build", "cgo"), filepath.Join(root, "toolchain")
	named := filepath.Join(toolchain, "libnamed.a")
	plain := filepath.Join(toolchain, "libplain.a")
	file(t, root, "lean/.lake/build/cgo/include/answer.h", "#define ANSWER 42\n")
	file(t, root, "lean/.lake/build/cgo/libdirect.a", string(archive(t, "direct.o", dataObject(t, "direct", 1, "pthread"), "direct")))
	file(t, root, "lean/.lake/build/cgo/libclean.a", string(archive(t, "clean.o", dataObject(t, "clean", 1, ""), "clean")))
	file(t, root, "toolchain/libnamed.a", string(archive(t, "named.o", dataObject(t, "named", 1, "rt"), "named")))
	file(t, root, "toolchain/libplain.a", string(archive(t, "plain.o", dataObject(t, "plain", 1, ""), "plain")))
	file(t, root, "lean/.lake/build/cgo/libmodel.a", fmt.Sprintf("GROUP ( %s %s -lm )\n", named, plain))
	original := map[string]string{named: contents(t, named), plain: contents(t, plain)}

	dest := filepath.Join(root, "go", "lean", ".lake", "build", "cgo")
	if err := linkableCgo(lake, dest); err != nil {
		t.Fatal(err)
	}
	if got := dependentLibrarySections(t, filepath.Join(lake, "libdirect.a")); got != 1 {
		t.Fatalf("the fixture's direct archive has %d dependent-library sections, want 1", got)
	}
	if got := dependentLibrarySections(t, filepath.Join(dest, "libdirect.a")); got != 0 {
		t.Errorf("the Go link's direct archive still has %d dependent-library sections", got)
	}
	for _, name := range []string{"include", "libclean.a"} {
		if target, err := os.Readlink(filepath.Join(dest, name)); err != nil || target != filepath.Join(lake, name) {
			t.Errorf("%s: link %q, %v; want a link to Lake's %s", name, target, err, name)
		}
	}
	script := contents(t, filepath.Join(dest, "libmodel.a"))
	var copied string
	if _, err := fmt.Sscanf(script, "GROUP ( %s ", &copied); err != nil || filepath.Dir(copied) != filepath.Join(dest, linkableArchives) {
		t.Fatalf("script %q names %q, want a copy under the Go link's cgo directory", script, copied)
	}
	if want := fmt.Sprintf("GROUP ( %s %s -lm )\n", copied, plain); script != want {
		t.Errorf("script %q, want %q", script, want)
	}
	if got := dependentLibrarySections(t, copied); got != 0 {
		t.Errorf("the copy of the named archive still has %d dependent-library sections", got)
	}
	for path, before := range original {
		if contents(t, path) != before {
			t.Errorf("%s changed", path)
		}
	}

	if err := linkableCgo(lake, lake); err != nil {
		t.Fatal(err)
	}
	if got := dependentLibrarySections(t, filepath.Join(lake, "libdirect.a")); got != 0 {
		t.Errorf("in place, the direct archive still has %d dependent-library sections", got)
	}
	if contents(t, named) != original[named] {
		t.Error("in place, the toolchain's archive changed")
	}
}
