package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/tools/testkeys/analysis"
)

// The go command can be a script that starts the real one, which lies beside it.
func TestTheProgramsOfGosOwnTreeCount(t *testing.T) {
	goroot := t.TempDir()
	bin := filepath.Join(goroot, "bin")
	if dirs := importedBy(&analysis.Binary{}, goroot); slices.Contains(dirs, bin) {
		t.Errorf("a directory that is not there is in %q", dirs)
	}
	if err := os.Mkdir(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	if dirs := importedBy(&analysis.Binary{}, goroot); !slices.Contains(dirs, bin) {
		t.Errorf("%s is not in %q", bin, dirs)
	}
}

func TestWhatLiesOutsideTheProjectCountsByItsContent(t *testing.T) {
	root, keep := t.TempDir(), t.TempDir()
	at := func(name string) string { return filepath.Join(root, "other", name) }
	write := func(name, text string, mode os.FileMode) {
		t.Helper()
		// Another inode and another time each, also for the same text.
		if err := os.MkdirAll(filepath.Dir(at(name)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(at(name)+".new", []byte(text), mode); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(at(name)+".new", at(name)); err != nil {
			t.Fatal(err)
		}
	}
	link := func(name, to string) {
		t.Helper()
		_ = os.Remove(at(name))
		if err := os.Symlink(to, at(name)); err != nil {
			t.Fatal(err)
		}
	}
	dirs := []string{"other"}
	// now is what a program says that starts now.
	now := func(keep string) any {
		t.Helper()
		var m importedDirs
		if changed, err := m.look(root, keep, dirs, time.Time{}); err != nil || changed != "" {
			t.Fatalf("the first look finds a change in %q: %v", changed, err)
		}
		return m.answer("other")
	}
	write("a.go", "package other", 0o644)
	write("sub/run", "true", 0o755)
	link("to", "a.go")
	first := now(keep)
	if first == nil || now("") != first {
		t.Fatalf("with and without a memory it is %v and %v", first, now(""))
	}
	for _, edit := range []struct {
		what       string
		edit, back func()
		same       bool
	}{
		{"the same text again", func() { write("a.go", "package other", 0o644) }, func() {}, true},
		{"another text of the same length", func() { write("a.go", "package othes", 0o644) }, func() { write("a.go", "package other", 0o644) }, false},
		{"a program that is none now", func() { write("sub/run", "true", 0o644) }, func() { write("sub/run", "true", 0o755) }, false},
		{"a link to another file", func() { link("to", "sub/run") }, func() { link("to", "a.go") }, false},
		{"a new file", func() { write("b.go", "", 0o644) }, func() { _ = os.Remove(at("b.go")) }, false},
		{"another name", func() { _ = os.Rename(at("sub"), at("sup")) }, func() { _ = os.Rename(at("sup"), at("sub")) }, false},
	} {
		edit.edit()
		if got := now(keep); (got == first) != edit.same {
			t.Errorf("after %s the answer is the same: %t", edit.what, got == first)
		}
		edit.back()
		if got := now(keep); got != first {
			t.Errorf("after %s and back it is another one", edit.what)
		}
	}

	// The memory is asked while the file system says the same, and not after that.
	files, err := filepath.Glob(filepath.Join(keep, "imported-*.json"))
	if err != nil || len(files) != 1 {
		t.Fatalf("the memory is %q: %v", files, err)
	}
	var known map[string]string
	data, err := os.ReadFile(files[0])
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &known); err != nil {
		t.Fatal(err)
	}
	known["Sum"] = "remembered"
	if data, err = json.Marshal(known); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(files[0], data, 0o644); err != nil {
		t.Fatal(err)
	}
	if got := now(keep); got != "remembered" {
		t.Errorf("the memory is not asked: %v", got)
	}
	write("a.go", "package other", 0o644)
	if got := now(keep); got != first {
		t.Errorf("the memory of what the directory was before is asked: %v", got)
	}

	// Within one run nobody can tell what a build took of a directory that changed, also where the change was taken back.
	var m importedDirs
	look := func(after time.Time) string {
		t.Helper()
		changed, err := m.look(root, keep, dirs, after)
		if err != nil {
			t.Fatal(err)
		}
		return changed
	}
	if look(time.Time{}) != "" || look(time.Now()) != "" || m.answer("other") != first {
		t.Error("a second look finds a change where there is none")
	}
	write("a.go", "package othes", 0o644)
	if look(time.Time{}) != "" {
		t.Error("a look is made again that nobody asked for")
	}
	write("a.go", "package other", 0o644)
	if look(time.Now()) != "other" || m.answer("other") == first {
		t.Error("a change that was taken back while the run was under way is not seen")
	}

	if _, err := m.look(root, keep, []string{"none"}, time.Time{}); err == nil || m.answer("none") != nil {
		t.Errorf("a directory that is not there has the answer %v", m.answer("none"))
	}
	if m.answer("never asked") != nil {
		t.Error("there is an answer for a directory at which nobody looked")
	}
}
