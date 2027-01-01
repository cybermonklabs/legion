package registry_test

import (
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/tools/moves/internal/gitx"
	"github.com/cybermonklabs/legion/tools/moves/internal/manifest"
	"github.com/cybermonklabs/legion/tools/moves/internal/refuse"
	"github.com/cybermonklabs/legion/tools/moves/internal/testrepo"
)

var foldTestdata = filepath.Join("..", "internal", "registryinputs", "testdata", "fold")

var (
	foldHeadSum            = "go.sum"
	foldBaseSum            = filepath.Join("base", "go.sum")
	foldMapSum             = filepath.Join("map", "go.sum")
	foldPatchesBaseSum     = filepath.Join("patches-base", "go.sum")
	foldBaseWorkSum        = filepath.Join("workspace", "go.work.sum")
	foldPatchesBaseWorkSum = filepath.Join("patches-base", "go.work.sum")
)

func foldSum(t *testing.T, name string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(foldTestdata, name))
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

const foldID = "20261222120000-fold"

func TestDeclaredRegistryReadsPatchesBaseFromThePack(t *testing.T) {
	target := fixtureRegistryTarget(t, registryTestTarget)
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

	testrepo.Git(t, dir, "commit-graph", "write", "--reachable")
	out, err := projectInputs(t, projector, dir, "head", mainTip, head)
	if err != nil {
		t.Fatal(err)
	}
	pack, made := filepath.Join(out, "trees.pack"), time.Unix(1, 0)
	if err := os.Chtimes(pack, made, made); err != nil {
		t.Fatal(err)
	}
	report, err := compareProjectedTargets(t, out, "head", target)
	if err != nil || len(report.Problems) != 0 || !slices.Equal(report.Moves, []string{asksMoveID}) {
		t.Fatalf("declared comparison of the patches map = %+v, %v; want %s regenerated", report, err, asksMoveID)
	}
	if info, err := os.Stat(pack); err != nil || !info.ModTime().Equal(made) {
		t.Fatalf("the comparison changed the file time of its input %s (%v)", pack, err)
	}

	data := readDeclared(t, filepath.Join(out, "comparison.json"))
	if present, err := loadTrees(t, out, data.ObjectFormat).Exists(ctx, parent+"^{commit}"); err != nil || present {
		t.Fatalf("the tree pack holds %s, patches_base's parent (%v); want patches_base without its history", parent, err)
	}
	writePack(t, dir, pack, data.Entries[0].BaseTree, data.Entries[0].HeadTree)
	_, err = compareProjected(t, out, "head")
	var refusal *refuse.Refusal
	if !errors.As(err, &refusal) || refusal.Kind != "bad-move-map" || !strings.Contains(err.Error(), patchesBase) {
		t.Fatalf("declared comparison with patches_base left out of the pack = %v; want a bad-move-map refusal naming %s", err, patchesBase)
	}
}

func TestDeclaredRegistryRefusesAPatchesBaseOffMain(t *testing.T) {
	projector := fixtureProjector(t)
	ctx := testrepo.Context(t.Context())
	fixtureGo(t, "")
	dir := testrepo.Init(t, map[string]string{
		"go.mod":                "module example.com/m\n\ngo 1.27\n",
		"internal/asks/asks.go": "package asks\n\nfunc Followers() int { return 1 }\n",
		"api/api.go":            "package api\n\nimport \"example.com/m/internal/asks\"\n\nvar N = asks.Followers()\n",
	})
	r, err := gitx.Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	mainTip := testrepo.Git(t, dir, "rev-parse", "HEAD")
	m := asksMove()
	text, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	testrepo.Git(t, dir, "checkout", "-q", "--detach")
	kindOnly := testrepo.Commit(t, dir, map[string]string{manifest.RegistryDir + "/" + m.ID + "/manifest.json": string(text) + "\n"}, nil, "the kind-only map")
	testrepo.Git(t, dir, "checkout", "-q", "--detach", testrepo.MoveCommit(t, r, kindOnly, m))
	testrepo.Write(t, dir, map[string]string{"api/api.go": strings.Replace(testrepo.Read(t, dir, "api/api.go"), "var N", "// Patched.\nvar N", 1)})
	diff := testrepo.Git(t, dir, "diff", "--full-index", "--no-ext-diff", "--", "api/api.go") + "\n"

	for _, tc := range []struct {
		name, patchesBase string
		refused           bool
	}{
		{"a commit of main", mainTip, false},
		{"the commit of the branch's kind-only map", kindOnly, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			testrepo.Git(t, dir, "checkout", "-q", "--force", "--detach", kindOnly)
			patched := m
			patched.Patches, patched.PatchesBase = []string{"diffs/api.diff"}, tc.patchesBase
			head := mapAndMove(t, r, dir, patched, map[string]string{"diffs/api.diff": diff})

			report, err := projectFixture(t, projector, dir, "head", mainTip, head)
			if !tc.refused {
				if err != nil || len(report.Problems) != 0 || !slices.Equal(report.Moves, []string{asksMoveID}) {
					t.Fatalf("declared comparison = %+v, %v; want %s regenerated", report, err, asksMoveID)
				}
				return
			}
			var refusal *refuse.Refusal
			if !errors.As(err, &refusal) || refusal.Kind != "bad-move-map" || !strings.Contains(refusal.Reason, "patches_base "+kindOnly+" is not a commit of main") {
				t.Fatalf("declared comparison = %+v, %v; want a bad-move-map refusal saying patches_base %s is not a commit of main", report, err, kindOnly)
			}
		})
	}

	t.Run("merged-range shared patches_base", func(t *testing.T) {
		dir := testrepo.Init(t, map[string]string{
			"first.txt":  "first before\n",
			"second.txt": "second before\n",
		})
		r, err := gitx.Open(ctx, dir)
		if err != nil {
			t.Fatal(err)
		}
		parent := testrepo.Git(t, dir, "rev-parse", "HEAD")
		side, err := r.CommitTree(ctx, nil, parent+"^{tree}", []string{parent}, "a side commit with the same tree\n")
		if err != nil {
			t.Fatal(err)
		}
		maps := []manifest.Manifest{
			{ID: "20261201130000-first", Kind: manifest.FileRename, Sources: []string{"first.txt"}, Destinations: []string{"moved/first.txt"}, Writes: []string{"first.txt", "moved/first.txt"}},
			{ID: "20261201140000-second", Kind: manifest.FileRename, Sources: []string{"second.txt"}, Destinations: []string{"moved/second.txt"}, Writes: []string{"second.txt", "moved/second.txt"}},
		}
		var diffs []string
		for i, m := range maps {
			testrepo.Git(t, dir, "checkout", "-q", "--force", "--detach", testrepo.MoveCommit(t, r, parent, m))
			testrepo.Write(t, dir, map[string]string{m.Destinations[0]: strings.TrimSuffix(m.Sources[0], ".txt") + " patched\n"})
			diffs = append(diffs, testrepo.Git(t, dir, "diff", "--full-index", "--no-ext-diff", "--", m.Destinations[0])+"\n")
			maps[i].Patches = []string{"diffs/change.diff"}
		}
		entry := func(t *testing.T, parents []string, m manifest.Manifest, diff string) string {
			t.Helper()
			testrepo.Git(t, dir, "checkout", "-q", "--force", "--detach", parents[0])
			raw, err := json.MarshalIndent(m, "", "  ")
			if err != nil {
				t.Fatal(err)
			}
			registry := manifest.RegistryDir + "/" + m.ID
			testrepo.Write(t, dir, map[string]string{
				registry + "/manifest.json":   string(raw) + "\n",
				registry + "/" + m.Patches[0]: diff,
			})
			testrepo.Git(t, dir, "add", "-A")
			tree := testrepo.Git(t, dir, "write-tree")
			m.Registry = testrepo.Git(t, dir, "rev-parse", tree+":"+registry)
			tree = testrepo.MoveTree(t, r, tree, m)
			commit, err := r.CommitTree(ctx, nil, tree, parents, "move "+m.ID+"\n")
			if err != nil {
				t.Fatal(err)
			}
			testrepo.Git(t, dir, "checkout", "-q", "--force", "--detach", commit)
			return commit
		}
		wantRefusal := func(t *testing.T, route string, err error, patchesBase string) {
			t.Helper()
			var refusal *refuse.Refusal
			file := manifest.RegistryDir + "/" + maps[0].ID + "/manifest.json"
			if !errors.As(err, &refusal) || refusal.Kind != "bad-move-map" || refusal.Subject != refuse.Path(file) ||
				!strings.Contains(refusal.Reason, "patches_base "+patchesBase+" is not a commit of main") {
				t.Errorf("%s = %v; want a bad-move-map refusal naming %s and patches_base %s", route, err, file, patchesBase)
			}
		}
		for _, tc := range []struct {
			name, firstBase string
			refused         bool
		}{
			{"the later entry cannot authorize the earlier entry's base", side, true},
			{"each entry has its own eligible base", parent, false},
		} {
			t.Run(tc.name, func(t *testing.T) {
				first, second := maps[0], maps[1]
				first.PatchesBase, second.PatchesBase = tc.firstBase, side
				earlier := entry(t, []string{parent, side}, first, diffs[0])
				head := entry(t, []string{earlier}, second, diffs[1])
				out, err := projectInputs(t, projector, dir, "merged-range", parent, head)
				if err != nil {
					t.Fatal(err)
				}
				packed, entries := projectedComparison(t, out, "merged-range")
				if len(entries) != 2 || entries[0].Base != parent || entries[0].Head != earlier ||
					entries[1].Base != earlier || entries[1].Head != head {
					t.Fatalf("declared entries = %+v; want exactly the two move commits against their first parents", entries)
				}
				for _, object := range []string{side + "^{commit}", side + "^{tree}"} {
					if present, err := packed.Exists(ctx, object); err != nil || !present {
						t.Fatalf("the shared pack holds %s = %t, %v; want the later entry's patches_base and its tree available", object, present, err)
					}
				}
				native, nativeErr := registryReport(ctx, dir, "merged-range", true, parent, head)
				if tc.refused {
					wantRefusal(t, "native comparison", nativeErr, side)
					for _, target := range append([]string{""}, registryTargets...) {
						report, err := compareDeclared(ctx, packed, entries, target)
						wantRefusal(t, "declared comparison under "+target, err, side)
						if len(report.Moves) != 0 || len(report.Problems) != 0 {
							t.Errorf("declared comparison under %s = %+v; want refusal before selection or regeneration", target, report)
						}
					}
					return
				}
				want := []string{first.ID, second.ID}
				if nativeErr != nil || len(native.Problems) != 0 || !slices.Equal(native.Moves, want) {
					t.Fatalf("native comparison = %+v, %v; want both maps %v regenerated", native, nativeErr, want)
				}
				for _, target := range append([]string{""}, registryTargets...) {
					report, err := compareDeclared(ctx, packed, entries, target)
					selected := want
					if target != "" && target != registryTestTarget {
						selected = nil
					}
					if err != nil || len(report.Problems) != 0 || !slices.Equal(report.Moves, selected) {
						t.Errorf("declared comparison under %s = %+v, %v; want maps %v regenerated", target, report, err, selected)
					}
				}
				raw, err := os.ReadFile(filepath.Join(out, "comparison.json"))
				if err != nil {
					t.Fatal(err)
				}
				var data struct {
					Entries []map[string]json.RawMessage
				}
				if err := json.Unmarshal(raw, &data); err != nil {
					t.Fatal(err)
				}
				delete(data.Entries[0], "patches_bases")
				raw, err = json.Marshal(data.Entries)
				if err != nil {
					t.Fatal(err)
				}
				var missing []comparison
				if err := json.Unmarshal(raw, &missing); err != nil {
					t.Fatal(err)
				}
				for _, target := range append([]string{""}, registryTargets...) {
					report, err := compareDeclared(ctx, packed, missing, target)
					wantRefusal(t, "declared comparison without eligibility metadata under "+target, err, parent)
					if len(report.Moves) != 0 || len(report.Problems) != 0 {
						t.Errorf("declared comparison without eligibility metadata under %s = %+v; want refusal before selection or regeneration", target, report)
					}
				}
			})
		}
	})
}

func TestDeclaredRegistryTidiesAFoldFromTheDeclaredModules(t *testing.T) {
	target := fixtureRegistryTarget(t, registryFoldTarget)
	projector := fixtureProjector(t)
	ctx := testrepo.Context(t.Context())
	modules := fixtureModules(t)
	fixtureGo(t, modules)
	dir := testrepo.Init(t, map[string]string{
		"a/go.mod":    "module example.com/a\n\ngo 1.27\n\nrequire golang.org/x/mod v0.40.0\n",
		"a/go.sum":    foldSum(t, foldPatchesBaseSum),
		"a/a.go":      "package a\n\nimport \"golang.org/x/mod/semver\"\n\nvar Valid = semver.IsValid(\"v1.0.0\")\n",
		"a/doc.txt":   "the folded module\n",
		"go.work":     "go 1.27\n\nuse ./a\n",
		"go.work.sum": foldSum(t, foldPatchesBaseWorkSum),
	})
	r, err := gitx.Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	patchesBase := testrepo.Git(t, dir, "rev-parse", "HEAD")
	mainTip := testrepo.Commit(t, dir, map[string]string{
		"a/go.mod":    "module example.com/a\n\ngo 1.27\n\nrequire golang.org/x/tools v0.52.0\n\nrequire (\n\tgolang.org/x/mod v0.42.0 // indirect\n\tgolang.org/x/sync v0.24.0 // indirect\n)\n",
		"a/go.sum":    foldSum(t, foldBaseSum),
		"a/a.go":      "package a\n\nimport \"golang.org/x/tools/go/packages\"\n\nvar Mode = packages.NeedName\n",
		"go.work":     "go 1.27\n\nuse ./a\n",
		"go.work.sum": foldSum(t, foldBaseWorkSum),
	}, nil, "the folded module requires golang.org/x/tools, in a workspace")
	m := manifest.Manifest{ID: foldID, Kind: manifest.ModuleMerge, Sources: []string{"a"}, Module: "example.com/fold", Writes: []string{"a", "go.mod", "go.sum", "go.work", "go.work.sum"}}
	testrepo.Git(t, dir, "checkout", "-q", "--detach", testrepo.MoveCommit(t, r, patchesBase, m))
	testrepo.Write(t, dir, map[string]string{"a/doc.txt": "the folded module, patched\n"})
	diff := testrepo.Git(t, dir, "diff", "--full-index", "--no-ext-diff", "--", "a/doc.txt") + "\n"
	testrepo.Git(t, dir, "checkout", "-q", "--force", "--detach", mainTip)
	m.Patches, m.PatchesBase = []string{"diffs/doc.diff"}, patchesBase
	head := mapAndMove(t, r, dir, m, map[string]string{"diffs/doc.diff": diff, "merge.sum": foldSum(t, foldMapSum)})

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
	var want []string
	for _, name := range []string{foldHeadSum, foldBaseSum, foldMapSum, foldPatchesBaseSum, foldBaseWorkSum, foldPatchesBaseWorkSum} {
		want = append(want, foldSum(t, name))
	}
	if slices.Sort(want); !slices.Equal(slices.Sorted(slices.Values(got)), want) {
		t.Fatalf("the projector wrote the go.sum files\n%q\nwant those the fixture's module tree is made from,\n%q", got, want)
	}
	for _, version := range []string{"v0.20.0", "v0.21.0", "v0.22.0", "v0.23.0"} {
		at := filepath.Join(modules, "golang.org", "x", "text", "@v", version)
		if _, err := os.Stat(at + ".mod"); err != nil {
			t.Errorf("the module tree holds no go.mod of golang.org/x/text %s: %v", version, err)
		}
		if _, err := os.Stat(at + ".zip"); err == nil {
			t.Errorf("the module tree holds a zip of golang.org/x/text %s, which no h1: line pins", version)
		}
	}
	report, err := compareProjectedTargets(t, out, "head", target)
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
	testrepo.Git(t, dir, "index-pack", "--no-rev-index", "-o", strings.TrimSuffix(path, ".pack")+".idx", path)
}

func fixtureModules(t *testing.T) string {
	t.Helper()
	if os.Getenv("TEST_SRCDIR") != "" {
		return runfile(t, "LEGION_REGISTRY_FIXTURE_MODULES")
	}
	var sums string
	for _, name := range []string{foldHeadSum, foldBaseSum, foldMapSum, foldPatchesBaseSum, foldBaseWorkSum, foldPatchesBaseWorkSum} {
		sums += foldSum(t, name)
	}
	zips, mods := []string{"mod", "download", "--"}, []string{"list", "-mod=mod", "-m", "--"}
	for line := range strings.Lines(sums) {
		f := strings.Fields(line)
		if len(f) != 3 || !strings.HasPrefix(f[2], "h1:") {
			t.Fatalf("%q is no line of a go.sum", line)
		}
		if version, isMod := strings.CutSuffix(f[1], "/go.mod"); isMod {
			mods = append(mods, f[0]+"@"+version)
		} else {
			zips = append(zips, f[0]+"@"+version)
		}
	}
	dir := t.TempDir()
	for name, text := range map[string]string{"go.mod": "module sums\n", "go.sum": sums} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	run := func(env []string, args ...string) string {
		cmd := exec.CommandContext(t.Context(), "go", args...)
		cmd.Dir, cmd.Env = dir, append(append(os.Environ(), "GOWORK=off", "GOTOOLCHAIN=local"), env...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("go %s: %v\n%s", strings.Join(args, " "), err, out)
		}
		return strings.TrimSpace(string(out))
	}
	users := url.URL{Scheme: "file", Path: filepath.Join(run(nil, "env", "GOMODCACHE"), "cache", "download")}
	pinned := t.TempDir()
	for _, env := range [][]string{nil, {"GOMODCACHE=" + pinned, "GOPROXY=" + users.String(), "GONOPROXY=none", "GOFLAGS=-modcacherw"}} {
		run(env, zips...)
		run(env, mods...)
	}
	return filepath.Join(pinned, "cache", "download")
}

func fixtureGo(t *testing.T, modules string) {
	t.Helper()
	if os.Getenv("TEST_SRCDIR") != "" {
		setupMoveTools(t, modules)
		return
	}
	declaredGo(t, modules)
}
