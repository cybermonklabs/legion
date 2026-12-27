package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const fixtureDate = "2026-12-27T00:00:00Z"

var fixtureLists = []string{"service/lists/crossing.txt", "service/lists/kits.txt"}

var selectionVariables = []string{"LEGION_BASE_SHA", "CI_COMPARISON_KIND", "REGISTRY_MODE", "REGISTRY_HEAD_SHA", "LEGION_REGISTRY_GIT"}

type crossingContract struct {
	Version            int               `json:"version"`
	State              string            `json:"state"`
	Mode               string            `json:"mode"`
	Lists              map[string]string `json:"lists"`
	Named              []string          `json:"named"`
	Added              []string          `json:"added"`
	HeadGoSymlinks     []string          `json:"head_go_symlinks"`
	AddedMapNonregular []string          `json:"added_map_nonregular"`
	HasMaps            bool              `json:"has_maps"`
	Base               string            `json:"base"`
	Head               string            `json:"head"`
	ObjectFormat       string            `json:"object_format"`
}

type projected struct {
	crossingContract
	raw     []byte
	pack    []byte
	out     string
	watched []string
}

func fixtureGitEnv() []string {
	return append(slices.DeleteFunc(os.Environ(), func(value string) bool { return strings.HasPrefix(value, "GIT_") }),
		"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+os.DevNull,
		"GIT_AUTHOR_NAME=crossing fixture", "GIT_AUTHOR_EMAIL=crossing@example.invalid",
		"GIT_COMMITTER_NAME=crossing fixture", "GIT_COMMITTER_EMAIL=crossing@example.invalid",
		"GIT_AUTHOR_DATE="+fixtureDate, "GIT_COMMITTER_DATE="+fixtureDate)
}

func tryGit(dir string, stdin []byte, args ...string) (string, error) {
	cmd := exec.Command("git", args...)
	cmd.Dir, cmd.Env = dir, fixtureGitEnv()
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return string(out), fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return string(out), nil
}

func runGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := tryGit(dir, nil, args...)
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(out)
}

type crossingFixture struct {
	t        *testing.T
	checkout string
	base     string
}

func newCrossingFixture(t *testing.T) *crossingFixture {
	t.Helper()
	f := &crossingFixture{t: t, checkout: t.TempDir()}
	f.git("init", "-q", "-b", "main")
	f.base = f.commit(map[string]string{"service/go.mod": "module example.com/service\n"})
	return f
}

func (f *crossingFixture) git(args ...string) string {
	f.t.Helper()
	return runGit(f.t, f.checkout, args...)
}

func (f *crossingFixture) path(name string) string {
	return filepath.Join(f.checkout, filepath.FromSlash(name))
}

func (f *crossingFixture) write(files map[string]string) {
	f.t.Helper()
	for name, content := range files {
		if err := os.MkdirAll(filepath.Dir(f.path(name)), 0o755); err != nil {
			f.t.Fatal(err)
		}
		if err := os.WriteFile(f.path(name), []byte(content), 0o644); err != nil {
			f.t.Fatal(err)
		}
	}
}

func (f *crossingFixture) link(name, target string) {
	f.t.Helper()
	if err := os.MkdirAll(filepath.Dir(f.path(name)), 0o755); err != nil {
		f.t.Fatal(err)
	}
	if err := os.Symlink(target, f.path(name)); err != nil {
		f.t.Fatal(err)
	}
}

func (f *crossingFixture) remove(names ...string) {
	f.t.Helper()
	for _, name := range names {
		if err := os.Remove(f.path(name)); err != nil {
			f.t.Fatal(err)
		}
	}
}

func (f *crossingFixture) commit(files map[string]string) string {
	f.t.Helper()
	f.write(files)
	f.git("add", "-A")
	f.git("commit", "-q", "--allow-empty", "--no-verify", "-m", "fixture")
	return f.git("rev-parse", "HEAD")
}

func (f *crossingFixture) detach(rev string) {
	f.t.Helper()
	f.git("checkout", "-q", "--detach", rev)
}

func (f *crossingFixture) merge(rev, message string) string {
	f.t.Helper()
	f.git("merge", "-q", "--no-ff", "-m", message, rev)
	return f.git("rev-parse", "HEAD")
}

func (f *crossingFixture) addLists() {
	f.t.Helper()
	f.base = f.commit(map[string]string{fixtureLists[0]: "", fixtureLists[1]: ""})
}

func (f *crossingFixture) project(mode, base string, lists []string) (projected, error) {
	f.t.Helper()
	setSelection(f.t, map[string]string{"LEGION_BASE_SHA": base, "REGISTRY_MODE": mode, "REGISTRY_HEAD_SHA": f.git("rev-parse", "HEAD")})
	return runProjection(f.t, f.checkout, lists, "")
}

func (f *crossingFixture) mustProject(mode, base string) projected {
	f.t.Helper()
	p, err := f.project(mode, base, fixtureLists)
	if err != nil {
		f.t.Fatal(err)
	}
	return p
}

func setSelection(t *testing.T, values map[string]string) {
	t.Helper()
	for _, name := range selectionVariables {
		value, set := values[name]
		t.Setenv(name, value)
		if !set {
			if err := os.Unsetenv(name); err != nil {
				t.Fatal(err)
			}
		}
	}
}

func runProjection(t *testing.T, checkout string, lists []string, scanRoot string) (projected, error) {
	t.Helper()
	out := t.TempDir()
	var watched bytes.Buffer
	if err := runCrossing(checkout, out, lists, scanRoot, &watched); err != nil {
		return projected{}, err
	}
	raw, err := os.ReadFile(filepath.Join(out, "comparison.json"))
	if err != nil {
		t.Fatal(err)
	}
	pack, err := os.ReadFile(filepath.Join(out, "trees.pack"))
	if err != nil {
		t.Fatal(err)
	}
	var contract crossingContract
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&contract); err != nil {
		t.Fatalf("comparison.json %s: %v", raw, err)
	}
	p := projected{crossingContract: contract, raw: raw, pack: pack, out: out}
	if watched.Len() > 0 {
		p.watched = strings.Split(strings.TrimSuffix(watched.String(), "\n"), "\n")
	}
	return p, nil
}

func unpack(t *testing.T, pack []byte) string {
	t.Helper()
	if len(pack) == 0 {
		t.Fatal("trees.pack is empty, and the projection names a base")
	}
	dir := t.TempDir()
	runGit(t, dir, "init", "-q", "--bare")
	if _, err := tryGit(dir, pack, "index-pack", "--stdin"); err != nil {
		t.Fatal(err)
	}
	return dir
}

func show(dir, rev string) (string, error) {
	return tryGit(dir, nil, "cat-file", "-p", rev)
}

func orderingLog(dir, tip, stop string) (string, error) {
	return tryGit(dir, nil, "log", "--first-parent", "--diff-merges=first-parent", "--reverse", "--no-renames", "--diff-filter=A",
		"--name-only", "-z", "--format=%x00%H %P", tip, "^"+stop, "--", "tools/moves/registry/")
}

func moduleSums(t *testing.T, out string) []string {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(out, "modules"))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var sums []string
	for _, entry := range entries {
		data, err := os.ReadFile(filepath.Join(out, "modules", entry.Name(), "go.sum"))
		if err != nil {
			t.Fatal(err)
		}
		sums = append(sums, string(data))
	}
	slices.Sort(sums)
	return sums
}

func TestCrossingWithoutABaseWritesOnlyTheState(t *testing.T) {
	f := newCrossingFixture(t)
	for _, tc := range []struct {
		env  map[string]string
		want string
	}{
		{map[string]string{}, `{"version":1,"state":"unset"}` + "\n"},
		{map[string]string{"LEGION_BASE_SHA": ""}, `{"version":1,"state":"unset"}` + "\n"},
		{map[string]string{"CI_COMPARISON_KIND": "none"}, `{"version":1,"state":"none"}` + "\n"},
	} {
		setSelection(t, tc.env)
		p, err := runProjection(t, f.checkout, fixtureLists, "")
		if err != nil {
			t.Fatalf("projection with %v: %v", tc.env, err)
		}
		if string(p.raw) != tc.want || len(p.pack) != 0 || p.watched != nil || moduleSums(t, p.out) != nil {
			t.Errorf("projection with %v = %s, a %d-byte pack, watched %q; want %s, an empty pack and no watched path", tc.env, p.raw, len(p.pack), p.watched, tc.want)
		}
	}
}

func TestCrossingRefusesConflictingOrMalformedSelections(t *testing.T) {
	f := newCrossingFixture(t)
	head := f.commit(map[string]string{"README.md": "head\n"})
	for _, tc := range []struct {
		env  map[string]string
		want string
	}{
		{map[string]string{"CI_COMPARISON_KIND": "none", "LEGION_BASE_SHA": f.base}, "a run has either LEGION_BASE_SHA or CI_COMPARISON_KIND=none"},
		{map[string]string{"CI_COMPARISON_KIND": "full"}, "a run has either LEGION_BASE_SHA or CI_COMPARISON_KIND=none"},
		{map[string]string{"LEGION_BASE_SHA": f.base[:12]}, "LEGION_BASE_SHA is not a full commit ID"},
		{map[string]string{"LEGION_BASE_SHA": f.base, "REGISTRY_MODE": "first-parent", "REGISTRY_HEAD_SHA": head}, `REGISTRY_MODE must be head or merged-range, not "first-parent"`},
		{map[string]string{"LEGION_BASE_SHA": f.base, "REGISTRY_MODE": "merged-range"}, "REGISTRY_MODE=merged-range needs REGISTRY_HEAD_SHA"},
		{map[string]string{"LEGION_BASE_SHA": f.base, "REGISTRY_HEAD_SHA": "HEAD"}, "REGISTRY_HEAD_SHA is not a full commit ID"},
		{map[string]string{"LEGION_BASE_SHA": f.base, "REGISTRY_HEAD_SHA": f.base}, "the checkout's head is " + head + ", not REGISTRY_HEAD_SHA " + f.base},
	} {
		setSelection(t, tc.env)
		if p, err := runProjection(t, f.checkout, fixtureLists, ""); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("projection with %v = %s, %v; want an error naming %q", tc.env, p.raw, err, tc.want)
		}
	}
}

func TestCrossingRefusesMalformedListsAndScanRoots(t *testing.T) {
	f := newCrossingFixture(t)
	setSelection(t, map[string]string{"LEGION_BASE_SHA": f.base})
	for _, tc := range []struct {
		lists    []string
		scanRoot string
		want     string
	}{
		{[]string{"../outside.txt"}, "", `crossing list "../outside.txt" is not a clean repository-relative path`},
		{[]string{"/abs/list.txt"}, "", `crossing list "/abs/list.txt" is not a clean repository-relative path`},
		{[]string{"."}, "", `crossing list "." is not a clean repository-relative path`},
		{[]string{"lists/a.txt", "lists/b.txt", "lists/a.txt"}, "", `crossing list "lists/a.txt" is named twice`},
		{fixtureLists, "/service", `invalid scan root "/service"`},
		{fixtureLists, "service/../tools", `invalid scan root "service/../tools"`},
		{fixtureLists, `service\cmd`, `invalid scan root "service\\cmd"`},
	} {
		if p, err := runProjection(t, f.checkout, tc.lists, tc.scanRoot); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("projection of lists %q with scan root %q = %s, %v; want an error naming %s", tc.lists, tc.scanRoot, p.raw, err, tc.want)
		}
	}
}

func TestCrossingCommandNeedsAListACheckoutAndAnOutput(t *testing.T) {
	command := subcommands["--crossing"]
	if command == nil {
		t.Fatal("registryinputs has no --crossing mode")
	}
	dir := t.TempDir()
	for _, args := range [][]string{
		{dir, dir},
		{"--list", "lists/a.txt", dir},
		{"--list", "lists/a.txt", dir, dir, dir},
		{"--lists", "lists/a.txt", dir, dir},
	} {
		if code := command(args); code != 2 {
			t.Errorf("registryinputs --crossing %q exited %d; want the usage status 2", args, code)
		}
	}
}

func TestCrossingHeadWithoutANewMapNamesNoCommit(t *testing.T) {
	f := newCrossingFixture(t)
	f.link("service/_kept/link.go", "../go.mod")
	for _, lists := range []bool{false, true} {
		if lists {
			f.addLists()
		}
		f.commit(map[string]string{"README.md": fmt.Sprintf("head %t\n", lists)})
		p := f.mustProject("head", f.base)
		wantLists := []string{}
		if lists {
			wantLists = fixtureLists
		}
		if !slices.Equal(p.HeadGoSymlinks, []string{"service/_kept/link.go"}) || !slices.Equal(slices.Sorted(maps.Keys(p.Lists)), wantLists) ||
			p.Mode != "head" || p.HasMaps || p.Head != "" || p.Base != "" || p.ObjectFormat != "" || len(p.pack) != 0 {
			t.Fatalf("lists %t: projection %s with a %d-byte pack; want the link, lists %q, no map, no commit and an empty pack", lists, p.raw, len(p.pack), wantLists)
		}
		for _, empty := range []string{`"added":[]`, `"added_map_nonregular":[]`} {
			if !bytes.Contains(p.raw, []byte(empty)) {
				t.Errorf("lists %t: projection %s holds no %s", lists, p.raw, empty)
			}
		}
		f.commit(map[string]string{"README.md": fmt.Sprintf("a later ordinary commit %t\n", lists)})
		if later := f.mustProject("head", f.base); !bytes.Equal(later.raw, p.raw) {
			t.Errorf("lists %t: a later ordinary commit projects %s; want the earlier %s", lists, later.raw, p.raw)
		}
	}
}

func TestCrossingBootstrapWithANewMapNamesNoCommit(t *testing.T) {
	f := newCrossingFixture(t)
	f.commit(map[string]string{"tools/moves/registry/20261227000000-first/manifest.json": "{}\n"})
	p := f.mustProject("head", f.base)
	if !slices.Equal(p.Added, []string{"20261227000000-first"}) || len(p.Lists) != 0 || p.HasMaps || p.Base != "" || p.Head != "" || len(p.pack) != 0 {
		t.Fatalf("bootstrap projection %s with a %d-byte pack; want the added map, no list, no map run, no commit and an empty pack", p.raw, len(p.pack))
	}
}

func TestCrossingPacksANewSplitMapWithoutRunningItsSplitter(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "splitter-ran")
	f := newCrossingFixture(t)
	f.base = f.commit(map[string]string{fixtureLists[0]: "", fixtureLists[1]: "", "service/source.txt": "entry\n"})
	dir := "tools/moves/registry/20261227000000-split/"
	head := f.commit(map[string]string{
		dir + "manifest.json": `{"id":"20261227000000-split","kind":"file_split","sources":["service/source.txt"],"destinations":["service/entries"],` +
			`"splitter":["sh","split.sh"],"writes":["service/source.txt","service/entries"]}` + "\n",
		dir + "split.sh": "#!/bin/sh\nprintf attempted > '" + strings.ReplaceAll(marker, "'", "'\\''") + "'\nexit 1\n",
	})
	p := f.mustProject("head", f.base)
	if _, err := os.Stat(marker); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("the splitter's marker: %v; want none", err)
	}
	if p.Base != f.base || p.Head != head || p.ObjectFormat != "sha1" || !slices.Equal(p.Added, []string{"20261227000000-split"}) || !p.HasMaps {
		t.Fatalf("projection %s; want base %s, head %s, object format sha1, the split map and has_maps", p.raw, f.base, head)
	}
	unpacked := unpack(t, p.pack)
	if got, err := show(unpacked, f.base+":service/source.txt"); err != nil || got != "entry\n" {
		t.Errorf("the pack's base source = %q, %v; want the base's bytes", got, err)
	}
	if got := runGit(t, unpacked, "rev-list", "--first-parent", head, "^"+f.base); got != head {
		t.Errorf("the pack's first-parent range = %q; want %s", got, head)
	}
}

func TestCrossingMergedRangeKeepsTheInputsOfARetiredMap(t *testing.T) {
	f := newCrossingFixture(t)
	f.addLists()
	dir := "tools/moves/registry/20261227000000-retired/"
	layer := f.commit(map[string]string{dir + "manifest.json": "{}\n", dir + "nested/split.go": "historical splitter\n"})
	f.remove(dir+"nested/split.go", dir+"manifest.json")
	f.commit(nil)
	ordinary := f.commit(map[string]string{"service/a.go": "package service\n"})
	p := f.mustProject("merged-range", f.base)
	if !p.HasMaps || len(p.Added) != 0 || p.Mode != "merged-range" || p.Head != ordinary {
		t.Fatalf("merged-range projection %s; want has_maps, no map at HEAD and head %s", p.raw, ordinary)
	}
	if got, err := show(unpack(t, p.pack), layer+":"+dir+"nested/split.go"); err != nil || got != "historical splitter\n" {
		t.Errorf("the retired map's splitter in the pack = %q, %v; want its committed bytes", got, err)
	}
	parent := f.git("rev-parse", ordinary+"^")
	p, err := f.project("merged-range", parent, fixtureLists)
	if err != nil {
		t.Fatal(err)
	}
	if p.HasMaps || p.Base != parent || p.Head != ordinary {
		t.Fatalf("merged-range projection of one ordinary commit %s; want no map, base %s and head %s", p.raw, parent, ordinary)
	}
	if got, err := show(unpack(t, p.pack), ordinary+":service/a.go"); err != nil || got != "package service\n" {
		t.Errorf("the ordinary commit's file in the pack = %q, %v; want its committed bytes", got, err)
	}
}

func TestCrossingModuleFoldPacksPatchesBaseAndWritesItsSums(t *testing.T) {
	f := newCrossingFixture(t)
	patches := f.commit(map[string]string{"a/go.sum": "example.com/x v1.0.0 h1:patches=\n"})
	f.base = f.commit(map[string]string{
		fixtureLists[0]: "", fixtureLists[1]: "",
		"a/go.sum":    "example.com/x v1.1.0 h1:base=\n",
		"go.work.sum": "example.com/y v1.0.0 h1:work=",
	})
	f.commit(map[string]string{
		"tools/moves/registry/20261227000000-fold/manifest.json": fmt.Sprintf(`{"id":"20261227000000-fold","kind":"module_merge","sources":["a"],"patches_base":%q}`, patches),
		"go.sum": "example.com/x v1.1.0 h1:head=\n",
	})
	p := f.mustProject("head", f.base)
	if !p.HasMaps {
		t.Fatalf("projection %s; want has_maps", p.raw)
	}
	want := []string{
		"example.com/x v1.0.0 h1:patches=\n",
		"example.com/x v1.1.0 h1:base=\n",
		"example.com/x v1.1.0 h1:head=\n",
		"example.com/y v1.0.0 h1:work=\n",
	}
	if got := moduleSums(t, p.out); !slices.Equal(got, want) {
		t.Errorf("modules/*/go.sum = %q; want %q", got, want)
	}
	if got, err := show(unpack(t, p.pack), patches+":a/go.sum"); err != nil || got != "example.com/x v1.0.0 h1:patches=\n" {
		t.Errorf("patches_base's a/go.sum in the pack = %q, %v; want its committed bytes", got, err)
	}
}

func TestCrossingStackedMergeKeepsTheTreesOfRecursiveOrderingWalks(t *testing.T) {
	f := newCrossingFixture(t)
	f.addLists()
	fork := f.base
	mainOne := f.commit(map[string]string{"main-one.txt": "one\n"})
	mainTwo := f.commit(map[string]string{"main-two.txt": "two\n"})
	f.base = f.commit(map[string]string{"main-three.txt": "three\n"})
	f.detach(fork)
	left := f.commit(map[string]string{"tools/moves/registry/20261227000001-left/manifest.json": "{}"})
	f.detach(mainTwo)
	f.commit(map[string]string{"tools/moves/registry/20261227000002-right/manifest.json": "{}"})
	right := f.commit(map[string]string{"tools/moves/registry/20261227000003-right/manifest.json": "{}"})
	f.detach(left)
	stacked := f.merge(right, "stacked merge")
	f.detach(f.base)
	f.merge(stacked, "comparison merge")
	p := f.mustProject("head", f.base)
	if want := []string{"20261227000001-left", "20261227000002-right", "20261227000003-right"}; !slices.Equal(p.Added, want) {
		t.Fatalf("added maps = %q; want %q", p.Added, want)
	}
	unpacked := unpack(t, p.pack)
	if _, err := show(unpacked, f.git("rev-parse", mainOne+"^{tree}")); err != nil {
		t.Errorf("the pack lacks the tree of %s on the inner ordering walk: %v", mainOne, err)
	}
	want, err := orderingLog(f.checkout, right, left)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := orderingLog(unpacked, right, left); err != nil || got != want {
		t.Errorf("the inner ordering log over the pack = %q, %v; want %q", got, err, want)
	}
}

func TestCrossingNestedOrderingKeepsTreesBelowTheForkMergeBase(t *testing.T) {
	f := newCrossingFixture(t)
	f.addLists()
	z := f.base
	w1 := f.commit(map[string]string{"main-one.txt": "one\n"})
	w2 := f.commit(map[string]string{"main-two.txt": "two\n"})
	x := f.commit(map[string]string{"main-three.txt": "three\n"})
	a, b := "20261227000001-a", "20261227000002-b"
	f.detach(w2)
	f.commit(map[string]string{"tools/moves/registry/" + a + "/input.txt": "a\n"})
	r1 := f.commit(map[string]string{"tools/moves/registry/" + b + "/input.txt": "b\n"})
	f.detach(z)
	q1 := f.commit(map[string]string{"q.txt": "q\n"})
	m := f.merge(r1, "inner merge")
	f.detach(x)
	f.base = f.merge(m, "base merge")
	f.detach(x)
	p1 := f.commit(map[string]string{"pr.txt": "pr\n"})
	f.merge(m, "PR merge")
	for _, name := range []string{a, b} {
		f.commit(map[string]string{"tools/moves/registry/" + name + "/manifest.json": fmt.Sprintf(
			`{"id":%q,"kind":"file_rename","sources":["main-one.txt"],"destinations":[%q],"writes":["main-one.txt",%q]}`, name, name+".txt", name+".txt")})
	}
	pr := f.git("rev-parse", "HEAD")
	f.detach(f.base)
	head := f.merge(pr, "comparison merge")
	p := f.mustProject("head", f.base)
	if !slices.Equal(p.Added, []string{a, b}) {
		t.Fatalf("added maps = %q; want %q", p.Added, []string{a, b})
	}
	unpacked := unpack(t, p.pack)
	for _, walk := range [][2]string{{head, f.base}, {pr, f.base}, {m, p1}, {r1, q1}} {
		want, err := orderingLog(f.checkout, walk[0], walk[1])
		if err != nil {
			t.Fatal(err)
		}
		if got, err := orderingLog(unpacked, walk[0], walk[1]); err != nil || got != want {
			t.Errorf("the ordering log %s ^%s over the pack = %q, %v; want %q", walk[0], walk[1], got, err, want)
		}
	}
	if _, err := show(unpacked, f.git("rev-parse", w1+"^{tree}")); err != nil {
		t.Errorf("the pack lacks the tree of %s below the fork: %v", w1, err)
	}
}

func TestCrossingKeepsForkTreesWhenTheBaseIsTheHeadsSecondParent(t *testing.T) {
	f := newCrossingFixture(t)
	root := f.base
	f.addLists()
	fork := f.base
	pr := f.commit(map[string]string{"tools/moves/registry/20261227000000-pr/manifest.json": "{}\n"})
	f.detach(fork)
	f.base = f.commit(map[string]string{"main.txt": "main\n"})
	f.detach(pr)
	head := f.merge(f.base, "merge the base into the pull request")
	p := f.mustProject("head", f.base)
	if p.Base != f.base || p.Head != head || !p.HasMaps {
		t.Fatalf("projection %s; want base %s, head %s and has_maps", p.raw, f.base, head)
	}
	unpacked := unpack(t, p.pack)
	if _, err := show(unpacked, f.git("rev-parse", root+"^{tree}")); err != nil {
		t.Errorf("the pack lacks the tree of %s, a first-parent ancestor of the walk's boundary %s: %v", root, fork, err)
	}
	want, err := orderingLog(f.checkout, head, f.base)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := orderingLog(unpacked, head, f.base); err != nil || got != want {
		t.Errorf("the ordering log over the pack = %q, %v; want %q", got, err, want)
	}
}

func TestCrossingRefusesABaseThatIsNotTheSingleMergeBase(t *testing.T) {
	f := newCrossingFixture(t)
	side := f.commit(map[string]string{"README.md": "side\n"})
	f.detach(f.base)
	f.commit(map[string]string{"README.md": "other\n"})
	for _, mode := range []string{"head", "merged-range"} {
		if p, err := f.project(mode, side, fixtureLists); err == nil || !strings.Contains(err.Error(), "LEGION_BASE_SHA "+side+" is not the single merge base") {
			t.Errorf("%s projection from the sibling %s = %s, %v; want a refusal naming it", mode, side, p.raw, err)
		}
	}
}

func TestCrossingMergedRangeRefusesABaseOffTheFirstParentHistory(t *testing.T) {
	f := newCrossingFixture(t)
	side := f.commit(map[string]string{"side.txt": "side\n"})
	f.detach(f.base)
	f.commit(map[string]string{"main.txt": "main\n"})
	head := f.merge(side, "merge the side branch")
	want := "registry range base " + side + " is not on the first-parent history of " + head
	if p, err := f.project("merged-range", side, fixtureLists); err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("merged-range projection from a second parent = %s, %v; want %q", p.raw, err, want)
	}
}

func TestCrossingSortsAddedMapsAndNamedManifestsAsTheirReadersDo(t *testing.T) {
	f := newCrossingFixture(t)
	f.base = f.commit(map[string]string{
		fixtureLists[0]: "", fixtureLists[1]: "",
		"docs/manifest.json": "{}\n",
		"tools/moves/registry/20261226000000-old-b/manifest.json": "{}\n",
		"tools/moves/registry/20261226000000-old/manifest.json":   "{}\n",
	})
	f.commit(map[string]string{"tools/moves/registry/20261227000000-a-b/manifest.json": "{}\n"})
	f.commit(map[string]string{"tools/moves/registry/20261227000000-a/manifest.json": "{}\n"})
	p := f.mustProject("head", f.base)
	if want := []string{"20261227000000-a", "20261227000000-a-b"}; !slices.Equal(p.Added, want) {
		t.Errorf("added maps = %q; want %q, the order of their directories", p.Added, want)
	}
	wantNamed := []string{
		"docs/manifest.json",
		"tools/moves/registry/20261226000000-old-b/manifest.json",
		"tools/moves/registry/20261226000000-old/manifest.json",
	}
	if !slices.Equal(p.Named, wantNamed) {
		t.Errorf("named manifests = %q; want every base manifest.json, byte-sorted: %q", p.Named, wantNamed)
	}
	if !p.HasMaps || p.Base != f.base {
		t.Errorf("projection %s; want has_maps and base %s", p.raw, f.base)
	}
}

func TestCrossingListsEveryTrackedGoSymlinkAtHead(t *testing.T) {
	f := newCrossingFixture(t)
	f.addLists()
	f.link("tools/link.go", "../service/go.mod")
	f.link("service/_fixtures/link.go", "../go.mod")
	f.link("docs/link.txt", "../service/go.mod")
	f.commit(nil)
	for _, scanRoot := range []string{"", "service"} {
		setSelection(t, map[string]string{"LEGION_BASE_SHA": f.base})
		p, err := runProjection(t, f.checkout, fixtureLists, scanRoot)
		if err != nil {
			t.Fatal(err)
		}
		if want := []string{"service/_fixtures/link.go", "tools/link.go"}; !slices.Equal(p.HeadGoSymlinks, want) {
			t.Errorf("scan root %q: head_go_symlinks = %q; want %q", scanRoot, p.HeadGoSymlinks, want)
		}
	}
}

func TestCrossingListsEveryNonregularEntryOfAnAddedMap(t *testing.T) {
	f := newCrossingFixture(t)
	old := "tools/moves/registry/20261226000000-old/"
	f.write(map[string]string{fixtureLists[0]: "", fixtureLists[1]: "", old + "manifest.json": "{}\n"})
	f.link(old+"link.go", "manifest.json")
	f.base = f.commit(nil)
	dir := "tools/moves/registry/20261227000000-linked/"
	f.write(map[string]string{dir + "manifest.json": "{}\n", dir + "run.sh": "#!/bin/sh\n"})
	if err := os.Chmod(f.path(dir+"run.sh"), 0o755); err != nil {
		t.Fatal(err)
	}
	f.link(dir+"split.go", "../../../../service/go.mod")
	f.link(dir+"data.txt", "manifest.json")
	f.link(dir+"nested/helper.go", "../manifest.json")
	f.git("add", "-A")
	f.git("update-index", "--add", "--cacheinfo", "160000,"+f.base+","+dir+"vendor")
	f.git("commit", "-q", "--no-verify", "-m", "a map with links")
	p := f.mustProject("head", f.base)
	if want := []string{dir + "data.txt", dir + "nested/helper.go", dir + "split.go", dir + "vendor"}; !slices.Equal(p.AddedMapNonregular, want) {
		t.Errorf("added_map_nonregular = %q; want %q", p.AddedMapNonregular, want)
	}
	if want := []string{old + "link.go", dir + "nested/helper.go", dir + "split.go"}; !slices.Equal(p.HeadGoSymlinks, want) {
		t.Errorf("head_go_symlinks = %q; want %q", p.HeadGoSymlinks, want)
	}
}

func TestCrossingReadsTheListsItIsGiven(t *testing.T) {
	f := newCrossingFixture(t)
	one, two := "docs/one.txt", "deep/nested/two.list"
	f.write(map[string]string{one: "one\n", two: "two, with: punctuation\n"})
	f.link("docs/linked.txt", "one.txt")
	f.base = f.commit(nil)
	f.commit(map[string]string{"README.md": "head\n"})
	for _, tc := range []struct {
		lists      []string
		want       map[string]string
		provenance bool
	}{
		{[]string{one, two}, map[string]string{one: "one\n", two: "two, with: punctuation\n"}, true},
		{[]string{two}, map[string]string{two: "two, with: punctuation\n"}, true},
		{[]string{one, "absent.txt"}, map[string]string{one: "one\n"}, false},
		{[]string{one, "docs/linked.txt"}, map[string]string{one: "one\n"}, false},
		{fixtureLists, map[string]string{}, false},
	} {
		p, err := f.project("merged-range", f.base, tc.lists)
		if err != nil {
			t.Fatalf("lists %q: %v", tc.lists, err)
		}
		if !maps.Equal(p.Lists, tc.want) || (p.Base != "") != tc.provenance || (len(p.pack) != 0) != tc.provenance {
			t.Errorf("lists %q: projection %s with a %d-byte pack; want lists %q and provenance %t", tc.lists, p.raw, len(p.pack), tc.want, tc.provenance)
		}
	}
}

func TestCrossingWatchesTheCheckoutsHeadInEveryMode(t *testing.T) {
	f := newCrossingFixture(t)
	head := f.commit(map[string]string{"README.md": "head\n"})
	for _, env := range []map[string]string{
		{"LEGION_BASE_SHA": f.base},
		{"LEGION_BASE_SHA": f.base, "REGISTRY_MODE": "merged-range", "REGISTRY_HEAD_SHA": head},
	} {
		setSelection(t, env)
		p, err := runProjection(t, f.checkout, fixtureLists, "")
		if err != nil {
			t.Fatal(err)
		}
		want := []string{"/.git/shallow", "/.git/HEAD", "/.git/packed-refs", "/.git/refs/heads/main"}
		ok := len(p.watched) == len(want)
		for i := 0; ok && i < len(want); i++ {
			ok = filepath.IsAbs(p.watched[i]) && strings.HasSuffix(filepath.ToSlash(p.watched[i]), want[i])
		}
		if !ok {
			t.Errorf("selection %v watched %q; want absolute paths ending %q", env, p.watched, want)
		}
	}
}

func TestCrossingRefusesAShallowCheckout(t *testing.T) {
	f := newCrossingFixture(t)
	f.commit(map[string]string{"README.md": "head\n"})
	clone := filepath.Join(t.TempDir(), "clone")
	runGit(t, f.checkout, "clone", "-q", "--no-local", "--depth", "1", f.checkout, clone)
	setSelection(t, map[string]string{"LEGION_BASE_SHA": runGit(t, clone, "rev-parse", "HEAD")})
	want := "incomplete history: fetch the full commit history before the crossing check"
	if p, err := runProjection(t, clone, fixtureLists, ""); err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("projection of a shallow clone = %s, %v; want %q", p.raw, err, want)
	}
}
