package selection

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/sjawhar/legion/tools/models/internal/checker"
	"github.com/sjawhar/legion/tools/models/internal/manifest"
)

func TestReplacementLinkRetargetSelectsModel(t *testing.T) {
	for _, tc := range []struct{ name, link, choice, replacement, target string }{
		{"outside-module", "linkedlib", "choice", "../linkedlib", "lib-two"},
		{"inside-module", "app/linkedlib", "app/choice", "./linkedlib", "../lib-two"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			put := func(name, text string) {
				t.Helper()
				p := filepath.Join(root, name)
				if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			put("app/go.mod", "module example.com/app\ngo 1.23\nrequire example.com/lib v0.0.0\nreplace example.com/lib => "+tc.replacement+"\n")
			put("app/checks/check_test.go", "package checks\nimport(\"testing\";\"example.com/lib\")\nfunc TestLib(t *testing.T){_ =lib.Value()}\n")
			put("lib-two/go.mod", "module example.com/lib\ngo 1.23\n")
			put("lib-two/lib.go", "package lib\nfunc Value()int{return 2}\n")
			if err := os.Symlink(tc.target, filepath.Join(root, tc.choice)); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink("choice", filepath.Join(root, tc.link)); err != nil {
				t.Fatal(err)
			}
			model := Model{Model: manifest.Model{ID: "example", Dir: "models/example", GoTests: []manifest.GoTest{{Module: "app", Package: "checks"}}}}
			packages := &Packages{Root: root, Run: checker.Capture}
			var stderr bytes.Buffer
			if got := Changed(t.Context(), root, []Model{model}, []string{"lib-two/lib.go"}, packages.List, &stderr); len(got) != 1 || stderr.Len() != 0 {
				t.Fatalf("compiled dependency positive control: %v; %s", got, &stderr)
			}
			for _, path := range []string{tc.link, tc.choice} {
				got := Changed(t.Context(), root, []Model{model}, []string{path}, packages.List, &stderr)
				if len(got) != 1 || stderr.Len() != 0 {
					t.Fatalf("retargeting %s selected %d models, want 1; stderr=%s", path, len(got), &stderr)
				}
			}
		})
	}
}

// "sub/../lib" goes up from sub. A change that makes sub a directory in place
// of sub -> deep/dir makes Go read lib in place of deep/lib, so it selects the
// model although nothing under lib changed.
func TestMiddleLinkBecomingDirectorySelectsModel(t *testing.T) {
	root := t.TempDir()
	for name, text := range map[string]string{
		"app/go.mod":      "module example.com/app\ngo 1.23\nrequire example.com/lib v0.0.0\nreplace example.com/lib => ../linkedlib\n",
		"lib/go.mod":      "module example.com/lib\ngo 1.23\n",
		"deep/lib/go.mod": "module example.com/lib\ngo 1.23\n",
		"deep/dir/keep":   "",
		"sub/keep":        "",
	} {
		p := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink("sub/../lib", filepath.Join(root, "linkedlib")); err != nil {
		t.Fatal(err)
	}
	resolved, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	if kernel, err := filepath.EvalSymlinks(filepath.Join(root, "linkedlib")); err != nil || kernel != filepath.Join(resolved, "lib") {
		t.Fatalf("kernel control: linkedlib resolves to %s (%v), want lib", kernel, err)
	}
	model := Model{Model: manifest.Model{ID: "example", Dir: "models/example", GoTests: []manifest.GoTest{{Module: "app", Package: "checks"}}}}
	list := func(context.Context, manifest.GoTest) (map[string][]string, error) { return nil, nil }
	var stderr bytes.Buffer
	if got := Changed(t.Context(), root, []Model{model}, []string{"elsewhere/file"}, list, &stderr); len(got) != 0 || stderr.Len() != 0 {
		t.Fatalf("unrelated change control selected %d models; stderr=%s", len(got), &stderr)
	}
	if got := Changed(t.Context(), root, []Model{model}, []string{"sub", "sub/keep"}, list, &stderr); len(got) != 1 || stderr.Len() != 0 {
		t.Errorf("sub becoming a directory selected %d models, want 1; stderr=%s", len(got), &stderr)
	}
}

// A module under a linked directory, pk -> real, is read where the kernel
// reads it, so a change to its pins or its package there selects the model,
// as the same change to an unlinked module does.
func TestLinkedModuleSelectsOnThePathsTheKernelReads(t *testing.T) {
	root := t.TempDir()
	for name, text := range map[string]string{
		"real/mod/go.mod":                "module example.com/checks\ngo 1.23\nrequire example.com/lib v0.0.0\nreplace example.com/lib => ../../lib\n",
		"real/mod/go.sum":                "",
		"real/mod/README.md":             "",
		"real/mod/checks/main_test.go":   "package checks\nimport(\"testing\";\"example.com/lib\")\nfunc TestLib(t *testing.T){_ = lib.Value()}\n",
		"real/mod/checks/testdata/value": "1",
		"lib/go.mod":                     "module example.com/lib\ngo 1.23\n",
		"lib/lib.go":                     "package lib\nfunc Value() int { return 1 }\n",
	} {
		p := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink("real", filepath.Join(root, "pk")); err != nil {
		t.Fatal(err)
	}
	model := Model{Model: manifest.Model{ID: "example", Dir: "models/example", GoTests: []manifest.GoTest{{Module: "pk/mod", Package: "checks"}}}}
	for _, tc := range []struct {
		path string
		want int
	}{
		{"real/mod/checks/main_test.go", 1}, // compiled package control
		{"real/mod/README.md", 0},           // read by nothing
		{"real/mod/go.mod", 1},
		{"real/mod/go.sum", 1},
		{"real/mod/checks/testdata/value", 1},
	} {
		packages := &Packages{Root: root, Run: checker.Capture}
		var stderr bytes.Buffer
		if got := Changed(t.Context(), root, []Model{model}, []string{tc.path}, packages.List, &stderr); len(got) != tc.want || stderr.Len() != 0 {
			t.Errorf("a change to %s selected %d models, want %d; stderr=%s", tc.path, len(got), tc.want, &stderr)
		}
	}
}
