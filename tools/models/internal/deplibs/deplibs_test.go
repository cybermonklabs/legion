package deplibs

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/models/internal/deplibs/deplibstest"
)

func file(t *testing.T, root, name, data string) {
	t.Helper()
	path := filepath.Join(root, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
}

func contents(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func dependentLibrarySections(t testing.TB, path string) int {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	n, err := RetypeArchive(data)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func changedRuns(before, after []byte) [][2]int {
	var runs [][2]int
	for i := range before {
		if before[i] == after[i] {
			continue
		}
		if len(runs) > 0 && runs[len(runs)-1][1] == i {
			runs[len(runs)-1][1] = i + 1
			continue
		}
		runs = append(runs, [2]int{i, i + 1})
	}
	return runs
}

func TestTheGoLinkGetsArchivesWithoutDependentLibraries(t *testing.T) {
	root := t.TempDir()
	lake, toolchain := filepath.Join(root, "lean", ".lake", "build", "cgo"), filepath.Join(root, "toolchain")
	named := filepath.Join(toolchain, "libnamed.a")
	plain := filepath.Join(toolchain, "libplain.a")
	linked := filepath.Join(toolchain, "liblinked.a")
	odd := append(deplibstest.DataObject(t, "second", 2, "rt"), 0)
	file(t, root, "lean/.lake/build/cgo/include/answer.h", "#define ANSWER 42\n")
	file(t, root, "lean/.lake/build/cgo/libdirect.a", string(deplibstest.Archive(t, deplibstest.Member{Name: "first.o", Symbol: "first", Object: deplibstest.DataObject(t, "first", 1, "pthread")}, deplibstest.Member{Name: "second.o", Symbol: "second", Object: odd})))
	file(t, root, "lean/.lake/build/cgo/libclean.a", string(deplibstest.Archive(t, deplibstest.Member{Name: "clean.o", Symbol: "clean", Object: deplibstest.DataObject(t, "clean", 1, "")})))
	file(t, root, "toolchain/libnamed.a", string(deplibstest.Archive(t, deplibstest.Member{Name: "named.o", Symbol: "named", Object: deplibstest.DataObject(t, "named", 1, "rt")})))
	file(t, root, "toolchain/libplain.a", string(deplibstest.Archive(t, deplibstest.Member{Name: "plain.o", Symbol: "plain", Object: deplibstest.DataObject(t, "plain", 1, "")})))
	file(t, root, "toolchain/liblinked.a", string(deplibstest.Archive(t, deplibstest.Member{Name: "linked.o", Symbol: "linked", Object: deplibstest.DataObject(t, "linked", 1, "dl")})))
	if err := os.Symlink(linked, filepath.Join(lake, "liblinked.a")); err != nil {
		t.Fatal(err)
	}
	file(t, root, "lean/.lake/build/cgo/libmodel.a", fmt.Sprintf("GROUP ( %s %s -lm )\n", named, plain))
	original := map[string]string{named: contents(t, named), plain: contents(t, plain), linked: contents(t, linked)}

	dest := filepath.Join(root, "go", "lean", ".lake", "build", "cgo")
	if err := LinkableCgo(lake, dest); err != nil {
		t.Fatal(err)
	}
	direct := []byte(contents(t, filepath.Join(lake, "libdirect.a")))
	copied := []byte(contents(t, filepath.Join(dest, "libdirect.a")))
	if got := dependentLibrarySections(t, filepath.Join(lake, "libdirect.a")); got != 2 {
		t.Fatalf("the fixture's direct archive has %d dependent-library sections, want 2", got)
	}
	if got := dependentLibrarySections(t, filepath.Join(dest, "libdirect.a")); got != 0 {
		t.Errorf("the Go link's direct archive still has %d dependent-library sections", got)
	}
	if runs := changedRuns(direct, copied); len(direct) != len(copied) || len(runs) != 2 || runs[0][1]-runs[0][0] != 4 || runs[1][1]-runs[1][0] != 4 {
		t.Errorf("the copy differs from Lake's archive in %v (lengths %d and %d), want two 4-byte section types", runs, len(direct), len(copied))
	}
	if got := dependentLibrarySections(t, filepath.Join(dest, "liblinked.a")); got != 0 {
		t.Errorf("the archive Lake links to still has %d dependent-library sections in the Go link", got)
	}
	for _, name := range []string{"include", "libclean.a"} {
		if target, err := os.Readlink(filepath.Join(dest, name)); err != nil || target != filepath.Join(lake, name) {
			t.Errorf("%s: link %q, %v; want a link to Lake's %s", name, target, err, name)
		}
	}
	script := contents(t, filepath.Join(dest, "libmodel.a"))
	var kept string
	if _, err := fmt.Sscanf(script, "GROUP ( %s ", &kept); err != nil || filepath.Dir(kept) != filepath.Join(dest, LinkableArchives) || !strings.HasSuffix(kept, "-libnamed.a") {
		t.Fatalf("script %q names %q, want a copy of libnamed.a under the Go link's cgo directory", script, kept)
	}
	if want := fmt.Sprintf("GROUP ( %s %s -lm )\n", kept, plain); script != want {
		t.Errorf("script %q, want %q", script, want)
	}
	if got := dependentLibrarySections(t, kept); got != 0 {
		t.Errorf("the copy of the named archive still has %d dependent-library sections", got)
	}
	for path, before := range original {
		if contents(t, path) != before {
			t.Errorf("%s changed", path)
		}
	}
	if !bytes.Equal(direct, []byte(contents(t, filepath.Join(lake, "libdirect.a")))) {
		t.Error("Lake's direct archive changed")
	}
	if err := LinkableCgo(lake, lake); err == nil {
		t.Error("linkableCgo wrote into Lake's own cgo directory")
	}
}

func TestDependentLibrariesNamesEachLibraryOnce(t *testing.T) {
	archive := deplibstest.Archive(t,
		deplibstest.Member{Name: "a.o", Symbol: "a", Object: deplibstest.DataObject(t, "a", 1, "rt")},
		deplibstest.Member{Name: "b.o", Symbol: "b", Object: deplibstest.DataObject(t, "b", 2, "dl\x00pthread")},
		deplibstest.Member{Name: "c.o", Symbol: "c", Object: deplibstest.DataObject(t, "c", 3, "pthread")},
		deplibstest.Member{Name: "d.o", Symbol: "d", Object: deplibstest.DataObject(t, "d", 4, "")})
	names, err := DependentLibraries(archive)
	if err != nil || !slices.Equal(names, []string{"dl", "pthread", "rt"}) {
		t.Fatalf("DependentLibraries = %v, %v; want dl, pthread, rt", names, err)
	}
	if n, err := RetypeArchive(archive); err != nil || n != 3 {
		t.Fatalf("RetypeArchive = %d, %v; want 3", n, err)
	}
	if names, err := DependentLibraries(archive); err != nil || len(names) != 0 {
		t.Errorf("after the retype, DependentLibraries = %v, %v; want none", names, err)
	}
}
