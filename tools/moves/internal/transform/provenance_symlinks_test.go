package transform_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/crossingscan"
	"github.com/sjawhar/legion/tools/moves/internal/gitx"
	"github.com/sjawhar/legion/tools/moves/internal/manifest"
	"github.com/sjawhar/legion/tools/moves/internal/testrepo"
	"github.com/sjawhar/legion/tools/moves/internal/transform"
)

func TestPreexistingSymlinkImporterContinuity(t *testing.T) {
	for _, route := range []string{
		"ordinary retarget", "ordinary replace", "ordinary remove", "patch retarget", "patch remove", "pure kind",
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
			if route == "ordinary replace" {
				regular, hashErr := r.HashBlob(ctx, []byte(imported))
				if hashErr != nil {
					t.Fatal(hashErr)
				}
				edit = gitx.Edit{Path: file, Mode: "100644", OID: regular}
			}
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
			eligible := crossingscan.ImporterEligibility("packages/envoy")
			if strings.HasPrefix(route, "ordinary") {
				removed, removeErr := transform.RemovedBetween(ctx, r, before, after, eligible)
				if edit.Delete || route == "ordinary replace" {
					if removeErr != nil || len(removed.Imports) != 0 {
						t.Fatalf("removed or replaced symlink = %+v, %v; want acceptance without parsing its target", removed, removeErr)
					}
				} else if removeErr == nil || !strings.Contains(removeErr.Error(), file) || !strings.Contains(removeErr.Error(), "not a regular file") {
					t.Errorf("preexisting symlink continuity = %v; want a nonregular-source refusal naming %s", removeErr, file)
				}
				_, restoreErr := transform.RemovedBetween(ctx, r, after, before, eligible)
				if restoreErr == nil || !strings.Contains(restoreErr.Error(), file) || !strings.Contains(restoreErr.Error(), "not a regular file") {
					t.Fatalf("symlink restoration = %v; want a nonregular-source refusal naming %s", restoreErr, file)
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
		gitx.Edit{Path: "packages/envoy/testdata/new.go", Mode: "120000", OID: targets[0]})
	after, err := r.EditTree(ctx, before, newLinks)
	if err != nil {
		t.Fatal(err)
	}
	eligible := crossingscan.ImporterEligibility("packages/envoy")
	want := []transform.Import{{File: file, Package: "p"}}
	removed, err := transform.RemovedBetween(ctx, r, before, after, eligible)
	if err != nil || !slices.Equal(removed.Imports, want) {
		t.Fatalf("selected removals = %+v, %v; want %+v without parsing excluded symlinks", removed.Imports, err, want)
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
		t.Fatalf("patched removals = %+v, %v; want %+v without parsing excluded symlinks", origins.Dropped, err, want)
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

func TestAddedSymlinkImporterIsRefused(t *testing.T) {
	for _, route := range []string{"ordinary addition", "ordinary replacement", "patch", "pure kind"} {
		t.Run(route, func(t *testing.T) {
			ctx := testrepo.Context(t.Context())
			const file = "packages/envoy/_dir/reader.go"
			files := map[string]string{"marker": "marker\n"}
			if route == "ordinary replacement" {
				files[file] = "package reader\n"
			}
			r, dir, tree := repo(t, files)
			target, err := r.HashBlob(ctx, []byte("missing.txt"))
			if err != nil {
				t.Fatal(err)
			}
			before := tree
			if route == "pure kind" {
				before, err = r.EditTree(ctx, tree, []gitx.Edit{{Path: file + ".txt", Mode: "120000", OID: target}})
				if err != nil {
					t.Fatal(err)
				}
			}
			after, err := r.EditTree(ctx, before, []gitx.Edit{{Path: file, Mode: "120000", OID: target}})
			if err != nil {
				t.Fatal(err)
			}
			eligible := crossingscan.ImporterEligibility("packages/envoy")
			if strings.HasPrefix(route, "ordinary") {
				_, err = transform.RemovedBetween(ctx, r, before, after, eligible)
			} else {
				m := manifest.Manifest{
					ID: "20261227000102-reader", Kind: manifest.FileRename,
					Sources: []string{file + ".txt"}, Destinations: []string{file}, Writes: []string{"**"},
				}
				if route == "patch" {
					patch, diffErr := r.Run(ctx, nil, "diff", "--binary", "--full-index", "--no-renames", before, after)
					if diffErr != nil {
						t.Fatal(diffErr)
					}
					m.Sources, m.Destinations = []string{"marker"}, []string{"moved-marker"}
					m = continuityPatchedMap(t, r, dir, before, m, string(patch))
				}
				_, _, err = transform.ApplyWithOrigins(ctx, r, before, m, eligible)
			}
			if err == nil || !strings.Contains(err.Error(), file) || !strings.Contains(err.Error(), "not a regular file") {
				t.Fatalf("new symlink importer = %v; want a nonregular-source refusal naming %s", err, file)
			}
		})
	}
}

func TestSymlinkImporterEligibilityOutsideScanRoot(t *testing.T) {
	for _, file := range []string{"tools/link.go", "tools/_fixtures/link.go"} {
		t.Run(file, func(t *testing.T) {
			ctx := testrepo.Context(t.Context())
			r, _, before := repo(t, map[string]string{"marker": "marker\n"})
			oid, err := r.HashBlob(ctx, []byte("missing.txt"))
			if err != nil {
				t.Fatal(err)
			}
			after, err := r.EditTree(ctx, before, []gitx.Edit{{Path: file, Mode: "120000", OID: oid}})
			if err != nil {
				t.Fatal(err)
			}
			got, err := transform.RemovedBetween(ctx, r, before, after, crossingscan.ImporterEligibility("packages/envoy"))
			if file == "tools/link.go" {
				if err == nil || !strings.Contains(err.Error(), fmt.Sprintf("%q", file)) || !strings.Contains(err.Error(), "not a regular file") {
					t.Fatalf("eligible outside-root symlink = %+v, %v; want a refusal naming the symlink", got, err)
				}
			} else if err != nil || len(got.Imports) != 0 || len(got.Packages) != 0 {
				t.Fatalf("excluded outside-root symlink = %+v, %v; want no removals or refusal", got, err)
			}
		})
	}
}

func TestProvenanceQuotesGitPaths(t *testing.T) {
	const file = "packages/envoy/reader-\x1b\n\t.go"
	for _, route := range []string{"symlink", "ordinary unresolved import", "pure kind unresolved import"} {
		t.Run(route, func(t *testing.T) {
			ctx := testrepo.Context(t.Context())
			r, dir, before := repo(t, map[string]string{
				"go.mod": "module example.com/m\n\ngo 1.27\n",
				file:     "package reader\n\nimport _ \"example.com/m/missing\"\n",
			})
			eligible := crossingscan.ImporterEligibility("packages/envoy")
			var err error
			switch route {
			case "symlink":
				oid, hashErr := r.HashBlob(ctx, []byte("missing.txt"))
				if hashErr != nil {
					t.Fatal(hashErr)
				}
				after, editErr := r.EditTree(ctx, before, []gitx.Edit{{Path: file, Mode: "120000", OID: oid}})
				if editErr != nil {
					t.Fatal(editErr)
				}
				_, err = transform.RemovedBetween(ctx, r, before, after, eligible)
			case "ordinary unresolved import":
				after := testrepo.Commit(t, dir, map[string]string{file: "package reader\n"}, nil, "remove unresolved import")
				_, err = transform.RemovedBetween(ctx, r, before, after, eligible)
			case "pure kind unresolved import":
				_, _, err = transform.ApplyWithOrigins(ctx, r, before, manifest.Manifest{
					ID: "20261227000300-reader", Kind: manifest.FileRename,
					Sources: []string{file}, Destinations: []string{"moved.txt"}, Writes: []string{"**"},
				}, eligible)
			}
			if err == nil || !strings.Contains(err.Error(), fmt.Sprintf("%q", file)) || strings.ContainsAny(err.Error(), "\x1b\n\t") {
				t.Fatalf("Git path diagnostic = %q; want the quoted path without raw control bytes", err)
			}
		})
	}
}
