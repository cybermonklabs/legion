package runner

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/tools/models/internal/checker"
	"github.com/cybermonklabs/legion/tools/models/internal/manifest"
	"github.com/cybermonklabs/legion/tools/models/internal/selection"
	"github.com/cybermonklabs/legion/tools/models/internal/verdict"
)

func replacementFixture(t *testing.T) (*session, manifest.Model) {
	t.Helper()
	s, m, _ := fixture(t)
	file(t, s.Root, "mod/go.mod", "module example.com/checks\n\ngo 1.22\nrequire example.com/lib v0.0.0\nreplace (\n example.com/lib => ../lib\n example.com/remote => example.com/fork v1.0.0\n)\n")
	file(t, s.Root, "lib/go.mod", "module example.com/lib\n\ngo 1.23\n")
	file(t, s.Root, "lib/lib.go", "package lib\nfunc Value() int { return 1 }\n")
	file(t, s.Root, "go.work", "go 1.27.3\nuse ./mod\n")
	file(t, s.Root, "go.work.sum", "")
	file(t, s.Root, "mod/checks/main_test.go", `package checks
import("testing";"example.com/lib")
func TestLib(t *testing.T) { if lib.Value()!=1 { t.Fatal("replacement changed") } }
`)
	m.GoTests[0].Run = "^TestLib$"
	m.GoTests[0].Tags = nil
	s.Capture = checker.Capture
	s.Packages = (&selection.Packages{Root: s.Root, Run: checker.Capture}).List
	return s, m
}

func rootModuleFixture(t *testing.T) (*session, manifest.Model) {
	t.Helper()
	t.Setenv("GOPROXY", "off")
	t.Setenv("GOSUMDB", "off")
	t.Setenv("GOTOOLCHAIN", "local")
	s, m, _ := fixture(t)
	file(t, s.Root, "go.mod", "module example.com/root\ngo 1.23\nrequire example.com/lib v0.0.0\nreplace example.com/lib => ./lib\n")
	file(t, s.Root, "go.sum", "")
	file(t, s.Root, "lib/go.mod", "module example.com/lib\ngo 1.23\n")
	file(t, s.Root, "lib/lib.go", "package lib\nfunc Value()int{return 1}\n")
	file(t, s.Root, "unrelated/keep.txt", "not a replay input")
	file(t, s.Root, "tools/models/README.md", "")
	file(t, s.Root, "packages/example/check/check_test.go", `package check
import("os";"testing";"example.com/lib")
func TestReplay(t *testing.T) {
	if lib.Value()!=1 { t.Fatal("replacement changed") }
	if err:=os.WriteFile("ran",[]byte("root module replay"),0600);err!=nil{t.Fatal(err)}
}
`)
	m.GoTests[0] = manifest.GoTest{Name: "comparison", Module: "packages/example", Package: "./check", Run: "^TestReplay$"}
	s.Capture = checker.Capture
	s.Packages = (&selection.Packages{Root: s.Root, Run: checker.Capture}).List
	return s, m
}

func TestRootModuleRunnerExecutesInScratchTree(t *testing.T) {
	s, m := rootModuleFixture(t)
	var tree string
	row, err := s.checkGo(t.Context(), m, m.GoTests[0], "", manifest.Depth{}, false, &tree)
	if err != nil || row.Verdict.Status != verdict.Pass || row.Backend != "Go 1.23" {
		t.Fatalf("root-module replay: %+v (%v), want PASS with the owning module's Go version", row, err)
	}
	if tree == "" || !manifest.Within(s.work, tree) {
		t.Fatalf("replay scratch tree = %q, want a tree under %q", tree, s.work)
	}
	if root, err := manifest.Root(filepath.Join(tree, m.GoTests[0].Module)); err != nil || root != tree {
		t.Fatalf("nested replay repository root = %q (%v), want %q", root, err, tree)
	}
	data, err := os.ReadFile(filepath.Join(tree, "packages/example/check/ran"))
	if err != nil || string(data) != "root module replay" {
		t.Fatalf("scratch replay marker = %q (%v)", data, err)
	}
	for _, path := range []string{
		filepath.Join(s.Root, "packages/example/check/ran"),
		filepath.Join(tree, "unrelated/keep.txt"),
	} {
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("unexpected replay write or unrelated copy at %s: %v", path, err)
		}
	}
	file(t, s.Root, "lib/lib.go", "package lib\nfunc Value()int{return 2}\n")
	failed, err := s.checkGo(t.Context(), m, m.GoTests[0], "", manifest.Depth{}, false, new(string))
	if err != nil || failed.Verdict.Status != verdict.Fail || !failed.Verdict.Counterexample {
		t.Fatalf("changed root-module replacement: %+v (%v), want a real Go test failure", failed.Verdict, err)
	}
}

func TestRootModuleRunnerRefusesOutsideReplacements(t *testing.T) {
	for _, linked := range []bool{false, true} {
		name := "direct"
		if linked {
			name = "symlink"
		}
		t.Run(name, func(t *testing.T) {
			s, m := rootModuleFixture(t)
			outside := t.TempDir()
			file(t, outside, "go.mod", "module example.com/lib\ngo 1.23\n")
			file(t, outside, "lib.go", "package lib\nfunc Value()int{return 1}\n")
			replacement := filepath.ToSlash(outside)
			if linked {
				if err := os.Symlink(outside, filepath.Join(s.Root, "outside-lib")); err != nil {
					t.Fatal(err)
				}
				replacement = "./outside-lib"
			}
			file(t, s.Root, "go.mod", "module example.com/root\ngo 1.23\nrequire example.com/lib v0.0.0\nreplace example.com/lib => \""+replacement+"\"\n")
			var tree string
			row, err := s.checkGo(t.Context(), m, m.GoTests[0], "", manifest.Depth{}, false, &tree)
			if err != nil || row.Verdict.Status != verdict.NoResult || !strings.Contains(row.Verdict.Detail, "outside the repository") || tree != "" {
				t.Fatalf("outside root-module replacement: %+v (%v), tree %q; want NORESULT without a scratch tree", row.Verdict, err, tree)
			}
		})
	}
}

func TestModelTreeRewritesOnlyItsPrivateWorkspace(t *testing.T) {
	s, m, _ := fixture(t)
	const original = "go 1.27.3\n\nuse ./mod // the source workspace\n"
	path := filepath.Join(s.Root, "go.work")
	if err := os.WriteFile(path, []byte(original), 0o444); err != nil {
		t.Fatal(err)
	}

	tree, err := s.tree(t.Context(), m, treeOptions{test: &m.GoTests[0]})
	if err != nil {
		t.Fatal(err)
	}
	copied := filepath.Join(tree, "go.work")
	data, err := os.ReadFile(copied)
	if err != nil {
		t.Fatal(err)
	}
	if want := "go 1.27.3\n\nuse (\n\t\"./mod\"\n)\n"; string(data) != want {
		t.Errorf("generated workspace = %q, want %q", data, want)
	}
	for _, item := range []struct {
		path string
		mode os.FileMode
	}{
		{path, 0o444},
		{copied, 0o600},
	} {
		info, err := os.Stat(item.path)
		if err != nil {
			t.Fatal(err)
		}
		if got := info.Mode().Perm(); got != item.mode {
			t.Errorf("mode of %s = %04o, want %04o", item.path, got, item.mode)
		}
	}
	data, err = os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != original {
		t.Errorf("source workspace changed to %q", data)
	}
}
