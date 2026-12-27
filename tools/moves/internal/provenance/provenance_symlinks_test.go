package provenance

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/moves/internal/testrepo"
)

func TestReadRejectsHeadGoSymlinks(t *testing.T) {
	t.Parallel()
	for _, scenario := range []string{"bootstrap", "head without map", "head with map", "merged-range"} {
		for _, selected := range []string{"", "packages/envoy/_dir/reader.go", "tools/link.go"} {
			t.Run(fmt.Sprintf("%s/%s", scenario, selected), func(t *testing.T) {
				files := map[string]string{"marker": "marker\n", "packages/envoy/_dir/target.txt": "package reader\n"}
				if scenario != "bootstrap" {
					files["list.txt"] = "held\n"
				}
				root := testrepo.Init(t, files)
				base := testrepo.Git(t, root, "rev-parse", "HEAD")
				links := []string{
					"packages/envoy/testdata/link.go", "packages/envoy/.fixtures/link.go",
					"packages/envoy/node_modules/link.go", "packages/envoy/_ignored.go",
					"tools/_fixtures/link.go",
					"tools/other/_fixtures/link.go",
				}
				if selected != "" {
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
				if selected != "" {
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

func TestReadPreexistingGoSymlinkContinuity(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"head", "merged-range"} {
		for _, action := range []string{"delete", "replace", "keep"} {
			t.Run(mode+"/"+action, func(t *testing.T) {
				const file = "packages/envoy/_dir/reader.go"
				const source = "package reader\n\nimport _ \"example.com/m/p\"\n"
				root := testrepo.Init(t, map[string]string{
					"go.mod": "module example.com/m\n\ngo 1.27\n",
					"p/p.go": "package p\n", "list.txt": "held\n",
					"packages/envoy/_dir/target.txt": source,
				})
				full := filepath.Join(root, filepath.FromSlash(file))
				if err := os.Symlink("target.txt", full); err != nil {
					t.Fatal(err)
				}
				base := testrepo.Commit(t, root, nil, nil, "preexisting symlink")
				changes := map[string]string{"ordinary.txt": "ordinary\n"}
				if action == "delete" || action == "replace" {
					if err := os.Remove(full); err != nil {
						t.Fatal(err)
					}
				}
				if action == "replace" {
					changes[file] = source
				}
				testrepo.Commit(t, root, changes, nil, action+" symlink")
				got, err := Read(testrepo.Context(t.Context()), root, base, []string{"list.txt"}, Options{Mode: mode, ScanRoot: "packages/envoy"})
				if action == "keep" {
					if err == nil || !strings.Contains(err.Error(), fmt.Sprintf("%q", file)) || !strings.Contains(err.Error(), "not a regular file") {
						t.Fatalf("retained head symlink = %+v, %v; want a refusal naming the symlink", got, err)
					}
					return
				}
				if err != nil || len(got.Maps) != 0 || string(got.Lists["list.txt"]) != "held\n" {
					t.Fatalf("%s head symlink = %+v, %v; want an accepted comparison", action, got, err)
				}
				if mode == "merged-range" && (got.Tail == nil || len(got.Tail.Imports) != 0 || len(got.Tail.Packages) != 0) {
					t.Fatalf("%s symlink continuity = %+v; want no parsed symlink import or removed package", action, got.Tail)
				}
			})
		}
	}
}

func TestReadRejectsCommittedMapSymlinksInDereferencedCheckout(t *testing.T) {
	t.Parallel()
	const directory = "tools/moves/registry/20261227000301-marker"
	const source = "package fixture\n"
	for _, input := range []string{"link.txt", "link.go", "testdata/link.go", "evidence-\x1b\n.txt"} {
		t.Run(input, func(t *testing.T) {
			root := testrepo.Init(t, map[string]string{"marker": "marker\n", "list.txt": "held\n", "referent.txt": source})
			base := testrepo.Git(t, root, "rev-parse", "HEAD")
			testrepo.Write(t, root, map[string]string{
				directory + "/manifest.json": `{"id":"20261227000301-marker","kind":"file_rename","sources":["marker"],"destinations":["moved-marker"],"writes":["**"]}`,
			})
			file := directory + "/" + input
			full := filepath.Join(root, filepath.FromSlash(file))
			if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
				t.Fatal(err)
			}
			target, err := filepath.Rel(filepath.Dir(full), filepath.Join(root, "referent.txt"))
			if err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(target, full); err != nil {
				t.Fatal(err)
			}
			testrepo.Commit(t, root, map[string]string{"moved-marker": "marker\n"}, []string{"marker"}, "map with committed symlink")
			if err := os.Remove(full); err != nil {
				t.Fatal(err)
			}
			testrepo.Write(t, root, map[string]string{file: source})
			if info, err := os.Lstat(full); err != nil || !info.Mode().IsRegular() {
				t.Fatalf("dereferenced checkout entry = %v, %v; want a regular file", info, err)
			}
			for _, mode := range []string{"head", "merged-range"} {
				t.Run(mode, func(t *testing.T) {
					got, err := Read(testrepo.Context(t.Context()), root, base, []string{"list.txt"}, Options{Mode: mode, ScanRoot: "packages/envoy"})
					if err == nil || !strings.Contains(err.Error(), fmt.Sprintf("%q", file)) ||
						(!strings.Contains(err.Error(), "non-regular input") && !strings.Contains(err.Error(), "not a regular file")) ||
						strings.ContainsAny(err.Error(), "\x1b\n") {
						t.Fatalf("committed map symlink = %+v, %q; want a nonregular-input refusal naming the quoted Git path", got, err)
					}
				})
			}
		})
	}
}

func TestReadQuotesSymlinkPaths(t *testing.T) {
	t.Parallel()
	const name = "link-\x1b\n\t"
	const directory = "tools/moves/registry/20261227000302-marker"
	for _, route := range []string{"head importer", "uncommitted map input", "historical map input"} {
		t.Run(route, func(t *testing.T) {
			root := testrepo.Init(t, map[string]string{"marker": "marker\n", "list.txt": "held\n", "referent.txt": "package fixture\n"})
			base := testrepo.Git(t, root, "rev-parse", "HEAD")
			file := "tools/" + name + ".go"
			if route != "head importer" {
				file = directory + "/" + name + ".txt"
				testrepo.Write(t, root, map[string]string{
					directory + "/manifest.json": `{"id":"20261227000302-marker","kind":"file_rename","sources":["marker"],"destinations":["moved-marker"],"writes":["**"]}`,
				})
			}
			full := filepath.Join(root, filepath.FromSlash(file))
			if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
				t.Fatal(err)
			}
			target, err := filepath.Rel(filepath.Dir(full), filepath.Join(root, "referent.txt"))
			if err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(target, full); err != nil {
				t.Fatal(err)
			}
			mode, quoted := "head", file
			switch route {
			case "head importer":
				testrepo.Commit(t, root, nil, nil, "head importer symlink")
			case "uncommitted map input":
				quoted = full
			case "historical map input":
				testrepo.Commit(t, root, map[string]string{"moved-marker": "marker\n"}, []string{"marker"}, "map with historical symlink")
				if err := os.Remove(full); err != nil {
					t.Fatal(err)
				}
				testrepo.Commit(t, root, map[string]string{file: "package fixture\n"}, nil, "replace registry symlink")
				mode, quoted = "merged-range", name+".txt"
			}
			_, err = Read(testrepo.Context(t.Context()), root, base, []string{"list.txt"}, Options{Mode: mode, ScanRoot: "packages/envoy"})
			if err == nil || !strings.Contains(err.Error(), fmt.Sprintf("%q", quoted)) || strings.ContainsAny(err.Error(), "\x1b\n\t") {
				t.Fatalf("symlink diagnostic = %q; want the quoted path without raw control bytes", err)
			}
		})
	}
}
