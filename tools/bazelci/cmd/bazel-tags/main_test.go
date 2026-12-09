package main

import (
	"bytes"
	"go/build"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// A drill file no configuration compiles: no tag set meets its constraint, so not even
// the Darwin vet, which runs under every tag the module names, compiles it.
const neverBuilt = "//go:build cachedrillneverbuilt && !cachedrillneverbuilt\n\npackage runnerlog\n"

// The file of a plain tag that no configuration of CI sets: the Darwin vet compiles it.
const plainTag = "//go:build cachedrillneverbuilt\n\npackage runnerlog\n"

const drill = "packages/envoy/internal/runnerlog/drill_neverbuilt.go"

const vetDarwin = "//packages/envoy:go_vet_darwin"

// The complete required configurations of the runnerlog and Darwin vet fixtures.
const fixtureConfigurations = `{
  "configurations": [
    {"name": "x86-64-runnerlog", "architecture": "x86-64", "job": "shard", "command": "test", "flags": ["--test_timeout=900"],
     "pattern_sets": [{"from": "runnerlog", "patterns": ["//packages/envoy/internal/runnerlog:runnerlog_test"]}]},
    {"name": "x86-64-vet", "architecture": "x86-64", "job": "shard", "command": "test", "flags": ["--test_timeout=900"],
     "pattern_sets": [{"from": "vet-darwin", "patterns": ["//packages/envoy:go_vet_darwin"]}]}
  ]
}`

// The arm64 configuration of the race and e2e fixtures.
const raceConfigurations = `{
  "configurations": [
    {"name": "arm64-race-e2e", "architecture": "arm64", "job": "shard", "command": "test",
     "flags": ["--config=race", "--config=e2e", "--test_timeout=900"],
     "pattern_sets": [{"from": "race-e2e", "patterns": ["//packages/envoy/internal/runnerlog:runnerlog_test"]}]}
  ]
}`

const fixtureWorkflow = "jobs:\n  shard:\n    timeout-minutes: 60\n"

// The Darwin vet of the module, as hostgo.json writes it.
var darwinVet = hostGoEntry{
	Target:   vetDarwin,
	Module:   "packages/envoy",
	Packages: []string{"./..."},
	GOOS:     "darwin",
	GOARCH:   "arm64",
	TagsFrom: tagsFromScript,
	Tests:    true,
}

// fixtureRepo writes the runnerlog package the fixtures name, with extra files beside them, under
// a directory of the test's own, and returns it.
func fixtureRepo(t *testing.T, extra map[string]string) string {
	t.Helper()
	root := t.TempDir()
	files := map[string]string{
		"packages/envoy/go.mod":                                  "module github.com/sjawhar/envoy\n",
		"packages/envoy/internal/runnerlog/runnerlog.go":         "package runnerlog\n",
		"packages/envoy/internal/runnerlog/runnerlog_test.go":    "package runnerlog\n",
		"packages/envoy/internal/runnerlog/testdata/fixture.go":  "package fixture\n",
		"packages/envoy/internal/runnerlog/_scratch/notbuilt.go": "package scratch\n",
	}
	for name, body := range extra {
		files[name] = body
	}
	for name, body := range files {
		path := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func writeFixtureWorkflow(t *testing.T, root string) {
	t.Helper()
	path := filepath.Join(root, ".github", "workflows", "ci.yaml")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(fixtureWorkflow), 0o644); err != nil {
		t.Fatal(err)
	}
}

// fixtureSources answers each query from the files under testdata/cquery, captured from real
// Bazel (testdata/cquery/README.md has each command), and fails the test on a query or flag set
// the fixtures do not hold.
func fixtureSources(t *testing.T, root, configs string, cqueries map[string]string, wantFlags []string) sources {
	t.Helper()
	writeFixtureWorkflow(t, root)
	configPath := filepath.Join(root, ".github", "ci", "configurations.json")
	if err := os.MkdirAll(filepath.Dir(configPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(configPath, []byte(configs), 0o644); err != nil {
		t.Fatal(err)
	}
	return sources{
		hostGo:  []hostGoEntry{},
		modules: func() ([]string, error) { return []string{"packages/envoy"}, nil },
		cquery: func(startupFlags, flags []string, expr string) (*cqueryOutput, error) {
			if len(startupFlags) != 0 {
				t.Errorf("unexpected cquery startup flags %q", startupFlags)
			}
			if !slices.Equal(flags, wantFlags) {
				t.Errorf("cquery flags %q, want %q", flags, wantFlags)
			}
			name, ok := cqueries[expr]
			if !ok {
				t.Fatalf("no fixture holds the cquery %s", expr)
			}
			raw, err := os.ReadFile(filepath.Join("testdata", "cquery", name))
			if err != nil {
				return nil, err
			}
			return decodeCquery(bytes.NewReader(raw))
		},
		// The script's first set: every tag a constraint of the module's files names.
		tagSets: func(module, goos, goarch string) ([][]string, error) {
			return [][]string{namedTags(t, root, module)}, nil
		},
		// go list's answer, read off the module's own files as go/build reads them.
		goList: func(e hostGoEntry, goos, goarch string, tags []string) ([]string, error) {
			return listWithGoBuild(t, root, e, goos, goarch, tags), nil
		},
	}
}

var runnerlogQueries = map[string]string{
	`tests("//packages/envoy/internal/runnerlog:runnerlog_test")`:                                    "runnerlog-top.json",
	`kind("rule", filter("^//", deps(tests("//packages/envoy/internal/runnerlog:runnerlog_test"))))`: "runnerlog-closure.json",
	`tests("//packages/envoy:go_vet_darwin")`:                                                        "vet-top.json",
	// The vet's closure is its tree's filegroups alone (3 MB of them, and no Go rule), so its
	// fixture is the vet target itself, the rule the walk starts from.
	`kind("rule", filter("^//", deps(tests("//packages/envoy:go_vet_darwin"))))`: "vet-top.json",
}

var raceQueries = map[string]string{
	`tests("//packages/envoy/internal/runnerlog:runnerlog_test")`:                                    "runnerlog-race-e2e-top.json",
	`kind("rule", filter("^//", deps(tests("//packages/envoy/internal/runnerlog:runnerlog_test"))))`: "runnerlog-race-e2e-closure.json",
}

func runTags(t *testing.T, src sources, args ...string) (stdout string, code int) {
	t.Helper()
	var out, errs bytes.Buffer
	code = runWith(args, &out, &errs, src)
	t.Logf("stderr:\n%s", errs.String())
	return out.String(), code
}

func TestTagsPrintsAFileNoTargetCompiles(t *testing.T) {
	root := fixtureRepo(t, map[string]string{drill: neverBuilt})
	src := fixtureSources(t, root, fixtureConfigurations, runnerlogQueries, []string{"--config=ci", "--test_timeout=900"})
	src.hostGo = []hostGoEntry{darwinVet}
	out, code := runTags(t, src, "-root", root)
	want := drill + "\tcachedrillneverbuilt && !cachedrillneverbuilt\n"
	if out != want || code != 1 {
		t.Fatalf("bazel-tags printed %q and exited %d, want %q and 1", out, code, want)
	}
}

// The control: the same repository without the drill file prints nothing, so the row above
// fails on the drill file alone.
func TestTagsPrintsNothingWhenEveryFileCompiles(t *testing.T) {
	root := fixtureRepo(t, nil)
	src := fixtureSources(t, root, fixtureConfigurations, runnerlogQueries, []string{"--config=ci", "--test_timeout=900"})
	src.hostGo = []hostGoEntry{darwinVet}
	if out, code := runTags(t, src, "-root", root); out != "" || code != 0 {
		t.Fatalf("bazel-tags printed %q and exited %d, want nothing and 0", out, code)
	}
}

// A plain tag no configuration sets is compiled by the Darwin vet under every tag; with that entry
// left out (-without) the file is printed.
func TestTagsCountsTheDarwinVetAndLeavesOutANamedEntry(t *testing.T) {
	root := fixtureRepo(t, map[string]string{drill: plainTag})
	src := fixtureSources(t, root, fixtureConfigurations, runnerlogQueries, []string{"--config=ci", "--test_timeout=900"})
	src.hostGo = []hostGoEntry{darwinVet}
	if out, code := runTags(t, src, "-root", root); out != "" || code != 0 {
		t.Fatalf("with the Darwin vet, bazel-tags printed %q and exited %d, want nothing and 0", out, code)
	}
	out, code := runTags(t, src, "-root", root, "-without", vetDarwin)
	if want := drill + "\tcachedrillneverbuilt\n"; out != want || code != 1 {
		t.Fatalf("without the Darwin vet, bazel-tags printed %q and exited %d, want %q and 1", out, code, want)
	}
}

// A configuration's tags and race flag decide which of a target's files it compiles: under
// --config=race --config=e2e, the library's file of `e2e && race` compiles and the test's file of
// `!race` does not.
func TestTagsReadsTheTagsAndRaceOfAConfiguration(t *testing.T) {
	root := fixtureRepo(t, map[string]string{
		"packages/envoy/internal/runnerlog/runnerlog.go":      "//go:build e2e && race\n\npackage runnerlog\n",
		"packages/envoy/internal/runnerlog/runnerlog_test.go": "//go:build !race\n\npackage runnerlog\n",
	})
	src := fixtureSources(t, root, raceConfigurations, raceQueries, []string{"--config=ci", "--config=race", "--config=e2e", "--test_timeout=900"})
	listed := filepath.Join(t.TempDir(), "inventory.tsv")
	out, code := runTags(t, src, "-root", root, "-list", listed)
	if want := "packages/envoy/internal/runnerlog/runnerlog_test.go\t!race\n"; out != want || code != 1 {
		t.Fatalf("bazel-tags printed %q and exited %d, want %q and 1", out, code, want)
	}
	inventory, err := os.ReadFile(listed)
	if err != nil {
		t.Fatal(err)
	}
	line := "packages/envoy/internal/runnerlog/runnerlog.go\te2e && race\tarm64-race-e2e\t//packages/envoy/internal/runnerlog:runnerlog\tlinux/arm64 tags=e2e race (--config=ci --config=race --config=e2e --test_timeout=900)\n"
	if !strings.Contains(string(inventory), line) {
		t.Fatalf("the inventory holds no line %q:\n%s", line, inventory)
	}
}

// A hostgo.json entry whose target no required configuration requests is refused.
func TestTagsRefusesAHostGoEntryNoConfigurationRequests(t *testing.T) {
	root := fixtureRepo(t, nil)
	src := fixtureSources(t, root, fixtureConfigurations, runnerlogQueries, []string{"--config=ci", "--test_timeout=900"})
	stray := darwinVet
	stray.Target = "//packages/envoy:go_vet_nowhere"
	src.hostGo = []hostGoEntry{darwinVet, stray}
	if out, code := runTags(t, src, "-root", root); code != 2 || out != "" {
		t.Fatalf("bazel-tags printed %q and exited %d, want nothing and 2", out, code)
	}
}

// The host-Go target is requested on both runner architectures.
const twoPlatformConfigurations = `{
  "configurations": [
    {"name": "a-arm", "architecture": "arm64", "job": "shard", "command": "test", "flags": ["--test_timeout=900"],
     "pattern_sets": [{"from": "a-arm", "patterns": ["//packages/envoy:go_vet_darwin"]}]},
    {"name": "b-amd64", "architecture": "x86-64", "job": "shard", "command": "test", "flags": ["--test_timeout=900"],
     "pattern_sets": [{"from": "b-amd64", "patterns": ["//packages/envoy:go_vet_darwin"]}]}
  ]
}`

// Platforms and the configuration credited by -list stay in sorted order.
func TestTagsTakesAnEntrysPlatformsInSortedOrder(t *testing.T) {
	root := fixtureRepo(t, map[string]string{drill: plainTag})
	src := fixtureSources(t, root, twoPlatformConfigurations, runnerlogQueries, []string{"--config=ci", "--test_timeout=900"})
	src.hostGo = []hostGoEntry{{
		Target:   vetDarwin,
		Module:   "packages/envoy",
		Packages: []string{"./..."},
		Tags:     [][]string{{"cachedrillneverbuilt"}},
		Tests:    true,
	}}
	listed := filepath.Join(t.TempDir(), "inventory.tsv")
	wantProgress := "bazel-tags: " + vetDarwin + ", host go linux/amd64 -tags=cachedrillneverbuilt\n" +
		"bazel-tags: " + vetDarwin + ", host go linux/arm64 -tags=cachedrillneverbuilt\n"
	wantLine := drill + "\tcachedrillneverbuilt\tb-amd64\t" + vetDarwin + "\thost go ./... linux/amd64 -tags=cachedrillneverbuilt\n"
	for range 20 {
		var out, errs bytes.Buffer
		if code := runWith([]string{"-root", root, "-list", listed}, &out, &errs, src); code != 0 {
			t.Fatalf("bazel-tags exited %d, want 0: %s%s", code, out.String(), errs.String())
		}
		var progress strings.Builder
		for _, line := range strings.SplitAfter(errs.String(), "\n") {
			if strings.Contains(line, ", host go ") {
				progress.WriteString(line)
			}
		}
		if progress.String() != wantProgress {
			t.Fatalf("bazel-tags printed the host go lines\n%s\nwant\n%s", progress.String(), wantProgress)
		}
		inventory, err := os.ReadFile(listed)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(inventory), wantLine) {
			t.Fatalf("the inventory holds no line %q:\n%s", wantLine, inventory)
		}
	}
}

// The committed hostgo.json reads, and names each host go target the required jobs run, the two
// cross vets of packages/envoy/BUILD.bazel among them.
func TestTheHostGoListReads(t *testing.T) {
	entries, err := readHostGo("hostgo.json")
	if err != nil {
		t.Fatal(err)
	}
	targets := map[string]bool{}
	for _, e := range entries {
		targets[e.Target] = true
	}
	for _, want := range []string{
		"//packages/daemon:go_vet_darwin", "//packages/envoy:go_vet_darwin", "//packages/envoy/infra:go_vet_darwin",
		"//packages/daemon:go_vet_e2e", "//packages/envoy:go_vet_modellive_agentloop", "//packages/envoy:go_vet_moto_cipher",
		"//packages/envoy:go_vet_cipher_no_kubernetes", "//packages/envoy:go_vet_cipher_no_google",
		"//packages/envoy:go_vet_cipher_no_github", "//packages/envoy/infra:go_vet_live",
		"//packages/envoy:go_vet_windows", "//packages/envoy:go_vet_freebsd_cipher",
		"//packages/envoy/cmd/cipher:cipher_test",
		"//packages/envoy/scripts:forced_order_test", "//packages/envoy/scripts:forced_order_linked_test",
		"//packages/envoy/scripts:forced_order_v2_15_3_test", "//packages/envoy/scripts:forced_order_v2_10_29_test",
		"//packages/envoy/scripts:forced_order_daemon_test", "//packages/envoy/scripts:forced_order_daemon_v2_15_3_test",
	} {
		if !targets[want] {
			t.Errorf("hostgo.json names no entry of %s", want)
		}
	}
}

// namedTags is the tags the constraints of the module's files name, as go_build_tags.py's first
// set takes them: every name but the platforms' and the toolchain's.
func namedTags(t *testing.T, root, module string) []string {
	t.Helper()
	files, err := walkModule(root, module, newExcluder(root))
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, f := range files {
		for _, name := range strings.FieldsFunc(f.Constraint, func(r rune) bool { return strings.ContainsRune(" !&|()", r) }) {
			if name != "race" {
				seen[name] = true
			}
		}
	}
	tags := make([]string, 0, len(seen))
	for name := range seen {
		tags = append(tags, name)
	}
	slices.Sort(tags)
	return tags
}

// listWithGoBuild lists the files of every package under the entry's module that the context of
// the platform and tags builds, as go list -deps of ./... would (the fixtures import nothing).
func listWithGoBuild(t *testing.T, root string, e hostGoEntry, goos, goarch string, tags []string) []string {
	t.Helper()
	ctx := build.Default
	ctx.GOOS, ctx.GOARCH, ctx.BuildTags, ctx.CgoEnabled = goos, goarch, tags, false
	var files []string
	module := filepath.Join(root, filepath.FromSlash(e.Module))
	err := filepath.WalkDir(module, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if path != module && (d.Name() == "testdata" || strings.HasPrefix(d.Name(), "_")) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(d.Name(), ".go") || (!e.Tests && strings.HasSuffix(d.Name(), "_test.go")) {
			return nil
		}
		if ok, err := ctx.MatchFile(filepath.Dir(path), d.Name()); err != nil {
			return err
		} else if ok {
			files = append(files, path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}
