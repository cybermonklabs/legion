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

// The declared comparison runs a map's Go splitter and joiner offline, with the standard library
// alone and CGO_ENABLED=0, so before it runs a map it reads the imports of every Go file in the
// map's registry directory. A map fails with one problem, and none of its commands runs, where it
// imports anything outside the standard library (each import named with its file and line), holds
// a Go file that does not parse, holds an entry that is not a regular file (go would compile what a
// symbolic link names), or runs go with -overlay (go would compile the overlay's files). Go alone
// would not fail each of these by name: with CGO_ENABLED=0 it leaves a cgo file out; it builds a
// vendored or a locally replaced dependency; it names a file of a go run -C command by its path in
// that directory; and it reports a module only as a lookup that GOPROXY=off disables.
func TestDeclaredRegistryRefusesAMapWhoseGoFilesImportOutsideTheStandardLibrary(t *testing.T) {
	projector := fixtureProjector(t)
	fixtureGo(t, "")
	sum, err := os.ReadFile(filepath.Join(foldTestdata, "patches-base", "go.sum"))
	if err != nil {
		t.Fatal(err)
	}
	const split = `package main

import (
	"io"
	"os"
)

var mode = "plain"

func main() {
	skeleton, err := io.ReadAll(os.Stdin)
	if err != nil {
		os.Exit(1)
	}
	os.Stdout.WriteString("docs/guide/mode\x00mode: " + mode + "\n\x00docs/guide.md\x00" + string(skeleton) + "\x00")
}
`
	const (
		cgo    = "package main\n\nimport \"C\"\n\nfunc init() { mode = \"cgo-helper\" }\n"
		dep    = "package main\n\nimport \"example.com/dep\"\n\nfunc init() { mode = dep.Mode }\n"
		semver = "package main\n\nimport (\n\t\"os\"\n\n\t\"golang.org/x/mod/semver\"\n)\n\nfunc main() { os.Exit(semver.Compare(\"v1\", \"v2\")) }\n"
		module = "module example.com/split\n\ngo 1.27\n"
		alone  = "with the standard library alone"
	)
	run := func(args ...string) []string { return append([]string{"go", "run"}, args...) }
	for _, tc := range []struct {
		name             string
		splitter, joiner []string
		files            map[string]string
		setup            func(t *testing.T, registry string)
		want             []string
	}{
		{name: `cgo's "C" in a file that CGO_ENABLED=0 leaves out`, splitter: run("split.go", "helper.go"),
			files: map[string]string{"split.go": split, "helper.go": cgo},
			want:  []string{`imports "C" (cgo, helper.go:3:8), outside`, alone}},
		{name: "a vendored dependency", splitter: run("split.go", "mode.go"),
			files: map[string]string{"split.go": split, "mode.go": dep, "go.mod": module + "\nrequire example.com/dep v1.0.0\n",
				"vendor/modules.txt": "# example.com/dep v1.0.0\n## explicit\nexample.com/dep\n", "vendor/example.com/dep/dep.go": "package dep\n\nconst Mode = \"vendored\"\n"},
			want: []string{"imports example.com/dep (mode.go:3:8), outside", alone}},
		{name: "a dependency replaced by a directory of the map", splitter: run("split.go", "mode.go"),
			files: map[string]string{"split.go": split, "mode.go": dep, "go.mod": module + "\nrequire example.com/dep v0.0.0\n\nreplace example.com/dep => ./dep\n",
				"dep/go.mod": "module example.com/dep\n\ngo 1.27\n", "dep/dep.go": "package dep\n\nconst Mode = \"replaced\"\n"},
			want: []string{"imports example.com/dep (mode.go:3:8), outside", alone}},
		{name: "a module, in a file of a go run -C command", splitter: run("-C", "sub", "split.go"),
			files: map[string]string{"sub/split.go": semver},
			want:  []string{"imports golang.org/x/mod/semver (sub/split.go:6:2), outside", alone}},
		{name: "a module that the map's go.mod requires", splitter: run("split.go"),
			files: map[string]string{"split.go": semver, "go.mod": module + "\nrequire golang.org/x/mod v0.40.0\n", "go.sum": string(sum)},
			want:  []string{"imports golang.org/x/mod/semver (split.go:6:2), outside", alone}},
		{name: "two imports and a file whose body does not parse", splitter: run("split.go"),
			files: map[string]string{"split.go": semver, "helper.go": cgo, "broken.go": "package main\n\nfunc broken( {\n"},
			want:  []string{`imports "C" (cgo, helper.go:3:8), golang.org/x/mod/semver (split.go:6:2), outside`, alone, "do not parse", "broken.go:3:"}},
		{name: "a Go symbolic link whose own text parses", splitter: run("split.go", "helper.go"),
			files: map[string]string{"split.go": split, "package main": cgo},
			setup: func(t *testing.T, registry string) {
				if err := os.MkdirAll(registry, 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink("package main", filepath.Join(registry, "helper.go")); err != nil {
					t.Fatal(err)
				}
			},
			want: []string{"not regular files (helper.go (a symbolic link))"}},
		{name: "a submodule", splitter: run("split.go"),
			files: map[string]string{"split.go": split},
			setup: func(t *testing.T, registry string) {
				sub := filepath.Join(registry, "sub")
				if err := os.MkdirAll(sub, 0o755); err != nil {
					t.Fatal(err)
				}
				testrepo.Git(t, sub, "init", "-q")
				testrepo.Git(t, sub, "commit", "-q", "--allow-empty", "-m", "a submodule")
			},
			want: []string{"not regular files (sub (a submodule))"}},
		{name: "go commands with -overlay", splitter: run("-overlay=overlay.json", "split.go"), joiner: run("-C", "sub", "--overlay", "overlay.json", "join.go"),
			files: map[string]string{"split.go": split, "overlay.json": "{\"Replace\": {\"split.go\": \"helper.txt\"}}\n"},
			want:  []string{"runs go with -overlay (go run -overlay=overlay.json split.go; go run -C sub --overlay overlay.json join.go)"}},
		{name: "go -- run with -overlay", splitter: []string{"go", "--", "run", "-overlay=o.json", "split.go"},
			files: map[string]string{"split.go": split, "o.json": "{\"Replace\": {\"split.go\": \"helper.txt\"}}\n"},
			want:  []string{"runs go with -overlay (go -- run -overlay=o.json split.go)"}},
		{name: "go test with -overlay", splitter: []string{"go", "test", "-short", "-overlay=o.json", "."},
			files: map[string]string{"split.go": split, "o.json": "{\"Replace\": {\"split.go\": \"helper.txt\"}}\n"},
			want:  []string{"runs go with -overlay (go test -short -overlay=o.json .)"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := testrepo.Init(t, map[string]string{"docs/guide.md": "# The guide.\nentry alpha\n"})
			base := testrepo.Git(t, dir, "rev-parse", "HEAD")
			m := manifest.Manifest{ID: "20261225120000-import-split", Kind: manifest.FileSplit,
				Sources: []string{"docs/guide.md"}, Destinations: []string{"docs/guide"}, Splitter: tc.splitter, Joiner: tc.joiner,
				Reads: []string{"docs/guide.md"}, Writes: []string{"docs/guide.md", "docs/guide"}}
			if tc.setup != nil {
				tc.setup(t, filepath.Join(dir, manifest.RegistryDir, m.ID))
			}
			head := commitMap(t, dir, m, tc.files)

			report, err := projectFixture(t, projector, dir, "head", base, head)
			if err != nil || len(report.Problems) != 1 {
				t.Fatalf("declared comparison of the map = %+v, %v; want one problem", report, err)
			}
			problem := report.Problems[0].Error()
			for _, want := range append(tc.want, "map "+m.ID) {
				if !strings.Contains(problem, want) {
					t.Errorf("the problem\n%s\nholds no %q: it names what the test cannot read", problem, want)
				}
			}
			for _, ran := range []string{"applied to", "module lookup disabled", "no required module", "cannot find module"} {
				if strings.Contains(problem, ran) {
					t.Errorf("the problem\n%s\nholds %q: the comparison ran the map's commands", problem, ran)
				}
			}
		})
	}
}

// A GOCACHE that does not hold a -trimpath build of the public standard library would leave each
// map's go run to compile it inside the test's deadline, so the check that runs before any map
// refuses an empty one, naming the first stale package and why.
func TestDeclaredGoRefusesAGoCacheThatDoesNotServeTheStandardLibrary(t *testing.T) {
	fixtureGo(t, "")
	t.Setenv("GOCACHE", t.TempDir())
	t.Setenv("CGO_ENABLED", "0")
	_, err := servesStandardLibrary(t.Context(), t.TempDir())
	if err == nil || !strings.Contains(err.Error(), ", first ") || !strings.Contains(err.Error(), "the declared prebuilt standard library") {
		t.Fatalf("the check over an empty GOCACHE = %v; want the first stale package and the declared standard library as the cause", err)
	}
}

// The prebuilt standard library and the module tree are directories, so a declared file in the
// place of either fails the test, except the empty file that @registry_inputs//:modules names
// where the run has no module to read.
func TestDeclaredGoRefusesAFileInThePlaceOfATree(t *testing.T) {
	dir := t.TempDir()
	file, empty := filepath.Join(dir, "file"), filepath.Join(dir, "empty")
	if err := errors.Join(os.WriteFile(file, []byte("x\n"), 0o644), os.WriteFile(empty, nil, 0o644)); err != nil {
		t.Fatal(err)
	}
	if err := linkTree(file, filepath.Join(dir, "cache")); err == nil || !strings.Contains(err.Error(), "not a directory") {
		t.Errorf("linkTree of a file = %v; want an error saying that it is not a directory", err)
	}
	if err := seedModules(filepath.Join(dir, "modcache"), file); err == nil || !strings.Contains(err.Error(), "not a directory") {
		t.Errorf("seedModules from a file that is not empty = %v; want an error saying that it is not a directory", err)
	}
	if err := seedModules(filepath.Join(dir, "modcache"), empty); err != nil {
		t.Errorf("seedModules from the empty file = %v; want no modules and no error", err)
	}
}

func commitMap(t *testing.T, dir string, m manifest.Manifest, files map[string]string) string {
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
	return testrepo.Commit(t, dir, committed, nil, "the map alone")
}

func mapAndMove(t *testing.T, r *gitx.Repo, dir string, m manifest.Manifest, files map[string]string) string {
	t.Helper()
	registry := manifest.RegistryDir + "/" + m.ID
	mapAlone := commitMap(t, dir, m, files)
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
	standardLibrary.once.Do(func() {
		standardLibrary.public, standardLibrary.err = publicStandardLibrary(t.Context(), t.TempDir())
	})
	if standardLibrary.err != nil {
		t.Fatal(standardLibrary.err)
	}
}
