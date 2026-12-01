package runner

import (
	"github.com/sjawhar/legion/tools/models/internal/checker"
	"github.com/sjawhar/legion/tools/models/internal/manifest"
	"github.com/sjawhar/legion/tools/models/internal/verdict"
	"os"
	"path/filepath"
	"testing"
)

func TestFaultRetargetsChainedReplacement(t *testing.T) {
	s, m := replacementFixture(t)
	file(t, s.Root, "lib-two/go.mod", "module example.com/lib\ngo 1.23\n")
	file(t, s.Root, "lib-two/lib.go", "package lib\nfunc Value() int { return 2 }\n")
	m.Code = append(m.Code, "lib-two")
	if err := os.Symlink("lib", filepath.Join(s.Root, "choice")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("choice", filepath.Join(s.Root, "linkedlib")); err != nil {
		t.Fatal(err)
	}
	file(t, s.Root, "mod/go.mod", "module example.com/checks\ngo 1.23\nrequire example.com/lib v0.0.0\nreplace example.com/lib => ../linkedlib\n")
	env := checker.Environment()
	env["GOWORK"] = "off"
	control := checker.Capture(t.Context(), checker.Command{Args: []string{"go", "test", "./checks"}, Dir: filepath.Join(s.Root, "mod"), Env: env})
	if control.Code != 0 || control.Incomplete() {
		t.Fatalf("unpatched source control: %+v", control)
	}
	if err := os.Remove(filepath.Join(s.Root, "choice")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("lib-two", filepath.Join(s.Root, "choice")); err != nil {
		t.Fatal(err)
	}
	changed := checker.Capture(t.Context(), checker.Command{Args: []string{"go", "test", "./checks"}, Dir: filepath.Join(s.Root, "mod"), Env: env})
	if changed.Code == 0 || changed.Incomplete() {
		t.Fatalf("source retarget negative control must fail TestLib: %+v", changed)
	}
	t.Logf("source retarget correctly fails: %s", changed.Text)
	if err := os.Remove(filepath.Join(s.Root, "choice")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("lib", filepath.Join(s.Root, "choice")); err != nil {
		t.Fatal(err)
	}
	baseline, err := s.checkGo(t.Context(), m, m.GoTests[0], "", manifest.Depth{}, false)
	if err != nil || baseline.Verdict.Status != verdict.Pass {
		t.Fatalf("baseline: %+v %v", baseline, err)
	}
	f := manifest.Fault{Name: "retarget", Patch: "patches/retarget.patch", Violates: "agrees"}
	file(t, s.Root, f.Patch, "diff --git a/choice b/choice\n--- a/choice\n+++ b/choice\n@@ -1 +1 @@\n-lib\n\\ No newline at end of file\n+lib-two\n\\ No newline at end of file\n")
	rows := s.goFault(t.Context(), m, f, m.GoTests[0], "", "", manifest.Depth{}, baseline)
	if len(rows) != 1 || rows[0].Verdict.Status != verdict.Pass {
		t.Fatalf("chained replacement fault not caught: %+v", rows)
	}
}

// The runner must check the module the source program reads. "sub/../lib" with
// sub -> deep/dir is deep/lib for the kernel and for Go; a tree built on lib
// would report about another module. A fault's tree reads the copied links, so
// it also needs deep/dir, the directory the ".." leaves, which no model path
// names.
func TestReplacementFollowsLinkBeforeDotDot(t *testing.T) {
	s, m := replacementFixture(t)
	file(t, s.Root, "lib/lib.go", "package lib\nfunc Value() int { return 2 }\n")
	file(t, s.Root, "deep/lib/go.mod", "module example.com/lib\ngo 1.23\n")
	file(t, s.Root, "deep/lib/lib.go", "package lib\nfunc Value() int { return 1 }\n")
	file(t, s.Root, "deep/dir/keep", "")
	if err := os.Symlink("deep/dir", filepath.Join(s.Root, "sub")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("sub/../lib", filepath.Join(s.Root, "linkedlib")); err != nil {
		t.Fatal(err)
	}
	file(t, s.Root, "mod/go.mod", "module example.com/checks\ngo 1.23\nrequire example.com/lib v0.0.0\nreplace example.com/lib => ../linkedlib\n")
	env := checker.Environment()
	env["GOWORK"] = "off"
	source := checker.Capture(t.Context(), checker.Command{Args: []string{"go", "test", "./checks"}, Dir: filepath.Join(s.Root, "mod"), Env: env})
	if source.Code != 0 || source.Incomplete() {
		t.Fatalf("source control must pass against deep/lib (lib fails TestLib): %+v", source)
	}
	baseline, err := s.checkGo(t.Context(), m, m.GoTests[0], "", manifest.Depth{}, false)
	if err != nil || baseline.Verdict.Status != verdict.Pass {
		t.Fatalf("the runner says %+v (%v) where the source program passes: it must read deep/lib too", baseline.Verdict, err)
	}
	f := manifest.Fault{Name: "break", Patch: "patches/break.patch", Violates: "agrees"}
	file(t, s.Root, f.Patch, "--- a/deep/lib/lib.go\n+++ b/deep/lib/lib.go\n@@ -1,2 +1,2 @@\n package lib\n-func Value() int { return 1 }\n+func Value() int { return 2 }\n")
	rows := s.goFault(t.Context(), m, f, m.GoTests[0], "", "", manifest.Depth{}, baseline)
	if len(rows) != 1 || rows[0].Verdict.Status != verdict.Pass {
		t.Fatalf("a fault on deep/lib, the module the source reads, gives %+v, want it caught", rows)
	}
}

// A Go test module reached through a linked parent directory, pk -> real, runs
// where the kernel reads it: in the copy, pk is the link, and real/mod holds
// the module's pins, its packages and their test data, which the tree copies
// through pk. The kernel and the walk both follow an absolute target inside
// the repository, where os.Root refuses one, so the copy reads the walk's
// resolved paths.
func TestModuleUnderLinkedParentRunsWhereTheKernelReadsIt(t *testing.T) {
	for _, absolute := range []bool{false, true} {
		t.Run(map[bool]string{false: "relative link", true: "absolute link"}[absolute], func(t *testing.T) {
			s, m := replacementFixture(t)
			if err := os.MkdirAll(filepath.Join(s.Root, "real"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Rename(filepath.Join(s.Root, "mod"), filepath.Join(s.Root, "real", "mod")); err != nil {
				t.Fatal(err)
			}
			target := "real"
			if absolute {
				root, err := filepath.EvalSymlinks(s.Root)
				if err != nil {
					t.Fatal(err)
				}
				target = filepath.Join(root, "real")
			}
			if err := os.Symlink(target, filepath.Join(s.Root, "pk")); err != nil {
				t.Fatal(err)
			}
			file(t, s.Root, "real/mod/go.mod", "module example.com/checks\ngo 1.23\nrequire example.com/lib v0.0.0\nreplace example.com/lib => ../../lib\n")
			file(t, s.Root, "real/mod/checks/testdata/value", "1")
			file(t, s.Root, "real/mod/checks/main_test.go", `package checks
import("os";"testing";"example.com/lib")
func TestLib(t *testing.T) {
	data, err := os.ReadFile("testdata/value")
	if err != nil || string(data) != "1" || lib.Value() != 1 { t.Fatalf("replacement changed: %q %v %d", data, err, lib.Value()) }
}
`)
			file(t, s.Root, "go.work", "go 1.27.3\nuse (\n ./pk/mod\n ./lib\n)\n")
			m.GoTests[0].Module = "pk/mod"
			env := checker.Environment()
			env["GOWORK"] = "off"
			source := checker.Capture(t.Context(), checker.Command{Args: []string{"go", "test", "./checks"}, Dir: filepath.Join(s.Root, "pk/mod"), Env: env})
			if source.Code != 0 || source.Incomplete() {
				t.Fatalf("source control must pass: %+v", source)
			}
			baseline, err := s.checkGo(t.Context(), m, m.GoTests[0], "", manifest.Depth{}, false)
			if err != nil || baseline.Verdict.Status != verdict.Pass {
				t.Fatalf("baseline of a module under a linked parent: %+v (%v), want PASS as in the source", baseline.Verdict, err)
			}
			f := manifest.Fault{Name: "break", Patch: "patches/break.patch", Violates: "agrees"}
			file(t, s.Root, f.Patch, "--- a/lib/lib.go\n+++ b/lib/lib.go\n@@ -1,2 +1,2 @@\n package lib\n-func Value() int { return 1 }\n+func Value() int { return 2 }\n")
			rows := s.goFault(t.Context(), m, f, m.GoTests[0], "", "", manifest.Depth{}, baseline)
			if len(rows) != 1 || rows[0].Verdict.Status != verdict.Pass {
				t.Fatalf("a fault on lib for a module under a linked parent gives %+v, want it caught", rows)
			}
		})
	}
}
