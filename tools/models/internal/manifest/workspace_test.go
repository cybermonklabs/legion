package manifest

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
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

// The root go.work is part of the build: a module it uses reaches the closure
// although no go.mod replaces it, and its replacement stands over the go.mod
// replacement of the same module, as Go applies it.
func TestWorkspaceReadsGoWorkUseAndReplace(t *testing.T) {
	root := t.TempDir()
	put(t, root, "app/go.mod", "module example.com/app\ngo 1.22\nrequire example.com/lib v0.0.0\nreplace example.com/lib => ../lib\n")
	put(t, root, "lib/go.mod", "module example.com/lib\ngo 1.23\n")
	put(t, root, "fork/go.mod", "module example.com/forked\ngo 1.25\n")
	put(t, root, "other/go.mod", "module example.com/other\ngo 1.24\n")
	put(t, root, "go.work", "go 1.23\n\nuse (\n\t./app\n\t./other\n)\n\nreplace example.com/lib => ./fork\n")
	w, err := Workspace(t.Context(), root, "app")
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"app", "other", "fork"}; !slices.Equal(w.Directories, want) || w.Go != "1.25" {
		t.Fatalf("closure %v at go %s, want %v at the highest version 1.25", w.Directories, w.Go, want)
	}
	tree := t.TempDir()
	if err := w.Write(tree, "/scratch"); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(tree, "go.work"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	for _, want := range []string{"\"/scratch/app\"", "\"/scratch/other\"", "\"/scratch/fork\"", "replace \"example.com/lib\" => \"/scratch/fork\""} {
		if !strings.Contains(text, want) {
			t.Errorf("the scratch workspace lacks %s:\n%s", want, text)
		}
	}
	if strings.Contains(text, "/scratch/lib") {
		t.Errorf("the scratch workspace keeps the replacement the go.work stands over:\n%s", text)
	}
}

// Go looks a module version up in the go.work's replacements by its path and
// version, then by its path alone, and reads a go.mod's replacement only when
// the go.work has none. So a go.work replacement without a version stands over
// every go.mod replacement of that path, and the go.mod's target is neither
// read nor copied (measured: go test builds against ./fork although the
// go.mod's ../gone does not exist). One with a version stands over that version
// only, and Go reads the go.mod's replacement without a version for any other.
func TestGoWorkReplacementStandsOverTheGoModReplacementsGoSkips(t *testing.T) {
	for _, tc := range []struct {
		name, work, mod string
		refused         bool
	}{
		{"go.work without a version", "replace example.com/lib => ./fork", "replace example.com/lib v1.2.3 => ../gone", false},
		{"go.work with a version", "replace example.com/lib v1.2.3 => ./fork", "replace example.com/lib => ../gone", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			put(t, root, "app/go.mod", "module example.com/app\ngo 1.23\nrequire example.com/lib v1.2.3\n"+tc.mod+"\n")
			put(t, root, "fork/go.mod", "module example.com/lib\ngo 1.23\n")
			put(t, root, "go.work", "go 1.23\n\nuse ./app\n\n"+tc.work+"\n")
			w, err := Workspace(t.Context(), root, "app")
			if tc.refused {
				if err == nil || !strings.Contains(err.Error(), "gone") {
					t.Fatalf("a go.mod replacement Go reads for other versions, with a missing target, gives %v, want it refused", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("a go.mod replacement the go.work stands over is read: %v", err)
			}
			tree := t.TempDir()
			if err := w.Write(tree, "/scratch"); err != nil {
				t.Fatal(err)
			}
			data, err := os.ReadFile(filepath.Join(tree, "go.work"))
			if err != nil {
				t.Fatal(err)
			}
			// fork is a module of the scratch workspace, so it resolves
			// example.com/lib with no replace line.
			if text := string(data); !slices.Equal(w.Directories, []string{"app", "fork"}) || !strings.Contains(text, "\"/scratch/fork\"") || strings.Contains(text, "gone") {
				t.Fatalf("closure %v and scratch workspace:\n%s\nwant app and fork, and no go.mod replacement", w.Directories, text)
			}
		})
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

// A file the tree copied through a link moves to where the kernel reads it,
// by the walk's rules: a path that leaves the repository and comes back is
// refused, where filepath.EvalSymlinks sees only an inside destination.
func TestCopyLinksRefusesAPathThatLeavesTheRepository(t *testing.T) {
	root, outside, tree := t.TempDir(), t.TempDir(), t.TempDir()
	root, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	put(t, root, "real/go.mod", "module example.com/lib\ngo 1.23\n")
	link(t, outside, "back", filepath.Join(root, "real"))
	link(t, root, "linkedlib", filepath.Join(outside, "back"))
	inside, err := filepath.EvalSymlinks(filepath.Join(root, "linkedlib", "go.mod"))
	if err != nil || !Within(root, inside) {
		t.Fatalf("control: linkedlib/go.mod resolves to %s (%v), want a path inside %s", inside, err, root)
	}
	put(t, tree, "linkedlib/go.mod", "module example.com/lib\ngo 1.23\n")
	w := GoWorkspace{root: root, links: map[string]string{"linkedlib": "real"}, left: map[string]bool{}}
	err = w.CopyLinks(tree)
	if err == nil || !strings.Contains(err.Error(), "outside the repository") {
		t.Fatalf("copy through %s not refused: %v", filepath.Join(outside, "back"), err)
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
	if _, err := w.InTree(t.Context(), tree, nil); err != nil {
		t.Errorf("the copy's workspace cannot be read: %v", err)
	}
}

// The boundary holds for every step of the walk, not for the cleaned text: the
// kernel leaves the repository through "up/../lib" when up points outside it,
// and through relative link text whose ".." goes up past the root. For the
// relative text the ".." step is the only check that stops the walk.
func TestWorkspaceRefusesDotDotThroughOutsideLink(t *testing.T) {
	for _, tc := range []struct {
		name     string
		up, text string // up is the middle link's text, if any; text is linkedlib's
	}{
		{"absolute middle link", "{outside}/inner", "up/../lib"},
		{"relative middle link", "{relative}/inner", "up/../lib"},
		{"relative link text", "", "{relative}/lib"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			outside := t.TempDir()
			relative, err := filepath.Rel(f.root, outside)
			if err != nil || !strings.HasPrefix(relative, "..") {
				t.Fatalf("outside %s is not reached from %s through \"..\": %s (%v)", outside, f.root, relative, err)
			}
			expand := strings.NewReplacer("{outside}", outside, "{relative}", relative).Replace
			put(t, outside, "inner/keep", "")
			put(t, outside, "lib/go.mod", "module example.com/lib\ngo 1.24\n")
			f.write("app/go.mod", "module example.com/app\ngo 1.23\nreplace example.com/lib => ../linkedlib\n")
			f.write("lib/go.mod", "module example.com/lib\ngo 1.23\n")
			if tc.up != "" {
				link(t, f.root, "up", expand(tc.up))
			}
			link(t, f.root, "linkedlib", expand(tc.text))
			kernel, err := filepath.EvalSymlinks(filepath.Join(f.root, "linkedlib"))
			if err != nil {
				t.Fatal(err)
			}
			if Within(f.root, kernel) || !RegularFile(filepath.Join(kernel, "go.mod")) {
				t.Fatalf("kernel control: linkedlib resolves to %s, want a module outside %s", kernel, f.root)
			}
			if _, err := Workspace(t.Context(), f.root, "app"); err == nil || !strings.Contains(err.Error(), "outside the repository") {
				t.Errorf("replacement through linkedlib -> %s not refused: %v", expand(tc.text), err)
			}
		})
	}
}

// A link cycle ends at the kernel's limit of 40 links, with ELOOP, naming the
// link past it.
func TestWorkspaceRefusesLinkCycle(t *testing.T) {
	f := newFixture(t)
	f.write("app/go.mod", "module example.com/app\ngo 1.23\nreplace example.com/lib => ../a\n")
	link(t, f.root, "a", "b")
	link(t, f.root, "b", "a")
	if _, err := os.ReadFile(filepath.Join(f.root, "a", "go.mod")); !errors.Is(err, syscall.ELOOP) {
		t.Fatalf("kernel control: reading a/go.mod gives %v, want ELOOP", err)
	}
	if _, err := Workspace(t.Context(), f.root, "app"); !errors.Is(err, syscall.ELOOP) || !strings.Contains(err.Error(), "symlink a ") {
		t.Errorf("cycle a -> b -> a not refused with ELOOP naming a: %v", err)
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

// The kernel reads no component after one that is not a directory: with f a
// file, "f/../lib" gives ENOTDIR where a walk that steps into f and back out
// would read lib.
func TestWorkspaceRefusesNonDirectoryBeforeMoreComponents(t *testing.T) {
	for _, text := range []string{"f/../lib", "lf/../lib"} {
		t.Run(text, func(t *testing.T) {
			f := newFixture(t)
			f.write("app/go.mod", "module example.com/app\ngo 1.23\nreplace example.com/lib => ../linkedlib\n")
			f.write("lib/go.mod", "module example.com/lib\ngo 1.23\n")
			f.write("f", "")
			link(t, f.root, "lf", "f")
			link(t, f.root, "linkedlib", text)
			if _, err := os.ReadFile(filepath.Join(f.root, "linkedlib", "go.mod")); !errors.Is(err, syscall.ENOTDIR) {
				t.Fatalf("kernel control: reading linkedlib/go.mod gives %v, want ENOTDIR", err)
			}
			w, err := Workspace(t.Context(), f.root, "app")
			if !errors.Is(err, syscall.ENOTDIR) || !strings.Contains(err.Error(), "linkedlib: f: ") {
				t.Errorf("linkedlib -> %s read %v (%v), want ENOTDIR naming linkedlib and f", text, w.Directories, err)
			}
		})
	}
}

// Linux follows at most 40 links in one lookup (MAXSYMLINKS), where
// filepath.EvalSymlinks follows 255: a chain of 41 links gives ELOOP.
func TestWorkspaceFollowsAtMostFortyLinks(t *testing.T) {
	for _, n := range []int{40, 41} {
		t.Run(strconv.Itoa(n), func(t *testing.T) {
			f := newFixture(t)
			f.write("app/go.mod", "module example.com/app\ngo 1.23\nreplace example.com/lib => ../c1\n")
			f.write("lib/go.mod", "module example.com/lib\ngo 1.23\n")
			for i := 1; i <= n; i++ {
				target := fmt.Sprintf("c%d", i+1)
				if i == n {
					target = "lib"
				}
				link(t, f.root, fmt.Sprintf("c%d", i), target)
			}
			_, kernel := os.ReadFile(filepath.Join(f.root, "c1", "go.mod"))
			w, err := Workspace(t.Context(), f.root, "app")
			if n <= 40 {
				if kernel != nil {
					t.Fatalf("kernel control: reading c1/go.mod through %d links gives %v", n, kernel)
				}
				if err != nil || len(w.Directories) != 2 || w.Directories[1] != "lib" {
					t.Errorf("%d links read %v (%v), want lib", n, w.Directories, err)
				}
				return
			}
			if !errors.Is(kernel, syscall.ELOOP) {
				t.Fatalf("kernel control: reading c1/go.mod through %d links gives %v, want ELOOP", n, kernel)
			}
			if !errors.Is(err, syscall.ELOOP) || !strings.Contains(err.Error(), "symlink c41 ") {
				t.Errorf("%d links read %v (%v), want ELOOP naming c41", n, w.Directories, err)
			}
		})
	}
}
