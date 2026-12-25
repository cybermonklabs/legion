package transform_test

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/moves/internal/gitx"
	"github.com/sjawhar/legion/tools/moves/internal/manifest"
	"github.com/sjawhar/legion/tools/moves/internal/testrepo"
	"github.com/sjawhar/legion/tools/moves/internal/transform"
)

func TestPureKindPackageContinuity(t *testing.T) {
	for _, tc := range []struct {
		name        string
		source      string
		remaining   string
		wantDropped []string
		wantMoved   []transform.PackageChange
	}{
		{
			name: "last production file moved before patch recreation", source: "internal/clock/clock.go",
			wantDropped: []string{"internal/clock"},
		},
		{
			name: "directory rename retains its successor", source: "internal/clock",
			wantMoved: []transform.PackageChange{{From: "internal/clock", To: "moved"}},
		},
		{
			name: "another production file preserves the package", source: "internal/clock/clock.go", remaining: "internal/clock/kept.go",
		},
		{
			name: "test file does not preserve the package", source: "internal/clock/clock.go", remaining: "internal/clock/clock_test.go",
			wantDropped: []string{"internal/clock"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := testrepo.Context(t.Context())
			files := map[string]string{
				"go.mod":                  "module example.com/m\n\ngo 1.27\n",
				"internal/clock/clock.go": "package clock\n",
				"caller/caller.go":        "package caller\n\nimport _ \"example.com/m/internal/clock\"\n",
			}
			if tc.remaining != "" {
				files[tc.remaining] = "package clock\n"
			}
			r, dir, tree := repo(t, files)
			destination := "moved/clock.go"
			if tc.source == "internal/clock" {
				destination = "moved"
			}
			m := manifest.Manifest{
				ID: "20261226000000-clock", Kind: manifest.FileRename,
				Sources: []string{tc.source}, Destinations: []string{destination}, Writes: []string{"**"},
			}
			kind, err := transform.Apply(ctx, r, tree, m)
			if err != nil {
				t.Fatal(err)
			}
			const replacement = "package clock\n"
			oid, err := r.HashBlob(ctx, []byte(replacement))
			if err != nil {
				t.Fatal(err)
			}
			patch := fmt.Sprintf("diff --git a/internal/clock/replacement.go b/internal/clock/replacement.go\nnew file mode 100644\nindex %s..%s\n--- /dev/null\n+++ b/internal/clock/replacement.go\n@@ -0,0 +1 @@\n+package clock\n", strings.Repeat("0", len(oid)), oid)
			patchOID, err := r.HashBlob(ctx, []byte(patch))
			if err != nil {
				t.Fatal(err)
			}
			registry, err := r.EditTree(ctx, tree, []gitx.Edit{{Path: "restore.diff", Mode: "100644", OID: patchOID}})
			if err != nil {
				t.Fatal(err)
			}
			m.Patches, m.PatchesBase, m.Registry = []string{"restore.diff"}, testrepo.Git(t, dir, "rev-parse", "HEAD"), registry
			got, origins, err := transform.ApplyWithOrigins(ctx, r, tree, m)
			if err != nil {
				t.Fatal(err)
			}
			if got == kind || testrepo.Show(t, dir, got, "internal/clock/replacement.go") != "package clock" {
				t.Fatal("patch did not recreate the original package")
			}
			if !slices.Equal(origins.DroppedPackages, tc.wantDropped) || !slices.Equal(origins.Packages, tc.wantMoved) {
				t.Fatalf("package continuity = moved %+v, dropped %v; want moved %+v, dropped %v", origins.Packages, origins.DroppedPackages, tc.wantMoved, tc.wantDropped)
			}
		})
	}
}

func TestOriginEvidenceUsesExplicitArrays(t *testing.T) {
	ctx := testrepo.Context(t.Context())
	r, _, tree := repo(t, map[string]string{"marker.txt": "marker\n"})
	_, origins, err := transform.ApplyWithOrigins(ctx, r, tree, manifest.Manifest{
		ID: "20261226000000-marker", Kind: manifest.FileRename,
		Sources: []string{"marker.txt"}, Destinations: []string{"renamed.txt"}, Writes: []string{"**"},
	})
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(origins)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"imports", "packages", "dropped", "dropped_packages"} {
		if string(fields[field]) != "[]" {
			t.Errorf("%s = %s; want explicit empty array in %s", field, fields[field], data)
		}
	}
}

func TestRemovedBetweenLocalReplacementContinuity(t *testing.T) {
	for _, tc := range []struct {
		name  string
		files map[string]string
	}{
		{
			name: "importer replacement resolves parent module despite fixtures",
			files: map[string]string{
				"go.mod":                      "module example.com/service\n\ngo 1.27\n",
				"infra/go.mod":                "module example.com/service/infra\n\ngo 1.27\n\nreplace example.com/service => ../\n",
				"internal/clock/clock.go":     "package clock\n",
				"aaa/go.mod":                  "module example.com/service\n\ngo 1.27\n",
				"aaa/internal/clock/clock.go": "package clock\n",
				"testdata/f/go.mod":           "module example.com/service/internal/clock\n\ngo 1.27\n",
				"testdata/f/clock.go":         "package clock\n",
			},
		},
		{
			name: "folded root module needs no replacement",
			files: map[string]string{
				"go.mod":                  "module example.com/service\n\ngo 1.27\n",
				"internal/clock/clock.go": "package clock\n",
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := testrepo.Context(t.Context())
			const importer = "infra/eventstore/reader.go"
			const source = "package eventstore\n\nimport _ \"example.com/service/internal/clock\"\n"
			tc.files[importer] = source
			r, dir, before := repo(t, tc.files)
			after := testrepo.Commit(t, dir, map[string]string{importer: "package eventstore\n"}, nil, "remove import")
			removed, err := transform.RemovedBetween(ctx, r, before, after)
			if err != nil {
				t.Fatal(err)
			}
			want := []transform.Import{{File: importer, Package: "internal/clock"}}
			if !slices.Equal(removed.Imports, want) {
				t.Fatalf("removed = %+v; want %+v", removed.Imports, want)
			}
			restored := testrepo.Commit(t, dir, map[string]string{importer: source}, nil, "restore import")
			added, err := transform.RemovedBetween(ctx, r, after, restored)
			if err != nil || len(added.Imports) != 0 {
				t.Fatalf("restored import removals = %+v, %v; want no new retirement", added, err)
			}
		})
	}
}

func TestRemovedBetweenRejectsUnresolvedLocalImports(t *testing.T) {
	for _, replacement := range []string{"", "replace example.com/service => ../../outside\n", "replace example.com/service => ../missing\n"} {
		t.Run(replacement, func(t *testing.T) {
			ctx := testrepo.Context(t.Context())
			r, dir, before := repo(t, map[string]string{
				"go.mod":                        "module example.com/service\n\ngo 1.27\n",
				"infra/go.mod":                  "module example.com/service/infra\n\ngo 1.27\n\n" + replacement,
				"infra/eventstore/reader.go":    "package eventstore\n\nimport _ \"example.com/service/internal/clock\"\n",
				"internal/clock/clock.go":       "package clock\n",
				"unrelated/go.mod":              "module example.com/service\n\ngo 1.27\n",
				"unrelated/internal/clock/x.go": "package clock\n",
			})
			after := testrepo.Commit(t, dir, map[string]string{"infra/eventstore/reader.go": "package eventstore\n"}, nil, "remove unresolved import")
			_, err := transform.RemovedBetween(ctx, r, before, after)
			if err == nil || !strings.Contains(err.Error(), "infra/eventstore/reader.go") || !strings.Contains(err.Error(), "example.com/service/internal/clock") {
				t.Fatalf("unresolved local import = %v; want error naming file and import", err)
			}
		})
	}
}

func TestRemovedBetweenIgnoresNonImporterFixtures(t *testing.T) {
	for _, resolverChange := range []bool{false, true} {
		t.Run(fmt.Sprintf("resolver change %t", resolverChange), func(t *testing.T) {
			ctx := testrepo.Context(t.Context())
			r, dir, before := repo(t, map[string]string{
				"go.mod":                           "module example.com/m\n\ngo 1.27\n",
				"caller/caller.go":                 "package caller\n\nimport (\n _ \"example.com/m/p\"\n _ \"example.net/external\"\n)\n",
				"p/p.go":                           "package p\n",
				"tools/other/testdata/invalid.go":  "package invalid\nimport (\n",
				"tools/other/_fixtures/invalid.go": "package invalid\nimport (\n",
				"tools/other/.fixtures/invalid.go": "package invalid\nimport (\n",
				"tools/other/_ignored.go":          "package invalid\nimport (\n",
				"tools/other/testdata/go.mod":      "module example.com/fixture\n\ngo 1.27\n\nreplace example.net/external => ./external\n",
				"unrelated/go.mod":                 "module example.com/unrelated\n\ngo 1.27\n\nreplace example.net/external => ./external\n",
			})
			files := map[string]string{
				"caller/caller.go":                 "package caller\n",
				"tools/new/invalid.go":             "package invalid\nimport (\n",
				"tools/other/testdata/new.go":      "package invalid\nimport (\n",
				"tools/other/testdata/invalid.go":  "package invalid\nimport not_a_string\n",
				"tools/other/_fixtures/invalid.go": "package invalid\nimport not_a_string\n",
				"tools/other/.fixtures/invalid.go": "package invalid\nimport not_a_string\n",
				"tools/other/_ignored.go":          "package invalid\nimport not_a_string\n",
			}
			if resolverChange {
				files["go.mod"] = "module example.com/m\n\ngo 1.27\n\nreplace example.com/unused => ./unused\n"
			}
			after := testrepo.Commit(t, dir, files, nil, "remove import and add negative fixtures")
			removed, err := transform.RemovedBetween(ctx, r, before, after)
			if err != nil {
				t.Fatal(err)
			}
			want := []transform.Import{{File: "caller/caller.go", Package: "p"}}
			if !slices.Equal(removed.Imports, want) {
				t.Fatalf("removed = %+v; want %+v despite unrelated fixtures", removed.Imports, want)
			}
		})
	}
}

func TestRemovedBetweenResolverChangesRetireUnchangedImport(t *testing.T) {
	ctx := testrepo.Context(t.Context())
	r, dir, before := repo(t, map[string]string{
		"go.mod":              "module example.com/client\n\ngo 1.27\n\nreplace example.com/service => ./one\n",
		"caller/caller.go":    "package caller\n\nimport _ \"example.com/service/p\"\n",
		"one/go.mod":          "module example.com/service\n\ngo 1.27\n",
		"one/p/p.go":          "package p\n",
		"two/go.mod":          "module example.com/service\n\ngo 1.27\n",
		"two/p/p.go":          "package p\n",
		"testdata/invalid.go": "package invalid\nimport (\n",
	})
	after := testrepo.Commit(t, dir, map[string]string{"go.mod": "module example.com/client\n\ngo 1.27\n\nreplace example.com/service => ./two\n"}, nil, "change local replacement")
	removed, err := transform.RemovedBetween(ctx, r, before, after)
	if err != nil {
		t.Fatal(err)
	}
	want := []transform.Import{{File: "caller/caller.go", Package: "one/p"}}
	if !slices.Equal(removed.Imports, want) {
		t.Fatalf("resolver-change removals = %+v; want %+v", removed.Imports, want)
	}
}
