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
			row, err := s.checkGo(t.Context(), m, m.GoTests[0], "", manifest.Depth{}, false, new(string))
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

func TestRootModuleRunnerRefusesLinkedWorkingDirectory(t *testing.T) {
	s, m := rootModuleFixture(t)
	if err := os.Symlink("packages", filepath.Join(s.Root, "pk")); err != nil {
		t.Fatal(err)
	}
	m.GoTests[0].Module = "pk/example"
	var tree string
	row, err := s.checkGo(t.Context(), m, m.GoTests[0], "", manifest.Depth{}, false, &tree)
	if err != nil || row.Verdict.Status != verdict.NoResult || !strings.Contains(row.Verdict.Detail, "under the symbolic link pk") || tree != "" {
		t.Fatalf("root-module working directory below a link: %+v (%v), tree %q; want NORESULT without a scratch tree", row.Verdict, err, tree)
	}
}

func TestRunnerRefusesAModuleFileLinkedOutsideBeforeReadingItsVersion(t *testing.T) {
	s, m := rootModuleFixture(t)
	outside := t.TempDir()
	file(t, outside, "go.mod", "module example.com/root\ngo 1.99\n")
	if err := os.Remove(filepath.Join(s.Root, "go.mod")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "go.mod"), filepath.Join(s.Root, "go.mod")); err != nil {
		t.Fatal(err)
	}
	var tree string
	row, err := s.checkGo(t.Context(), m, m.GoTests[0], "", manifest.Depth{}, false, &tree)
	if err == nil || !strings.Contains(err.Error(), "outside the repository") || row.Backend != "" || tree != "" {
		t.Fatalf("outside module pin: row %+v, error %v, tree %q", row, err, tree)
	}
}

func TestNestedModuleRootReplacementStagesOnlyPinsAndSelectedDependencies(t *testing.T) {
	t.Setenv("GOPROXY", "off")
	t.Setenv("GOSUMDB", "off")
	t.Setenv("GOTOOLCHAIN", "local")
	for _, tc := range []struct {
		name, replace, alias string
	}{
		{"parent path", "../..", ""},
		{"link to the root", "../../alias", "alias"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, m, _ := fixture(t)
			file(t, s.Root, "go.mod", "module example.com/root\ngo 1.23\n")
			file(t, s.Root, "go.sum", "")
			file(t, s.Root, "shared/value.go", "package shared\nfunc Value() int { return 7 }\n")
			file(t, s.Root, "unrelated/keep.txt", "not a replay input")
			if tc.alias != "" {
				if err := os.Symlink(".", filepath.Join(s.Root, tc.alias)); err != nil {
					t.Fatal(err)
				}
			}
			file(t, s.Root, "packages/nested/go.mod", "module example.com/nested\ngo 1.23\nrequire example.com/root v0.0.0\nreplace example.com/root => "+tc.replace+"\n")
			file(t, s.Root, "packages/nested/check/check_test.go", `package check
import ("os"; "testing"; "example.com/root/shared")
func TestReplay(t *testing.T) {
	if shared.Value() != 7 { t.Fatal("wrong replacement") }
	if err := os.WriteFile("ran", []byte("selected root dependency"), 0600); err != nil { t.Fatal(err) }
}
`)
			file(t, s.Root, manifest.Path, `{"schema":1,"models":[{"id":"fixture","kind":"quint","dir":"model","code":[],"faults":[],"inputs":[],"go_tests":[{"module":"packages/nested","package":"./check"}]}]}`)
			m.Code, m.Inputs = nil, nil
			m.GoTests[0] = manifest.GoTest{Name: "comparison", Module: "packages/nested", Package: "./check", Run: "^TestReplay$"}
			s.Capture = checker.Capture
			s.Packages = (&selection.Packages{Root: s.Root, Run: checker.Capture}).List
			var tree string
			row, err := s.checkGo(t.Context(), m, m.GoTests[0], "", manifest.Depth{}, false, &tree)
			if err != nil || row.Verdict.Status != verdict.Pass {
				t.Fatalf("root replacement replay: %+v (%v)", row, err)
			}
			data, err := os.ReadFile(filepath.Join(tree, "packages/nested/check/ran"))
			if err != nil || string(data) != "selected root dependency" {
				t.Fatalf("scratch replay output = %q (%v)", data, err)
			}
			for _, name := range []string{"go.mod", "go.sum", "shared/value.go"} {
				if !manifest.RegularFile(filepath.Join(tree, name)) {
					t.Fatalf("scratch tree lacks the root module's %s", name)
				}
			}
			if tc.alias != "" {
				if target, err := os.Readlink(filepath.Join(tree, tc.alias)); err != nil || target != "." {
					t.Fatalf("scratch %s = %q (%v), want the link to .", tc.alias, target, err)
				}
			}
			for _, path := range []string{
				filepath.Join(tree, "unrelated/keep.txt"),
				filepath.Join(s.Root, "packages/nested/check/ran"),
			} {
				if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("unexpected repository copy or checkout write at %s: %v", path, err)
				}
			}
		})
	}
}
