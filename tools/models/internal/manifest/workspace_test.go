package manifest

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func put(t *testing.T, root, path, text string) {
	t.Helper()
	full := filepath.Join(root, path)
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

func link(t *testing.T, root, name, target string) {
	t.Helper()
	full := filepath.Join(root, name)
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, full); err != nil {
		t.Fatal(err)
	}
}

func TestWorkspaceBoundaryAndClosureControls(t *testing.T) {
	root := t.TempDir()
	put(t, root, "app/go.mod", "module example.com/app\ngo 1.22\nreplace example.com/lib => ../lib\n")
	put(t, root, "lib/go.mod", "module example.com/lib\ngo 1.24\nreplace example.com/dep => ../dep\n")
	put(t, root, "dep/go.mod", "module example.com/dep\ngo 1.23\nreplace example.com/app => ../app\n")
	put(t, root, "go.work", "go 1.23\n")
	w, err := Workspace(t.Context(), root, "app")
	if err != nil || len(w.Directories) != 3 || w.Go != "1.24" {
		t.Fatalf("closure/version control: %+v %v", w, err)
	}
	outside := t.TempDir()
	put(t, outside, "go.mod", "module example.com/lib\ngo 1.23\n")
	link(t, root, "escape", outside)
	for _, replacement := range []string{"../../outside", outside, "../escape"} {
		put(t, root, "app/go.mod", "module example.com/app\ngo 1.22\nreplace example.com/lib => "+replacement+"\n")
		_, err := Workspace(t.Context(), root, "app")
		if err == nil || !strings.Contains(err.Error(), "outside the repository") {
			t.Errorf("boundary %s not refused: %v", replacement, err)
		}
	}
}

func TestWorkspaceCopiesImmediateLinkTargets(t *testing.T) {
	f := newFixture(t)
	f.write("app/go.mod", "module example.com/app\ngo 1.23\nreplace example.com/lib => ../linkedlib\n")
	f.write("lib/go.mod", "module example.com/lib\ngo 1.23\n")
	if err := os.Symlink(filepath.Join(f.root, "lib"), filepath.Join(f.root, "choice")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("./choice", filepath.Join(f.root, "linkedlib")); err != nil {
		t.Fatal(err)
	}
	w, err := Workspace(t.Context(), f.root, "app")
	if err != nil {
		t.Fatal(err)
	}
	tree := t.TempDir()
	if err := os.MkdirAll(filepath.Join(tree, "lib"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := w.CopyLinks(tree); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{"choice": "lib", "linkedlib": "./choice"} {
		got, err := os.Readlink(filepath.Join(tree, name))
		if err != nil || got != want {
			t.Errorf("copied link %s targets %q (%v), want immediate target %q", name, got, err, want)
		}
	}
}

// A ".." in link text goes up from where the text before it leads, so
// "sub/../lib" with sub -> deep/dir is deep/lib. Discovery must read the module
// the kernel reads, and must record the link it passed through, so a change to
// that link selects the model.
func TestWorkspaceFollowsLinksBeforeDotDot(t *testing.T) {
	f := newFixture(t)
	f.write("app/go.mod", "module example.com/app\ngo 1.23\nreplace example.com/lib => ../linkedlib\n")
	f.write("lib/go.mod", "module example.com/lib\ngo 1.23\n")
	f.write("deep/lib/go.mod", "module example.com/lib\ngo 1.24\n")
	f.write("deep/dir/keep", "")
	link(t, f.root, "sub", "deep/dir")
	link(t, f.root, "linkedlib", "sub/../lib")
	kernel, err := os.ReadFile(filepath.Join(f.root, "linkedlib", "go.mod"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(kernel), "go 1.24") {
		t.Fatalf("kernel control: linkedlib/go.mod is %q, want deep/lib", kernel)
	}
	w, err := Workspace(t.Context(), f.root, "app")
	if err != nil {
		t.Fatal(err)
	}
	if len(w.Directories) != 2 || w.Directories[1] != "deep/lib" || w.Go != "1.24" {
		t.Errorf("discovery read %v at go %s, want deep/lib, the module the kernel reads", w.Directories, w.Go)
	}
	if !slices.Contains(w.Inputs, "sub") {
		t.Errorf("Inputs are %v, want the passed link sub among them", w.Inputs)
	}
}

// The kernel goes up from deep/dir when it reads "sub/../lib" with
// sub -> deep/dir, so deep/dir is an input of the model, and a copy of the
// workspace needs deep/dir for its copied links to lead to deep/lib.
func TestWorkspaceCopiesDirectoryLeftByDotDot(t *testing.T) {
	f := newFixture(t)
	f.write("app/go.mod", "module example.com/app\ngo 1.23\nreplace example.com/lib => ../linkedlib\n")
	f.write("lib/go.mod", "module example.com/lib\ngo 1.23\n")
	f.write("deep/lib/go.mod", "module example.com/lib\ngo 1.24\n")
	f.write("deep/dir/keep", "")
	link(t, f.root, "sub", "deep/dir")
	link(t, f.root, "linkedlib", "sub/../lib")
	w, err := Workspace(t.Context(), f.root, "app")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(w.Inputs, "deep/dir") {
		t.Errorf("Inputs are %v, want deep/dir, the directory the \"..\" leaves", w.Inputs)
	}
	tree := t.TempDir()
	for _, directory := range w.Directories { // The runner copies each module.
		data, err := os.ReadFile(filepath.Join(f.root, directory, "go.mod"))
		if err != nil {
			t.Fatal(err)
		}
		put(t, tree, filepath.Join(directory, "go.mod"), string(data))
	}
	if err := w.CopyLinks(tree); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(filepath.Join(tree, "linkedlib", "go.mod")); err != nil || !strings.Contains(string(data), "go 1.24") {
		t.Errorf("the copy reads linkedlib/go.mod as %q (%v), want deep/lib's", data, err)
	}
	if _, err := w.InTree(t.Context(), tree); err != nil {
		t.Errorf("the copy's workspace cannot be read: %v", err)
	}
}

// The boundary holds for every step of the walk, not for the cleaned text: the
// kernel leaves the repository through "up/../lib" when up points outside it.
func TestWorkspaceRefusesDotDotThroughOutsideLink(t *testing.T) {
	f := newFixture(t)
	outside := t.TempDir()
	put(t, outside, "inner/keep", "")
	put(t, outside, "lib/go.mod", "module example.com/lib\ngo 1.24\n")
	f.write("app/go.mod", "module example.com/app\ngo 1.23\nreplace example.com/lib => ../linkedlib\n")
	f.write("lib/go.mod", "module example.com/lib\ngo 1.23\n")
	link(t, f.root, "up", filepath.Join(outside, "inner"))
	link(t, f.root, "linkedlib", "up/../lib")
	kernel, err := filepath.EvalSymlinks(filepath.Join(f.root, "linkedlib"))
	if err != nil {
		t.Fatal(err)
	}
	if Within(f.root, kernel) {
		t.Fatalf("kernel control: linkedlib resolves to %s, want a path outside %s", kernel, f.root)
	}
	if _, err := Workspace(t.Context(), f.root, "app"); err == nil || !strings.Contains(err.Error(), "outside the repository") {
		t.Errorf("replacement through an outside link not refused: %v", err)
	}
}

// An absolute target is read as text against the repository boundary, which
// cleans a ".." in it away from the link it follows. Such a target is refused,
// so no link text is ever read where the kernel would follow a link.
func TestWorkspaceRefusesDotDotInAbsoluteLinkText(t *testing.T) {
	f := newFixture(t)
	root, err := filepath.EvalSymlinks(f.root)
	if err != nil {
		t.Fatal(err)
	}
	f.write("app/go.mod", "module example.com/app\ngo 1.23\nreplace example.com/lib => ../linkedlib\n")
	f.write("lib/go.mod", "module example.com/lib\ngo 1.23\n")
	f.write("deep/lib/go.mod", "module example.com/lib\ngo 1.24\n")
	f.write("deep/dir/keep", "")
	link(t, f.root, "sub", "deep/dir")
	text := root + "/sub/../lib"
	link(t, f.root, "linkedlib", text)
	kernel, err := os.ReadFile(filepath.Join(f.root, "linkedlib", "go.mod"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(kernel), "go 1.24") {
		t.Fatalf("kernel control: linkedlib/go.mod is %q, want deep/lib", kernel)
	}
	_, err = Workspace(t.Context(), f.root, "app")
	if err == nil || !strings.Contains(err.Error(), "linkedlib") || !strings.Contains(err.Error(), text) || !strings.Contains(err.Error(), `".."`) {
		t.Errorf("absolute link text %q not refused by name: %v", text, err)
	}
}
