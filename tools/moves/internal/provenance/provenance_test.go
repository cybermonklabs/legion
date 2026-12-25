package provenance

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/moves/internal/testrepo"
)

func blobID(content string) string {
	sum := sha1.Sum([]byte(fmt.Sprintf("blob %d\x00%s", len(content), content)))
	return hex.EncodeToString(sum[:])
}

func TestReadRenameOrigins(t *testing.T) {
	t.Parallel()
	files := map[string]string{
		"go.mod":   "module example.com/m\n\ngo 1.27\n",
		"a/a.go":   "package a\n\nimport _ \"example.com/m/p\"\n",
		"p/p.go":   "package p\n",
		"list.txt": "a/a.go p rule remover\n",
	}
	root := testrepo.Init(t, files)
	base := testrepo.Git(t, root, "rev-parse", "HEAD")
	testrepo.Write(t, root, map[string]string{
		"tools/moves/registry/20261220000000-rename/manifest.json": `{"id":"20261220000000-rename","kind":"file_rename","sources":["a"],"destinations":["b"],"writes":["**"]}`,
	})
	got, err := Read(testrepo.Context(context.Background()), root, base, []string{"list.txt"})
	if err != nil {
		t.Fatal(err)
	}
	if got.Version != 1 || string(got.Lists["list.txt"]) != files["list.txt"] || len(got.Maps) != 1 {
		t.Fatalf("document = %+v", got)
	}
	origins := got.Maps[0]
	if len(origins.Imports) != 1 || origins.Imports[0].From.File != "a/a.go" || origins.Imports[0].From.Package != "p" ||
		len(origins.Imports[0].To) != 1 || origins.Imports[0].To[0].File != "b/a.go" || origins.Imports[0].To[0].Package != "p" {
		t.Fatalf("rename origins = %+v; want a/a.go -> b/a.go importing p", origins.Imports)
	}
	if len(origins.Packages) != 1 || origins.Packages[0].From != "a" || origins.Packages[0].To != "b" {
		t.Fatalf("package origins = %+v; want a -> b", origins.Packages)
	}
	if len(origins.Inputs) != 1 || len(origins.Inputs["manifest.json"]) != 64 {
		t.Fatalf("registry input binding = %+v", origins.Inputs)
	}
}

func TestReadRequiresOrderedDirtyMaps(t *testing.T) {
	t.Parallel()
	root := testrepo.Init(t, map[string]string{"list.txt": "", "go.mod": "module example.com/m\n\ngo 1.27\n"})
	base := testrepo.Git(t, root, "rev-parse", "HEAD")
	for _, id := range []string{"20261220000000-first", "20261220000001-second"} {
		testrepo.Write(t, root, map[string]string{"tools/moves/registry/" + id + "/manifest.json": `{}`})
	}
	if _, err := Read(testrepo.Context(context.Background()), root, base, []string{"list.txt"}); err == nil || !strings.Contains(err.Error(), "unordered-move-map") {
		t.Fatalf("two uncommitted maps: %v; want missing history order", err)
	}
}

func TestReadBootstrapDoesNotTransformMaps(t *testing.T) {
	t.Parallel()
	root := testrepo.Init(t, map[string]string{"go.mod": "module example.com/m\n\ngo 1.27\n"})
	base := testrepo.Git(t, root, "rev-parse", "HEAD")
	testrepo.Write(t, root, map[string]string{"tools/moves/registry/20261220000000-unsupported/manifest.json": `{}`})
	got, err := Read(testrepo.Context(context.Background()), root, base, []string{"one.txt", "two.txt"})
	if err != nil || len(got.Maps) != 0 || len(got.Lists) != 0 {
		t.Fatalf("bootstrap = %+v, %v; want no transforms", got, err)
	}
}

func TestPatchesRemoveButNeverSupplyOrigins(t *testing.T) {
	t.Parallel()
	const imported = "package a\n\nimport _ \"example.com/m/p\"\n"
	files := map[string]string{
		"go.mod":                  "module example.com/m\n\ngo 1.27\n",
		"x/a/a.go":                imported,
		"x/a/b.go":                "package a\n",
		"p/p.go":                  "package p\n",
		"testdata/fixture/go.mod": "module example.com/m/p\n\ngo 1.27\n",
		"testdata/fixture/p.go":   "package p\n",
		"list.txt":                "x/a/a.go p rule remover\n",
	}
	root := testrepo.Init(t, files)
	base := testrepo.Git(t, root, "rev-parse", "HEAD")
	removal := "diff --git a/y/a/a.go b/y/a/a.go\nindex " + blobID(imported) + ".." + blobID("package a\n") + " 100644\n--- a/y/a/a.go\n+++ b/y/a/a.go\n@@ -1,3 +1 @@\n package a\n-\n-import _ \"example.com/m/p\"\n"
	addition := "diff --git a/y/a/b.go b/y/a/b.go\nindex " + blobID("package a\n") + ".." + blobID(imported) + " 100644\n--- a/y/a/b.go\n+++ b/y/a/b.go\n@@ -1 +1,3 @@\n package a\n+\n+import _ \"example.com/m/p\"\n"
	manifest, err := json.Marshal(map[string]any{
		"id": "20261220000000-patched", "kind": "file_rename", "sources": []string{"x/a"}, "destinations": []string{"y/a"},
		"patches": []string{"remove.diff", "add.diff"}, "patches_base": base, "writes": []string{"**"},
	})
	if err != nil {
		t.Fatal(err)
	}
	testrepo.Write(t, root, map[string]string{
		"tools/moves/registry/20261220000000-patched/manifest.json": string(manifest),
		"tools/moves/registry/20261220000000-patched/remove.diff":   removal,
		"tools/moves/registry/20261220000000-patched/add.diff":      addition,
	})
	got, err := Read(testrepo.Context(context.Background()), root, base, []string{"list.txt"})
	if err != nil {
		t.Fatal(err)
	}
	origins := got.Maps[0]
	if len(origins.Dropped) != 1 || origins.Dropped[0].File != "y/a/a.go" || origins.Dropped[0].Package != "p" {
		t.Fatalf("patch removals = %+v; want the moved a.go import", origins.Dropped)
	}
	if len(origins.Imports) != 1 || len(origins.Imports[0].To) != 1 || origins.Imports[0].To[0].File != "y/a/a.go" {
		t.Fatalf("kind origins = %+v; want the rename of a.go alone", origins.Imports)
	}
	if text := fmt.Sprintf("%+v", origins); strings.Contains(text, "y/a/b.go") {
		t.Fatalf("a patch-added import became an origin: %s", text)
	}
}

func TestExtractionOriginsFollowTheMovedDeclaration(t *testing.T) {
	t.Parallel()
	files := map[string]string{
		"go.mod":   "module example.com/m\n\ngo 1.27\n",
		"p/p.go":   "package p\n\ntype T int\n",
		"src/a.go": "package src\n\nimport \"example.com/m/p\"\n\nfunc Moved() p.T { var v p.T; return v }\n",
		"src/b.go": "package src\n\nimport \"example.com/m/p\"\n\nfunc Kept() p.T { var v p.T; return v }\n",
		"list.txt": "src/a.go p rule remover\nsrc/b.go p rule remover\n",
	}
	root := testrepo.Init(t, files)
	base := testrepo.Git(t, root, "rev-parse", "HEAD")
	manifest, err := json.Marshal(map[string]any{
		"id": "20261220000000-extract", "kind": "go_decl_extract", "sources": []string{"src"}, "destinations": []string{"dst/d.go"},
		"source_package": "example.com/m/src", "dest_package": "example.com/m/dst", "funcs": []string{"Moved"}, "writes": []string{"**"},
	})
	if err != nil {
		t.Fatal(err)
	}
	testrepo.Write(t, root, map[string]string{"tools/moves/registry/20261220000000-extract/manifest.json": string(manifest)})
	got, err := Read(testrepo.Context(context.Background()), root, base, []string{"list.txt"})
	if err != nil {
		t.Fatal(err)
	}
	imports := got.Maps[0].Imports
	if len(imports) != 1 || imports[0].From.File != "src/a.go" || len(imports[0].To) != 1 || imports[0].To[0].File != "dst/d.go" || imports[0].To[0].Package != "p" {
		t.Fatalf("extraction origins = %+v; want src/a.go's p import to follow Moved into dst/d.go alone", imports)
	}
}

func TestReadOriginsResolveRepositoryPackages(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		files    map[string]string
		imported string
		caller   string
		want     string
	}{
		{
			name: "root package beats fixture module prefixes",
			files: map[string]string{
				"go.mod":                              "module example.com/m\n\ngo 1.27\n",
				"p/p.go":                              "package p\n",
				"tools/moves/registry/fixture/go.mod": "module example.com/m/p\n\ngo 1.27\n",
				"tools/moves/registry/fixture/p.go":   "package p\n",
			},
			imported: "example.com/m/p", want: "p",
		},
		{
			name: "own module beats duplicate fixtures without workspace",
			files: map[string]string{
				"go.mod":     "module example.com/m\n\ngo 1.27\n",
				"p/p.go":     "package p\n",
				"aaa/go.mod": "module example.com/m\n\ngo 1.27\n",
				"aaa/p/p.go": "package p\n",
			},
			imported: "example.com/m/p", want: "p",
		},
		{
			name: "own module cannot borrow a missing package from a fixture",
			files: map[string]string{
				"go.mod":     "module example.com/m\n\ngo 1.27\n",
				"aaa/go.mod": "module example.com/m\n\ngo 1.27\n",
				"aaa/p/p.go": "package p\n",
			},
			imported: "example.com/m/p",
		},
		{
			name: "workspace selects used duplicate and excludes longer fixture",
			files: map[string]string{
				"go.work":                 "go 1.27\n\nuse (\n .\n ./service\n)\n",
				"go.mod":                  "module example.com/client\n\ngo 1.27\n",
				"service/go.mod":          "module example.com/m\n\ngo 1.27\n",
				"service/p/p.go":          "package p\n",
				"aaa/go.mod":              "module example.com/m\n\ngo 1.27\n",
				"aaa/p/p.go":              "package p\n",
				"testdata/fixture/go.mod": "module example.com/m/p\n\ngo 1.27\n",
				"testdata/fixture/p.go":   "package p\n",
			},
			imported: "example.com/m/p", want: "service/p",
		},
		{
			name: "used modules need the imported package",
			files: map[string]string{
				"go.work":               "go 1.27\n\nuse (\n .\n ./longer\n)\n",
				"go.mod":                "module example.com/m\n\ngo 1.27\n",
				"p/q/q.go":              "package q\n",
				"longer/go.mod":         "module example.com/m/p\n\ngo 1.27\n",
				"longer/other/other.go": "package other\n",
			},
			imported: "example.com/m/p/q", want: "p/q",
		},
		{
			name: "nested module owns its packages",
			files: map[string]string{
				"go.mod":        "module example.com/m\n\ngo 1.27\n",
				"nested/go.mod": "module example.com/nested\n\ngo 1.27\n",
				"nested/p/p.go": "package p\n",
			},
			imported: "example.com/nested/p", caller: "nested/", want: "nested/p",
		},
		{
			name: "nested module beats duplicate fixtures without workspace",
			files: map[string]string{
				"nested/go.mod": "module example.com/m\n\ngo 1.27\n",
				"nested/p/p.go": "package p\n",
				"aaa/go.mod":    "module example.com/m\n\ngo 1.27\n",
				"aaa/p/p.go":    "package p\n",
			},
			imported: "example.com/m/p", caller: "nested/", want: "nested/p",
		},
		{
			name: "parent module cannot cross nested boundary",
			files: map[string]string{
				"go.mod":        "module example.com/m\n\ngo 1.27\n",
				"nested/go.mod": "module example.com/nested\n\ngo 1.27\n",
				"nested/p/p.go": "package p\n",
			},
			imported: "example.com/m/nested/p",
		},
		{
			name: "missing package has no origin",
			files: map[string]string{
				"go.mod":       "module example.com/m\n\ngo 1.27\n",
				"p/readme.txt": "not a Go package\n",
			},
			imported: "example.com/m/p",
		},
		{
			name: "test only package has no origin",
			files: map[string]string{
				"go.mod":      "module example.com/m\n\ngo 1.27\n",
				"p/p_test.go": "package p\n",
			},
			imported: "example.com/m/p",
		},
		{
			name: "ignored Go filenames do not establish a package",
			files: map[string]string{
				"go.mod":        "module example.com/m\n\ngo 1.27\n",
				"p/_ignored.go": "package p\n",
				"p/.ignored.go": "package p\n",
			},
			imported: "example.com/m/p",
		},
		{
			name: "unselected module has no workspace origin",
			files: map[string]string{
				"go.work":        "go 1.27\n\nuse .\n",
				"go.mod":         "module example.com/client\n\ngo 1.27\n",
				"service/go.mod": "module example.com/m\n\ngo 1.27\n",
				"service/p/p.go": "package p\n",
			},
			imported: "example.com/m/p",
		},
		{
			name: "ambiguous modules do not invent ownership",
			files: map[string]string{
				"go.work":    "go 1.27\n\nuse (\n .\n ./one\n ./two\n)\n",
				"go.mod":     "module example.com/client\n\ngo 1.27\n",
				"one/go.mod": "module example.com/m\n\ngo 1.27\n",
				"one/p/p.go": "package p\n",
				"two/go.mod": "module example.com/m\n\ngo 1.27\n",
				"two/p/p.go": "package p\n",
			},
			imported: "example.com/m/p",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			from, to := tc.caller+"a/a.go", tc.caller+"b/a.go"
			tc.files[from] = fmt.Sprintf("package a\n\nimport _ %q\n", tc.imported)
			tc.files["list.txt"] = from + " " + tc.want + " rule remover\n"
			root := testrepo.Init(t, tc.files)
			base := testrepo.Git(t, root, "rev-parse", "HEAD")
			m, err := json.Marshal(map[string]any{
				"id": "20261220000000-rename", "kind": "file_rename", "sources": []string{tc.caller + "a"},
				"destinations": []string{tc.caller + "b"}, "writes": []string{"**"},
			})
			if err != nil {
				t.Fatal(err)
			}
			testrepo.Write(t, root, map[string]string{
				"tools/moves/registry/20261220000000-rename/manifest.json": string(m),
			})
			got, err := Read(testrepo.Context(context.Background()), root, base, []string{"list.txt"})
			if err != nil {
				t.Fatal(err)
			}
			if len(got.Maps) != 1 {
				t.Fatalf("maps = %+v; want the rename", got.Maps)
			}
			imports := got.Maps[0].Imports
			if tc.want == "" {
				if len(imports) != 0 {
					t.Fatalf("unresolved import acquired origins: %+v", imports)
				}
				return
			}
			if len(imports) != 1 || imports[0].From.File != from || imports[0].From.Package != tc.want ||
				len(imports[0].To) != 1 || imports[0].To[0].File != to || imports[0].To[0].Package != tc.want {
				t.Fatalf("rename origins = %+v; want %s -> %s importing %s", imports, from, to, tc.want)
			}
		})
	}
}

func TestReadOriginsResolveRenamedPackages(t *testing.T) {
	t.Parallel()
	root := testrepo.Init(t, map[string]string{
		"go.work":                 "go 1.27\n\nuse (\n .\n ./service\n)\n",
		"go.mod":                  "module example.com/client\n\ngo 1.27\n",
		"a/a.go":                  "package a\n\nimport _ \"example.com/m/p\"\n",
		"service/go.mod":          "module example.com/m\n\ngo 1.27\n",
		"service/p/p.go":          "package p\n",
		"aaa/go.mod":              "module example.com/m\n\ngo 1.27\n",
		"aaa/p/p.go":              "package p\n",
		"testdata/fixture/go.mod": "module example.com/m/p\n\ngo 1.27\n",
		"testdata/fixture/p.go":   "package p\n",
		"list.txt":                "a/a.go service/p rule remover\n",
	})
	base := testrepo.Git(t, root, "rev-parse", "HEAD")
	testrepo.Write(t, root, map[string]string{
		"tools/moves/registry/20261220000000-rename/manifest.json": `{"id":"20261220000000-rename","kind":"file_rename","sources":["service/p"],"destinations":["service/q"],"writes":["**"]}`,
	})
	got, err := Read(testrepo.Context(context.Background()), root, base, []string{"list.txt"})
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Maps) != 1 {
		t.Fatalf("maps = %+v; want the package rename", got.Maps)
	}
	imports := got.Maps[0].Imports
	if len(imports) != 1 || imports[0].From.File != "a/a.go" || imports[0].From.Package != "service/p" ||
		len(imports[0].To) != 1 || imports[0].To[0].File != "a/a.go" || imports[0].To[0].Package != "service/q" {
		t.Fatalf("package rename origins = %+v; want a/a.go's import service/p -> service/q", imports)
	}
}

func TestReadModuleMergeOriginsKeepPackageIdentity(t *testing.T) {
	t.Parallel()
	root := testrepo.Init(t, map[string]string{
		"go.work":                 "go 1.27\n\nuse (\n ./service\n ./service/nested\n)\n",
		"service/go.mod":          "module example.com/m\n\ngo 1.27\n",
		"service/a/a.go":          "package a\n\nimport _ \"example.com/m/p\"\n",
		"service/p/p.go":          "package p\n",
		"service/nested/go.mod":   "module example.com/nested\n\ngo 1.27\n",
		"service/nested/a/a.go":   "package a\n\nimport _ \"example.com/m/p\"\n",
		"testdata/fixture/go.mod": "module example.com/m/p\n\ngo 1.27\n",
		"testdata/fixture/p.go":   "package p\n",
		"list.txt":                "service/nested/a/a.go service/p rule remover\n",
	})
	base := testrepo.Git(t, root, "rev-parse", "HEAD")
	testrepo.Commit(t, root, map[string]string{
		"tools/moves/registry/20261220000000-fold/manifest.json": `{"id":"20261220000000-fold","kind":"module_merge","sources":["service","service/nested"],"module":"example.com/root","writes":["**"]}`,
	}, nil, "fold module map")
	testrepo.Write(t, root, map[string]string{
		"tools/moves/registry/20261220000001-rename/manifest.json": `{"id":"20261220000001-rename","kind":"file_rename","sources":["service/nested/a"],"destinations":["service/nested/b"],"writes":["**"]}`,
	})
	got, err := Read(testrepo.Context(context.Background()), root, base, []string{"list.txt"})
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Maps) != 2 {
		t.Fatalf("maps = %+v; want the fold followed by the rename", got.Maps)
	}
	if imports := got.Maps[0].Imports; len(imports) != 0 {
		t.Fatalf("module fold changed repository package identities: %+v", imports)
	}
	imports := got.Maps[1].Imports
	if len(imports) != 1 || imports[0].From.File != "service/nested/a/a.go" || imports[0].From.Package != "service/p" ||
		len(imports[0].To) != 1 || imports[0].To[0].File != "service/nested/b/a.go" || imports[0].To[0].Package != "service/p" {
		t.Fatalf("post-fold rename origins = %+v; want service/nested/a/a.go -> service/nested/b/a.go importing service/p", imports)
	}
}

func TestReadOriginsUseWorkspaceModuleRoots(t *testing.T) {
	t.Parallel()
	root := testrepo.Init(t, map[string]string{
		"go.work":                 "go 1.27\n\nuse (\n .\n \"./testdata/service\"\n)\n",
		"go.mod":                  "module example.com/client\n\ngo 1.27\n",
		"a/a.go":                  "package a\n\nimport _ \"example.com/m\"\n",
		"testdata/service/go.mod": "module example.com/m\n\ngo 1.27\n",
		"testdata/service/m.go":   "package m\n",
		"service/go.mod":          "module example.com/m\n\ngo 1.27\n",
		"service/m.go":            "package m\n",
		"list.txt":                "a/a.go testdata/service rule remover\n",
	})
	base := testrepo.Git(t, root, "rev-parse", "HEAD")
	testrepo.Write(t, root, map[string]string{
		"tools/moves/registry/20261220000000-rename/manifest.json": `{"id":"20261220000000-rename","kind":"file_rename","sources":["a"],"destinations":["b"],"writes":["**"]}`,
	})
	got, err := Read(testrepo.Context(context.Background()), root, base, []string{"list.txt"})
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Maps) != 1 {
		t.Fatalf("maps = %+v; want the rename", got.Maps)
	}
	imports := got.Maps[0].Imports
	if len(imports) != 1 || imports[0].From.File != "a/a.go" || imports[0].From.Package != "testdata/service" ||
		len(imports[0].To) != 1 || imports[0].To[0].File != "b/a.go" || imports[0].To[0].Package != "testdata/service" {
		t.Fatalf("workspace module-root origins = %+v; want a/a.go -> b/a.go importing testdata/service", imports)
	}
}

func TestReadOriginsRejectMalformedWorkspace(t *testing.T) {
	t.Parallel()
	root := testrepo.Init(t, map[string]string{
		"go.work":  "go 1.27\n\nuse (\n",
		"go.mod":   "module example.com/m\n\ngo 1.27\n",
		"a/a.go":   "package a\n\nimport _ \"example.com/m/p\"\n",
		"p/p.go":   "package p\n",
		"list.txt": "a/a.go p rule remover\n",
	})
	base := testrepo.Git(t, root, "rev-parse", "HEAD")
	testrepo.Write(t, root, map[string]string{
		"tools/moves/registry/20261220000000-rename/manifest.json": `{"id":"20261220000000-rename","kind":"file_rename","sources":["a"],"destinations":["b"],"writes":["**"]}`,
	})
	if _, err := Read(testrepo.Context(context.Background()), root, base, []string{"list.txt"}); err == nil || !strings.Contains(err.Error(), "go.work") {
		t.Fatalf("malformed workspace = %v; want a go.work parse error", err)
	}
}

func TestReadOriginsKeepUnusedNestedModuleBoundary(t *testing.T) {
	t.Parallel()
	root := testrepo.Init(t, map[string]string{
		"go.work":       "go 1.27\n\nuse .\n",
		"go.mod":        "module example.com/m\n\ngo 1.27\n",
		"a/a.go":        "package a\n\nimport _ \"example.com/m/nested/p\"\n",
		"nested/go.mod": "module example.com/nested\n\ngo 1.27\n",
		"nested/p/p.go": "package p\n",
		"list.txt":      "a/a.go nested/p rule remover\n",
	})
	base := testrepo.Git(t, root, "rev-parse", "HEAD")
	testrepo.Write(t, root, map[string]string{
		"tools/moves/registry/20261220000000-rename/manifest.json": `{"id":"20261220000000-rename","kind":"file_rename","sources":["a"],"destinations":["b"],"writes":["**"]}`,
	})
	got, err := Read(testrepo.Context(context.Background()), root, base, []string{"list.txt"})
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Maps) != 1 || len(got.Maps[0].Imports) != 0 {
		t.Fatalf("unused nested module origins = %+v; want no parent-module import origin", got.Maps)
	}
}
