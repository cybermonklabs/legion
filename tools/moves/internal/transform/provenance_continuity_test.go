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
			wantDropped: []string{"internal/clock"},
			wantMoved:   []transform.PackageChange{{From: "internal/clock", To: "moved"}},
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
			got, origins, err := transform.ApplyWithOrigins(ctx, r, tree, m, transform.ImporterEligibility(""))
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
	}, transform.ImporterEligibility(""))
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
			removed, err := transform.RemovedBetween(ctx, r, before, after, transform.ImporterEligibility(""))
			if err != nil {
				t.Fatal(err)
			}
			want := []transform.Import{{File: importer, Package: "internal/clock"}}
			if !slices.Equal(removed.Imports, want) {
				t.Fatalf("removed = %+v; want %+v", removed.Imports, want)
			}
			restored := testrepo.Commit(t, dir, map[string]string{importer: source}, nil, "restore import")
			added, err := transform.RemovedBetween(ctx, r, after, restored, transform.ImporterEligibility(""))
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
			_, err := transform.RemovedBetween(ctx, r, before, after, transform.ImporterEligibility(""))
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
				"go.mod":                              "module example.com/m\n\ngo 1.27\n",
				"caller/caller.go":                    "package caller\n\nimport (\n _ \"example.com/m/p\"\n _ \"example.net/external\"\n)\n",
				"p/p.go":                              "package p\n",
				"tools/other/testdata/invalid.go":     "package invalid\nimport (\n",
				"tools/other/_fixtures/invalid.go":    "package invalid\nimport (\n",
				"tools/other/node_modules/invalid.go": "package invalid\nimport (\n",
				"tools/other/.fixtures/invalid.go":    "package invalid\nimport (\n",
				"tools/other/_ignored.go":             "package invalid\nimport (\n",
				"tools/other/testdata/go.mod":         "module example.com/fixture\n\ngo 1.27\n\nreplace example.net/external => ./external\n",
				"unrelated/go.mod":                    "module example.com/unrelated\n\ngo 1.27\n\nreplace example.net/external => ./external\n",
			})
			files := map[string]string{
				"caller/caller.go":                    "package caller\n",
				"tools/new/invalid.go":                "package invalid\nimport (\n",
				"tools/other/testdata/new.go":         "package invalid\nimport (\n",
				"tools/other/testdata/invalid.go":     "package invalid\nimport not_a_string\n",
				"tools/other/_fixtures/invalid.go":    "package invalid\nimport not_a_string\n",
				"tools/other/node_modules/invalid.go": "package invalid\nimport not_a_string\n",
				"tools/other/.fixtures/invalid.go":    "package invalid\nimport not_a_string\n",
				"tools/other/_ignored.go":             "package invalid\nimport not_a_string\n",
			}
			if resolverChange {
				files["go.mod"] = "module example.com/m\n\ngo 1.27\n\nreplace example.com/unused => ./unused\n"
			}
			after := testrepo.Commit(t, dir, files, nil, "remove import and add negative fixtures")
			removed, err := transform.RemovedBetween(ctx, r, before, after, transform.ImporterEligibility("packages/envoy"))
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
	removed, err := transform.RemovedBetween(ctx, r, before, after, transform.ImporterEligibility(""))
	if err != nil {
		t.Fatal(err)
	}
	want := []transform.Import{{File: "caller/caller.go", Package: "one/p"}}
	if !slices.Equal(removed.Imports, want) {
		t.Fatalf("resolver-change removals = %+v; want %+v", removed.Imports, want)
	}
}

func TestRemovedBetweenParsesOnlyNeededOutputCounterparts(t *testing.T) {
	ctx := testrepo.Context(t.Context())
	r, dir, before := repo(t, map[string]string{
		"go.mod":                        "module example.com/m\n\ngo 1.27\n",
		"packages/envoy/_dir/reader.go": "package reader\n\nimport _ \"example.com/m/p\"\n",
		"packages/envoy/unrelated.go":   "package envoy\n",
		"p/p.go":                        "package p\n",
	})
	after := testrepo.Commit(t, dir, map[string]string{
		"packages/envoy/_dir/reader.go": "package reader\n",
		"packages/envoy/unrelated.go":   "package invalid\nimport (\n",
	}, nil, "remove import and change unrelated output")
	got, err := transform.RemovedBetween(ctx, r, before, after, transform.ImporterEligibility("packages/envoy"))
	want := []transform.Import{{File: "packages/envoy/_dir/reader.go", Package: "p"}}
	if err != nil || !slices.Equal(got.Imports, want) {
		t.Fatalf("selected removals = %+v, %v; want %+v without parsing an unrelated output", got.Imports, err, want)
	}
}

func TestUnderscoreDirectoryImportContinuity(t *testing.T) {
	for _, standalone := range []bool{false, true} {
		for _, patched := range []bool{false, true} {
			t.Run(fmt.Sprintf("standalone %t/patches %t", standalone, patched), func(t *testing.T) {
				ctx := testrepo.Context(t.Context())
				const file = "packages/envoy/_dir/reader.go"
				const fixture = "tools/other/_fixtures/invalid.go"
				const malformed = "package invalid\nimport (\n"
				const changedMalformed = "package invalid\nimport not_a_string\n"
				const imported = "package reader\n\nimport _ \"example.com/m/p\"\n"
				files := map[string]string{
					"go.mod": "module example.com/m\n\ngo 1.27\n",
					file:     imported, "p/p.go": "package p\n", "marker": "marker\n", fixture: malformed,
				}
				if standalone {
					files["go.work"] = "go 1.27\n\nuse .\n"
					files["packages/envoy/_dir/go.mod"] = "module example.com/reader\n\ngo 1.27\n\nrequire example.com/m v0.0.0\n\nreplace example.com/m => ../../..\n"
				}
				r, dir, tree := repo(t, files)
				want := []transform.Import{{File: file, Package: "p"}}
				if !patched {
					removed := testrepo.Commit(t, dir, map[string]string{file: "package reader\n", fixture: changedMalformed}, nil, "remove underscore-directory import")
					got, err := transform.RemovedBetween(ctx, r, tree, removed, transform.ImporterEligibility("packages/envoy"))
					if err != nil || !slices.Equal(got.Imports, want) {
						t.Fatalf("underscore-directory removal = %+v, %v; want %+v", got.Imports, err, want)
					}
					restored := testrepo.Commit(t, dir, map[string]string{file: imported, fixture: malformed}, nil, "restore underscore-directory import")
					got, err = transform.RemovedBetween(ctx, r, removed, restored, transform.ImporterEligibility("packages/envoy"))
					if err != nil || len(got.Imports) != 0 {
						t.Fatalf("restoration = %+v, %v; want no newly retired identity", got, err)
					}
					return
				}
				m := continuityPatchedMap(t, r, dir, tree, manifest.Manifest{
					ID: "20261226000100-marker", Kind: manifest.FileRename,
					Sources: []string{"marker"}, Destinations: []string{"moved-marker"}, Writes: []string{"**"},
				}, continuityFilePatch(t, r, file, imported, "package reader\n"),
					continuityFilePatch(t, r, file, "package reader\n", imported),
					continuityFilePatch(t, r, fixture, malformed, changedMalformed))
				got, origins, err := transform.ApplyWithOrigins(ctx, r, tree, m, transform.ImporterEligibility("packages/envoy"))
				if err != nil {
					t.Fatal(err)
				}
				if !slices.Equal(origins.Dropped, want) || testrepo.Show(t, dir, got, file)+"\n" != imported {
					t.Fatalf("patched underscore-directory import = dropped %+v; want %+v despite restored bytes", origins.Dropped, want)
				}
			})
		}
	}
}

func TestPureKindRejectsUnresolvedLocalImport(t *testing.T) {
	ctx := testrepo.Context(t.Context())
	const file = "infra/eventstore/reader.go"
	const imported = "package eventstore\n\nimport _ \"example.com/service/internal/clock\"\n"
	r, dir, tree := repo(t, map[string]string{
		"go.mod":       "module example.com/service\n\ngo 1.27\n",
		"infra/go.mod": "module example.com/service/infra\n\ngo 1.27\n\nrequire example.com/service v1.0.0\n\nreplace example.com/service v1.0.0 => ../\n",
		file:           imported, "internal/clock/clock.go": "package clock\n",
	})
	m := continuityPatchedMap(t, r, dir, tree, manifest.Manifest{
		ID: "20261226000101-reader", Kind: manifest.FileRename,
		Sources: []string{file}, Destinations: []string{"infra/eventstore/reader.txt"}, Writes: []string{"**"},
	}, continuityFilePatch(t, r, file, "", imported))
	if _, err := transform.Apply(ctx, r, tree, m); err != nil {
		t.Fatalf("existing transform rejected fixture: %v", err)
	}
	_, _, err := transform.ApplyWithOrigins(ctx, r, tree, m, transform.ImporterEligibility(""))
	if err == nil || !strings.Contains(err.Error(), file) || !strings.Contains(err.Error(), "example.com/service/internal/clock") {
		t.Fatalf("unresolved kind origin = %v; want diagnostic naming preexisting file and local import", err)
	}
}

func TestDirectorySuccessorRetiresUnchangedLostTargetImport(t *testing.T) {
	ctx := testrepo.Context(t.Context())
	const file = "src/caller/reader.go"
	const imported = "package caller\n\nimport _ \"example.com/service/internal/clock\"\n"
	r, dir, tree := repo(t, map[string]string{
		"src/go.mod":                  "module example.com/service\n\ngo 1.27\n",
		"src/internal/clock/clock.go": "package clock\n",
		file:                          imported,
		"src/unrelated/negative.go":   "package negative\nimport (\n",
	})
	m := continuityPatchedMap(t, r, dir, tree, manifest.Manifest{
		ID: "20261226000102-clock", Kind: manifest.FileRename,
		Sources: []string{"src/internal/clock"}, Destinations: []string{"archive/clock"}, Writes: []string{"**"},
	}, continuityFilePatch(t, r, "src/internal/clock/replacement.go", "", "package clock\n"))
	got, origins, err := transform.ApplyWithOrigins(ctx, r, tree, m, transform.ImporterEligibility(""))
	if err != nil {
		t.Fatal(err)
	}
	if testrepo.Show(t, dir, got, file)+"\n" != imported || testrepo.Show(t, dir, got, "src/internal/clock/replacement.go") != "package clock" {
		t.Fatal("fixture must retain importer bytes and recreate its old target package")
	}
	wantMoved := []transform.PackageChange{{From: "src/internal/clock", To: "archive/clock"}}
	if !slices.Equal(origins.Packages, wantMoved) || !slices.Contains(origins.DroppedPackages, "src/internal/clock") {
		t.Fatalf("directory successor and vanished source package must both be recorded: %+v", origins)
	}
	want := transform.Import{File: file, Package: "src/internal/clock"}
	if !slices.ContainsFunc(origins.Imports, func(change transform.ImportChange) bool {
		return change.From == want && len(change.To) == 0
	}) && !slices.Contains(origins.Dropped, want) {
		t.Fatalf("unchanged importer of vanished pure-kind package retained its origin: %+v", origins)
	}
}

func TestImporterEligibility(t *testing.T) {
	for _, tc := range []struct {
		root string
		file string
		want bool
	}{
		{"packages/envoy", "packages/envoy/_dir/a.go", true},
		{"packages/envoy", "packages/envoy/_dir/a_test.go", true},
		{"packages/envoy", "packages/envoy/_dir/_a.go", false},
		{"packages/envoy", "packages/envoy/.dir/a.go", false},
		{"packages/envoy", "packages/envoy/testdata/a.go", false},
		{"packages/envoy", "packages/envoy/node_modules/a.go", false},
		{"packages/envoy", "tools/other/_fixtures/a.go", false},
		{"packages/envoy", "packages/envoy-other/_dir/a.go", false},
		{"packages/envoy", "tools/other/a.go", true},
		{"", "packages/envoy/_dir/a.go", false},
		{".", "tools/other/_dir/a.go", true},
		{"_root", "_root/_dir/a.go", true},
		{"packages/envoy", "packages/envoy/a.txt", false},
	} {
		t.Run(tc.root+"/"+tc.file, func(t *testing.T) {
			if got := transform.ImporterEligibility(tc.root)(tc.file); got != tc.want {
				t.Fatalf("importer eligibility = %t; want %t", got, tc.want)
			}
		})
	}
}

func TestPureKindIgnoresMalformedNonProgramFiles(t *testing.T) {
	for _, source := range []string{"testdata/invalid.go", ".fixtures/invalid.go", "node_modules/invalid.go", "_fixtures/invalid.go", "_ignored.go", "packages/envoy/testdata/invalid.go", "packages/envoy/.fixtures/invalid.go", "packages/envoy/node_modules/invalid.go", "packages/envoy/_ignored.go"} {
		t.Run(source, func(t *testing.T) {
			ctx := testrepo.Context(t.Context())
			r, _, tree := repo(t, map[string]string{
				"go.mod": "module example.com/m\n\ngo 1.27\n",
				source:   "package invalid\nimport (\n",
			})
			m := manifest.Manifest{
				ID: "20261226000103-fixture", Kind: manifest.FileRename,
				Sources: []string{source}, Destinations: []string{"moved/" + source}, Writes: []string{"**"},
			}
			want, err := transform.Apply(ctx, r, tree, m)
			if err != nil {
				t.Fatalf("existing file-only transform rejected fixture: %v", err)
			}
			got, origins, err := transform.ApplyWithOrigins(ctx, r, tree, m, transform.ImporterEligibility("packages/envoy"))
			if err != nil || got != want || len(origins.Imports) != 0 {
				t.Fatalf("origin-aware transform = %s, %+v, %v; want existing tree %s without parsing ignored source", got, origins, err, want)
			}
		})
	}
	t.Run("eligible malformed source still fails", func(t *testing.T) {
		ctx := testrepo.Context(t.Context())
		r, _, tree := repo(t, map[string]string{
			"go.mod":                         "module example.com/m\n\ngo 1.27\n",
			"packages/envoy/_dir/invalid.go": "package invalid\nimport (\n",
		})
		m := manifest.Manifest{
			ID: "20261226000104-source", Kind: manifest.FileRename,
			Sources: []string{"packages/envoy/_dir/invalid.go"}, Destinations: []string{"renamed.txt"}, Writes: []string{"**"},
		}
		if _, err := transform.Apply(ctx, r, tree, m); err != nil {
			t.Fatalf("existing file-only transform rejected fixture: %v", err)
		}
		if _, _, err := transform.ApplyWithOrigins(ctx, r, tree, m, transform.ImporterEligibility("packages/envoy")); err == nil {
			t.Fatal("eligible malformed preexisting source must not be silently ignored")
		}
	})
}

func TestPureKindStandaloneReplacementOrigins(t *testing.T) {
	ctx := testrepo.Context(t.Context())
	const file = "packages/envoy/_dir/reader.go"
	const destination = "packages/envoy/_dir/moved.go"
	r, dir, tree := repo(t, map[string]string{
		"go.work":                          "go 1.27\n\nuse .\n",
		"go.mod":                           "module example.com/m\n\ngo 1.27\n",
		"packages/envoy/_dir/go.mod":       "module example.com/reader\n\ngo 1.27\n\nrequire example.com/m v0.0.0\n\nreplace example.com/m => ../../..\n",
		file:                               "package reader\n\nimport _ \"example.com/m/p\"\n",
		"p/p.go":                           "package p\n",
		"tools/other/_fixtures/invalid.go": "package invalid\nimport (\n",
	})
	got, origins, err := transform.ApplyWithOrigins(ctx, r, tree, manifest.Manifest{
		ID: "20261226000105-reader", Kind: manifest.FileRename,
		Sources: []string{file}, Destinations: []string{destination}, Writes: []string{"**"},
	}, transform.ImporterEligibility("packages/envoy"))
	if err != nil {
		t.Fatalf("standalone replacement origin = %v; want a resolved local origin", err)
	}
	want := []transform.ImportChange{{
		From: transform.Import{File: file, Package: "p"},
		To:   []transform.Import{{File: destination, Package: "p"}},
	}}
	if !slices.EqualFunc(origins.Imports, want, func(a, b transform.ImportChange) bool {
		return a.From == b.From && slices.Equal(a.To, b.To)
	}) || testrepo.Show(t, dir, got, destination) != "package reader\n\nimport _ \"example.com/m/p\"" {
		t.Fatalf("standalone replacement origins = %+v; want %+v with the moved importer intact", origins.Imports, want)
	}
}

func TestStandaloneLocalImportRefusals(t *testing.T) {
	for _, tc := range []struct {
		name        string
		file        string
		imported    string
		replacement string
	}{
		{
			name: "standalone caller cannot borrow workspace ownership",
			file: "packages/envoy/_dir/reader.go", imported: "example.com/m/p",
		},
		{
			name: "standalone replacement leaves the repository",
			file: "packages/envoy/_dir/reader.go", imported: "example.com/m/p",
			replacement: "replace example.com/m => ../../../../outside\n",
		},
		{
			name: "standalone version-specific replacement outranks wildcard",
			file: "packages/envoy/_dir/reader.go", imported: "example.com/m/p",
			replacement: "replace example.com/m v1.0.0 => ../../..\n\nreplace example.com/m => ../../../mirror\n",
		},
		{
			name: "workspace caller cannot import an unselected module",
			file: "packages/envoy/caller/reader.go", imported: "example.com/reader/p",
		},
	} {
		for _, route := range []string{"ordinary", "patches", "pure kind"} {
			t.Run(tc.name+"/"+route, func(t *testing.T) {
				ctx := testrepo.Context(t.Context())
				imported := fmt.Sprintf("package reader\n\nimport _ %q\n", tc.imported)
				r, dir, tree := repo(t, map[string]string{
					"go.work":                    "go 1.27\n\nuse .\n",
					"go.mod":                     "module example.com/m\n\ngo 1.27\n",
					"packages/envoy/_dir/go.mod": "module example.com/reader\n\ngo 1.27\n\nrequire example.com/m v1.0.0\n\n" + tc.replacement,
					"packages/envoy/_dir/p/p.go": "package p\n",
					"p/p.go":                     "package p\n",
					"mirror/go.mod":              "module example.com/m\n\ngo 1.27\n",
					"mirror/p/p.go":              "package p\n",
					"marker":                     "marker\n",
					tc.file:                      imported,
				})
				var err error
				if route == "ordinary" {
					after := testrepo.Commit(t, dir, map[string]string{tc.file: "package reader\n"}, nil, "remove unresolved local import")
					_, err = transform.RemovedBetween(ctx, r, tree, after, transform.ImporterEligibility("packages/envoy"))
				} else {
					m := manifest.Manifest{
						ID: "20261226000106-reader", Kind: manifest.FileRename,
						Sources: []string{tc.file}, Destinations: []string{tc.file + ".txt"}, Writes: []string{"**"},
					}
					if route == "patches" {
						m.Sources, m.Destinations = []string{"marker"}, []string{"moved-marker"}
						m = continuityPatchedMap(t, r, dir, tree, m,
							continuityFilePatch(t, r, tc.file, imported, "package reader\n"),
							continuityFilePatch(t, r, tc.file, "package reader\n", imported))
					}
					if _, applyErr := transform.Apply(ctx, r, tree, m); applyErr != nil {
						t.Fatalf("existing transform rejected fixture: %v", applyErr)
					}
					_, _, err = transform.ApplyWithOrigins(ctx, r, tree, m, transform.ImporterEligibility("packages/envoy"))
				}
				if err == nil || !strings.Contains(err.Error(), tc.file) || !strings.Contains(err.Error(), tc.imported) {
					t.Fatalf("unresolved local origin = %v; want a refusal naming %s and %s", err, tc.file, tc.imported)
				}
			})
		}
	}
}

func TestPreexistingSymlinkImporterIsRefused(t *testing.T) {
	for _, route := range []string{
		"ordinary retarget", "ordinary remove", "patch retarget", "patch remove", "pure kind",
		"ordinary unchanged Go referent", "ordinary unchanged nonGo referent",
		"patch unchanged Go referent", "patch unchanged nonGo referent",
	} {
		t.Run(route, func(t *testing.T) {
			ctx := testrepo.Context(t.Context())
			const file = "packages/envoy/_dir/reader.go"
			const imported = "package reader\n\nimport _ \"example.com/m/p\"\n"
			referent := "_with.go"
			if strings.HasSuffix(route, "nonGo referent") {
				referent = "with.txt"
			}
			r, dir, tree := repo(t, map[string]string{
				"go.mod":                          "module example.com/m\n\ngo 1.27\n",
				"packages/envoy/_dir/" + referent: imported,
				"packages/envoy/_dir/_without.go": "package reader\n",
				"p/p.go":                          "package p\n",
				"marker":                          "marker\n",
			})
			targets, err := r.HashBlobs(ctx, [][]byte{[]byte(referent), []byte("_without.go")})
			if err != nil {
				t.Fatal(err)
			}
			before, err := r.EditTree(ctx, tree, []gitx.Edit{{Path: file, Mode: "120000", OID: targets[0]}})
			if err != nil {
				t.Fatal(err)
			}
			before = testrepo.Git(t, dir, "commit-tree", before, "-p", "HEAD", "-m", "symlink importer")
			edit := gitx.Edit{Path: file, Mode: "120000", OID: targets[1], Delete: strings.HasSuffix(route, "remove")}
			if strings.Contains(route, "unchanged") {
				without, hashErr := r.HashBlob(ctx, []byte("package reader\n"))
				if hashErr != nil {
					t.Fatal(hashErr)
				}
				edit = gitx.Edit{Path: "packages/envoy/_dir/" + referent, Mode: "100644", OID: without}
			}
			after, err := r.EditTree(ctx, before, []gitx.Edit{edit})
			if err != nil {
				t.Fatal(err)
			}
			eligible := transform.ImporterEligibility("packages/envoy")
			if strings.HasPrefix(route, "ordinary") {
				_, err = transform.RemovedBetween(ctx, r, before, after, eligible)
				if err == nil || !strings.Contains(err.Error(), file) || !strings.Contains(err.Error(), "not a regular file") {
					t.Errorf("preexisting symlink removal = %v; want a nonregular-source refusal naming %s", err, file)
				}
				restored, restoreErr := transform.RemovedBetween(ctx, r, after, before, eligible)
				if edit.Delete {
					if restoreErr != nil || len(restored.Imports) != 0 {
						t.Fatalf("newly restored symlink = %+v, %v; want no preexisting importer", restored, restoreErr)
					}
				} else if restoreErr == nil || !strings.Contains(restoreErr.Error(), file) || !strings.Contains(restoreErr.Error(), "not a regular file") {
					t.Fatalf("preexisting symlink restoration = %v; want a nonregular-source refusal naming %s", restoreErr, file)
				}
				return
			}
			m := manifest.Manifest{
				ID: "20261226000107-reader", Kind: manifest.FileRename,
				Sources: []string{file}, Destinations: []string{file + ".txt"}, Writes: []string{"**"},
			}
			if strings.HasPrefix(route, "patch") {
				forward, diffErr := r.Run(ctx, nil, "diff", "--binary", "--full-index", "--no-renames", before, after)
				if diffErr != nil {
					t.Fatal(diffErr)
				}
				backward, diffErr := r.Run(ctx, nil, "diff", "--binary", "--full-index", "--no-renames", after, before)
				if diffErr != nil {
					t.Fatal(diffErr)
				}
				m.Sources, m.Destinations = []string{"marker"}, []string{"moved-marker"}
				m = continuityPatchedMap(t, r, dir, before, m, string(forward), string(backward))
				m.PatchesBase = before
			}
			got, applyErr := transform.Apply(ctx, r, before, m)
			if applyErr != nil {
				t.Fatalf("existing transform rejected fixture: %v", applyErr)
			}
			destination := file
			if route == "pure kind" {
				destination += ".txt"
			}
			if testrepo.Show(t, dir, got, destination) != referent {
				t.Fatal("fixture must retain the original symlink target after the move or restoration")
			}
			_, _, err = transform.ApplyWithOrigins(ctx, r, before, m, eligible)
			if err == nil || !strings.Contains(err.Error(), file) || !strings.Contains(err.Error(), "not a regular file") {
				t.Fatalf("preexisting symlink origin = %v; want a nonregular-source refusal naming %s", err, file)
			}
		})
	}
}

func TestExcludedSymlinksDoNotBlockImportContinuity(t *testing.T) {
	ctx := testrepo.Context(t.Context())
	const file = "packages/envoy/reader.go"
	const imported = "package reader\n\nimport _ \"example.com/m/p\"\n"
	r, dir, tree := repo(t, map[string]string{
		"go.mod": "module example.com/m\n\ngo 1.27\n",
		file:     imported, "p/p.go": "package p\n", "marker": "marker\n",
	})
	targets, err := r.HashBlobs(ctx, [][]byte{[]byte("_with.go"), []byte("_without.go")})
	if err != nil {
		t.Fatal(err)
	}
	var oldLinks, newLinks []gitx.Edit
	for _, link := range []string{
		"packages/envoy/.fixtures/link.go", "packages/envoy/testdata/link.go",
		"packages/envoy/node_modules/link.go", "packages/envoy/_ignored.go",
		"tools/other/_fixtures/link.go",
	} {
		oldLinks = append(oldLinks, gitx.Edit{Path: link, Mode: "120000", OID: targets[0]})
		newLinks = append(newLinks, gitx.Edit{Path: link, Mode: "120000", OID: targets[1]})
	}
	before, err := r.EditTree(ctx, tree, oldLinks)
	if err != nil {
		t.Fatal(err)
	}
	before = testrepo.Git(t, dir, "commit-tree", before, "-p", "HEAD", "-m", "excluded symlink fixtures")
	source, err := r.HashBlob(ctx, []byte("package reader\n"))
	if err != nil {
		t.Fatal(err)
	}
	newLinks = append(newLinks, gitx.Edit{Path: file, Mode: "100644", OID: source},
		gitx.Edit{Path: "packages/envoy/new.go", Mode: "120000", OID: targets[0]})
	after, err := r.EditTree(ctx, before, newLinks)
	if err != nil {
		t.Fatal(err)
	}
	eligible := transform.ImporterEligibility("packages/envoy")
	want := []transform.Import{{File: file, Package: "p"}}
	removed, err := transform.RemovedBetween(ctx, r, before, after, eligible)
	if err != nil || !slices.Equal(removed.Imports, want) {
		t.Fatalf("selected removals = %+v, %v; want %+v without parsing excluded or new symlinks", removed.Imports, err, want)
	}
	patch, err := r.Run(ctx, nil, "diff", "--binary", "--full-index", "--no-renames", before, after)
	if err != nil {
		t.Fatal(err)
	}
	m := continuityPatchedMap(t, r, dir, before, manifest.Manifest{
		ID: "20261226000108-marker", Kind: manifest.FileRename,
		Sources: []string{"marker"}, Destinations: []string{"moved-marker"}, Writes: []string{"**"},
	}, string(patch))
	m.PatchesBase = before
	_, origins, err := transform.ApplyWithOrigins(ctx, r, before, m, eligible)
	if err != nil || !slices.Equal(origins.Dropped, want) {
		t.Fatalf("patched removals = %+v, %v; want %+v without parsing excluded or new symlinks", origins.Dropped, err, want)
	}
	sources, destinations := []string{}, []string{}
	for _, link := range oldLinks {
		sources = append(sources, link.Path)
		destinations = append(destinations, link.Path+".txt")
	}
	_, origins, err = transform.ApplyWithOrigins(ctx, r, before, manifest.Manifest{
		ID: "20261226000109-fixtures", Kind: manifest.FileRename,
		Sources: sources, Destinations: destinations, Writes: []string{"**"},
	}, eligible)
	if err != nil || len(origins.Imports) != 0 {
		t.Fatalf("excluded symlink moves = %+v, %v; want no parsed importer origins", origins, err)
	}
}

func continuityPatchedMap(t *testing.T, r *gitx.Repo, dir, tree string, m manifest.Manifest, patches ...string) manifest.Manifest {
	t.Helper()
	ctx := testrepo.Context(t.Context())
	var edits []gitx.Edit
	for i, patch := range patches {
		name := fmt.Sprintf("patch-%d.diff", i)
		oid, err := r.HashBlob(ctx, []byte(patch))
		if err != nil {
			t.Fatal(err)
		}
		m.Patches = append(m.Patches, name)
		edits = append(edits, gitx.Edit{Path: name, Mode: "100644", OID: oid})
	}
	registry, err := r.EditTree(ctx, tree, edits)
	if err != nil {
		t.Fatal(err)
	}
	m.PatchesBase, m.Registry = testrepo.Git(t, dir, "rev-parse", "HEAD"), registry
	return m
}

func continuityFilePatch(t *testing.T, r *gitx.Repo, file, before, after string) string {
	t.Helper()
	ctx := testrepo.Context(t.Context())
	was, err := r.HashBlob(ctx, []byte(before))
	if err != nil {
		t.Fatal(err)
	}
	now, err := r.HashBlob(ctx, []byte(after))
	if err != nil {
		t.Fatal(err)
	}
	oldPath := "a/" + file
	mode := ""
	indexMode := " 100644"
	start := 1
	if before == "" {
		was, oldPath, mode, indexMode, start = strings.Repeat("0", len(was)), "/dev/null", "new file mode 100644\n", "", 0
	}
	patch := fmt.Sprintf("diff --git a/%s b/%s\n%sindex %s..%s%s\n--- %s\n+++ b/%s\n@@ -%d,%d +1,%d @@\n", file, file, mode, was, now, indexMode, oldPath, file, start, strings.Count(before, "\n"), strings.Count(after, "\n"))
	for _, line := range strings.Split(strings.TrimSuffix(before, "\n"), "\n") {
		if before != "" {
			patch += "-" + line + "\n"
		}
	}
	for _, line := range strings.Split(strings.TrimSuffix(after, "\n"), "\n") {
		patch += "+" + line + "\n"
	}
	return patch
}
