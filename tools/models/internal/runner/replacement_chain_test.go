package runner

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/models/internal/manifest"
	"github.com/sjawhar/legion/tools/models/internal/verdict"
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
