package selection

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/tools/models/internal/checker"
	"github.com/cybermonklabs/legion/tools/models/internal/manifest"
)

func rootModuleFixture(t *testing.T) (string, manifest.GoTest) {
	t.Helper()
	t.Setenv("GOPROXY", "off")
	t.Setenv("GOSUMDB", "off")
	t.Setenv("GOTOOLCHAIN", "local")
	root := t.TempDir()
	for name, text := range map[string]string{
		"go.mod":                               "module example.com/root\ngo 1.23\n",
		"go.sum":                               "",
		"packages/example/check/check_test.go": "package check\nimport(\"testing\";\"example.com/root/packages/shared\")\nfunc TestReplay(t *testing.T){if shared.Value()!=7{t.Fatal(\"wrong dependency\")}}\n",
		"packages/shared/shared.go":            "package shared\nimport _ \"embed\"\n//go:embed data/value.txt\nvar value string\nfunc Value()int{return len(value)}\n",
		"packages/shared/data/value.txt":       "fixture",
		"packages/unrelated/other.go":          "package unrelated\n",
		"packages/separate/go.mod":             "module example.com/separate\ngo 1.23\n",
		"packages/separate/other.go":           "package separate\n",
	} {
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return root, manifest.GoTest{Name: "replay", Module: "packages/example", Package: "./check", Run: "^TestReplay$"}
}

func TestPackagesListRootModuleSubdirectory(t *testing.T) {
	root, test := rootModuleFixture(t)
	p := &Packages{Root: root, Run: checker.Capture}
	packages, err := p.List(t.Context(), test)
	if err != nil {
		t.Fatal(err)
	}
	if len(packages) != 2 || !slices.Equal(packages["packages/shared"], []string{"data/value.txt"}) {
		t.Fatalf("compiled root-module dependencies and embeds: %v", packages)
	}
	if _, ok := packages["packages/example/check"]; !ok {
		t.Fatalf("declared working directory's test package missing: %v", packages)
	}
}

func TestRootModulePinsAndDependenciesSelectModel(t *testing.T) {
	root, test := rootModuleFixture(t)
	model := Model{Model: manifest.Model{ID: "example", Dir: "models/example", GoTests: []manifest.GoTest{test}}}
	packages := &Packages{Root: root, Run: checker.Capture}
	for _, tc := range []struct {
		path string
		want int
	}{
		{"go.mod", 1},
		{"go.sum", 1},
		{"packages/example/check/check_test.go", 1},
		{"packages/shared/shared.go", 1},
		{"packages/shared/data/value.txt", 1},
		{"packages/unrelated/other.go", 0},
		{"packages/separate/go.mod", 0},
		{"packages/separate/other.go", 0},
	} {
		t.Run(tc.path, func(t *testing.T) {
			var stderr bytes.Buffer
			got := Changed(t.Context(), root, []Model{model}, []string{tc.path}, packages.List, &stderr)
			if len(got) != tc.want || stderr.Len() != 0 {
				t.Fatalf("selected %+v, want %d models; warnings: %s", got, tc.want, &stderr)
			}
		})
	}
}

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
		{"app/checks/check_test.go", 1},
		{"other/go.mod", 1},
		{"other/go.sum", 1},
		{"other/README.md", 0},
		{"other/other.go", 0},
	} {
		packages := &Packages{Root: root, Run: checker.Capture}
		var stderr bytes.Buffer
		if got := Changed(t.Context(), root, []Model{model}, []string{tc.path}, packages.List, &stderr); len(got) != tc.want || stderr.Len() != 0 {
			t.Errorf("a change to %s selected %d models, want %d; stderr=%s", tc.path, len(got), tc.want, &stderr)
		}
	}
}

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
		{"fork/lib.go", 1},
		{"shadowed/go.mod", 1},
		{"shadowed/lib.go", 0},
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
		{"app/checks/check_test.go", 1},
		{"other/go.mod", 1},
		{"pins/mid.mod", 1},
		{"pins/other.mod", 1},
		{"pins/app.mod", 1},
		{"pins/README.md", 0},
	} {
		packages := &Packages{Root: root, Run: checker.Capture}
		var stderr bytes.Buffer
		if got := Changed(t.Context(), root, []Model{model}, []string{tc.path}, packages.List, &stderr); len(got) != tc.want || stderr.Len() != 0 {
			t.Errorf("a change to %s selected %d models, want %d; stderr=%s", tc.path, len(got), tc.want, &stderr)
		}
	}
}
