package runner

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/models/internal/manifest"
	"github.com/sjawhar/legion/tools/models/internal/verdict"
)

// A Go module under a linked parent is refused by the runner even without manifest validation.
// Go would join relative replacements to the path that names the module, while the scratch tree
// would join them to the path the link leads to. The same module named where it lies passes.
func TestRunnerRefusesAModuleUnderALinkedParent(t *testing.T) {
	for _, tc := range []struct {
		name, link, module string
	}{
		{"relative link", "real", "pk/mod"},
		{"absolute link", "{root}/real", "pk/mod"},
		{"control: no link", "", "real/mod"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, m := replacementFixture(t)
			if err := os.MkdirAll(filepath.Join(s.Root, "real"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Rename(filepath.Join(s.Root, "mod"), filepath.Join(s.Root, "real", "mod")); err != nil {
				t.Fatal(err)
			}
			if tc.link != "" {
				root, err := filepath.EvalSymlinks(s.Root)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(strings.ReplaceAll(tc.link, "{root}", root), filepath.Join(s.Root, "pk")); err != nil {
					t.Fatal(err)
				}
			}
			file(t, s.Root, "real/mod/go.mod", "module example.com/checks\ngo 1.23\nrequire example.com/lib v0.0.0\nreplace example.com/lib => ../../lib\n")
			file(t, s.Root, "go.work", "go 1.27.3\nuse (\n ./"+tc.module+"\n ./lib\n)\n")
			m.GoTests[0].Module = tc.module
			row, err := s.checkGo(t.Context(), m, m.GoTests[0], "", manifest.Depth{}, false)
			if tc.link == "" {
				if err != nil || row.Verdict.Status != verdict.Pass {
					t.Fatalf("a module under no link: %+v (%v), want PASS", row.Verdict, err)
				}
				return
			}
			if want := "Go module pk/mod is under the symbolic link pk: Go joins"; err != nil || row.Verdict.Status != verdict.NoResult || !strings.Contains(row.Verdict.Detail, want) {
				t.Fatalf("a module under a linked parent gives %+v (%v), want NORESULT naming %q", row.Verdict, err, want)
			}
		})
	}
}

// A link inside a directory a Go tree copies is read by the walk, as a listed
// path is: the copy makes it a link and copies what it leads to. So it takes an
// absolute target inside the repository and a chain past the eight links
// os.Root follows, as the kernel does; a link to the directory it is in stays a
// link, not a cycle the copy refuses; a link to an ancestor of the input is
// copied once, though the copy of the ancestor holds the input again; and a
// relative link stays a link, which a test that reads it as a link needs.
func TestLinkInsideACopiedDirectoryIsCopiedAsTheKernelReadsIt(t *testing.T) {
	for _, tc := range []struct {
		name  string
		input string
		links func(root string) map[string]string
		read  string
	}{
		{"absolute target in the repository", "", func(root string) map[string]string {
			return map[string]string{"link": filepath.Join(root, "elsewhere")}
		}, "target.txt"},
		{"nine links", "", func(string) map[string]string {
			return map[string]string{"link": "c1", "c1": "c2", "c2": "c3", "c3": "c4", "c4": "c5", "c5": "c6", "c6": "c7", "c7": "c8", "c8": "../../elsewhere"}
		}, "target.txt"},
		{"the directory it is in", "", func(string) map[string]string {
			return map[string]string{"link": "../dir"}
		}, "real.txt"},
		{"an ancestor of the input", "fixed/dir/sub", func(string) map[string]string {
			return map[string]string{"link": ".."}
		}, "real.txt"},
		{"relative link", "", func(string) map[string]string {
			return map[string]string{"link": "../../elsewhere"}
		}, "target.txt"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, m, _ := fixture(t)
			input := tc.input
			if input == "" {
				input = "fixed/dir"
			}
			m.Inputs = append(m.Inputs, manifest.Input{Use: "go-test-data", Depth: "ci", Path: input})
			file(t, s.Root, "fixed/dir/real.txt", "real\n")
			file(t, s.Root, "fixed/dir/sub/keep", "")
			file(t, s.Root, "elsewhere/target.txt", "target\n")
			root, err := filepath.EvalSymlinks(s.Root)
			if err != nil {
				t.Fatal(err)
			}
			links := tc.links(root)
			for name, text := range links {
				if err := os.Symlink(text, filepath.Join(s.Root, input, name)); err != nil {
					t.Fatal(err)
				}
			}
			if data, err := os.ReadFile(filepath.Join(s.Root, input, "link", tc.read)); err != nil {
				t.Fatalf("kernel control: %v", err)
			} else if string(data) == "" {
				t.Fatal("kernel control read nothing")
			}
			tree, err := s.tree(t.Context(), m, treeOptions{test: &m.GoTests[0]})
			if err != nil {
				t.Fatalf("copy of a directory holding the link: %v", err)
			}
			defer os.RemoveAll(tree)
			for name, text := range links {
				copied, err := os.Readlink(filepath.Join(tree, input, name))
				if !filepath.IsAbs(text) && copied != text || err != nil {
					t.Errorf("%s/%s in the tree reads %q (%v), want the link %q", input, name, copied, err, text)
				}
			}
			want, _ := os.ReadFile(filepath.Join(s.Root, input, "link", tc.read))
			through := filepath.Join(tree, input, "link", tc.read)
			data, err := os.ReadFile(through)
			resolved, _ := filepath.EvalSymlinks(through)
			treeRoot, _ := filepath.EvalSymlinks(tree)
			if err != nil || string(data) != string(want) || !manifest.Within(treeRoot, resolved) {
				t.Fatalf("%s/link/%s in the tree reads %q from %s (%v), want %q from inside the tree", input, tc.read, data, resolved, err, want)
			}
		})
	}
}

// The walk refuses a link inside a copied directory whose path leaves the
// repository, though it comes back to a path inside, where
// filepath.EvalSymlinks sees only the inside destination.
func TestLinkInsideACopiedDirectoryThatLeavesTheRepositoryIsRefused(t *testing.T) {
	s, m, _ := fixture(t)
	m.Inputs = append(m.Inputs, manifest.Input{Use: "go-test-data", Depth: "ci", Path: "fixed/dir"})
	file(t, s.Root, "elsewhere/target.txt", "target\n")
	root, err := filepath.EvalSymlinks(s.Root)
	if err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir()
	if err := os.Symlink(filepath.Join(root, "elsewhere"), filepath.Join(outside, "back")); err != nil {
		t.Fatal(err)
	}
	file(t, s.Root, "fixed/dir/real.txt", "real\n")
	if err := os.Symlink(filepath.Join(outside, "back"), filepath.Join(s.Root, "fixed/dir/link")); err != nil {
		t.Fatal(err)
	}
	if inside, err := filepath.EvalSymlinks(filepath.Join(s.Root, "fixed/dir/link")); err != nil || !manifest.Within(root, inside) {
		t.Fatalf("control: the link resolves to %s (%v), want a path inside %s", inside, err, root)
	}
	if tree, err := s.tree(t.Context(), m, treeOptions{test: &m.GoTests[0]}); err == nil || !strings.Contains(err.Error(), "outside the repository") {
		os.RemoveAll(tree)
		t.Fatalf("a copy through %s gives %v, want it refused", filepath.Join(outside, "back"), err)
	}
}
