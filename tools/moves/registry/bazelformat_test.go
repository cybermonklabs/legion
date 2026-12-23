package registry_test

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/tools/moves/internal/manifest"
	"github.com/sjawhar/legion/tools/moves/internal/refuse"
	"github.com/sjawhar/legion/tools/moves/internal/sealedbazel"
	"github.com/sjawhar/legion/tools/moves/internal/testrepo"
)

func shapeBuild(dir, visibility string) string {
	return `load("//bazel/go:defs.bzl", "go_library")

go_library(
    name = "shape",
    srcs = ["shape.go"],
    importpath = "github.com/sjawhar/legion/` + dir + `",
    visibility = ["` + visibility + `"],
)
`
}

// The bazel_format fixture: on a tree of the head's own files (@registry_head_bazel, tree.tar),
// with the head's MODULE.bazel, MODULE.bazel.lock, .bazelversion and root BUILD.bazel, a map with
// bazel_format moves a package the test adds to the tools module out of internal/, where Gazelle
// writes a go_library's visibility public. The move's head is as its author commits it, with that
// visibility, which the head's //:gazelle writes and the kind transform does not. With the sealed
// nested Bazel of the head's module graph and the declared buildozer and buildifier, the declared
// comparison regenerates the head, and that Bazel downloads nothing; the same comparison with git
// alone on PATH refuses the map with no-bazel-tool.
func TestDeclaredRegistryRegeneratesABazelFormatMapOnTheHeadsModuleGraph(t *testing.T) {
	if os.Getenv("TEST_SRCDIR") == "" {
		t.Skip("run //tools/moves/registry:registry_native_test, which gives this test the head's tree and the sealed Bazel, buildozer and buildifier of its module graph")
	}
	testrepo.Isolate(t)
	projector := fixtureProjector(t)
	fixtureGo(t, "")
	cache := sealedBazel(t)
	cached := sealedbazel.Cached(t, cache)

	const old, moved = "tools/formatfixture/internal/shape", "tools/formatfixture/shape"
	const source = "package shape\n\n// N is the fixture package's one declaration.\nconst N = 1\n"
	files := headTree(t, runfile(t, "LEGION_REGISTRY_BAZEL_TREE"))
	if os.Getenv("REGISTRY_FIXTURE_PLANT") == "module" {
		files["MODULE.bazel"] += "\nbazel_dep(name = \"planted_module\", version = \"1.0.0\")\n"
	}
	files[old+"/shape.go"] = source
	files[old+"/BUILD.bazel"] = shapeBuild(old, "//tools/formatfixture:__subpackages__")
	dir := testrepo.Init(t, files)
	base := testrepo.Git(t, dir, "rev-parse", "HEAD")
	m := manifest.Manifest{ID: "20261223120000-shape", Kind: manifest.FileRename,
		Sources: []string{old}, Destinations: []string{moved},
		Reads: []string{"**/*.go"}, NonGoTargets: []string{"**/BUILD.bazel", "**/*.bzl"},
		Writes: []string{"**/*.go", "**/BUILD.bazel", "**/*.bzl"}, BazelFormat: true}
	text, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	testrepo.Commit(t, dir, map[string]string{manifest.RegistryDir + "/" + m.ID + "/manifest.json": string(text) + "\n"}, nil, "the map alone")
	head := testrepo.Commit(t, dir, map[string]string{
		moved + "/shape.go":    source,
		moved + "/BUILD.bazel": shapeBuild(moved, "//visibility:public"),
	}, []string{old + "/shape.go", old + "/BUILD.bazel"}, "the move")

	out, err := projectInputs(t, projector, dir, "head", base, head)
	if err != nil {
		t.Fatal(err)
	}
	compared := time.Now()
	report, err := compareProjected(t, out, "head")
	t.Logf("measurement: the declared comparison of the bazel_format map took %s", time.Since(compared).Round(time.Millisecond))
	if err != nil || len(report.Problems) != 0 || !slices.Equal(report.Moves, []string{m.ID}) {
		t.Fatalf("declared comparison of the bazel_format map = %+v, %v; want %s regenerated", report, err, m.ID)
	}
	if added := slices.DeleteFunc(sealedbazel.Cached(t, cache), func(f string) bool { return slices.Contains(cached, f) }); len(added) > 0 {
		t.Fatalf("the nested Bazel downloaded into its repository cache: %q", added)
	}
	t.Logf("the declared comparison regenerated %s with the head's module graph, and the nested Bazel downloaded nothing: its repository cache holds the %d files it was given", m.ID, len(cached))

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

func headTree(t *testing.T, archive string) map[string]string {
	t.Helper()
	dir := t.TempDir()
	sealedbazel.Unpack(t, archive, dir)
	files := map[string]string{}
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		raw, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dir, p)
		files[filepath.ToSlash(rel)] = string(raw)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(files) == 0 {
		t.Fatalf("the head's tree %s holds no file", archive)
	}
	return files
}

func TestRegistryGazelleCacheFill(t *testing.T) {
	out := os.Getenv("REGISTRY_GAZELLE_CACHE_OUT")
	if out == "" {
		t.Skip("the gazelle_cache action runs this")
	}
	testrepo.Isolate(t)
	sealedBazel(t)
	dir := testrepo.Init(t, headTree(t, runfile(t, "LEGION_REGISTRY_BAZEL_TREE")))
	start := time.Now()
	base := filepath.Join(t.TempDir(), "output-base")
	cmd := exec.Command("bazel", "--output_base="+base, "build", "--disk_cache="+out, "//:gazelle")
	cmd.Dir = dir
	if log, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("bazel build //:gazelle: %v\n%s", err, log)
	}
	t.Logf("measurement: the nested build of //:gazelle filled the disk cache in %s", time.Since(start).Round(time.Millisecond))
	cmd = exec.Command("bazel", "--output_base="+base, "clean", "--expunge")
	cmd.Dir = dir
	if log, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("bazel clean --expunge: %v\n%s", err, log)
	}
}
