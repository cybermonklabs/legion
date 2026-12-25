package registry_test

import (
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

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
		t.Skip("run //tools/moves/registry:registry_format_test, which gives this test the head's tree and the sealed Bazel, buildozer and buildifier of its module graph")
	}
	projector := fixtureProjector(t)
	fixtureGo(t, "")
	cache := sealedBazel(t)
	cached := sealedbazel.Cached(t, cache)

	const old, moved = "tools/formatfixture/internal/shape", "tools/formatfixture/shape"
	const source = "package shape\n\n// N is the fixture package's one declaration.\nconst N = 1\n"
	files := headTree(t, runfile(t, "LEGION_REGISTRY_BAZEL_TREE"))
	// PLANT reg-4: remove one repository of main's module graph, gazelle's module archive, from
	// the fixture's copy of the declared repository cache.
	var lock struct {
		RegistryFileHashes map[string]*string `json:"registryFileHashes"`
	}
	if err := json.Unmarshal([]byte(files["MODULE.bazel.lock"]), &lock); err != nil {
		t.Fatal(err)
	}
	removed := ""
	for url, sum := range lock.RegistryFileHashes {
		if sum == nil || !strings.HasPrefix(url, "https://bcr.bazel.build/modules/gazelle/") || !strings.HasSuffix(url, "/source.json") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(cache, "content_addressable", "sha256", *sum, "file"))
		if err != nil {
			t.Fatal(err)
		}
		var src struct {
			Integrity string `json:"integrity"`
		}
		if err := json.Unmarshal(raw, &src); err != nil {
			t.Fatal(err)
		}
		digest, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(src.Integrity, "sha256-"))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(filepath.Join(cache, "content_addressable", "sha256", hex.EncodeToString(digest), "file")); err != nil {
			t.Fatal(err)
		}
		removed = url
	}
	if removed == "" {
		t.Fatal("PLANT reg-4: no gazelle source archive found to remove")
	}
	t.Logf("PLANT reg-4: removed the module archive of %s from the nested Bazel's repository cache", removed)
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
	report, err := compareProjected(t, out, "head")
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
	if err := sealedbazel.Unpack(archive, dir); err != nil {
		t.Fatal(err)
	}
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
