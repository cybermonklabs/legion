package selection

import (
	"bytes"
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
