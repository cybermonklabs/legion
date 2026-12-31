package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/tools/incremental/gotests/testkeys/analysis"
)

// Of a module in the cache only the directories count from which the binary takes a package, or what that embeds or includes, and those
// above them. The go command can be a script that starts the real one, which lies beside it.
func TestWhatABinaryTakesFromElsewhereIsNamed(t *testing.T) {
	top := t.TempDir()
	goroot, module := filepath.Join(top, "go"), filepath.Join(top, "mod", "other@v1")
	tools := filepath.Join(goroot, "pkg", "tool", "linux_amd64")
	for _, dir := range []string{filepath.Join(goroot, "bin"), tools, filepath.Join(module, "a", "b", "web", "img"), filepath.Join(module, "a", "b", "c", "include"), filepath.Join(module, "unused")} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	page := filepath.Join(module, "a", "b", "web", "img", "one.png")
	if err := os.WriteFile(page, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	b := &analysis.Binary{Packages: []*analysis.Package{
		{Path: "example.com/project", Own: true, Dir: filepath.Join(top, "project"), Root: filepath.Join(top, "project")},
		{Path: "net/http", Std: true, Dir: filepath.Join(goroot, "src", "net", "http"), Root: goroot},
		{Path: "other/a/b", Dir: filepath.Join(module, "a", "b"), Root: module, Embeds: []string{"web/img/one.png"}, Patterns: []string{"web"}, Reads: []string{filepath.Join(module, "a", "b", "c", "include", "x.h"), "/usr/include/stdio.h"}},
	}}
	var got []string
	for _, dir := range importedBy(b, goroot, tools) {
		name, err := filepath.Rel(top, dir)
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, name)
	}
	want := []string{
		"go/bin", "go/pkg/tool/linux_amd64", "go/src", "go/src/net", "go/src/net/http",
		"mod/other@v1", "mod/other@v1/a", "mod/other@v1/a/b", "mod/other@v1/a/b/c", "mod/other@v1/a/b/c/include", "mod/other@v1/a/b/web", "mod/other@v1/a/b/web/img",
	}
	if !slices.Equal(got, want) {
		t.Errorf("it is\n%q, want\n%q", got, want)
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
	dirs := []string{"other", "other/sub"}
	// now is what a program says that starts now.
	now := func(keep string) any {
		t.Helper()
		var m importedDirs
		if changed, err := m.look(root, keep, dirs, time.Time{}); err != nil || changed != "" {
			t.Fatalf("the first look finds a change in %q: %v", changed, err)
		}
		of, below := m.answer("other"), m.answer("other/sub")
		if of == nil || below == nil {
			t.Fatalf("of a directory that is there it says %v and %v", of, below)
		}
		return fmt.Sprint(of, " ", below)
	}
	write("a.go", "package other", 0o644)
	write("sub/run", "true", 0o755)
	write("apart/b.go", "package apart", 0o644)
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
		{"another name", func() { _ = os.Rename(at("sub/run"), at("sub/ran")) }, func() { _ = os.Rename(at("sub/ran"), at("sub/run")) }, false},
		{"a new directory", func() { _ = os.Mkdir(at("deep"), 0o755) }, func() { _ = os.Remove(at("deep")) }, false},
		{"another text in a directory that nobody named", func() { write("apart/b.go", "package aparu", 0o644) }, func() {}, true},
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
	var known map[string]importedKnown
	data, err := os.ReadFile(filepath.Join(keep, importedFile))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &known); err != nil {
		t.Fatal(err)
	}
	known["other"] = importedKnown{known["other"].Stat, "remembered"}
	if data, err = json.Marshal(known); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(keep, importedFile), data, 0o644); err != nil {
		t.Fatal(err)
	}
	if got := now(keep); !strings.HasPrefix(fmt.Sprint(got), "remembered ") {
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
	if look(time.Time{}) != "" || look(time.Now()) != "" || fmt.Sprint(m.answer("other"), " ", m.answer("other/sub")) != first {
		t.Error("a second look finds a change where there is none")
	}
	write("a.go", "package othes", 0o644)
	if look(time.Time{}) != "" {
		t.Error("a look is made again that nobody asked for")
	}
	write("a.go", "package other", 0o644)
	if look(time.Now()) != "other" || !strings.HasPrefix(fmt.Sprint(m.answer("other")), "it changed") {
		t.Error("a change that was taken back while the run was under way is not seen")
	}

	if _, err := m.look(root, keep, []string{"none"}, time.Time{}); err == nil || m.answer("none") != nil {
		t.Errorf("a directory that is not there has the answer %v", m.answer("none"))
	}
	if m.answer("never asked") != nil {
		t.Error("there is an answer for a directory at which nobody looked")
	}
}
