package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/moves/internal/manifest"
	"github.com/sjawhar/legion/tools/moves/internal/testrepo"
)

// The runfiles this test runs, each named by its rlocationpath: Bazel, buildozer, buildifier,
// and registry.json of a pinned registry of Bazel's default module graph, with the registry files
// beside it in files/ and the module archives in archives/, each file named by its SHA-256.
const (
	outputBaseBazel      = "LEGION_TEST_BAZEL"
	outputBaseBuildozer  = "LEGION_TEST_BUILDOZER"
	outputBaseBuildifier = "LEGION_TEST_BUILDIFIER"
	outputBaseRegistry   = "LEGION_TEST_BAZEL_REGISTRY"
)

// A user .bazelrc that sends every Bazel command to a fixed output base with startup
// --output_base gets no command of bazel_format: that base holds after the carry exactly what it
// held before, though bazel_format ran Bazel and ended with clean --expunge.
func TestApplyLeavesTheOutputBaseAnRcNames(t *testing.T) {
	runfiles := map[string]string{}
	var missing []string
	for _, name := range []string{outputBaseBazel, outputBaseBuildozer, outputBaseBuildifier, outputBaseRegistry} {
		if runfiles[name] = os.Getenv(name); runfiles[name] == "" || os.Getenv("TEST_SRCDIR") == "" {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		t.Skipf("%s not set: run //tools/moves/cmd/legion-carry:output_base_test, which gives this test Bazel, buildozer, buildifier and Bazel's default module graph", strings.Join(missing, ", "))
	}
	for name, runfile := range runfiles {
		runfiles[name] = filepath.Join(os.Getenv("TEST_SRCDIR"), runfile)
	}
	bin := testrepo.LegionCarry(t, ".")
	dropPodEnvironment(t)
	testrepo.Isolate(t)
	work := t.TempDir()

	tools := filepath.Join(work, "tools")
	for name, runfile := range map[string]string{"bazel": runfiles[outputBaseBazel], "buildozer": runfiles[outputBaseBuildozer], "buildifier": runfiles[outputBaseBuildifier]} {
		if err := os.MkdirAll(tools, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(runfile, filepath.Join(tools, name)); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", tools+string(os.PathListSeparator)+os.Getenv("PATH"))

	// Bazel resolves the module graph from a local registry and finds each archive in its
	// repository cache by the integrity the registry gives, so it reads no network.
	pinned := filepath.Dir(runfiles[outputBaseRegistry])
	var index struct{ Files map[string]string }
	if err := json.Unmarshal([]byte(testrepo.Read(t, pinned, "registry.json")), &index); err != nil {
		t.Fatal(err)
	}
	inputs := map[string]string{"registry/bazel_registry.json": "{}"}
	for p, sha := range index.Files {
		inputs["registry/"+p] = testrepo.Read(t, pinned, "files/"+sha)
	}
	archives, err := filepath.Glob(filepath.Join(pinned, "archives", "*"))
	if err != nil || len(archives) == 0 {
		t.Fatalf("the pinned registry holds no archive: %v", err)
	}
	for _, archive := range archives {
		inputs["repository-cache/content_addressable/sha256/"+filepath.Base(archive)+"/file"] = testrepo.Read(t, filepath.Dir(archive), filepath.Base(archive))
	}
	testrepo.Write(t, work, inputs)
	registry, cache := filepath.Join(work, "registry"), filepath.Join(work, "repository-cache")

	shared := filepath.Join(work, "shared-output-base")
	testrepo.Write(t, shared, map[string]string{"kept": "another workspace's output base\n"})
	home := filepath.Join(work, "home")
	testrepo.Write(t, home, map[string]string{".bazelrc": strings.Join([]string{
		"startup --output_base=" + shared,
		"startup --host_jvm_args=-Xmx512m",
		"common --registry=file://" + registry,
		"common --lockfile_mode=off",
		"common --repository_cache=" + cache,
		// The test's own sandbox holds the run: Bazel runs //:gazelle's one action in it.
		"build --spawn_strategy=standalone",
		"",
	}, "\n")})
	t.Setenv("HOME", home)
	ran := filepath.Join(work, "gazelle-ran")
	t.Setenv("GAZELLE_RAN", ran)

	dir := testrepo.Init(t, map[string]string{
		"MODULE.bazel": "module(name = \"rc_output_base\")\n",
		// bazel run //:gazelle runs this stand-in, which records its arguments and changes no
		// file, in place of Gazelle.
		"BUILD.bazel":           "genrule(\n    name = \"gazelle\",\n    srcs = [\"gazelle.sh\"],\n    outs = [\"gazelle-run.sh\"],\n    cmd = \"cp $< $@ && chmod +x $@\",\n    executable = True,\n)\n",
		"gazelle.sh":            "#!/bin/sh\necho \"$@\" >> \"$GAZELLE_RAN\"\n",
		"old/clock/clock.go":    "package clock\n",
		"old/clock/BUILD.bazel": "go_library(\n    name = \"clock\",\n    srcs = [\"clock.go\"],\n    visibility = [\"//old:__subpackages__\"],\n)\n",
	})
	m := manifest.Manifest{ID: "20261223000000-rc-output-base", Kind: manifest.FileRename,
		Sources: []string{"old/clock"}, Destinations: []string{"new/clock"},
		Reads: []string{"**/*.go"}, NonGoTargets: []string{"**/BUILD.bazel"},
		Writes: []string{"**/*.go", "**/BUILD.bazel"}, BazelFormat: true}
	testrepo.Commit(t, dir, map[string]string{manifest.RegistryDir + "/" + m.ID + "/manifest.json": mapJSON(t, m)}, nil, "map "+m.ID)
	patchCLI(t, dir, bin, 0, "apply", "-C", dir, m.ID)

	if got := strings.TrimSpace(testrepo.Read(t, work, "gazelle-ran")); got != "new/clock" {
		t.Fatalf("bazel run //:gazelle ran with %q, want new/clock", got)
	}
	if got := testrepo.Read(t, dir, "new/clock/BUILD.bazel"); strings.Contains(got, "visibility") {
		t.Fatalf("buildozer left the moved library's visibility:\n%s", got)
	}
	entries, err := os.ReadDir(shared)
	if err != nil {
		t.Fatalf("the output base the rc names: %v", err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	if !slices.Equal(names, []string{"kept"}) || testrepo.Read(t, shared, "kept") != "another workspace's output base\n" {
		t.Fatalf("bazel_format wrote to the output base the rc names: it holds %q", names)
	}
}
