package registry_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/moves/internal/gitx"
	"github.com/sjawhar/legion/tools/moves/internal/manifest"
	"github.com/sjawhar/legion/tools/moves/internal/refuse"
	"github.com/sjawhar/legion/tools/moves/internal/testrepo"
)

// foldTestdata holds the root go.mod and go.sum of the fold fixture's head, the files the declared
// module cache of that fixture is made from (//tools/moves/internal/registryinputs:fixture_modules).
var foldTestdata = filepath.Join("..", "internal", "registryinputs", "testdata", "fold")

const foldID = "20261222120000-fold"

// A map's patches are diffs against the kind's transform of patches_base, here a main commit older
// than the entry's base. The declared comparison reads patches_base from the projector's tree pack
// alone, which holds that commit but not its history, and the same comparison over a pack of the
// entry's two trees refuses the map.
func TestDeclaredRegistryReadsPatchesBaseFromThePack(t *testing.T) {
	testrepo.Isolate(t)
	projector := fixtureProjector(t)
	ctx := context.Background()
	dir := testrepo.Init(t, map[string]string{
		"go.mod":                "module example.com/m\n\ngo 1.27\n",
		"internal/asks/asks.go": "package asks\n\nfunc Followers() int { return 1 }\n",
		"api/api.go":            "package api\n\nimport \"example.com/m/internal/asks\"\n\nvar N = asks.Followers()\n",
		"README.md":             "readme\n",
	})
	r, err := gitx.Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	parent := testrepo.Git(t, dir, "rev-parse", "HEAD")
	patchesBase := testrepo.Commit(t, dir, map[string]string{"README.md": "readme at patches_base\n"}, nil, "patches_base")
	mainTip := testrepo.Commit(t, dir, map[string]string{"README.md": "main after patches_base\n"}, nil, "main moves on")

	m := asksMove()
	testrepo.Git(t, dir, "checkout", "-q", "--detach", testrepo.MoveCommit(t, r, patchesBase, m))
	testrepo.Write(t, dir, map[string]string{"api/api.go": strings.Replace(testrepo.Read(t, dir, "api/api.go"), "var N", "// Patched.\nvar N", 1)})
	diff := testrepo.Git(t, dir, "diff", "--full-index", "--no-ext-diff", "--", "api/api.go") + "\n"
	testrepo.Git(t, dir, "checkout", "-q", "--force", "--detach", mainTip)
	m.Patches, m.PatchesBase = []string{"diffs/api.diff"}, patchesBase
	head := mapAndMove(t, r, dir, m, map[string]string{"diffs/api.diff": diff})
	if !strings.Contains(testrepo.Show(t, dir, head, "api/api.go"), "// Patched.") {
		t.Fatal("the fixture's move applied no patch")
	}

	out, err := projectInputs(t, projector, dir, "head", mainTip, head)
	if err != nil {
		t.Fatal(err)
	}
	report, err := compareProjected(t, out, "head")
	if err != nil || len(report.Problems) != 0 || !slices.Equal(report.Moves, []string{asksMoveID}) {
		t.Fatalf("declared comparison of the patches map = %+v, %v; want %s regenerated", report, err, asksMoveID)
	}

	data := readDeclared(t, filepath.Join(out, "comparison.json"))
	if present, err := loadTrees(t, filepath.Join(out, "trees.pack"), data.ObjectFormat).Exists(ctx, parent+"^{commit}"); err != nil || present {
		t.Fatalf("the tree pack holds %s, patches_base's parent (%v); want patches_base without its history", parent, err)
	}
	writePack(t, dir, filepath.Join(out, "trees.pack"), data.Entries[0].BaseTree, data.Entries[0].HeadTree)
	_, err = compareProjected(t, out, "head")
	var refusal *refuse.Refusal
	if !errors.As(err, &refusal) || refusal.Kind != "bad-move-map" || !strings.Contains(err.Error(), patchesBase) {
		t.Fatalf("declared comparison with patches_base left out of the pack = %v; want a bad-move-map refusal naming %s", err, patchesBase)
	}
}

// A module_merge fold of a module that requires golang.org/x/tools, whose tests import
// github.com/google/go-cmp. The fold's go mod tidy reads go-cmp, which the head's go.sum names and no
// go.mod requires. The projector writes the head's root go.mod and go.sum, the declared module tree
// holds every module version that go.sum names, and the declared comparison tidies the fold offline
// from it. The same comparison with go-cmp left out of the module cache fails, naming it.
func TestDeclaredRegistryTidiesAFoldFromTheDeclaredModules(t *testing.T) {
	testrepo.Isolate(t)
	projector := fixtureProjector(t)
	ctx := context.Background()
	modules := fixtureModules(t)
	fixtureGo(t, modules)
	root := map[string]string{}
	for _, name := range []string{"go.mod", "go.sum"} {
		raw, err := os.ReadFile(filepath.Join(foldTestdata, name))
		if err != nil {
			t.Fatal(err)
		}
		root[name] = string(raw)
	}
	dir := testrepo.Init(t, map[string]string{
		"a/go.mod": "module example.com/a\n\ngo 1.27\n\nrequire golang.org/x/tools v0.52.0\n\nrequire (\n\tgolang.org/x/mod v0.42.0 // indirect\n\tgolang.org/x/sync v0.24.0 // indirect\n)\n",
		"a/go.sum": root["go.sum"],
		"a/a.go":   "package a\n\nimport \"golang.org/x/tools/go/packages\"\n\nvar Mode = packages.NeedName\n",
	})
	r, err := gitx.Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	mainTip := testrepo.Git(t, dir, "rev-parse", "HEAD")
	m := manifest.Manifest{ID: foldID, Kind: manifest.ModuleMerge, Sources: []string{"a"}, Module: "example.com/fold", Writes: []string{"a", "go.mod", "go.sum"}}
	head := mapAndMove(t, r, dir, m, nil)

	out, err := projectInputs(t, projector, dir, "head", mainTip, head)
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range root {
		got, err := os.ReadFile(filepath.Join(out, "modules", head, name))
		if err != nil {
			t.Fatal(err)
		}
		testrepo.SameLines(t, "the projector's "+name+" of the fold's head", string(got), want)
	}
	report, err := compareProjected(t, out, "head")
	if err != nil || len(report.Problems) != 0 || !slices.Equal(report.Moves, []string{foldID}) {
		t.Fatalf("declared comparison of the fold = %+v, %v; want %s regenerated", report, err, foldID)
	}

	declaredGo(t, modules)
	if err := os.RemoveAll(filepath.Join(os.Getenv("GOMODCACHE"), "cache", "download", "github.com", "google", "go-cmp")); err != nil {
		t.Fatal(err)
	}
	report, err = compareProjected(t, out, "head")
	if err != nil || len(report.Problems) != 1 || !strings.Contains(report.Problems[0].Error(), "github.com/google/go-cmp") {
		t.Fatalf("declared comparison of the fold with github.com/google/go-cmp left out of the module cache = %+v, %v; want one problem naming it", report, err)
	}
}

// A fold of a module with no requirement: its head's root module has no go.sum, so the projector
// writes no module files, @registry_inputs//:modules is the empty file, and the fold tidies with no
// module source at all.
func TestDeclaredRegistryTidiesAFoldWithNoRequirementFromNoModules(t *testing.T) {
	testrepo.Isolate(t)
	projector := fixtureProjector(t)
	ctx := context.Background()
	fixtureGo(t, "")
	dir := testrepo.Init(t, map[string]string{
		"a/go.mod": "module example.com/a\n\ngo 1.27\n",
		"a/a.go":   "package a\n\nconst N = 1\n",
	})
	r, err := gitx.Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	mainTip := testrepo.Git(t, dir, "rev-parse", "HEAD")
	m := manifest.Manifest{ID: foldID, Kind: manifest.ModuleMerge, Sources: []string{"a"}, Module: "example.com/fold", Writes: []string{"a", "go.mod", "go.sum"}}
	head := mapAndMove(t, r, dir, m, nil)

	out, err := projectInputs(t, projector, dir, "head", mainTip, head)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(out, "modules")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the projector wrote module files for a fold whose head has no go.sum (%v); want none", err)
	}
	report, err := compareProjected(t, out, "head")
	if err != nil || len(report.Problems) != 0 || !slices.Equal(report.Moves, []string{foldID}) {
		t.Fatalf("declared comparison of the fold with no requirement = %+v, %v; want %s regenerated", report, err, foldID)
	}
}

// mapAndMove commits on dir's HEAD m's manifest.json and files, at paths in m's registry directory,
// as a move branch's first commit, then the move, which it checks out and returns.
func mapAndMove(t *testing.T, r *gitx.Repo, dir string, m manifest.Manifest, files map[string]string) string {
	t.Helper()
	registry := manifest.RegistryDir + "/" + m.ID
	text, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	committed := map[string]string{registry + "/manifest.json": string(text) + "\n"}
	for path, content := range files {
		committed[registry+"/"+path] = content
	}
	mapAlone := testrepo.Commit(t, dir, committed, nil, "the map alone")
	m.Registry = testrepo.Git(t, dir, "rev-parse", mapAlone+":"+registry)
	move := testrepo.MoveCommit(t, r, mapAlone, m)
	testrepo.Git(t, dir, "checkout", "-q", "--detach", move)
	return move
}

// writePack writes to path a pack of trees and the objects under them, and nothing else.
func writePack(t *testing.T, dir, path string, trees ...string) {
	t.Helper()
	out, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("git", "pack-objects", "--stdout", "--revs")
	cmd.Dir = dir
	cmd.Stdin = strings.NewReader(strings.Join(trees, "\n") + "\n")
	cmd.Stdout = out
	runErr := cmd.Run()
	if err := errors.Join(runErr, out.Close()); err != nil {
		t.Fatalf("git pack-objects: %v", err)
	}
}

// fixtureModules is the GOPROXY tree of every module version foldTestdata's go.sum names: under
// Bazel the declared fixture_modules, made as @registry_inputs//:modules is made from a run's heads,
// and in a plain go test the same tree, made by the same downloader in the same mode.
func fixtureModules(t *testing.T) string {
	t.Helper()
	if os.Getenv("TEST_SRCDIR") != "" {
		return runfile(t, "LEGION_REGISTRY_FIXTURE_MODULES")
	}
	// The downloader changes directory before it runs the pin check, so its paths are absolute.
	root, err := filepath.Abs(filepath.Join("..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	tree, out := t.TempDir(), filepath.Join(t.TempDir(), "modules")
	for _, name := range []string{"go.mod", "go.sum"} {
		raw, err := os.ReadFile(filepath.Join(foldTestdata, name))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(tree, name), raw, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	cmd := exec.CommandContext(t.Context(), "bash", filepath.Join(root, "bazel", "go", "module-proxy.sh"),
		filepath.Join(runtime.GOROOT(), "bin", "go"), filepath.Join(root, "bazel", "tools", "go-module-pinned.sh"),
		tree, out, "registry_test", "sums")
	if log, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("bazel/go/module-proxy.sh in sums mode: %v\n%s", err, log)
	}
	return out
}

// fixtureGo runs go as the declared test runs it, with the modules of the GOPROXY tree at modules:
// under Bazel the declared go first on PATH, and in a plain go test the caller's go.
func fixtureGo(t *testing.T, modules string) {
	t.Helper()
	if os.Getenv("TEST_SRCDIR") != "" {
		setupMoveTools(t, modules)
		return
	}
	declaredGo(t, modules)
}
