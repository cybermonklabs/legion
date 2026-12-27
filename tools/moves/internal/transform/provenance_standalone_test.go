package transform_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/crossingscan"
	"github.com/sjawhar/legion/tools/moves/internal/manifest"
	"github.com/sjawhar/legion/tools/moves/internal/testrepo"
	"github.com/sjawhar/legion/tools/moves/internal/transform"
)

func TestModulelessWorkspaceImportContinuity(t *testing.T) {
	for _, tc := range []struct {
		name         string
		work         string
		nextWork     string
		removeImport bool
		absentTarget bool
		wantPackage  string
		wantRefusal  bool
	}{
		{
			name: "unique selected package survives metadata edit despite unselected duplicate",
			work: "go 1.27\n\nuse ./one\n",
		},
		{
			name: "unique selected package supplies removed import identity",
			work: "go 1.27\n\nuse ./one\n", removeImport: true, wantPackage: "one/p",
		},
		{
			name: "ambiguous selected packages refuse",
			work: "go 1.27\n\nuse (\n ./one\n ./two\n)\n", wantRefusal: true,
		},
		{
			name: "absent target in the single selected module refuses",
			work: "go 1.27\n\nuse ./one\n", absentTarget: true, wantRefusal: true,
		},
		{
			name: "only unselected packages refuse",
			work: "go 1.27\n\nuse ./client\n", wantRefusal: true,
		},
		{
			name: "no workspace refuses moduleless ownership", wantRefusal: true,
		},
		{
			name: "workspace selection change retires unchanged import",
			work: "go 1.27\n\nuse ./one\n", nextWork: "go 1.27\n\nuse ./two\n", wantPackage: "one/p",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := testrepo.Context(t.Context())
			const file = "packages/pi-legion/scripts/caller.go"
			const imported = "example.com/service/p"
			const module = "module example.com/service\n\ngo 1.27\n"
			files := map[string]string{
				"client/go.mod": "module example.com/client\n\ngo 1.27\n",
				"one/go.mod":    module,
				"one/p/p.go":    "package p\n",
				"two/go.mod":    module,
				"two/p/p.go":    "package p\n",
				file:            fmt.Sprintf("package caller\n\nimport _ %q\n", imported),
			}
			if tc.absentTarget {
				delete(files, "one/p/p.go")
				delete(files, "two/p/p.go")
			}
			if tc.work != "" {
				files["go.work"] = tc.work
			} else {
				delete(files, "two/go.mod")
				delete(files, "two/p/p.go")
			}
			r, dir, before := repo(t, files)
			changes := map[string]string{"one/go.mod": module + "\n"}
			if tc.nextWork != "" {
				changes["go.work"] = tc.nextWork
			}
			if tc.removeImport {
				changes[file] = "package caller\n"
			}
			after := testrepo.Commit(t, dir, changes, nil, "moduleless importer continuity")
			got, err := transform.RemovedBetween(ctx, r, before, after, crossingscan.ImporterEligibility("packages/envoy"))
			if tc.wantRefusal {
				if err == nil || !strings.Contains(err.Error(), file) || !strings.Contains(err.Error(), imported) {
					t.Fatalf("moduleless import = %+v, %v; want an unresolved-local-import refusal naming file and import", got, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			var want []transform.Import
			if tc.wantPackage != "" {
				want = []transform.Import{{File: file, Package: tc.wantPackage}}
			}
			if !slices.Equal(got.Imports, want) || len(got.Packages) != 0 {
				t.Fatalf("moduleless import continuity = %+v; want imports %+v and no removed package directory", got, want)
			}
		})
	}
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
	}, crossingscan.ImporterEligibility("packages/envoy"))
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

func TestStandaloneSelfImportContinuity(t *testing.T) {
	for _, imported := range []string{"example.com/reader", "example.com/reader/p"} {
		for _, route := range []string{"ordinary", "patches", "pure kind"} {
			t.Run(imported+"/"+route, func(t *testing.T) {
				ctx := testrepo.Context(t.Context())
				const root = "packages/envoy/_dir"
				const file = root + "/caller/reader.go"
				const destination = root + "/caller/moved.go"
				source := fmt.Sprintf("package caller\n\nimport _ %q\n", imported)
				r, dir, tree := repo(t, map[string]string{
					"go.work":           "go 1.27\n\nuse .\n",
					"go.mod":            "module example.com/workspace\n\ngo 1.27\n",
					root + "/go.mod":    "module example.com/reader\n\ngo 1.27\n\nreplace example.com/reader v1.0.0 => ../../../mirror\n\nreplace example.com/reader => ../../../mirror\n",
					root + "/reader.go": "package reader\n",
					root + "/p/p.go":    "package p\n",
					"mirror/go.mod":     "module example.com/reader\n\ngo 1.27\n",
					"mirror/reader.go":  "package reader\n",
					"mirror/p/p.go":     "package p\n",
					file:                source, "marker": "marker\n",
				})
				pkg := root
				if strings.HasSuffix(imported, "/p") {
					pkg += "/p"
				}
				want := []transform.Import{{File: file, Package: pkg}}
				eligible := crossingscan.ImporterEligibility("packages/envoy")
				if route == "ordinary" {
					after := testrepo.Commit(t, dir, map[string]string{file: "package caller\n"}, nil, "remove standalone self import")
					got, err := transform.RemovedBetween(ctx, r, tree, after, eligible)
					if err != nil || !slices.Equal(got.Imports, want) {
						t.Fatalf("standalone self-import removal = %+v, %v; want %+v", got.Imports, err, want)
					}
					restored := testrepo.Commit(t, dir, map[string]string{file: source}, nil, "restore standalone self import")
					got, err = transform.RemovedBetween(ctx, r, after, restored, eligible)
					if err != nil || len(got.Imports) != 0 {
						t.Fatalf("standalone self-import restoration = %+v, %v; want no new retirement", got.Imports, err)
					}
					return
				}
				m := manifest.Manifest{
					ID: "20261227000100-reader", Kind: manifest.FileRename,
					Sources: []string{file}, Destinations: []string{destination}, Writes: []string{"**"},
				}
				if route == "patches" {
					m.Sources, m.Destinations = []string{"marker"}, []string{"moved-marker"}
					m = continuityPatchedMap(t, r, dir, tree, m,
						continuityFilePatch(t, r, file, source, "package caller\n"),
						continuityFilePatch(t, r, file, "package caller\n", source))
				}
				_, origins, err := transform.ApplyWithOrigins(ctx, r, tree, m, eligible)
				if err != nil {
					t.Fatal(err)
				}
				if route == "patches" {
					if !slices.Equal(origins.Dropped, want) {
						t.Fatalf("standalone self-import patch retirement = %+v; want %+v", origins.Dropped, want)
					}
					return
				}
				if len(origins.Imports) != 1 || origins.Imports[0].From != want[0] ||
					!slices.Equal(origins.Imports[0].To, []transform.Import{{File: destination, Package: pkg}}) {
					t.Fatalf("standalone self-import origins = %+v; want %s -> %s importing %s", origins.Imports, file, destination, pkg)
				}
			})
		}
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
		{
			name: "standalone self import cannot cross a nested module boundary",
			file: "packages/envoy/_dir/reader.go", imported: "example.com/reader/nested/p",
		},
	} {
		for _, route := range []string{"ordinary", "patches", "pure kind"} {
			t.Run(tc.name+"/"+route, func(t *testing.T) {
				ctx := testrepo.Context(t.Context())
				const nested = "packages/envoy/_dir/nested"
				imported := fmt.Sprintf("package reader\n\nimport _ %q\n", tc.imported)
				r, dir, tree := repo(t, map[string]string{
					"go.work":                    "go 1.27\n\nuse .\n",
					"go.mod":                     "module example.com/m\n\ngo 1.27\n",
					"packages/envoy/_dir/go.mod": "module example.com/reader\n\ngo 1.27\n\nrequire example.com/m v1.0.0\n\n" + tc.replacement,
					"packages/envoy/_dir/p/p.go": "package p\n",
					nested + "/go.mod":           "module example.com/nested\n\ngo 1.27\n",
					nested + "/p/p.go":           "package p\n",
					"p/p.go":                     "package p\n",
					"mirror/go.mod":              "module example.com/m\n\ngo 1.27\n",
					"mirror/p/p.go":              "package p\n",
					"marker":                     "marker\n",
					tc.file:                      imported,
				})
				var err error
				if route == "ordinary" {
					after := testrepo.Commit(t, dir, map[string]string{tc.file: "package reader\n"}, nil, "remove unresolved local import")
					_, err = transform.RemovedBetween(ctx, r, tree, after, crossingscan.ImporterEligibility("packages/envoy"))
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
					_, _, err = transform.ApplyWithOrigins(ctx, r, tree, m, crossingscan.ImporterEligibility("packages/envoy"))
				}
				if err == nil || !strings.Contains(err.Error(), tc.file) || !strings.Contains(err.Error(), tc.imported) {
					t.Fatalf("unresolved local origin = %v; want a refusal naming %s and %s", err, tc.file, tc.imported)
				}
			})
		}
	}
}
