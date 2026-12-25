package registry_test

import (
	"encoding/json"
	"errors"
	"fmt"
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

func TestDeclaredRegistryProjectsTheGoRunProgramsOfAMap(t *testing.T) {
	projector := fixtureProjector(t)
	dir := testrepo.Init(t, map[string]string{"docs/guide.md": "# The guide.\n"})
	base := testrepo.Git(t, dir, "rev-parse", "HEAD")
	const (
		split  = "//go:build ignore\n\npackage main\n\nfunc main() { helper() }\n"
		common = "package main\n\n//go:build ignore is a line of the body here\nfunc helper() {}\n"
	)
	registered := []struct {
		m     manifest.Manifest
		files map[string]string
		built bool
	}{
		{manifest.Manifest{ID: "20261223120000-prebuilt", Kind: manifest.FileSplit,
			Splitter: []string{"go", "run", "split.go", "common.go", "-local", "docs/guide.md"}, Joiner: []string{"python3", "join.py"}},
			map[string]string{"split.go": split, "common.go": common, "join.py": "print()\n"}, true},
		{manifest.Manifest{ID: "20261223130000-missing", Kind: manifest.FileSplit, Splitter: []string{"go", "run", "gone.go", "docs/guide.md"}}, nil, false},
		{manifest.Manifest{ID: "20261223140000-flagged", Kind: manifest.FileSplit, Splitter: []string{"go", "run", "-tags", "x", "split.go"}},
			map[string]string{"split.go": split}, false},
		{manifest.Manifest{ID: "20261223150000-named", Kind: manifest.FileSplit, Splitter: []string{"go", "run", "split.go", "split_linux.go", "docs/guide.md"}},
			map[string]string{"split.go": split, "split_linux.go": common}, false},
		{manifest.Manifest{ID: "20261223160000-test-file", Kind: manifest.FileSplit, Splitter: []string{"go", "run", "split.go", "helper.v2_test.go", "docs/guide.md"}},
			map[string]string{"split.go": split, "helper.v2_test.go": common}, false},
		{manifest.Manifest{ID: "20261223170000-flag-file", Kind: manifest.FileSplit, Splitter: []string{"go", "run", "-x.go", "split.go", "docs/guide.md"}},
			map[string]string{"-x.go": common, "split.go": split}, false},
		{manifest.Manifest{ID: "20261223180000-platform-file", Kind: manifest.FileSplit, Splitter: []string{"go", "run", "split.go", "common.v2_linux_arm64.go", "docs/guide.md"}},
			map[string]string{"split.go": split, "common.v2_linux_arm64.go": common}, false},
		{manifest.Manifest{ID: "20261223190000-go-version", Kind: manifest.FileSplit, Splitter: []string{"go", "run", "split.go", "docs/guide.md"}},
			map[string]string{"split.go": "//go:build ignore && go1.21\n\npackage main\n\nfunc main() {}\n"}, false},
		{manifest.Manifest{ID: "20261223200000-tab-separated", Kind: manifest.FileSplit, Splitter: []string{"go", "run", "split.go", "docs/guide.md"}},
			map[string]string{"split.go": "//go:build\tignore\n\npackage main\n\nfunc main() {}\n"}, true},
		{manifest.Manifest{ID: "20261223210000-cgo", Kind: manifest.FileSplit, Splitter: []string{"go", "run", "split.go", "common.go", "docs/guide.md"}},
			map[string]string{"split.go": split, "common.go": "package main\n\nimport \"C\"\n\nfunc helper() {}\n"}, false},
		{manifest.Manifest{ID: "20261223220000-embed", Kind: manifest.FileSplit, Splitter: []string{"go", "run", "split.go", "common.go", "docs/guide.md"}},
			map[string]string{"split.go": split, "common.go": "package main\n\nimport _ \"embed\"\n\n//go:embed table\nvar table string\n\nfunc helper() {}\n"}, false},
	}
	head := base
	for _, added := range registered {
		registry := manifest.RegistryDir + "/" + added.m.ID
		text, err := json.MarshalIndent(added.m, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		committed := map[string]string{registry + "/manifest.json": string(text) + "\n"}
		for name, content := range added.files {
			committed[registry+"/"+name] = content
		}
		head = testrepo.Commit(t, dir, committed, nil, "map "+added.m.ID)
	}
	testrepo.Git(t, dir, "checkout", "-q", "--detach", head)

	out, err := projectInputs(t, projector, dir, "head", base, head)
	if err != nil {
		t.Fatal(err)
	}
	keys := map[string]string{}
	for _, added := range registered {
		key := testrepo.Git(t, dir, "rev-parse", head+":"+manifest.RegistryDir+"/"+added.m.ID) + "-splitter"
		keys[added.m.ID] = key
		if _, err := os.Stat(filepath.Join(out, "programs", key)); (err == nil) != added.built {
			t.Errorf("%s: the projector wrote a program for %q: %t, want %t", added.m.ID, strings.Join(added.m.Splitter, " "), err == nil, added.built)
		}
	}
	for key, files := range map[string]map[string]string{
		keys["20261223120000-prebuilt"]:      {"split.go": "\n\npackage main\n\nfunc main() { helper() }\n", "common.go": common},
		keys["20261223200000-tab-separated"]: {"split.go": "\n\npackage main\n\nfunc main() {}\n"},
	} {
		for name, want := range files {
			if got, err := os.ReadFile(filepath.Join(out, "programs", key, name)); err != nil || string(got) != want {
				t.Errorf("program %s/%s = %q (%v), want %q: the file with each build constraint above its package clause blanked", key, name, got, err, want)
			}
		}
	}
	var order map[string][]string
	raw, err := os.ReadFile(filepath.Join(out, "programs.json"))
	if err == nil {
		err = json.Unmarshal(raw, &order)
	}
	want := map[string][]string{keys["20261223120000-prebuilt"]: {"split.go", "common.go"}, keys["20261223200000-tab-separated"]: {"split.go"}}
	if err != nil || !maps.EqualFunc(order, want, slices.Equal) {
		t.Errorf("the projector recorded the files of its programs as %v (%v), want %v: each program's files in the order its command names them", order, err, want)
	}
}

func TestDeclaredRegistryRunsAGoCommandAsItsPrebuiltProgram(t *testing.T) {
	programs := t.TempDir()
	order := map[string][]string{}
	build := func(key string, files ...string) string {
		t.Helper()
		program := filepath.Join(programs, "program-"+key)
		if err := os.WriteFile(program, nil, 0o755); err != nil {
			t.Fatal(err)
		}
		order[key] = files
		return program
	}
	splitter := build("both-splitter", "split.go", "common.go")
	joiner := build("both-joiner", "join.go")
	build("fewer-splitter", "split.go")
	raw, err := json.Marshal(order)
	if err != nil {
		t.Fatal(err)
	}
	testrepo.Write(t, programs, map[string]string{"programs.json": string(raw)})
	loaded := func(registry string, splitter, joiner []string) manifest.Loaded {
		return manifest.Loaded{Manifest: manifest.Manifest{ID: "20261224120000-" + registry, Kind: manifest.FileSplit, Registry: registry, Splitter: splitter, Joiner: joiner}}
	}

	m := loaded("both", []string{"go", "run", "split.go", "common.go", "-local", "x.go", "docs/guide.md"}, []string{"go", "run", "join.go", "^@entry (.+)$", "docs/guide.md"})
	got, err := withPrograms(programs, m)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{splitter, "-local", "x.go", "docs/guide.md"}; !slices.Equal(got.Splitter, want) {
		t.Fatalf("splitter = %q, want the program with the command's arguments %q", got.Splitter, want)
	}
	if want := []string{joiner, "^@entry (.+)$", "docs/guide.md"}; !slices.Equal(got.Joiner, want) {
		t.Fatalf("joiner = %q, want %q", got.Joiner, want)
	}
	shown := got.restore(fmt.Errorf("map runs %s", strings.Join(got.Splitter, " "))).Error()
	if want := "map runs go run split.go common.go -local x.go docs/guide.md"; shown != want {
		t.Fatalf("a refusal naming the program reads %q, want the map's own command: %q", shown, want)
	}

	other := loaded("both", []string{"python3", "split.py"}, nil)
	if got, err := withPrograms(programs, other); err != nil || !slices.Equal(got.Splitter, other.Splitter) || got.Joiner != nil {
		t.Fatalf("a command of another program = %q, %q (%v), want it as written", got.Splitter, got.Joiner, err)
	}

	for name, tc := range map[string]struct {
		m    manifest.Loaded
		want string
	}{
		"no program":         {loaded("none", []string{"go", "run", "split.go"}, nil), "no program built for the splitter of map 20261224120000-none (go run split.go)"},
		"a build flag":       {loaded("both", []string{"go", "run", "-tags", "x", "split.go"}, nil), "no program built for the splitter of map 20261224120000-both"},
		"a package":          {loaded("both", []string{"go", "run", "./cmd", "docs/guide.md"}, nil), "no program built for the splitter of map 20261224120000-both"},
		"another go command": {loaded("both", []string{"go", "build", "split.go"}, nil), "no program built for the splitter of map 20261224120000-both"},
		"a joiner":           {loaded("none", []string{"python3", "split.py"}, []string{"go", "run", "join.go"}), "no program built for the joiner of map 20261224120000-none"},
		"one file fewer":     {loaded("fewer", []string{"go", "run", "split.go", "common.go"}, nil), "the program built for the splitter of map 20261224120000-fewer (go run split.go common.go) comes from [split.go], not from the files its command names, [split.go common.go]"},
		"another order":      {loaded("both", []string{"go", "run", "common.go", "split.go"}, nil), "the program built for the splitter of map 20261224120000-both (go run common.go split.go) comes from [split.go common.go], not from the files its command names, [common.go split.go]"},
	} {
		if _, err := withPrograms(programs, tc.m); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: withPrograms = %v, want an error holding %q", name, err, tc.want)
		}
	}
}

// go run initializes a program's files in the order its command names them, so the program the
// registry test runs keeps that order: the fixture stands for go run z.go a.go, built as a map's
// program is, and a build that sorted its files would print az.
func TestRegistryProgramInitializesItsFilesInTheCommandsOrder(t *testing.T) {
	if os.Getenv("TEST_SRCDIR") == "" {
		t.Skip("the program under test is //tools/moves/internal/registryinputs:fixture_program, which Bazel builds")
	}
	out, err := exec.CommandContext(t.Context(), runfile(t, "LEGION_REGISTRY_FIXTURE_PROGRAM")).Output()
	if err != nil || string(out) != "za" {
		t.Fatalf("the program built from z.go and a.go printed %q (%v), want %q, as go run z.go a.go prints", out, err, "za")
	}
}
