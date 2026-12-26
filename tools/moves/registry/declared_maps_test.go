package registry_test

import (
	"encoding/json"
	"errors"
	"maps"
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
	"github.com/sjawhar/legion/tools/moves/internal/transform"
)

var foldTestdata = filepath.Join("..", "internal", "registryinputs", "testdata", "fold")

var foldSums = []string{
	"go.sum",
	filepath.Join("base", "go.sum"),
	filepath.Join("patches-base", "go.sum"),
	filepath.Join("workspace", "go.work.sum"),
	filepath.Join("patches-base", "go.work.sum"),
}

const foldID = "20261222120000-fold"

// A map's patches are diffs against the kind's transform of patches_base, here a main commit older
// than the entry's base. The declared comparison reads patches_base from the projector's tree pack
// alone, which holds that commit but not its history, and the same comparison over a pack of the
// entry's two trees refuses the map.
func TestDeclaredRegistryReadsPatchesBaseFromThePack(t *testing.T) {
	projector := fixtureProjector(t)
	ctx := testrepo.Context(t.Context())
	fixtureGo(t, "")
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
// github.com/google/go-cmp: the fold's go mod tidy reads go-cmp, which the head's go.sum names and
// the fold's root go.mod does not require. The map also patches the fold, against its transform of
// patches_base, where the module required golang.org/x/mod v0.40.0 alone, so making the patch's
// preimages tidies that older fold too. Both trees hold the module in a workspace. The projector
// writes the go.sum and go.work.sum files that name the module versions those folds can read, the
// declared module tree holds every version they name, and the declared comparison makes both folds
// offline from it. The same comparison fails, naming the module, with go-cmp left out of the module
// cache, and again with golang.org/x/mod v0.40.0 left out.
func TestDeclaredRegistryTidiesAFoldFromTheDeclaredModules(t *testing.T) {
	projector := fixtureProjector(t)
	ctx := testrepo.Context(t.Context())
	modules := fixtureModules(t)
	fixtureGo(t, modules)
	sums := map[string]string{}
	for _, name := range foldSums {
		raw, err := os.ReadFile(filepath.Join(foldTestdata, name))
		if err != nil {
			t.Fatal(err)
		}
		sums[name] = string(raw)
	}
	dir := testrepo.Init(t, map[string]string{
		"a/go.mod":    "module example.com/a\n\ngo 1.27\n\nrequire golang.org/x/mod v0.40.0\n",
		"a/go.sum":    sums[foldSums[2]],
		"a/a.go":      "package a\n\nimport \"golang.org/x/mod/semver\"\n\nvar Valid = semver.IsValid(\"v1.0.0\")\n",
		"a/doc.txt":   "the folded module\n",
		"go.work":     "go 1.27\n\nuse ./a\n",
		"go.work.sum": sums[foldSums[4]],
	})
	r, err := gitx.Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	patchesBase := testrepo.Git(t, dir, "rev-parse", "HEAD")
	mainTip := testrepo.Commit(t, dir, map[string]string{
		"a/go.mod":    "module example.com/a\n\ngo 1.27\n\nrequire golang.org/x/tools v0.52.0\n\nrequire (\n\tgolang.org/x/mod v0.42.0 // indirect\n\tgolang.org/x/sync v0.24.0 // indirect\n)\n",
		"a/go.sum":    sums[foldSums[1]],
		"a/a.go":      "package a\n\nimport \"golang.org/x/tools/go/packages\"\n\nvar Mode = packages.NeedName\n",
		"go.work":     "go 1.27\n\nuse ./a\n",
		"go.work.sum": sums[foldSums[3]],
	}, nil, "the folded module requires golang.org/x/tools, in a workspace")
	m := manifest.Manifest{ID: foldID, Kind: manifest.ModuleMerge, Sources: []string{"a"}, Module: "example.com/fold", Writes: []string{"a", "go.mod", "go.sum", "go.work", "go.work.sum"}}
	testrepo.Git(t, dir, "checkout", "-q", "--detach", testrepo.MoveCommit(t, r, patchesBase, m))
	testrepo.Write(t, dir, map[string]string{"a/doc.txt": "the folded module, patched\n"})
	diff := testrepo.Git(t, dir, "diff", "--full-index", "--no-ext-diff", "--", "a/doc.txt") + "\n"
	testrepo.Git(t, dir, "checkout", "-q", "--force", "--detach", mainTip)
	m.Patches, m.PatchesBase = []string{"diffs/doc.diff"}, patchesBase
	head := mapAndMove(t, r, dir, m, map[string]string{"diffs/doc.diff": diff})

	out, err := projectInputs(t, projector, dir, "head", mainTip, head)
	if err != nil {
		t.Fatal(err)
	}
	dirs, err := os.ReadDir(filepath.Join(out, "modules"))
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, entry := range dirs {
		raw, err := os.ReadFile(filepath.Join(out, "modules", entry.Name(), "go.sum"))
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, string(raw))
	}
	if want := slices.Sorted(maps.Values(sums)); !slices.Equal(slices.Sorted(slices.Values(got)), want) {
		t.Fatalf("the projector wrote the go.sum files\n%q\nwant those the fixture's module tree is made from,\n%q", got, want)
	}
	for _, version := range []string{"v0.20.0", "v0.21.0", "v0.22.0"} {
		at := filepath.Join(modules, "golang.org", "x", "text", "@v", version)
		if _, err := os.Stat(at + ".mod"); err != nil {
			t.Errorf("the module tree holds no go.mod of golang.org/x/text %s: %v", version, err)
		}
		if _, err := os.Stat(at + ".zip"); err == nil {
			t.Errorf("the module tree holds a zip of golang.org/x/text %s, which no h1: line pins", version)
		}
	}
	report, err := compareProjected(t, out, "head")
	if err != nil || len(report.Problems) != 0 || !slices.Equal(report.Moves, []string{foldID}) {
		t.Fatalf("declared comparison of the fold = %+v, %v; want %s regenerated", report, err, foldID)
	}

	for _, left := range []struct{ module, dir, prefix string }{
		{"github.com/google/go-cmp", filepath.Join("github.com", "google"), "go-cmp"},
		{"golang.org/x/mod v0.40.0", filepath.Join("golang.org", "x", "mod", "@v"), "v0.40.0."},
	} {
		declaredGo(t, modules)
		dir := filepath.Join(os.Getenv("GOMODCACHE"), "cache", "download", left.dir)
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		removed := 0
		for _, entry := range entries {
			if strings.HasPrefix(entry.Name(), left.prefix) {
				if err := os.RemoveAll(filepath.Join(dir, entry.Name())); err != nil {
					t.Fatal(err)
				}
				removed++
			}
		}
		if removed == 0 {
			t.Fatalf("the module cache holds no %s to leave out", left.module)
		}
		report, err = compareProjected(t, out, "head")
		if err != nil || len(report.Problems) != 1 || !strings.Contains(report.Problems[0].Error(), left.module) {
			t.Fatalf("declared comparison of the fold with %s left out of the module cache = %+v, %v; want one problem naming it", left.module, report, err)
		}
	}
}

// A fold of a module with no requirement: neither the folded module nor the head's root module has
// a go.sum, so the projector writes no go.sum, @registry_inputs//:modules is the empty file, and the
// fold tidies with no module source at all.
func TestDeclaredRegistryTidiesAFoldWithNoRequirementFromNoModules(t *testing.T) {
	projector := fixtureProjector(t)
	ctx := testrepo.Context(t.Context())
	unused := filepath.Join(t.TempDir(), "unused")
	if err := os.WriteFile(unused, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	fixtureGo(t, unused)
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

func writePack(t *testing.T, dir, path string, trees ...string) {
	t.Helper()
	out, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	cmd := testrepo.Command(dir, "git", "pack-objects", "--stdout", "--revs")
	cmd.Stdin = strings.NewReader(strings.Join(trees, "\n") + "\n")
	cmd.Stdout = out
	runErr := cmd.Run()
	if err := errors.Join(runErr, out.Close()); err != nil {
		t.Fatalf("git pack-objects: %v", err)
	}
}

func fixtureModules(t *testing.T) string {
	t.Helper()
	if os.Getenv("TEST_SRCDIR") != "" {
		return runfile(t, "LEGION_REGISTRY_FIXTURE_MODULES")
	}
	root, err := filepath.Abs(filepath.Join("..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	tree, out := t.TempDir(), filepath.Join(t.TempDir(), "modules")
	for _, name := range foldSums {
		raw, err := os.ReadFile(filepath.Join(foldTestdata, name))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Dir(filepath.Join(tree, name)), 0o755); err != nil {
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

func fixtureGo(t *testing.T, modules string) {
	t.Helper()
	if os.Getenv("TEST_SRCDIR") != "" {
		setupMoveTools(t, modules)
		return
	}
	declaredGo(t, modules)
}

func TestDeclaredRegistrySourceOrigin(t *testing.T) {
	projector := fixtureProjector(t)
	fixtureGo(t, "")
	ctx := testrepo.Context(t.Context())
	replacement := "replace example.com/old => example.com/fork v1.0.0\n"
	dir := testrepo.Init(t, map[string]string{
		"a/go.mod":    "module example.com/a\n\ngo 1.27\n\n" + replacement,
		"a/a.go":      "package a\n\nconst Value = 1\n",
		"copy/go.mod": "module example.com/copy\n\ngo 1.27\n\n" + replacement,
	})
	base := testrepo.Git(t, dir, "rev-parse", "HEAD")
	r, err := gitx.Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	m := manifest.Manifest{ID: foldID, Kind: manifest.ModuleMerge, Sources: []string{"a", "copy"}, Module: "example.com/root", Writes: []string{"**"},
		ReplacementSources: []manifest.ReplacementSources{{Old: manifest.ModuleVersion{Path: "example.com/old"}, Owner: "a/go.mod", Replicas: []string{"copy/go.mod"}}}}
	head := mapAndMove(t, r, dir, m, nil)
	out, err := projectInputs(t, projector, dir, "head", base, head)
	if err != nil {
		t.Fatal(err)
	}
	report, err := compareProjected(t, out, "head")
	if err != nil || len(report.Problems) != 0 {
		t.Fatalf("offline source fold = %+v, %v", report, err)
	}
	data := readDeclared(t, filepath.Join(out, "comparison.json"))
	offline := loadTrees(t, filepath.Join(out, "trees.pack"), data.ObjectFormat)
	if present, err := offline.Exists(ctx, base+"^{commit}"); err != nil || !present {
		t.Fatalf("exact origin commit omitted from pack: %v, %v", present, err)
	}
	loaded, err := manifest.Read(ctx, offline, data.Entries[0].HeadTree, foldID)
	if err != nil {
		t.Fatal(err)
	}
	_, onlineEvidence, err := transform.ApplyWithOrigins(ctx, r, base, loaded.Manifest, transform.ImporterEligibility(""), transform.SourceInput{Origin: base})
	if err != nil {
		t.Fatal(err)
	}
	_, offlineEvidence, err := transform.ApplyWithOrigins(gitx.WithoutLazyFetch(ctx), offline, data.Entries[0].BaseTree, loaded.Manifest, transform.ImporterEligibility(""), transform.SourceInput{Origin: base})
	if err != nil || onlineEvidence.Source == nil || offlineEvidence.Source == nil {
		t.Fatalf("origin evidence = %+v, %+v, %v", onlineEvidence, offlineEvidence, err)
	}
	onlineJSON, err := json.Marshal(onlineEvidence.Source)
	if err != nil {
		t.Fatal(err)
	}
	offlineJSON, err := json.Marshal(offlineEvidence.Source)
	if err != nil {
		t.Fatal(err)
	}
	if string(onlineJSON) != string(offlineJSON) {
		t.Fatalf("offline origin identity differs:\n%s\n%s", onlineJSON, offlineJSON)
	}
	writePack(t, dir, filepath.Join(out, "trees.pack"), data.Entries[0].BaseTree, data.Entries[0].HeadTree)
	withoutOrigin := loadTrees(t, filepath.Join(out, "trees.pack"), data.ObjectFormat)
	if tree, err := transform.Apply(gitx.WithoutLazyFetch(ctx), withoutOrigin, data.Entries[0].BaseTree, loaded.Manifest, transform.SourceInput{Origin: base}); err == nil || tree != "" {
		t.Fatalf("missing exact origin commit accepted: %s, %v", tree, err)
	}
}

func TestDeclaredRegistryAdditionalSourceOrigin(t *testing.T) {
	projector := fixtureProjector(t)
	fixtureGo(t, "")
	ctx := testrepo.Context(t.Context())
	replacement := "replace example.com/old => example.com/fork v1.0.0\n"
	dir := testrepo.Init(t, map[string]string{
		"a/go.mod":    "module example.com/a\n\ngo 1.27\n\n" + replacement,
		"a/a.go":      "package a\n\nconst Value = 1\n",
		"copy/go.mod": "module example.com/copy\n\ngo 1.27\n\n" + replacement,
	})
	base := testrepo.Git(t, dir, "rev-parse", "HEAD")
	extra := testrepo.Commit(t, dir, map[string]string{"origin.txt": "additional immutable origin\n"}, nil, "additional origin")
	testrepo.Git(t, dir, "checkout", "-q", "--detach", base)
	r, err := gitx.Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	m := manifest.Manifest{ID: foldID, Kind: manifest.ModuleMerge, Sources: []string{"a", "copy"}, Module: "example.com/root", Writes: []string{"**"},
		ReplacementSources: []manifest.ReplacementSources{{Old: manifest.ModuleVersion{Path: "example.com/old"}, Owner: "a/go.mod", Replicas: []string{"copy/go.mod"}}}}
	head := mapAndMove(t, r, dir, m, nil)
	t.Setenv("LEGION_REGISTRY_SOURCE_ORIGIN", extra)
	out, err := projectInputs(t, projector, dir, "head", base, head)
	if err != nil {
		t.Fatal(err)
	}
	data := readDeclared(t, filepath.Join(out, "comparison.json"))
	offline := loadTrees(t, filepath.Join(out, "trees.pack"), data.ObjectFormat)
	if present, err := offline.Exists(ctx, extra+"^{commit}"); err != nil || !present {
		t.Fatalf("explicit additional origin omitted: %v, %v", present, err)
	}
	loaded, err := manifest.Read(ctx, offline, data.Entries[0].HeadTree, foldID)
	if err != nil {
		t.Fatal(err)
	}
	got, evidence, err := transform.ApplyWithOrigins(gitx.WithoutLazyFetch(ctx), offline, data.Entries[0].BaseTree, loaded.Manifest, transform.ImporterEligibility(""), transform.SourceInput{Origin: extra})
	if err != nil || evidence.Source == nil || evidence.Source.OriginCommit != extra || got == "" {
		t.Fatalf("additional exact-origin offline request = %s, %+v, %v", got, evidence.Source, err)
	}
	t.Setenv("LEGION_REGISTRY_SOURCE_ORIGIN", strings.Repeat("0", 40))
	if _, err := projectInputs(t, projector, dir, "head", base, head); err == nil {
		t.Fatal("projector accepted an unavailable explicit origin")
	}
	t.Setenv("LEGION_REGISTRY_SOURCE_ORIGIN", "")
	out, err = projectInputs(t, projector, dir, "head", base, head)
	if err != nil {
		t.Fatal(err)
	}
	data = readDeclared(t, filepath.Join(out, "comparison.json"))
	offline = loadTrees(t, filepath.Join(out, "trees.pack"), data.ObjectFormat)
	if got, err := transform.Apply(gitx.WithoutLazyFetch(ctx), offline, data.Entries[0].BaseTree, loaded.Manifest, transform.SourceInput{Origin: extra}); err == nil || got != "" {
		t.Fatalf("unpacked explicit origin accepted: %s, %v", got, err)
	}
}
