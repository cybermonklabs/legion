package provenance

import (
	"context"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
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
	got, err := Read(testrepo.Context(context.Background()), root, base, []string{"list.txt"}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if got.Version != 2 || got.Mode != "head" || got.Tail != nil || string(got.Lists["list.txt"]) != files["list.txt"] || len(got.Maps) != 1 || got.Maps[0].Gap != nil {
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
	if _, err := Read(testrepo.Context(context.Background()), root, base, []string{"list.txt"}, Options{}); err == nil || !strings.Contains(err.Error(), "unordered-move-map") {
		t.Fatalf("two uncommitted maps: %v; want missing history order", err)
	}
}

func TestReadBootstrapDoesNotTransformMaps(t *testing.T) {
	t.Parallel()
	root := testrepo.Init(t, map[string]string{"go.mod": "module example.com/m\n\ngo 1.27\n"})
	base := testrepo.Git(t, root, "rev-parse", "HEAD")
	testrepo.Write(t, root, map[string]string{"tools/moves/registry/20261220000000-unsupported/manifest.json": `{}`})
	got, err := Read(testrepo.Context(context.Background()), root, base, []string{"one.txt", "two.txt"}, Options{})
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
	got, err := Read(testrepo.Context(context.Background()), root, base, []string{"list.txt"}, Options{})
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
	testrepo.Write(t, root, map[string]string{
		"tools/moves/registry/20261220000000-extract/manifest.json":   string(manifest),
		"tools/moves/registry/20261220000000-extract/testdata/go.mod": "module example.com/m\n\ngo 1.27\n",
		"tools/moves/registry/20261220000000-extract/testdata/p/p.go": "package p\n\nimport _ \"example.com/m/dst\"\n",
	})
	got, err := Read(testrepo.Context(context.Background()), root, base, []string{"list.txt"}, Options{})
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
			got, err := Read(testrepo.Context(context.Background()), root, base, []string{"list.txt"}, Options{})
			if tc.want == "" {
				if err == nil || !strings.Contains(err.Error(), from) || !strings.Contains(err.Error(), tc.imported) {
					t.Fatalf("unresolved local import = %+v, %v; want error naming %s and %s", got, err, from, tc.imported)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if len(got.Maps) != 1 {
				t.Fatalf("maps = %+v; want the rename", got.Maps)
			}
			imports := got.Maps[0].Imports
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
	got, err := Read(testrepo.Context(context.Background()), root, base, []string{"list.txt"}, Options{})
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
	got, err := Read(testrepo.Context(context.Background()), root, base, []string{"list.txt"}, Options{})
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
	got, err := Read(testrepo.Context(context.Background()), root, base, []string{"list.txt"}, Options{})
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
	if _, err := Read(testrepo.Context(context.Background()), root, base, []string{"list.txt"}, Options{}); err == nil || !strings.Contains(err.Error(), "go.work") {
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
	got, err := Read(testrepo.Context(context.Background()), root, base, []string{"list.txt"}, Options{})
	if err == nil || !strings.Contains(err.Error(), "a/a.go") || !strings.Contains(err.Error(), "example.com/m/nested/p") {
		t.Fatalf("unused nested module origins = %+v, %v; want fail-closed error naming a/a.go and example.com/m/nested/p", got, err)
	}
}

func TestReadMergedRangeContinuity(t *testing.T) {
	t.Parallel()
	const imported = "package a\n\nimport _ \"example.com/m/p\"\n"
	for _, tc := range []struct {
		name        string
		edit        func(*testing.T, string)
		wantImport  bool
		wantPackage string
		wantRemoved string
		wantAdded   string
	}{
		{"import disappears and returns", func(t *testing.T, root string) {
			testrepo.Commit(t, root, map[string]string{"a/a.go": "package a\n"}, nil, "remove import")
			testrepo.Commit(t, root, map[string]string{"a/a.go": imported}, nil, "restore import")
		}, true, "", "", ""},
		{"ordinary rename grants no successor", func(t *testing.T, root string) {
			testrepo.Commit(t, root, map[string]string{"b/a.go": imported}, []string{"a/a.go"}, "ordinary rename")
		}, true, "a", "", ""},
		{"package disappears and returns", func(t *testing.T, root string) {
			testrepo.Commit(t, root, nil, []string{"p/p.go"}, "remove package")
			testrepo.Commit(t, root, map[string]string{"p/p.go": "package p\n"}, nil, "restore package")
		}, false, "p", "", ""},
		{"list disappears and returns", func(t *testing.T, root string) {
			testrepo.Commit(t, root, map[string]string{"list.txt": ""}, nil, "remove allowance")
			testrepo.Commit(t, root, map[string]string{"list.txt": "a/a.go p rule old\n"}, nil, "restore allowance")
		}, false, "", "a/a.go p rule old", ""},
		{"remover label changes", func(t *testing.T, root string) {
			testrepo.Commit(t, root, map[string]string{"list.txt": "a/a.go p rule new\n"}, nil, "change label")
		}, false, "", "a/a.go p rule old", "a/a.go p rule new"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, tail := range []bool{false, true} {
				t.Run(map[bool]string{false: "gap", true: "tail"}[tail], func(t *testing.T) {
					root := testrepo.Init(t, map[string]string{
						"go.mod": "module example.com/m\n\ngo 1.27\n",
						"a/a.go": imported, "p/p.go": "package p\n",
						"marker": "marker\n", "list.txt": "a/a.go p rule old\n",
					})
					base := testrepo.Git(t, root, "rev-parse", "HEAD")
					if !tail {
						tc.edit(t, root)
					}
					testrepo.Commit(t, root, map[string]string{
						"moved-marker": "marker\n",
						"tools/moves/registry/20261220000000-marker/manifest.json": `{"id":"20261220000000-marker","kind":"file_rename","sources":["marker"],"destinations":["moved-marker"],"writes":["**"]}`,
					}, []string{"marker"}, "verified marker move")
					if tail {
						tc.edit(t, root)
					}
					got, err := Read(testrepo.Context(context.Background()), root, base, []string{"list.txt"}, Options{Mode: "merged-range"})
					if err != nil {
						t.Fatal(err)
					}
					if got.Mode != "merged-range" || len(got.Maps) != 1 || got.Maps[0].Gap == nil || got.Tail == nil {
						t.Fatalf("merged-range document = %+v", got)
					}
					facts := got.Maps[0].Gap
					if tail {
						facts = got.Tail
					}
					if tc.wantImport {
						if len(facts.Imports) != 1 || facts.Imports[0].File != "a/a.go" || facts.Imports[0].Package != "p" {
							t.Fatalf("removed imports = %+v; want a/a.go importing p", facts.Imports)
						}
					} else if len(facts.Imports) != 0 {
						t.Fatalf("unchanged imports were removed: %+v", facts.Imports)
					}
					if tc.wantPackage != "" && (len(facts.Packages) != 1 || facts.Packages[0] != tc.wantPackage) {
						t.Fatalf("removed packages = %+v; want %s", facts.Packages, tc.wantPackage)
					}
					if tc.wantRemoved != "" {
						if len(facts.Lists) == 0 || facts.Lists[0].Path != "list.txt" || len(facts.Lists[0].Removed) != 1 || facts.Lists[0].Removed[0] != tc.wantRemoved {
							t.Fatalf("list removal facts = %+v", facts.Lists)
						}
						if tc.wantAdded != "" && (len(facts.Lists[0].Added) != 1 || facts.Lists[0].Added[0] != tc.wantAdded) {
							t.Fatalf("label-only addition facts = %+v", facts.Lists)
						}
					}
					if len(got.Maps[0].Imports) != 0 || len(got.Maps[0].Packages) != 0 {
						t.Fatalf("ordinary edits acquired map substitutions: %+v", got.Maps[0])
					}
				})
			}
		})
	}
}

func TestReadMergedRangeRejectsNonFirstParentBase(t *testing.T) {
	t.Parallel()
	root := testrepo.Init(t, map[string]string{"list.txt": "", "marker": "base\n"})
	testrepo.Git(t, root, "checkout", "-q", "-b", "side")
	side := testrepo.Commit(t, root, map[string]string{"side": "side\n"}, nil, "side")
	testrepo.Git(t, root, "checkout", "-q", "main")
	testrepo.Commit(t, root, map[string]string{"main": "main\n"}, nil, "main")
	testrepo.Git(t, root, "merge", "-q", "--no-ff", "-m", "merge side", "side")
	if _, err := Read(testrepo.Context(context.Background()), root, side, []string{"list.txt"}, Options{Mode: "merged-range"}); err == nil {
		t.Fatal("accepted a comparison base outside the head's first-parent history")
	}
}

func TestPatchesRetireOriginsAtEveryStep(t *testing.T) {
	t.Parallel()
	const imported = "package a\n\nimport _ \"example.com/m/p\"\n"
	const bare = "package a\n"
	root := testrepo.Init(t, map[string]string{
		"go.mod":   "module example.com/m\n\ngo 1.27\n",
		"x/a/a.go": imported, "p/p.go": "package p\n", "list.txt": "x/a/a.go p rule remover\n",
	})
	base := testrepo.Git(t, root, "rev-parse", "HEAD")
	remove := "diff --git a/y/a/a.go b/y/a/a.go\nindex " + blobID(imported) + ".." + blobID(bare) + " 100644\n--- a/y/a/a.go\n+++ b/y/a/a.go\n@@ -1,3 +1 @@\n package a\n-\n-import _ \"example.com/m/p\"\n"
	restore := "diff --git a/y/a/a.go b/y/a/a.go\nindex " + blobID(bare) + ".." + blobID(imported) + " 100644\n--- a/y/a/a.go\n+++ b/y/a/a.go\n@@ -1 +1,3 @@\n package a\n+\n+import _ \"example.com/m/p\"\n"
	data, err := json.Marshal(map[string]any{
		"id": "20261220000000-patched", "kind": "file_rename", "sources": []string{"x/a"}, "destinations": []string{"y/a"},
		"patches": []string{"remove.diff", "restore.diff"}, "patches_base": base, "writes": []string{"**"},
	})
	if err != nil {
		t.Fatal(err)
	}
	testrepo.Write(t, root, map[string]string{
		"tools/moves/registry/20261220000000-patched/manifest.json": string(data),
		"tools/moves/registry/20261220000000-patched/remove.diff":   remove,
		"tools/moves/registry/20261220000000-patched/restore.diff":  restore,
	})
	got, err := Read(testrepo.Context(context.Background()), root, base, []string{"list.txt"}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Maps) != 1 || len(got.Maps[0].Dropped) != 1 || got.Maps[0].Dropped[0].File != "y/a/a.go" || got.Maps[0].Dropped[0].Package != "p" {
		t.Fatalf("multi-step patch removals = %+v; want the temporarily removed origin retired", got.Maps)
	}
}

func TestReadMergedRangeOriginsUseEntryPreimage(t *testing.T) {
	t.Parallel()
	root := testrepo.Init(t, map[string]string{
		"go.mod":   "module example.com/m\n\ngo 1.27\n",
		"p/p.go":   "package p\n\ntype T int\n",
		"src/a.go": "package src\n\nimport \"example.com/m/p\"\n\nfunc Kept() p.T { return 0 }\n\nfunc Moved() int { return 0 }\n",
		"list.txt": "src/a.go p rule remover\n",
	})
	base := testrepo.Git(t, root, "rev-parse", "HEAD")
	testrepo.Commit(t, root, map[string]string{
		"src/a.go": "package src\n\nimport \"example.com/m/p\"\n\nfunc Kept() int { return 0 }\n\nfunc Moved() p.T { return 0 }\n",
	}, nil, "shift import use")
	testrepo.Commit(t, root, map[string]string{
		"src/a.go": "package src\n\nfunc Kept() int { return 0 }\n",
		"dst/d.go": "package dst\n\nimport \"example.com/m/p\"\n\nfunc Moved() p.T { return 0 }\n",
		"list.txt": "dst/d.go p rule remover\n",
		"tools/moves/registry/20261220000000-extract/manifest.json": `{"id":"20261220000000-extract","kind":"go_decl_extract","sources":["src"],"destinations":["dst/d.go"],"source_package":"example.com/m/src","dest_package":"example.com/m/dst","funcs":["Moved"],"non_go_targets":["list.txt"],"writes":["**"]}`,
	}, nil, "extract moved function")
	got, err := Read(testrepo.Context(context.Background()), root, base, []string{"list.txt"}, Options{Mode: "merged-range"})
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Maps) != 1 || len(got.Maps[0].Imports) != 1 {
		t.Fatalf("extraction origins = %+v; want the import used by the actual preimage's Moved", got.Maps)
	}
	change := got.Maps[0].Imports[0]
	if change.From.File != "src/a.go" || change.From.Package != "p" || len(change.To) != 1 || change.To[0].File != "dst/d.go" || change.To[0].Package != "p" {
		t.Fatalf("extraction origin = %+v; want src/a.go -> dst/d.go importing p", change)
	}
	if len(got.Maps[0].Gap.Imports) != 0 {
		t.Fatalf("same-file declaration shift removed an import identity: %+v", got.Maps[0].Gap)
	}
}

func TestReadMergedRangeOrdersMapsWithinMergeEntry(t *testing.T) {
	t.Parallel()
	const imported = "package a\n\nimport _ \"example.com/m/p\"\n"
	root := testrepo.Init(t, map[string]string{
		"go.mod": "module example.com/m\n\ngo 1.27\n",
		"a/a.go": imported, "p/p.go": "package p\n", "list.txt": "a/a.go p rule remover\n",
	})
	base := testrepo.Git(t, root, "rev-parse", "HEAD")
	testrepo.Git(t, root, "checkout", "-q", "-b", "moves")
	testrepo.Commit(t, root, map[string]string{
		"b/a.go": imported,
		"tools/moves/registry/20261220000002-first/manifest.json": `{"id":"20261220000002-first","kind":"file_rename","sources":["a"],"destinations":["b"],"writes":["**"]}`,
	}, []string{"a/a.go"}, "first move")
	testrepo.Commit(t, root, map[string]string{
		"c/a.go": imported,
		"tools/moves/registry/20261220000001-second/manifest.json": `{"id":"20261220000001-second","kind":"file_rename","sources":["b"],"destinations":["c"],"writes":["**"]}`,
	}, []string{"b/a.go"}, "second move")
	testrepo.Git(t, root, "checkout", "-q", "main")
	testrepo.Commit(t, root, map[string]string{"ordinary.txt": "ordinary\n"}, nil, "ordinary change")
	testrepo.Git(t, root, "merge", "-q", "--no-ff", "-m", "merge moves", "moves")
	got, err := Read(testrepo.Context(context.Background()), root, base, []string{"list.txt"}, Options{Mode: "merged-range"})
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Maps) != 2 || got.Maps[0].ID != "20261220000002-first" || got.Maps[1].ID != "20261220000001-second" {
		t.Fatalf("merged entry map order = %+v; want branch history order", got.Maps)
	}
	for i, files := range [][2]string{{"a/a.go", "b/a.go"}, {"b/a.go", "c/a.go"}} {
		imports := got.Maps[i].Imports
		if len(imports) != 1 || imports[0].From.File != files[0] || len(imports[0].To) != 1 || imports[0].To[0].File != files[1] {
			t.Fatalf("merged entry map %d = %+v; want %s -> %s", i, imports, files[0], files[1])
		}
		if got.Maps[i].LayerEnd == nil || *got.Maps[i].LayerEnd != (i == 1) {
			t.Fatalf("merged entry map %d layer end = %+v; want %t", i, got.Maps[i].LayerEnd, i == 1)
		}
		if i == 0 && got.Maps[i].CompletedLists != nil {
			t.Fatalf("intermediate map holds completed lists: %+v", got.Maps[i].CompletedLists)
		}
	}
	if len(got.Maps[1].CompletedLists) != 1 || string(got.Maps[1].CompletedLists["list.txt"]) != "a/a.go p rule remover\n" {
		t.Fatalf("merged entry completed lists = %+v; want the final commit's raw bytes", got.Maps[1].CompletedLists)
	}
}

func TestReadMergedRangeRejectsUnverifiedMapInputs(t *testing.T) {
	t.Parallel()
	for _, dirty := range []bool{false, true} {
		t.Run(map[bool]string{false: "changed registry input", true: "uncommitted map"}[dirty], func(t *testing.T) {
			root := testrepo.Init(t, map[string]string{"marker": "marker\n", "list.txt": "opaque\n"})
			base := testrepo.Git(t, root, "rev-parse", "HEAD")
			files := map[string]string{
				"moved-marker": "marker\n",
				"tools/moves/registry/20261220000000-marker/manifest.json": `{"id":"20261220000000-marker","kind":"file_rename","sources":["marker"],"destinations":["moved-marker"],"writes":["**"]}`,
			}
			if dirty {
				testrepo.Write(t, root, files)
			} else {
				testrepo.Commit(t, root, files, []string{"marker"}, "move marker")
				testrepo.Write(t, root, map[string]string{"tools/moves/registry/20261220000000-marker/extra.txt": "not verified\n"})
			}
			if _, err := Read(testrepo.Context(context.Background()), root, base, []string{"list.txt"}, Options{Mode: "merged-range"}); err == nil {
				t.Fatal("accepted a map without matching committed registry evidence")
			}
		})
	}
}

func TestReadMergedRangeCompletedLists(t *testing.T) {
	t.Parallel()
	const imported = "package a\n\nimport _ \"example.com/m/p\"\n"
	for _, renamed := range []bool{false, true} {
		t.Run(map[bool]string{false: "unchanged kit removed by patch", true: "transported crossing removed by patch"}[renamed], func(t *testing.T) {
			root := testrepo.Init(t, map[string]string{
				"go.mod":   "module example.com/m\n\ngo 1.27\n",
				"src/a.go": imported, "p/p.go": "package p\n", "marker": "marker\n",
				"crossing.txt": "src/a.go p rule remover\n", "kits.txt": "p\n",
			})
			base := testrepo.Git(t, root, "rev-parse", "HEAD")
			source, destination := "marker", "moved-marker"
			list, before := "kits.txt", "p\n"
			files := map[string]string{"moved-marker": "marker\n", "kits.txt": ""}
			remove := []string{"marker"}
			targets := []string{}
			if renamed {
				source, destination = "src", "dst"
				list, before = "crossing.txt", "dst/a.go p rule remover\n"
				files = map[string]string{"dst/a.go": imported, "crossing.txt": ""}
				remove = []string{"src/a.go"}
				targets = []string{"crossing.txt"}
			}
			data, err := json.Marshal(map[string]any{
				"id": "20261220000000-removal", "kind": "file_rename",
				"sources": []string{source}, "destinations": []string{destination},
				"non_go_targets": targets, "writes": []string{"**"},
				"patches": []string{"remove.diff"}, "patches_base": base,
			})
			if err != nil {
				t.Fatal(err)
			}
			files["tools/moves/registry/20261220000000-removal/manifest.json"] = string(data)
			files["tools/moves/registry/20261220000000-removal/remove.diff"] = "diff --git a/" + list + " b/" + list + "\nindex " +
				blobID(before) + ".." + blobID("") + " 100644\n--- a/" + list + "\n+++ b/" + list + "\n@@ -1 +0,0 @@\n-" + before
			testrepo.Commit(t, root, files, remove, "move and remove allowance")
			testrepo.Commit(t, root, map[string]string{list: before}, nil, "restore allowance")
			got, err := Read(testrepo.Context(context.Background()), root, base, []string{"crossing.txt", "kits.txt"}, Options{Mode: "merged-range"})
			if err != nil {
				t.Fatal(err)
			}
			if len(got.Maps) != 1 {
				t.Fatalf("maps = %+v; want the removal map", got.Maps)
			}
			raw, err := json.Marshal(got.Maps[0])
			if err != nil {
				t.Fatal(err)
			}
			var layer struct {
				End   *bool             `json:"layer_end"`
				Lists map[string][]byte `json:"completed_lists"`
			}
			if err := json.Unmarshal(raw, &layer); err != nil {
				t.Fatal(err)
			}
			if layer.End == nil || !*layer.End || len(layer.Lists) != 2 {
				t.Fatalf("completed layer = %s; want explicit layer end and both final lists", raw)
			}
			if data, present := layer.Lists[list]; !present || len(data) != 0 {
				t.Fatalf("completed %s = %q, present %t; want the patch's empty committed list before restoration", list, data, present)
			}
			other, want := "crossing.txt", "src/a.go p rule remover\n"
			if renamed {
				other, want = "kits.txt", "p\n"
				if len(got.Maps[0].Imports) != 1 || got.Maps[0].Imports[0].To[0].File != "dst/a.go" {
					t.Fatalf("transported origins = %+v; want src/a.go -> dst/a.go before list retirement", got.Maps[0].Imports)
				}
			}
			if string(layer.Lists[other]) != want {
				t.Fatalf("completed %s = %q; want %q", other, layer.Lists[other], want)
			}
			if len(got.Tail.Lists) != 1 || len(got.Tail.Lists[0].Added) != 1 || got.Tail.Lists[0].Added[0] != strings.TrimSuffix(before, "\n") {
				t.Fatalf("restoring commit facts = %+v; want a separate later addition", got.Tail)
			}
		})
	}
}

func TestReadMergedRangeRetainsRetiredMap(t *testing.T) {
	t.Parallel()
	const id = "20261220000000-rename"
	const directory = "tools/moves/registry/" + id
	const data = `{"id":"20261220000000-rename","kind":"file_rename","sources":["a"],"destinations":["b"],"non_go_targets":["list.txt"],"writes":["**"]}`
	const imported = "package a\n\nimport _ \"example.com/m/p\"\n"
	for _, state := range []string{"committed whole retirement", "dirty whole deletion", "committed partial deletion", "dirty partial deletion", "retired with dirty remainder"} {
		t.Run(state, func(t *testing.T) {
			root := testrepo.Init(t, map[string]string{
				"go.mod": "module example.com/m\n\ngo 1.27\n",
				"a/a.go": imported, "p/p.go": "package p\n", "list.txt": "a/a.go p rule old\n",
			})
			base := testrepo.Git(t, root, "rev-parse", "HEAD")
			testrepo.Commit(t, root, map[string]string{
				"b/a.go": imported, "list.txt": "b/a.go p rule old\n",
				directory + "/manifest.json": data, directory + "/evidence.txt": "committed input\n",
			}, []string{"a/a.go"}, "rename with registry inputs")
			switch state {
			case "committed whole retirement", "retired with dirty remainder":
				testrepo.Commit(t, root, nil, []string{directory}, "retire whole map")
				if state == "retired with dirty remainder" {
					testrepo.Write(t, root, map[string]string{directory + "/evidence.txt": "dirty remainder\n"})
				}
			case "committed partial deletion":
				testrepo.Commit(t, root, nil, []string{directory + "/manifest.json"}, "delete only manifest")
			case "dirty partial deletion":
				if err := os.Remove(filepath.Join(root, filepath.FromSlash(directory), "manifest.json")); err != nil {
					t.Fatal(err)
				}
			case "dirty whole deletion":
				if err := os.RemoveAll(filepath.Join(root, filepath.FromSlash(directory))); err != nil {
					t.Fatal(err)
				}
			}
			got, err := Read(testrepo.Context(context.Background()), root, base, []string{"list.txt"}, Options{Mode: "merged-range"})
			if state != "committed whole retirement" {
				if err == nil {
					t.Fatalf("accepted %s without a complete committed retirement: %+v", state, got)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if len(got.Maps) != 1 || got.Maps[0].ID != id ||
				len(got.Maps[0].Imports) != 1 || got.Maps[0].Imports[0].To[0].File != "b/a.go" {
				t.Fatalf("retired map origins = %+v; want the historical rename retained", got.Maps)
			}
			inputs := got.Maps[0].Inputs
			if len(inputs) != 2 || inputs["manifest.json"] != fmt.Sprintf("%x", sha256.Sum256([]byte(data))) ||
				inputs["evidence.txt"] != fmt.Sprintf("%x", sha256.Sum256([]byte("committed input\n"))) {
				t.Fatalf("historical registry input binding = %+v", inputs)
			}
			raw, err := json.Marshal(got.Maps[0])
			if err != nil {
				t.Fatal(err)
			}
			var historical struct {
				Retired bool     `json:"retired"`
				Targets []string `json:"non_go_targets"`
			}
			if err := json.Unmarshal(raw, &historical); err != nil {
				t.Fatal(err)
			}
			if !historical.Retired || len(historical.Targets) != 1 || historical.Targets[0] != "list.txt" {
				t.Fatalf("historical authority = %s; want retired map with exact list authority", raw)
			}
		})
	}
}

func TestReadEmitsRequiredOriginArrays(t *testing.T) {
	t.Parallel()
	root := testrepo.Init(t, map[string]string{"marker": "marker\n", "list.txt": "opaque\n"})
	base := testrepo.Git(t, root, "rev-parse", "HEAD")
	testrepo.Commit(t, root, map[string]string{
		"moved-marker": "marker\n",
		"tools/moves/registry/20261220000000-marker/manifest.json": `{"id":"20261220000000-marker","kind":"file_rename","sources":["marker"],"destinations":["moved-marker"],"writes":["**"]}`,
	}, []string{"marker"}, "move marker")
	for _, mode := range []string{"head", "merged-range"} {
		t.Run(mode, func(t *testing.T) {
			got, err := Read(testrepo.Context(context.Background()), root, base, []string{"list.txt"}, Options{Mode: mode})
			if err != nil {
				t.Fatal(err)
			}
			raw, err := json.Marshal(got.Maps[0])
			if err != nil {
				t.Fatal(err)
			}
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(raw, &fields); err != nil {
				t.Fatal(err)
			}
			for _, key := range []string{"imports", "packages", "dropped", "dropped_packages", "non_go_targets"} {
				if string(fields[key]) != "[]" {
					t.Errorf("%s = %s; want explicit empty array", key, fields[key])
				}
			}
			if mode == "head" && (fields["layer_end"] != nil || fields["completed_lists"] != nil) {
				t.Fatalf("head mode holds merged-range layer evidence: %s", raw)
			}
		})
	}
}

func TestReadScanRootImporterContinuity(t *testing.T) {
	t.Parallel()
	const scanRoot = "packages/envoy"
	const file = scanRoot + "/_dir/a.go"
	const fixture = "tools/other/_fixtures/invalid.go"
	const imported = "package a\n\nimport _ \"example.com/m/p\"\n"
	const bare = "package a\n"
	const malformed = "package invalid\nimport (\n"
	const changedMalformed = "package invalid\nimport not_a_string\n"
	for _, patched := range []bool{false, true} {
		t.Run(fmt.Sprintf("patches %t", patched), func(t *testing.T) {
			root := testrepo.Init(t, map[string]string{
				"go.mod": "module example.com/m\n\ngo 1.27\n",
				file:     imported, "p/p.go": "package p\n", fixture: malformed,
				"marker": "marker\n", "list.txt": "held\n",
			})
			base := testrepo.Git(t, root, "rev-parse", "HEAD")
			mode := "merged-range"
			if patched {
				mode = "head"
				patch := func(file, before, after string) string {
					diff := fmt.Sprintf("diff --git a/%s b/%s\nindex %s..%s 100644\n--- a/%s\n+++ b/%s\n@@ -1,%d +1,%d @@\n",
						file, file, blobID(before), blobID(after), file, file, strings.Count(before, "\n"), strings.Count(after, "\n"))
					for line := range strings.Lines(before) {
						diff += "-" + line
					}
					for line := range strings.Lines(after) {
						diff += "+" + line
					}
					return diff
				}
				data, err := json.Marshal(map[string]any{
					"id": "20261226000201-scoped", "kind": "file_rename",
					"sources": []string{"marker"}, "destinations": []string{"moved-marker"},
					"patches": []string{"remove.diff", "restore.diff", "fixture.diff"}, "patches_base": base,
					"writes": []string{"**"},
				})
				if err != nil {
					t.Fatal(err)
				}
				testrepo.Write(t, root, map[string]string{
					"tools/moves/registry/20261226000201-scoped/manifest.json": string(data),
					"tools/moves/registry/20261226000201-scoped/remove.diff":   patch(file, imported, bare),
					"tools/moves/registry/20261226000201-scoped/restore.diff":  patch(file, bare, imported),
					"tools/moves/registry/20261226000201-scoped/fixture.diff":  patch(fixture, malformed, changedMalformed),
				})
			} else {
				testrepo.Commit(t, root, map[string]string{file: bare, fixture: changedMalformed}, nil, "remove scoped import")
				testrepo.Commit(t, root, map[string]string{file: imported, fixture: malformed}, nil, "restore scoped import")
			}
			got, err := Read(testrepo.Context(t.Context()), root, base, []string{"list.txt"}, Options{Mode: mode, ScanRoot: scanRoot})
			if err != nil {
				t.Fatal(err)
			}
			if patched {
				if len(got.Maps) != 1 || len(got.Maps[0].Dropped) != 1 || got.Maps[0].Dropped[0].File != file || got.Maps[0].Dropped[0].Package != "p" {
					t.Fatalf("scoped patch continuity = %+v; want the temporarily removed import retired", got.Maps)
				}
			} else if got.Tail == nil || len(got.Tail.Imports) != 1 || got.Tail.Imports[0].File != file || got.Tail.Imports[0].Package != "p" {
				t.Fatalf("scoped ordinary continuity = %+v; want the temporarily removed import retired", got.Tail)
			}
		})
	}
}

func TestReadRejectsInvalidScanRoot(t *testing.T) {
	t.Parallel()
	for _, root := range []string{"/absolute", "../outside", "packages/../envoy", "packages//envoy", "packages/envoy/", "packages\\envoy", "packages/envoy\n"} {
		if _, err := Read(t.Context(), "", "", nil, Options{ScanRoot: root}); err == nil || !strings.Contains(err.Error(), "scan root") {
			t.Errorf("scan root %q = %v; want refusal before reading the checkout", root, err)
		}
	}
}

func TestReadRejectsHeadGoSymlinks(t *testing.T) {
	t.Parallel()
	for _, scenario := range []string{"bootstrap", "head without map", "head with map", "merged-range"} {
		for _, eligible := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/eligible %t", scenario, eligible), func(t *testing.T) {
				files := map[string]string{"marker": "marker\n", "packages/envoy/_dir/target.txt": "package reader\n"}
				if scenario != "bootstrap" {
					files["list.txt"] = "held\n"
				}
				root := testrepo.Init(t, files)
				base := testrepo.Git(t, root, "rev-parse", "HEAD")
				links := []string{
					"packages/envoy/testdata/link.go", "packages/envoy/.fixtures/link.go",
					"packages/envoy/node_modules/link.go", "packages/envoy/_ignored.go",
					"tools/other/_fixtures/link.go",
				}
				const selected = "packages/envoy/_dir/reader.go"
				if eligible {
					links = append(links, selected)
				}
				for _, link := range links {
					full := filepath.Join(root, filepath.FromSlash(link))
					if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
						t.Fatal(err)
					}
					if err := os.Symlink("target.txt", full); err != nil {
						t.Fatal(err)
					}
				}
				changes := map[string]string{"ordinary.txt": "ordinary\n"}
				var remove []string
				if scenario == "head with map" {
					changes["tools/moves/registry/20261227000200-marker/manifest.json"] = `{"id":"20261227000200-marker","kind":"file_rename","sources":["marker"],"destinations":["moved-marker"],"writes":["**"]}`
					changes["moved-marker"] = "marker\n"
					remove = []string{"marker"}
				}
				testrepo.Commit(t, root, changes, remove, "head symlinks")
				mode := "head"
				if scenario == "merged-range" {
					mode = "merged-range"
				}
				got, err := Read(testrepo.Context(t.Context()), root, base, []string{"list.txt"}, Options{Mode: mode, ScanRoot: "packages/envoy"})
				if eligible {
					if err == nil || !strings.Contains(err.Error(), selected) || !strings.Contains(err.Error(), "not a regular file") {
						t.Fatalf("eligible head symlink = %+v, %v; want refusal naming %s", got, err, selected)
					}
					return
				}
				if err != nil {
					t.Fatalf("excluded head symlinks = %v; want no importer refusal", err)
				}
				wantMaps := 0
				if scenario == "head with map" {
					wantMaps = 1
				}
				if len(got.Maps) != wantMaps || (len(got.Lists) == 0) != (scenario == "bootstrap") {
					t.Fatalf("excluded head symlink control = %+v; want %d maps and the selected base lists", got, wantMaps)
				}
			})
		}
	}
}

func TestReadAllowsDeletedGoSymlink(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"head", "merged-range"} {
		t.Run(mode, func(t *testing.T) {
			root := testrepo.Init(t, map[string]string{"list.txt": "held\n", "packages/envoy/_dir/target.txt": "package reader\n"})
			const file = "packages/envoy/_dir/reader.go"
			if err := os.Symlink("target.txt", filepath.Join(root, filepath.FromSlash(file))); err != nil {
				t.Fatal(err)
			}
			base := testrepo.Commit(t, root, nil, nil, "preexisting symlink")
			testrepo.Commit(t, root, nil, []string{file}, "remove symlink")
			got, err := Read(testrepo.Context(t.Context()), root, base, []string{"list.txt"}, Options{Mode: mode, ScanRoot: "packages/envoy"})
			if err != nil || len(got.Maps) != 0 || string(got.Lists["list.txt"]) != "held\n" {
				t.Fatalf("deleted head symlink = %+v, %v; want a permitted removal", got, err)
			}
			if mode == "merged-range" && (got.Tail == nil || len(got.Tail.Imports) != 0) {
				t.Fatalf("deleted symlink continuity = %+v; want no parsed symlink import", got.Tail)
			}
		})
	}
}

func TestReadHeadRequiresSelectedMergeBase(t *testing.T) {
	t.Parallel()
	for _, bootstrap := range []bool{false, true} {
		for _, history := range []string{"same head", "ancestor", "second parent ancestor", "diverged", "unrelated", "multiple bases"} {
			t.Run(fmt.Sprintf("bootstrap %t/%s", bootstrap, history), func(t *testing.T) {
				files := map[string]string{"marker": "marker\n"}
				if !bootstrap {
					files["list.txt"] = "held\n"
				}
				root := testrepo.Init(t, files)
				ancestor := testrepo.Git(t, root, "rev-parse", "HEAD")
				tree := testrepo.Git(t, root, "rev-parse", "HEAD^{tree}")
				first := testrepo.Git(t, root, "commit-tree", tree, "-p", ancestor, "-m", "first")
				second := testrepo.Git(t, root, "commit-tree", tree, "-p", ancestor, "-m", "second")
				base, head := ancestor, ancestor
				switch history {
				case "ancestor":
					head = first
				case "second parent ancestor":
					base = second
					head = testrepo.Git(t, root, "commit-tree", tree, "-p", first, "-p", second, "-m", "merge")
				case "diverged":
					base, head = second, first
				case "unrelated":
					base = testrepo.Git(t, root, "commit-tree", tree, "-m", "unrelated")
					head = first
				case "multiple bases":
					base = testrepo.Git(t, root, "commit-tree", tree, "-p", first, "-p", second, "-m", "left")
					head = testrepo.Git(t, root, "commit-tree", tree, "-p", second, "-p", first, "-m", "right")
				}
				testrepo.Git(t, root, "checkout", "-q", "--detach", head)
				got, err := Read(testrepo.Context(t.Context()), root, base, []string{"list.txt"}, Options{Mode: "head"})
				switch history {
				case "diverged", "unrelated", "multiple bases":
					if err == nil || (!strings.Contains(err.Error(), "merge base") && !strings.Contains(err.Error(), "merge-base")) {
						t.Fatalf("head comparison with %s base = %+v, %v; want a merge-base refusal", history, got, err)
					}
				default:
					if err != nil || len(got.Maps) != 0 || (len(got.Lists) == 0) != bootstrap {
						t.Fatalf("head comparison with %s base = %+v, %v; want the selected ancestor accepted", history, got, err)
					}
				}
			})
		}
	}
}

func TestExtractionOriginsFollowRewrittenCaller(t *testing.T) {
	t.Parallel()
	root := testrepo.Init(t, map[string]string{
		"go.mod":           "module example.com/m\n\ngo 1.27\n",
		"src/src.go":       "package src\n\nfunc Moved() int { return 1 }\n\nfunc Kept() int { return 2 }\n",
		"caller/caller.go": "package caller\n\nimport \"example.com/m/src\"\n\nvar Value = src.Moved()\n",
		"list.txt":         "caller/caller.go src rule remover\n",
	})
	base := testrepo.Git(t, root, "rev-parse", "HEAD")
	testrepo.Write(t, root, map[string]string{
		"tools/moves/registry/20261227000201-extract/manifest.json": `{"id":"20261227000201-extract","kind":"go_decl_extract","sources":["src"],"destinations":["dst/dst.go"],"source_package":"example.com/m/src","dest_package":"example.com/m/dst","funcs":["Moved"],"writes":["**"]}`,
	})
	got, err := Read(testrepo.Context(t.Context()), root, base, []string{"list.txt"}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Maps) != 1 || len(got.Maps[0].Imports) != 1 {
		t.Fatalf("extraction caller origins = %+v; want the rewritten caller", got.Maps)
	}
	change := got.Maps[0].Imports[0]
	if change.From.File != "caller/caller.go" || change.From.Package != "src" ||
		len(change.To) != 1 || change.To[0].File != "caller/caller.go" || change.To[0].Package != "dst" {
		t.Fatalf("extraction caller origin = %+v; want src -> dst in caller/caller.go", change)
	}
}
