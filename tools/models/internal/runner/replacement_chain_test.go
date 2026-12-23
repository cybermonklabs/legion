package runner

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/models/internal/checker"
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
			// Keep the real package listing and scratch tree. This check decides which paths
			// may reach Go testing; compiling the synthetic package is not part of that decision.
			calls := 0
			s.Capture = func(ctx context.Context, c checker.Command) checker.Output {
				if len(c.Args) < 2 || c.Args[0] != "go" || c.Args[1] != "test" {
					return checker.Capture(ctx, c)
				}
				calls++
				if tc.link != "" || !slices.Contains(c.Args, m.GoTests[0].Run) {
					t.Fatalf("unexpected Go test in %s: %v", c.Dir, c.Args)
				}
				return checker.Output{Text: goPackageEvents("example.com/checks/checks", "TestLib", "pass")}
			}
			row, err := s.checkGo(t.Context(), m, m.GoTests[0], "", manifest.Depth{}, false)
			if tc.link == "" {
				if err != nil || row.Verdict.Status != verdict.Pass || calls != 1 {
					t.Fatalf("a module under no link: %+v (%v), Go test calls=%d; want PASS and one test call", row.Verdict, err, calls)
				}
				return
			}
			if want := "Go module pk/mod is under the symbolic link pk: Go joins"; err != nil || row.Verdict.Status != verdict.NoResult || !strings.Contains(row.Verdict.Detail, want) {
				t.Fatalf("a module under a linked parent gives %+v (%v), want NORESULT naming %q", row.Verdict, err, want)
			}
		})
	}
}
