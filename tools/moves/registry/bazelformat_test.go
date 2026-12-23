package registry_test

import (
	"encoding/json"
	"errors"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/moves/internal/gitx"
	"github.com/sjawhar/legion/tools/moves/internal/manifest"
	"github.com/sjawhar/legion/tools/moves/internal/refuse"
	"github.com/sjawhar/legion/tools/moves/internal/sealedbazel"
	"github.com/sjawhar/legion/tools/moves/internal/testrepo"
)

// The runfiles of TestDeclaredRegistryRegeneratesABazelFormatMapSealed, each named by its
// rlocationpath: the native clock fixture's commit and the sealed nested Bazel of its tree
// (tools/moves/cmd/legion-carry/native_clock.bzl), with this repository's buildozer and
// buildifier.
var formatRunfiles = []string{
	"LEGION_REGISTRY_FORMAT_FIXTURE",
	"LEGION_REGISTRY_FORMAT_BAZEL",
	"LEGION_REGISTRY_FORMAT_REPOSITORY_CACHE",
	"LEGION_REGISTRY_FORMAT_MODULES",
	"LEGION_REGISTRY_BUILDOZER",
	"LEGION_REGISTRY_BUILDIFIER",
}

// formatFixtureCommit is the commit the native clock fixture holds, the head of
// cybermonklabs/legion#6877, fetched alone.
const formatFixtureCommit = "e1d913cca477f8dc94e99aa99fec09691b0d4e78"

// A file_rename that sets bazel_format, on the whole tree of the native clock fixture, moves
// packages/envoy/internal/shapetest to packages/envoy/shapetest, outside internal/, where Gazelle
// writes a go_library's visibility public: bazel_format gives the moved library that visibility,
// which the kind transform leaves as it was. With the fixture tree's sealed Bazel, buildozer and
// buildifier, the declared comparison regenerates the move, and its nested Bazel downloads
// nothing; the same comparison with git alone on PATH refuses the map with no-bazel-tool.
func TestDeclaredRegistryRegeneratesABazelFormatMapSealed(t *testing.T) {
	var missing []string
	for _, name := range formatRunfiles {
		if os.Getenv(name) == "" || os.Getenv("TEST_SRCDIR") == "" {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		t.Skipf("%s not set: run //tools/moves/registry:bazel_format_test, which gives this test the native clock fixture and its tree's sealed Bazel, buildozer and buildifier", strings.Join(missing, ", "))
	}
	testrepo.Isolate(t)
	projector := fixtureProjector(t)
	ctx := t.Context()
	fixtureGo(t, "")
	work := t.TempDir()
	sealedbazel.Unpack(t, runfile(t, "LEGION_REGISTRY_FORMAT_FIXTURE"), work)
	cache := sealedBazel(t, runfile(t, "LEGION_REGISTRY_FORMAT_BAZEL"), runfile(t, "LEGION_REGISTRY_FORMAT_REPOSITORY_CACHE"), runfile(t, "LEGION_REGISTRY_FORMAT_MODULES"))
	cached := sealedbazel.Cached(t, cache)

	// The fixture holds its commit alone, so the repository is shallow, and the projector reads
	// a complete history: a root commit of the same tree, read through the fixture's objects,
	// stands in for it.
	dir := filepath.Join(work, "repository")
	testrepo.Git(t, work, "init", "-q", "-b", "main", dir)
	if err := os.WriteFile(filepath.Join(dir, ".git", "objects", "info", "alternates"), []byte(filepath.Join(work, "fixture.git", "objects")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	r, err := gitx.Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	base, err := r.CommitTree(ctx, nil, formatFixtureCommit+"^{tree}", nil, "the native clock fixture's tree\n")
	if err != nil {
		t.Fatal(err)
	}
	m := manifest.Manifest{ID: "20261223120000-shapetest", Kind: manifest.FileRename,
		Sources: []string{"packages/envoy/internal/shapetest"}, Destinations: []string{"packages/envoy/shapetest"},
		Reads: []string{"**/*.go"}, NonGoTargets: []string{"**/BUILD.bazel", "**/*.bzl"},
		Writes: []string{"**/*.go", "**/BUILD.bazel", "**/*.bzl"}, BazelFormat: true}
	text, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	blob, err := r.HashBlob(ctx, append(text, '\n'))
	if err != nil {
		t.Fatal(err)
	}
	mapTree, err := r.EditTree(ctx, base, []gitx.Edit{{Path: manifest.RegistryDir + "/" + m.ID + "/manifest.json", Mode: "100644", OID: blob}})
	if err != nil {
		t.Fatal(err)
	}
	mapAlone, err := r.CommitTree(ctx, nil, mapTree, []string{base}, "the map alone\n")
	if err != nil {
		t.Fatal(err)
	}
	head := testrepo.MoveCommit(t, r, mapAlone, m)
	testrepo.Git(t, dir, "update-ref", "refs/heads/main", head)
	if got := testrepo.Show(t, dir, head, "packages/envoy/shapetest/BUILD.bazel"); !strings.Contains(got, `visibility = ["//visibility:public"],`) {
		t.Fatalf("bazel_format did not give the moved go_library the visibility Gazelle writes outside internal/:\n%s", got)
	}

	out, err := projectInputs(t, projector, dir, "head", base, head)
	if err != nil {
		t.Fatal(err)
	}
	report, err := compareProjected(t, out, "head")
	if err != nil || len(report.Problems) != 0 || !slices.Equal(report.Moves, []string{m.ID}) {
		t.Fatalf("declared comparison of the bazel_format map = %+v, %v; want %s regenerated", report, err, m.ID)
	}
	if added := slices.DeleteFunc(sealedbazel.Cached(t, cache), func(f string) bool { return slices.Contains(cached, f) }); len(added) > 0 {
		t.Fatalf("the nested Bazel downloaded into its repository cache: %q", added)
	}
	t.Logf("the declared comparison regenerated %s, and the nested Bazel downloaded nothing: its repository cache holds the %d files it was given", m.ID, len(cached))

	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	if err := os.Symlink(git, filepath.Join(bin, "git")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	report, err = compareProjected(t, out, "head")
	var refusal *refuse.Refusal
	if err != nil || len(report.Problems) != 1 || !errors.As(report.Problems[0], &refusal) || refusal.Kind != "no-bazel-tool" || refusal.Subject != "bazel" {
		t.Fatalf("declared comparison of the bazel_format map with git alone on PATH = %+v, %v; want one no-bazel-tool refusal naming bazel", report, err)
	}
	t.Logf("with git alone on PATH, the declared comparison refuses the map: %v", report.Problems[0])
}

// A map that sets bazel_format runs, in a checkout of the tree the map makes, that tree's own
// Bazel, and that tree is the head's wherever the map regenerates. For an entry that adds such a
// map, the projector writes the head's files that @registry_inputs makes the sealed nested Bazel's
// inputs from: its MODULE.bazel.lock, .bazelversion and .github/ci-tools.yaml, its go.work, or its
// root go.mod where it has none, and the sums files that name the module versions its go_deps can
// fetch: go.work.sum, the root go.sum and the go.sum of each module go.work uses. It writes no
// go.sum of a module go.work does not use, and nothing for a map without bazel_format.
func TestDeclaredRegistryProjectsTheTreeABazelFormatMapRuns(t *testing.T) {
	testrepo.Isolate(t)
	projector := fixtureProjector(t)
	const lock, headLock = "{\"lockFileVersion\": 24}\n", "{\"lockFileVersion\": 24, \"head\": true}\n"
	pins := map[string]string{
		"MODULE.bazel.lock":     lock,
		".bazelversion":         "8.9.0\n",
		".github/ci-tools.yaml": "tools:\n  - name: bazel\n    version: 8.9.0\n",
		"README.md":             "readme\n",
	}
	workspace := map[string]string{
		"go.work":     "go 1.27\n\nuse (\n\t./a\n\t./b // the second module\n)\n",
		"go.work.sum": "example.com/w v1.0.0/go.mod h1:w=\n",
		"a/go.mod":    "module example.com/a\n\ngo 1.27\n",
		"a/go.sum":    "example.com/x v1.0.0 h1:a=\n",
		"b/go.mod":    "module example.com/b\n\ngo 1.27\n",
		"b/go.sum":    "example.com/x v1.0.0 h1:b=\n",
		"c/go.mod":    "module example.com/c\n\ngo 1.27\n",
		"c/go.sum":    "example.com/x v1.0.0 h1:c=\n",
	}
	module := map[string]string{
		"go.mod":   "module example.com/m\n\ngo 1.27\n",
		"go.sum":   "example.com/x v1.0.0 h1:m=\n",
		"c/go.mod": "module example.com/c\n\ngo 1.27\n",
		"c/go.sum": "example.com/x v1.0.0 h1:c=\n",
	}
	for _, tc := range []struct {
		name   string
		tree   map[string]string
		format bool
		want   []map[string]string
	}{
		{"a workspace", workspace, true, []map[string]string{{
			"MODULE.bazel.lock":     headLock,
			".bazelversion":         "8.9.0\n",
			".github/ci-tools.yaml": "tools:\n  - name: bazel\n    version: 8.9.0\n",
			"go.work":               "go 1.27\n\nuse (\n\t./a\n\t./b // the second module\n)\n",
			"go.work.sum":           "example.com/w v1.0.0/go.mod h1:w=\n",
			"a/go.sum":              "example.com/x v1.0.0 h1:a=\n",
			"b/go.sum":              "example.com/x v1.0.0 h1:b=\n",
		}}},
		{"a root module", module, true, []map[string]string{{
			"MODULE.bazel.lock":     headLock,
			".bazelversion":         "8.9.0\n",
			".github/ci-tools.yaml": "tools:\n  - name: bazel\n    version: 8.9.0\n",
			"go.mod":                "module example.com/m\n\ngo 1.27\n",
			"go.sum":                "example.com/x v1.0.0 h1:m=\n",
		}}},
		{"no bazel_format", workspace, false, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			files := maps.Clone(pins)
			maps.Copy(files, tc.tree)
			dir := testrepo.Init(t, files)
			mainTip := testrepo.Git(t, dir, "rev-parse", "HEAD")
			m := manifest.Manifest{ID: "20261223120000-readme", Kind: manifest.FileRename,
				Sources: []string{"README.md"}, Destinations: []string{"docs/README.md"},
				Writes: []string{"README.md", "docs/README.md"}, BazelFormat: tc.format}
			text, err := json.MarshalIndent(m, "", "  ")
			if err != nil {
				t.Fatal(err)
			}
			head := testrepo.Commit(t, dir, map[string]string{
				manifest.RegistryDir + "/" + m.ID + "/manifest.json": string(text) + "\n",
				"MODULE.bazel.lock": headLock,
			}, nil, "the map, with the head's lock")

			out, err := projectInputs(t, projector, dir, "head", mainTip, head)
			if err != nil {
				t.Fatal(err)
			}
			if got := projectedTrees(t, out); !slices.EqualFunc(got, tc.want, maps.Equal) {
				t.Fatalf("the projector wrote the trees\n%q\nwant\n%q", got, tc.want)
			}
		})
	}
}

// projectedTrees reads each tree the projector wrote under bazel_format/, as its files by their
// paths in the tree.
func projectedTrees(t *testing.T, out string) []map[string]string {
	t.Helper()
	root := filepath.Join(out, "bazel_format")
	dirs, err := os.ReadDir(root)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var trees []map[string]string
	for _, d := range dirs {
		tree := map[string]string{}
		base := filepath.Join(root, d.Name())
		err := filepath.WalkDir(base, func(p string, e fs.DirEntry, err error) error {
			if err != nil || e.IsDir() {
				return err
			}
			raw, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			rel, err := filepath.Rel(base, p)
			tree[filepath.ToSlash(rel)] = string(raw)
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		trees = append(trees, tree)
	}
	return trees
}
