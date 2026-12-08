package selection

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/tools/models/internal/checker"
	"github.com/cybermonklabs/legion/tools/models/internal/manifest"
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

// A module under a linked directory, pk -> real, is refused by the walk
// (manifest validation refuses it first), so selection cannot read its
// workspace and selects the model on any change it cannot place, saying why.
func TestLinkedModuleSelectsWithTheRefusal(t *testing.T) {
	root := t.TempDir()
	for name, text := range map[string]string{
		"real/mod/go.mod":              "module example.com/checks\ngo 1.23\n",
		"real/mod/README.md":           "",
		"real/mod/checks/main_test.go": "package checks\n",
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
	packages := &Packages{Root: root, Run: checker.Capture}
	var stderr bytes.Buffer
	if got := Changed(t.Context(), root, []Model{model}, []string{"real/mod/README.md"}, packages.List, &stderr); len(got) != 1 || !strings.Contains(stderr.String(), "Go module pk/mod is under the symbolic link pk") {
		t.Errorf("a change under a linked module selected %d models, want 1 with the refusal; stderr=%s", len(got), &stderr)
	}
}
