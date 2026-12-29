package registry_test

import (
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"golang.org/x/mod/modfile"

	"github.com/cybermonklabs/legion/tools/moves/internal/manifest"
	"github.com/cybermonklabs/legion/tools/moves/internal/refuse"
	"github.com/cybermonklabs/legion/tools/moves/internal/sealedbazel"
	"github.com/cybermonklabs/legion/tools/moves/internal/testrepo"
)

func shapeBuild(t *testing.T, files map[string]string, dir, visibility string) string {
	t.Helper()
	importpath := ""
	for root := dir; importpath == ""; root = path.Dir(root) {
		text, present := files[path.Join(root, "go.mod")]
		if module := modfile.ModulePath([]byte(text)); module != "" {
			importpath = path.Join(module, strings.TrimPrefix(dir, root))
		} else if present || root == "." {
			t.Fatalf("the tree has no go.mod with a module line at or above %s", dir)
		}
	}
	return `load("//bazel/go:defs.bzl", "go_library")

go_library(
    name = "shape",
    srcs = ["shape.go"],
    importpath = "` + importpath + `",
    visibility = ["` + visibility + `"],
)
`
}

func TestShapeFixtureTakesItsImportPathFromTheTree(t *testing.T) {
	const dir = "tools/formatfixture/shape"
	for _, tc := range []struct {
		name  string
		files map[string]string
		want  string
	}{
		{"a module above the package", map[string]string{"go.mod": "module example.com/root\n", "tools/go.mod": "module example.com/tools // the tools\n"}, "example.com/tools/formatfixture/shape"},
		{"the root module alone", map[string]string{"go.mod": "module example.com/root\n"}, "example.com/root/tools/formatfixture/shape"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if build := shapeBuild(t, tc.files, dir, "//visibility:public"); !strings.Contains(build, `importpath = "`+tc.want+`",`) {
				t.Fatalf("the fixture's BUILD file = %s\nwant importpath %s", build, tc.want)
			}
		})
	}
}

func TestDeclaredRegistryRegeneratesABazelFormatMapOnTheHeadsModuleGraph(t *testing.T) {
	target := fixtureRegistryTarget(t, registryFormatTarget)
	if os.Getenv("TEST_SRCDIR") == "" {
		t.Skip("run //tools/moves/registry:registry_format_test, which gives this test the head's tree and the sealed Bazel, buildozer and buildifier of its module graph")
	}
	projector := fixtureProjector(t)
	fixtureGo(t, "")
	cache := sealedBazel(t)
	cached := sealedbazel.Cached(t, cache)
	if os.Getenv("LEGION_REGISTRY_GAZELLE_VENDOR") != "" {
		vendor := runfile(t, "LEGION_REGISTRY_GAZELLE_VENDOR")
		for _, repository := range []string{"hermetic_cc_toolchain++toolchains+zig_config", "gazelle++non_module_deps+bazel_gazelle_go_repository_tools"} {
			if info, err := os.Stat(filepath.Join(vendor, repository)); err != nil || !info.IsDir() {
				t.Fatalf("the declared vendor directory holds no %s, so the nested Bazel compiles that repository's programs: %v", repository, err)
			}
		}
	}
	events := filepath.Join(t.TempDir(), "gazelle-bep.json")
	if os.Getenv("LEGION_REGISTRY_GAZELLE_CACHE") != "" {
		rc, err := os.OpenFile(filepath.Join(os.Getenv("HOME"), ".bazelrc"), os.O_WRONLY|os.O_APPEND, 0)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(rc, "build --build_event_json_file="+events+"\n"); err != nil {
			rc.Close()
			t.Fatal(err)
		}
		if err := rc.Close(); err != nil {
			t.Fatal(err)
		}
	}

	const old, moved = "tools/formatfixture/internal/shape", "tools/formatfixture/shape"
	const source = "package shape\n\n// N is the fixture package's one declaration.\nconst N = 1\n"
	files := headTree(t, runfile(t, "LEGION_REGISTRY_BAZEL_TREE"))
	files[old+"/shape.go"] = source
	files[old+"/BUILD.bazel"] = shapeBuild(t, files, old, "//tools/formatfixture:__subpackages__")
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
		moved + "/BUILD.bazel": shapeBuild(t, files, moved, "//visibility:public"),
	}, []string{old + "/shape.go", old + "/BUILD.bazel"}, "the move")

	out, err := projectInputs(t, projector, dir, "head", base, head)
	if err != nil {
		t.Fatal(err)
	}
	report, err := compareProjectedTargets(t, out, "head", target)
	if err != nil || len(report.Problems) != 0 || !slices.Equal(report.Moves, []string{m.ID}) {
		t.Fatalf("declared comparison of the bazel_format map = %+v, %v; want %s regenerated", report, err, m.ID)
	}
	if os.Getenv("LEGION_REGISTRY_GAZELLE_CACHE") != "" {
		log, err := os.Open(events)
		if err != nil {
			t.Fatal(err)
		}
		defer log.Close()
		var hits int64
		decoder := json.NewDecoder(log)
		for {
			var event struct {
				BuildMetrics struct {
					ActionSummary struct {
						RunnerCount []struct {
							Name  string
							Count int64
						}
					}
				}
			}
			if err := decoder.Decode(&event); err == io.EOF {
				break
			} else if err != nil {
				t.Fatalf("read the nested Bazel's build events: %v", err)
			}
			for _, runner := range event.BuildMetrics.ActionSummary.RunnerCount {
				if runner.Name == "disk cache hit" {
					hits += runner.Count
				}
			}
		}
		if hits == 0 {
			t.Fatal("the nested Bazel reported no disk cache hit from the declared Gazelle cache")
		}
		t.Logf("the nested Bazel reused %d actions from its private copy of the declared Gazelle disk cache", hits)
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
	report, err = compareProjectedTarget(t, out, "head", target)
	var refusal *refuse.Refusal
	if err != nil || len(report.Problems) != 1 || !errors.As(report.Problems[0], &refusal) || refusal.Kind != "no-bazel-tool" || refusal.Subject != "bazel" {
		t.Fatalf("declared comparison of the bazel_format map with git alone on PATH = %+v, %v; want one no-bazel-tool refusal naming bazel", report, err)
	}
	t.Logf("with git alone on PATH, the declared comparison refuses the map: %v", report.Problems[0])
}

// TestRegistryHeadTreeHoldsEachHeadPackage holds the head's tree to the head's packages, as
// @legion_workspace_packages lists them to the head's root package: a macro of that package that
// reads the list, such as private_name_tests, sees in the tree what it sees in the head.
func TestRegistryHeadTreeHoldsEachHeadPackage(t *testing.T) {
	if os.Getenv("TEST_SRCDIR") == "" {
		t.Skip("run //tools/moves/registry:registry_format_test, which gives this test the head's tree and the head's package list")
	}
	raw, err := os.ReadFile(runfile(t, "LEGION_REGISTRY_HEAD_PACKAGES"))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{}
	for _, p := range strings.Split(string(raw), "\n") {
		want[p] = true
	}
	have := map[string]bool{}
	files := headTree(t, runfile(t, "LEGION_REGISTRY_BAZEL_TREE"))
	for name := range files {
		if base := path.Base(name); base != "BUILD.bazel" && base != "BUILD" {
			continue
		}
		dir := path.Dir(name)
		if dir == "." {
			dir = ""
		}
		have[dir] = true
	}
	var missing, extra []string
	for p := range want {
		if !have[p] {
			missing = append(missing, p)
		}
	}
	for p := range have {
		if !want[p] {
			extra = append(extra, p)
		}
	}
	slices.Sort(missing)
	slices.Sort(extra)
	if len(missing) > 0 || len(extra) > 0 {
		t.Fatalf("the head's tree leaves out %d of the head's %d packages, first %q, and has %d packages the head lacks, first %q",
			len(missing), len(want), missing[:min(10, len(missing))], len(extra), extra[:min(10, len(extra))])
	}
	t.Logf("the head's tree holds each of the head's %d packages and no other", len(want))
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
