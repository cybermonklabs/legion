package selection

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/sjawhar/legion/tools/models/internal/checker"
	"github.com/sjawhar/legion/tools/models/internal/manifest"
)

func TestReplacementAndRootWorkspaceChangesSelectModel(t *testing.T) {
	root := t.TempDir()
	write := func(name, text string) {
		t.Helper()
		p := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("app/go.mod", "module example.com/app\ngo 1.23\nrequire example.com/lib v0.0.0\nreplace example.com/lib => ../lib\n")
	write("app/checks/check_test.go", "package checks\nimport(\"testing\";\"example.com/lib\")\nfunc TestLib(t *testing.T){lib.F()}\n")
	// Go reads no replacement in the go.mod of lib, which app reaches through
	// one, so nothing under dep is part of the build.
	write("lib/go.mod", "module example.com/lib\ngo 1.23\nreplace example.com/dep => ../dep\n")
	write("dep/go.mod", "module example.com/dep\ngo 1.23\n")
	write("dep/dep.go", "package dep\n")
	write("lib/lib.go", "package lib\nimport _ \"embed\"\n//go:embed data/file.txt\nvar s string\nfunc F(){}\n")
	write("lib/data/file.txt", "embedded\n")
	p := &Packages{Root: root, Run: checker.Capture}
	packages, err := p.List(t.Context(), manifest.GoTest{Module: "app", Package: "checks"})
	if err != nil {
		t.Fatal(err)
	}
	if len(packages) != 2 || !slices.Equal(packages["lib"], []string{"data/file.txt"}) {
		t.Fatalf("actual compiled dependencies and embeds: %v", packages)
	}
	if _, ok := packages["app/checks"]; !ok {
		t.Fatalf("tested package missing from discovery: %v", packages)
	}
	model := Model{Model: manifest.Model{ID: "example", Dir: "models/example", GoTests: []manifest.GoTest{{Module: "app", Package: "checks"}}}}
	for _, tc := range []struct {
		path string
		want int
	}{{"lib/lib.go", 1}, {"lib/data/file.txt", 1}, {"lib/go.mod", 1}, {"go.work", 1}, {"go.work.sum", 1}, {"elsewhere/file.go", 0}, {"dep", 0}, {"dep/go.mod", 0}, {"dep/dep.go", 0}} {
		var stderr bytes.Buffer
		got := Changed(t.Context(), root, []Model{model}, []string{tc.path}, p.List, &stderr)
		if len(got) != tc.want || stderr.Len() != 0 {
			t.Errorf("%s selected %+v, want %d, warnings: %s", tc.path, got, tc.want, &stderr)
		}
	}
}

// A module the root go.work uses is part of every Go test's build, so a change
// to its go.mod or go.sum selects the model, as a change to the test's own
// module's pins does; a file of that module no package compiles does not.
func TestUsedModulePinsSelectModel(t *testing.T) {
	root := t.TempDir()
	for name, text := range map[string]string{
		"go.work":                  "go 1.23\n\nuse (\n\t./app\n\t./other\n)\n",
		"app/go.mod":               "module example.com/app\ngo 1.23\n",
		"app/checks/check_test.go": "package checks\nimport \"testing\"\nfunc TestApp(t *testing.T){}\n",
		"other/go.mod":             "module example.com/other\ngo 1.23\n",
		"other/go.sum":             "",
		"other/README.md":          "",
		"other/other.go":           "package other\n",
	} {
		p := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	model := Model{Model: manifest.Model{ID: "example", Dir: "models/example", GoTests: []manifest.GoTest{{Module: "app", Package: "checks"}}}}
	for _, tc := range []struct {
		path string
		want int
	}{
		{"app/checks/check_test.go", 1}, // compiled package control
		{"other/go.mod", 1},
		{"other/go.sum", 1},
		{"other/README.md", 0}, // read by no build
		{"other/other.go", 0},  // compiled by no test of the model
	} {
		packages := &Packages{Root: root, Run: checker.Capture}
		var stderr bytes.Buffer
		if got := Changed(t.Context(), root, []Model{model}, []string{tc.path}, packages.List, &stderr); len(got) != tc.want || stderr.Len() != 0 {
			t.Errorf("a change to %s selected %d models, want %d; stderr=%s", tc.path, len(got), tc.want, &stderr)
		}
	}
}

// The go.work replaces lib at every version, so Go reads neither target of
// app's go.mod replacements of lib. Go decides that, not the walk, so the
// target that exists, shadowed, selects the model by its pins as any target
// does (a selection too many), and the one that does not exist, gone, selects
// it by a change that creates it, in which Go then decides too.
func TestEveryTargetOfAMembersReplacementSelectsModel(t *testing.T) {
	root := t.TempDir()
	for name, text := range map[string]string{
		"go.work":                  "go 1.23\n\nuse ./app\n\nreplace example.com/lib => ./fork\n",
		"app/go.mod":               "module example.com/app\ngo 1.23\nrequire example.com/lib v1.2.3\nreplace example.com/lib v1.2.3 => ../shadowed\nreplace example.com/lib v1.2.4 => ../gone\n",
		"app/checks/check_test.go": "package checks\nimport(\"testing\";\"example.com/lib\")\nfunc TestLib(t *testing.T){lib.F()}\n",
		"fork/go.mod":              "module example.com/lib\ngo 1.23\n",
		"fork/lib.go":              "package lib\nfunc F(){}\n",
		"shadowed/go.mod":          "module example.com/lib\ngo 1.23\n",
		"shadowed/lib.go":          "package lib\nfunc F(){}\n",
	} {
		p := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	model := Model{Model: manifest.Model{ID: "example", Dir: "models/example", GoTests: []manifest.GoTest{{Module: "app", Package: "checks"}}}}
	for _, tc := range []struct {
		path string
		want int
	}{
		{"fork/lib.go", 1}, // compiled package control
		{"shadowed/go.mod", 1},
		{"shadowed/lib.go", 0}, // compiled by no test of the model
		{"gone", 1},
		{"gone/go.mod", 1},
		{"gone/lib.go", 1},
		{"elsewhere/go.mod", 0},
	} {
		packages := &Packages{Root: root, Run: checker.Capture}
		var stderr bytes.Buffer
		if got := Changed(t.Context(), root, []Model{model}, []string{tc.path}, packages.List, &stderr); len(got) != tc.want || stderr.Len() != 0 {
			t.Errorf("a change to %s selected %d models, want %d; stderr=%s", tc.path, len(got), tc.want, &stderr)
		}
	}
}

// A fault's patch points app at lib-two, which the unpatched workspace does
// not reach, and leaves lib-two alone. A commit that changes only lib-two
// changes what the fault's test builds, so it selects the model; so does a
// change to a module a patch adds as a member. Without the fault, or for a
// path no workspace reaches, nothing is selected.
func TestModuleOnlyAFaultReachesSelectsModel(t *testing.T) {
	const repoint = "--- a/app/go.mod\n+++ b/app/go.mod\n@@ -1,4 +1,4 @@\n module example.com/app\n go 1.23\n require example.com/lib v0.0.0\n-replace example.com/lib => ../lib\n+replace example.com/lib => ../lib-two\n"
	const member = "--- a/go.work\n+++ b/go.work\n@@ -1,3 +1,4 @@\n go 1.23\n \n use ./app\n+use ./extra\n"
	for _, tc := range []struct {
		name, patch, path string
		faulty            bool
		want              int
	}{
		{"a module the patch's replacement names", repoint, "lib-two/lib.go", true, 1},
		{"its go.mod", repoint, "lib-two/go.mod", true, 1},
		{"a module the patch adds as a member", member, "extra/extra.go", true, 1},
		{"control: no fault", repoint, "lib-two/lib.go", false, 0},
		{"control: a path no workspace reaches", repoint, "elsewhere/lib.go", true, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			for name, text := range map[string]string{
				"go.work":                  "go 1.23\n\nuse ./app\n",
				"app/go.mod":               "module example.com/app\ngo 1.23\nrequire example.com/lib v0.0.0\nreplace example.com/lib => ../lib\n",
				"app/checks/check_test.go": "package checks\nimport(\"testing\";\"example.com/lib\")\nfunc TestLib(t *testing.T){lib.F()}\n",
				"lib/go.mod":               "module example.com/lib\ngo 1.23\n",
				"lib/lib.go":               "package lib\nfunc F(){}\n",
				"lib-two/go.mod":           "module example.com/lib\ngo 1.23\n",
				"lib-two/lib.go":           "package lib\nfunc F(){}\n",
				"extra/go.mod":             "module example.com/extra\ngo 1.23\n",
				"extra/extra.go":           "package extra\n",
				"elsewhere/lib.go":         "package lib\n",
				"patches/fault.patch":      tc.patch,
			} {
				p := filepath.Join(root, name)
				if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			model := Model{Model: manifest.Model{ID: "example", Dir: "models/example",
				GoTests:    []manifest.GoTest{{Name: "replay", Module: "app", Package: "checks"}},
				Properties: []manifest.Property{{Name: "agrees", Kind: "hold", GoTest: "replay"}}}}
			if tc.faulty {
				model.Faults = []manifest.Fault{{Name: "other-module", Patch: "patches/fault.patch", Violates: "agrees"}}
			}
			packages := &Packages{Root: root, Run: checker.Capture}
			var stderr bytes.Buffer
			if got := Changed(t.Context(), root, []Model{model}, []string{tc.path}, packages.List, &stderr); len(got) != tc.want || stderr.Len() != 0 {
				t.Errorf("a change to %s selected %d models, want %d; stderr=%s", tc.path, len(got), tc.want, &stderr)
			}
		})
	}
}

// The root go.work stands over app's replacement of lib with ../shadowed, so
// the walk copies shadowed but the checkout builds the go.work's target. A
// fault's patch that drops that line, or retargets the link the line names,
// makes the fault's tree build shadowed (measured with go: value shadowed),
// so a change to shadowed's source selects the model though the walk before
// the patch reaches shadowed too. A patch that changes nothing the walk reads
// leaves shadowed copied and unbuilt, and selects nothing, as no fault does.
func TestTargetAFaultMakesGoBuildSelectsModel(t *testing.T) {
	const dropWork = "--- a/go.work\n+++ b/go.work\n@@ -1,5 +1,3 @@\n go 1.23\n \n use ./app\n-\n-replace example.com/lib => ./w\n"
	const retarget = "diff --git a/w b/w\nindex 1111111..2222222 120000\n--- a/w\n+++ b/w\n@@ -1 +1 @@\n-fork\n\\ No newline at end of file\n+shadowed\n\\ No newline at end of file\n"
	const source = "--- a/fork/lib.go\n+++ b/fork/lib.go\n@@ -1,2 +1,2 @@\n package lib\n-func F(){}\n+func F(){ panic(0) }\n"
	for _, tc := range []struct {
		name, patch, path string
		want              int
	}{
		{"a patch that drops the go.work's replacement", dropWork, "shadowed/lib.go", 1},
		{"a patch that retargets the link the go.work names", retarget, "shadowed/lib.go", 1},
		{"control: a patch that changes nothing the walk reads", source, "shadowed/lib.go", 0},
		{"control: no fault", "", "shadowed/lib.go", 0},
		{"control: the module the checkout builds", "", "fork/lib.go", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			for name, text := range map[string]string{
				"go.work":                  "go 1.23\n\nuse ./app\n\nreplace example.com/lib => ./w\n",
				"app/go.mod":               "module example.com/app\ngo 1.23\nrequire example.com/lib v0.0.0\nreplace example.com/lib => ../shadowed\n",
				"app/checks/check_test.go": "package checks\nimport(\"testing\";\"example.com/lib\")\nfunc TestLib(t *testing.T){lib.F()}\n",
				"fork/go.mod":              "module example.com/lib\ngo 1.23\n",
				"fork/lib.go":              "package lib\nfunc F(){}\n",
				"shadowed/go.mod":          "module example.com/lib\ngo 1.23\n",
				"shadowed/lib.go":          "package lib\nfunc F(){}\n",
				"patches/fault.patch":      tc.patch,
			} {
				p := filepath.Join(root, name)
				if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.Symlink("fork", filepath.Join(root, "w")); err != nil {
				t.Fatal(err)
			}
			model := Model{Model: manifest.Model{ID: "example", Dir: "models/example",
				GoTests:    []manifest.GoTest{{Name: "replay", Module: "app", Package: "checks"}},
				Properties: []manifest.Property{{Name: "agrees", Kind: "hold", GoTest: "replay"}}}}
			if tc.patch != "" {
				model.Faults = []manifest.Fault{{Name: "unshadow", Patch: "patches/fault.patch", Violates: "agrees"}}
			}
			packages := &Packages{Root: root, Run: checker.Capture}
			var stderr bytes.Buffer
			if got := Changed(t.Context(), root, []Model{model}, []string{tc.path}, packages.List, &stderr); len(got) != tc.want || stderr.Len() != 0 {
				t.Errorf("a change to %s selected %d models, want %d; stderr=%s", tc.path, len(got), tc.want, &stderr)
			}
		})
	}
}

// A pin that is a link, other/go.mod -> ../pins/mid.mod -> other.mod, is read
// by Go at its target, so a change there or to the link on the way selects the
// model as a change to the pin does; the test's own module's pin is held to
// the same rule.
func TestLinkedPinSelectsModelWhereGoReadsIt(t *testing.T) {
	root := t.TempDir()
	for name, text := range map[string]string{
		"go.work":                  "go 1.23\n\nuse (\n\t./app\n\t./other\n)\n",
		"pins/app.mod":             "module example.com/app\ngo 1.23\n",
		"pins/other.mod":           "module example.com/other\ngo 1.23\n",
		"pins/README.md":           "",
		"app/checks/check_test.go": "package checks\nimport \"testing\"\nfunc TestApp(t *testing.T){}\n",
		"other/other.go":           "package other\n",
	} {
		p := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for link, target := range map[string]string{"app/go.mod": "../pins/app.mod", "other/go.mod": "../pins/mid.mod", "pins/mid.mod": "other.mod"} {
		if err := os.Symlink(target, filepath.Join(root, link)); err != nil {
			t.Fatal(err)
		}
	}
	model := Model{Model: manifest.Model{ID: "example", Dir: "models/example", GoTests: []manifest.GoTest{{Module: "app", Package: "checks"}}}}
	for _, tc := range []struct {
		path string
		want int
	}{
		{"app/checks/check_test.go", 1}, // compiled package control
		{"other/go.mod", 1},
		{"pins/mid.mod", 1},
		{"pins/other.mod", 1},
		{"pins/app.mod", 1},
		{"pins/README.md", 0}, // read by no build
	} {
		packages := &Packages{Root: root, Run: checker.Capture}
		var stderr bytes.Buffer
		if got := Changed(t.Context(), root, []Model{model}, []string{tc.path}, packages.List, &stderr); len(got) != tc.want || stderr.Len() != 0 {
			t.Errorf("a change to %s selected %d models, want %d; stderr=%s", tc.path, len(got), tc.want, &stderr)
		}
	}
}
