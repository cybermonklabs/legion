package main

import (
	"archive/tar"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/tools/moves/internal/manifest"
	"github.com/sjawhar/legion/tools/moves/internal/sealedbazel"
	"github.com/sjawhar/legion/tools/moves/internal/testrepo"
	"golang.org/x/mod/modfile"
)

// The inputs of the native clock scenario, each a runfile that the environment variable names by
// its rlocationpath. The repository cache's runfile is the listing of its files, and the Go SDK's
// names the SDK's archive among them.
var nativeClockInputs = []struct{ name, variable string }{
	{"bazel", "NATIVE_CLOCK_BAZEL"},
	{"buildozer", outputBaseBuildozer},
	{"buildifier", outputBaseBuildifier},
	{"the fixture", "NATIVE_CLOCK_FIXTURE"},
	{"the repository cache", "NATIVE_CLOCK_REPOSITORY_CACHE"},
	{"the Go SDK", "NATIVE_CLOCK_GO_SDK"},
	{"the Go modules", "NATIVE_CLOCK_GO_MODULES"},
}

const (
	// nativeClockControl marks a run of this test that only checks its inputs: the prerequisite
	// controls start the test binary again with one input left out.
	nativeClockControl = "NATIVE_CLOCK_CONTROL"
	// nativeClockShard names the importer packages a run builds (nativeClockShardOf); unset, it
	// builds them all and makes the checks of nativeClockChecks too.
	nativeClockShard = "NATIVE_CLOCK_SHARD"
	// nativeClockChecks is the shard whose run applies the maps itself and makes the scenario's
	// checks of the carry and its tree: the prerequisite controls, native Gazelle's whole-tree
	// diff before the first map and after each, the moved packages' names and visibility, the
	// moved and model targets' build, the SDK the build ran and fresh Gazelle's names. It also
	// requires the carried fixture to hold its own carry's trees.
	nativeClockChecks = "cipher"
	// nativeClockCarried names the carried fixture (nativeClockWriteCarried), which the carry
	// action makes once from the same inputs: every other shard builds its importers on it and
	// applies no map, which keeps each shard within its time.
	nativeClockCarried = "NATIVE_CLOCK_CARRIED"
	// nativeClockCarriedOut, set for the carry action alone, is where it writes the carried
	// fixture; that run applies the maps and builds nothing.
	nativeClockCarriedOut = "NATIVE_CLOCK_CARRIED_OUT"
)

// nativeClockCPUsOf is the CPUs shard's nested build hands its actions, and the go commands'
// GOMAXPROCS: four, the test's whole reservation, but two for dispatch, whose many test binaries
// of one package outgrow a CI runner's memory when four build at once.
func nativeClockCPUsOf(shard string) string {
	if shard == "dispatch" {
		return "2"
	}
	return "4"
}

// nativeClockShardOf is the shard that builds importer package pkg: each package is in exactly one,
// so the shards together build every importer the scenario derives. The dispatch shard holds the
// dispatch packages whose path below internal/dispatch starts with a letter up to f, among them
// api and its many test binaries; the rest of them go to other.
func nativeClockShardOf(pkg string) string {
	if rest, under := strings.CutPrefix(pkg, "packages/envoy/internal/dispatch/"); under {
		if rest < "g" {
			return "dispatch"
		}
		return "other"
	}
	for _, shard := range []struct{ name, dir string }{
		{"cipher", "packages/envoy/internal/cipher"},
		{"infra", "packages/envoy/infra"},
	} {
		if pkg == shard.dir || strings.HasPrefix(pkg, shard.dir+"/") {
			return shard.name
		}
	}
	return "other"
}

// TestNativeClockBuild is the native clock scenario (tools/moves/README.md, "Native clock build")
// on the whole tree of cybermonklabs/legion#6877's head, with that tree's own Bazel, which reads
// no network: the root-module map and the move of the clock closure, each applied by the built
// CLI, leave the tree as native Gazelle writes it, and that Bazel builds every Go target of the
// moved packages and of untouched model, and every Go target of each importer package of a moved
// package that the run's shard holds. The shard nativeClockChecks makes the checks; every shard's
// nested Bazel downloads nothing.
func TestNativeClockBuild(t *testing.T) {
	runfiles, missing := map[string]string{}, []string{}
	for _, input := range nativeClockInputs {
		if value := os.Getenv(input.variable); value != "" && os.Getenv("TEST_SRCDIR") != "" {
			runfiles[input.name] = filepath.Join(os.Getenv("TEST_SRCDIR"), value)
		} else {
			missing = append(missing, input.name)
		}
	}
	if _, err := exec.LookPath("git"); err != nil {
		missing = append(missing, "git")
	}
	shard, carryOut := os.Getenv(nativeClockShard), os.Getenv(nativeClockCarriedOut)
	var carried string
	if value := os.Getenv(nativeClockCarried); value != "" {
		carried = filepath.Join(os.Getenv("TEST_SRCDIR"), value)
	} else if shard != "" && carryOut == "" {
		missing = append(missing, "the carried fixture")
	}
	if len(runfiles) == 0 && os.Getenv(nativeClockControl) == "" {
		t.Skip("run //tools/moves/cmd/legion-carry:native_clock_*_test, which gives this test its Bazel, fixture, repository cache, Go SDK and modules, buildozer and buildifier")
	}
	for _, name := range missing {
		t.Errorf("native clock requires %s", name)
	}
	if len(missing) > 0 || os.Getenv(nativeClockControl) != "" {
		t.FailNow()
	}
	checks := carryOut == "" && (shard == "" || shard == nativeClockChecks)
	applies := checks || carryOut != ""
	cpus := nativeClockCPUsOf(shard)
	if checks {
		nativeClockPrerequisiteControls(t)
	}
	start := time.Now()
	stage := func(name string) {
		t.Logf("%s: %s after the scenario's start", name, time.Since(start).Round(time.Second))
	}

	out := filepath.Join(os.Getenv("TEST_UNDECLARED_OUTPUTS_DIR"), "native-clock")
	work := t.TempDir()
	// The carry runs go with GOFLAGS empty, so the module cache it fills is read-only.
	t.Cleanup(func() { nativeClockWritable(t, filepath.Join(work, "go-mod-cache")) })
	declaredCache := filepath.Join(filepath.Dir(runfiles["the repository cache"]), "repository-cache")
	sdk := filepath.Join(declaredCache, strings.TrimSpace(testrepo.Read(t, filepath.Dir(runfiles["the Go SDK"]), filepath.Base(runfiles["the Go SDK"]))))
	sealedbazel.Unpack(t, sdk, filepath.Join(work, "go-sdk"))
	fixture := filepath.Join(work, "fixture")
	sealedbazel.Unpack(t, runfiles["the fixture"], fixture)
	// The carry's go commands, go mod tidy among them, run the fixture's own Go.
	t.Setenv("PATH", filepath.Join(work, "go-sdk", "go", "bin")+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("GOROOT", "")
	cache := sealedbazel.Setup(t, work, sealedbazel.Inputs{
		Bazel: runfiles["bazel"], Buildozer: runfiles["buildozer"], Buildifier: runfiles["buildifier"],
		RepositoryCache: runfiles["the repository cache"], Modules: runfiles["the Go modules"], CPUs: cpus,
	})
	modules := "file://" + runfiles["the Go modules"]
	t.Setenv(bazelGraphSource, filepath.Join(fixture, "fixture.git"))
	for name, value := range map[string]string{"GOPROXY": modules, "GOSUMDB": "off", "GOWORK": "off", "GOTOOLCHAIN": "local", "GOENV": "off",
		"GOFLAGS": "-modcacherw -p=" + cpus, "GOMAXPROCS": cpus, "GOMODCACHE": filepath.Join(work, "go-mod-cache"), "GOCACHE": filepath.Join(work, "go-cache")} {
		t.Setenv(name, value)
	}
	cached := sealedbazel.Cached(t, cache)

	const model = "packages/envoy/internal/dispatch/model"
	old := []string{"packages/envoy/internal/clock", "packages/envoy/internal/clock/clocktest", "packages/envoy/internal/testwait", "packages/envoy/internal/logtest"}
	moved := []string{"internal/clock", "internal/clock/clocktest", "internal/testkit/testwait", "internal/testkit/logtest"}
	var c *nativeCheckout
	var base, head string
	var names []string
	if applies {
		c = newNative(t)
	} else {
		c, base, head = nativeClockCarriedCheckout(t, carried)
	}
	t.Cleanup(func() { nativeClockSnapshot(t, c, out, "final") })
	nativeClockSnapshot(t, c, out, "source")
	code, backend, stderr := c.bazel("info", "release", "output_base", "repository_cache")
	if code != 0 {
		t.Fatalf("bazel info release output_base repository_cache in the fixture: exit %d\n%s", code, tail(stderr))
	}
	pinned := strings.TrimSpace(testrepo.Read(t, c.dir, ".bazelversion"))
	if !slices.Contains(strings.Split(backend, "\n"), "release: release "+pinned) {
		t.Fatalf("the declared Bazel is not the fixture's .bazelversion %s:\n%s", pinned, backend)
	}
	if !strings.Contains(backend, "repository_cache: "+cache+"\n") {
		t.Fatalf("the nested Bazel's repository cache is not the declared one, %s:\n%s", cache, backend)
	}
	nativeClockWrite(t, filepath.Join(out, "native-bazel.txt"), []byte(backend))
	if applies {
		if got := testrepo.Git(t, c.dir, "rev-parse", "HEAD", "HEAD^{tree}"); got != bazelGraph+"\nc087f3433b31a19255e02bfdd625106ca2c80292" {
			t.Fatalf("fixture is not the complete pinned tree: %s", got)
		}
		if checks {
			c.requireGazelleClean(t)
			stage("the fixture is as Gazelle writes it")
		}

		// The root is the composed module_merge and patch map, with no bazel_format, applied once by
		// the CLI to the kind-only map's commit, and it must equal the kind output plus the
		// configuration diff recorded over it.
		root := c.rootModule(t, false)
		prepared := testrepo.Git(t, c.dir, "rev-parse", "HEAD")
		diffPath := manifest.RegistryDir + "/" + root.ID + "/" + root.Patches[0]
		code, diff, stderr := nativeRun(c.dir, "git", "show", prepared+":"+diffPath)
		if code != 0 {
			t.Fatalf("read the recorded configuration diff: exit %d\n%s", code, stderr)
		}
		testrepo.Git(t, c.dir, "reset", "-q", "--hard", prepared+"^")
		c.commitMap(t, root, map[string]string{diffPath: diff}, "composed root-module map")
		nativeClockMap(t, c, out, root)
		patchCLI(t, c.dir, c.bin, 0, "apply", "-C", c.dir, root.ID)
		rootOutput := testrepo.Commit(t, c.dir, nil, nil, "root module (legion-carry apply)")
		if code, stat, stderr := nativeRun(c.dir, "git", "diff", "--stat", "--exit-code", prepared, rootOutput, "--", ".", ":(exclude)"+manifest.RegistryDir); code != 0 {
			t.Fatalf("the composed CLI root differs from the kind output plus its recorded diff: exit %d\n%s%s", code, stat, stderr)
		}
		nativeClockSnapshot(t, c, out, "root-module")
		if checks {
			c.requireGazelleClean(t)
			stage("the root module is as Gazelle writes it")
		} else {
			stage("the root module is applied")
		}

		var modelRules string
		if checks {
			for _, pkg := range old {
				names = append(names, c.print(t, "//"+pkg+":all", "kind name"))
			}
			modelRules = c.print(t, "//"+model+":all", "kind name visibility")
		}
		m := manifest.Manifest{ID: "20261208160000-clock-closure", Kind: manifest.FileRename,
			Sources: []string{old[0], old[2], old[3]}, Destinations: []string{moved[0], moved[2], moved[3]},
			Reads: []string{"**/*.go"}, NonGoTargets: []string{"**/BUILD.bazel", "**/*.bzl"},
			Writes: []string{"**/*.go", "**/BUILD.bazel", "**/*.bzl"}, BazelFormat: true}
		c.commitMap(t, m, nil, "clock closure map")
		base = testrepo.Git(t, c.dir, "rev-parse", "HEAD")
		nativeClockMap(t, c, out, m)
		patchCLI(t, c.dir, c.bin, 0, "apply", "-C", c.dir, m.ID)
		head = testrepo.Commit(t, c.dir, nil, nil, "clock closure output")
		nativeClockSnapshot(t, c, out, "move-output")
		if checks {
			for i, pkg := range moved {
				if got := c.print(t, "//"+pkg+":all", "kind name"); got != names[i] {
					t.Errorf("%s's names changed:\n%s\nwere:\n%s", pkg, got, names[i])
				}
				libs := lines(c.print(t, "//"+pkg+":all", "kind name visibility"), "go_library ")
				if len(libs) == 0 || slices.ContainsFunc(libs, func(s string) bool { return !strings.HasSuffix(s, " [//:__subpackages__]") }) {
					t.Errorf("%s does not have root-internal visibility: %q", pkg, libs)
				}
			}
			if got := c.print(t, "//"+model+":all", "kind name visibility"); got != modelRules || !strings.Contains(got, "go_library model [//packages/envoy:__subpackages__]") {
				t.Errorf("untouched model's rules changed:\n%s\nwere:\n%s", got, modelRules)
			}
		}
		added, deleted := 0, 0
		for line := range strings.Lines(testrepo.Git(t, c.dir, "diff", "--name-status", "--no-renames", base, head)) {
			status, path, _ := strings.Cut(strings.TrimSpace(line), "\t")
			var roots []string
			switch status {
			case "A":
				added++
				roots = m.Destinations
			case "D":
				deleted++
				roots = m.Sources
			default:
				continue
			}
			if !slices.ContainsFunc(roots, func(root string) bool { return strings.HasPrefix(path, root+"/") }) {
				t.Errorf("clock map added or deleted a path outside its three roots: %s", line)
			}
		}
		if added == 0 || deleted == 0 {
			t.Fatal("clock map did not move the three roots")
		}
		for _, file := range strings.Fields(testrepo.Git(t, c.dir, "diff", "--name-only", "--no-renames", "--diff-filter=M", base, head, "--", ":(glob)**/BUILD.bazel", ":(glob)**/*.bzl")) {
			for line := range strings.Lines(testrepo.Git(t, c.dir, "diff", "-U0", base, head, "--", file)) {
				if (strings.HasPrefix(line, "+") || strings.HasPrefix(line, "-")) && !strings.HasPrefix(line, "+++") && !strings.HasPrefix(line, "---") && strings.Contains(line, "visibility") {
					t.Errorf("visibility changed outside moved packages: %s: %s", file, line)
				}
			}
		}
		if checks {
			c.requireGazelleClean(t)
			stage("the clock move is as Gazelle writes it")
		} else {
			stage("the clock move is applied")
		}
		if carryOut != "" {
			nativeClockWriteCarried(t, c, base, head, carryOut)
			nativeClockRequireNoDownload(t, cache, cached)
			return
		}
		if carried != "" {
			if side, path := nativeClockCarriedDifference(t, c, carried, base, head); path != "" {
				t.Fatalf("the carried fixture, which the other shards build on, is not this run's carry: its %s differs at %s", side, path)
			}
			t.Logf("the carried fixture holds this run's carry: the same trees of the clock move's map commit and its output")
		}
	}

	// The importers: the packages of the one-deep reverse dependencies of the moved packages and
	// the directories of the changed Go files, less the moved packages; then every
	// go_library, go_test and go_binary rule of those packages.
	rdeps := nativeClockQuery(t, c, "rdeps(//..., set("+strings.Join(nativeClockPatterns(moved), " ")+"), 1)")
	dirs := map[string]bool{}
	for _, label := range strings.Fields(rdeps) {
		if strings.HasPrefix(label, "//") {
			pkg, _, _ := strings.Cut(strings.TrimPrefix(label, "//"), ":")
			dirs[pkg] = true
		}
	}
	changed := map[string]bool{}
	var emptied []string
	for _, file := range strings.Fields(testrepo.Git(t, c.dir, "diff", "--name-only", "--no-renames", base, head, "--", "*.go")) {
		dir := filepath.ToSlash(filepath.Dir(file))
		if info, err := os.Stat(filepath.Join(c.dir, dir)); err == nil && info.IsDir() {
			dirs[dir] = true
			changed[dir] = true
		} else if os.IsNotExist(err) {
			emptied = append(emptied, dir)
		} else {
			t.Fatalf("changed Go directory %s: %v", dir, err)
		}
	}
	var importers, built []string
	for dir := range dirs {
		if !slices.Contains(moved, dir) {
			importers = append(importers, dir)
			if shard == "" || nativeClockShardOf(dir) == shard {
				built = append(built, dir)
			}
		}
	}
	slices.Sort(importers)
	slices.Sort(built)
	slices.Sort(emptied)
	nativeClockWrite(t, filepath.Join(out, "targets", "importer-rdeps.txt"), []byte(rdeps))
	nativeClockWrite(t, filepath.Join(out, "targets", "changed-go-directories.txt"), []byte(strings.Join(slices.Sorted(maps.Keys(changed)), "\n")+"\n"))
	nativeClockWrite(t, filepath.Join(out, "targets", "emptied-go-directories.txt"), []byte(strings.Join(slices.Compact(emptied), "\n")+"\n"))
	nativeClockWrite(t, filepath.Join(out, "targets", "importer-packages.txt"), []byte(strings.Join(importers, "\n")+"\n"))
	if len(importers) == 0 {
		t.Fatal("incomplete derivation: the native query found no importer package of the moved packages")
	}
	movedAndModel := append(slices.Clone(moved), model)
	var buildMoved []string
	if checks {
		buildMoved = movedAndModel
	}
	// The sets are derived from this transformed tree; the counts of the frozen clock proof on the
	// same pinned tree are a baseline, logged beside each derived count and not a gate.
	for _, group := range []struct {
		name           string
		pkgs, built    []string
		baseline       int
		requireTargets bool
	}{
		{"moved-and-model", movedAndModel, buildMoved, 10, true},
		{"importers", importers, built, 300, false},
	} {
		targets := strings.Fields(nativeClockQuery(t, c, `kind("go_(library|test|binary) rule", set(`+strings.Join(nativeClockPatterns(group.pkgs), " ")+"))"))
		slices.Sort(targets)
		var build []string
		byPackage := map[string]int{}
		for _, pkg := range group.pkgs {
			byPackage[pkg] = 0
		}
		for _, label := range targets {
			pkg, _, _ := strings.Cut(strings.TrimPrefix(label, "//"), ":")
			byPackage[pkg]++
			if slices.Contains(group.built, pkg) {
				build = append(build, label)
			}
		}
		if len(targets) == 0 {
			t.Fatalf("incomplete derivation: the native query gave %s no Go target", group.name)
		}
		for pkg, n := range byPackage {
			if group.requireTargets && n == 0 {
				t.Fatalf("incomplete derivation: %s has no Go target", pkg)
			}
		}
		t.Logf("%s: the transformed tree derives %d Go targets of %d packages (the frozen clock proof's baseline: %d); this run builds %d of them, of %d packages (shard %q)",
			group.name, len(targets), len(group.pkgs), group.baseline, len(build), len(group.built), shard)
		patternFile := filepath.Join(out, "targets", "clock-build-"+group.name+".txt")
		bep := filepath.Join(out, "clock-build-"+group.name+".bep.json")
		nativeClockWrite(t, filepath.Join(out, "targets", "derived-"+group.name+".txt"), []byte(strings.Join(targets, "\n")+"\n"))
		nativeClockWrite(t, patternFile, []byte(strings.Join(build, "\n")+"\n"))
		if len(build) == 0 {
			continue
		}
		if code, stdout, stderr := c.bazel("build", "--keep_going", "--target_pattern_file="+patternFile, "--build_event_json_file="+bep); code != 0 {
			t.Fatalf("bazel build of the %s: exit %d\n%s\n%s", group.name, code, stdout, tail(stderr))
		}
		nativeClockRequireBuilt(t, bep, build)
		stage("the " + group.name + " are built")
	}

	if checks {
		// The native SDK the build ran is the fixture's own: the version of its go.mod, for this
		// machine.
		code, outputBase, stderr := c.bazel("info", "output_base")
		if code != 0 {
			t.Fatalf("locate native SDK: exit %d: %s", code, stderr)
		}
		sdks, err := filepath.Glob(filepath.Join(strings.TrimSpace(outputBase), "external", "*", "bin", "go"))
		if err != nil {
			t.Fatal(err)
		}
		module, err := modfile.Parse("go.mod", []byte(testrepo.Read(t, c.dir, "go.mod")), nil)
		if err != nil || module.Go == nil {
			t.Fatalf("read native SDK selection from the fixture go.mod: %v", err)
		}
		want := "go version go" + module.Go.Version + " " + runtime.GOOS + "/" + runtime.GOARCH
		var selected []string
		for _, sdk := range sdks {
			if _, version, _ := nativeRun(c.dir, sdk, "version"); strings.TrimSpace(version) == want {
				selected = append(selected, sdk)
			}
		}
		if len(selected) == 0 {
			t.Fatalf("no loaded native SDK is the fixture's %s; inspected %q", want, sdks)
		}
		nativeClockWrite(t, filepath.Join(out, "native-sdk.txt"), []byte(strings.Join(selected, "\n")+"\n"))

		// Every moved package's names against a fresh native Gazelle generation, then exactly the
		// CLI's output back.
		for _, pkg := range moved {
			if err := os.Remove(filepath.Join(c.dir, pkg, "BUILD.bazel")); err != nil {
				t.Fatal(err)
			}
		}
		if code, stdout, stderr := c.bazel(append([]string{"run", "//:gazelle", "--"}, moved...)...); code != 0 {
			t.Fatalf("bazel run //:gazelle of the moved packages: exit %d\n%s\n%s", code, stdout, tail(stderr))
		}
		for i, pkg := range moved {
			if got := lines(c.print(t, "//"+pkg+":all", "kind name"), "go_"); !slices.Equal(got, lines(names[i], "go_")) {
				t.Errorf("%s's names differ from fresh native Gazelle: %q", pkg, got)
			}
		}
		nativeClockSnapshot(t, c, out, "fresh-gazelle")
		testrepo.Git(t, c.dir, append([]string{"restore", "--source=" + head, "--worktree", "--"}, nativeClockBuildFiles(moved)...)...)
		c.requireGazelleClean(t)
		stage("fresh Gazelle gives the moved packages their names")
	}

	nativeClockRequireNoDownload(t, cache, cached)
}

// nativeClockRequireNoDownload requires the repository cache at cache to hold the files cached
// alone: the nested Bazel downloaded nothing.
func nativeClockRequireNoDownload(t *testing.T, cache string, cached []string) {
	t.Helper()
	if added := slices.DeleteFunc(sealedbazel.Cached(t, cache), func(f string) bool { return slices.Contains(cached, f) }); len(added) > 0 {
		t.Fatalf("the nested Bazel downloaded into its repository cache: %q", added)
	}
	t.Logf("the nested Bazel downloaded nothing: its repository cache holds the %d files it was given", len(cached))
}

// The carried fixture of the same trees has the same bytes, and the checks shard's comparison
// finds no difference with the carry that made it; with one file of the carry's output changed,
// the comparison names that file.
func TestNativeClockCarriedFixture(t *testing.T) {
	testrepo.Isolate(t)
	dir := testrepo.Init(t, map[string]string{"model/model.go": "package model\n", "clock/clock.go": "package clock\n"})
	base := testrepo.Git(t, dir, "rev-parse", "HEAD")
	head := testrepo.Commit(t, dir, map[string]string{"internal/clock/clock.go": "package clock\n"}, []string{"clock/clock.go"}, "the move")
	c := &nativeCheckout{dir: dir}
	var digests []string
	var carried string
	for range 2 {
		carried = filepath.Join(t.TempDir(), "carried.tar")
		nativeClockWriteCarried(t, c, base, head, carried)
		digests = append(digests, testrepo.Git(t, dir, "hash-object", carried))
	}
	if digests[0] != digests[1] {
		t.Fatalf("two carried fixtures of the same trees differ: %s and %s", digests[0], digests[1])
	}
	if side, path := nativeClockCarriedDifference(t, c, carried, base, head); path != "" {
		t.Fatalf("the carried fixture differs from the carry that made it: its %s at %s", side, path)
	}
	testrepo.Git(t, dir, "checkout", "-q", head)
	other := testrepo.Commit(t, dir, map[string]string{"model/model.go": "package model // changed\n"}, nil, "another output")
	if side, path := nativeClockCarriedDifference(t, c, carried, base, other); side != "head" || path != "model/model.go" {
		t.Fatalf("the comparison with an output that differs in model/model.go = %q, %q; want head, model/model.go", side, path)
	}
}

// nativeClockWriteCarried writes to out the carried fixture: a tar of a bare git repository whose
// branches base and head hold the trees of base, the clock move's map commit, and head, its
// output, in commits of a fixed author, date and message. The same trees give the same bytes, so
// Bazel's cache answers the shards that build on it while the carry's inputs are unchanged.
func nativeClockWriteCarried(t *testing.T, c *nativeCheckout, base, head, out string) {
	t.Helper()
	commit := func(tree string, parents ...string) string {
		args := []string{"-C", c.dir, "commit-tree", tree, "-m", "native clock carry"}
		for _, p := range parents {
			args = append(args, "-p", p)
		}
		cmd := exec.Command("git", args...)
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=native clock", "GIT_AUTHOR_EMAIL=native-clock@example.invalid", "GIT_AUTHOR_DATE=@0 +0000",
			"GIT_COMMITTER_NAME=native clock", "GIT_COMMITTER_EMAIL=native-clock@example.invalid", "GIT_COMMITTER_DATE=@0 +0000")
		id, err := cmd.Output()
		if err != nil {
			t.Fatalf("git commit-tree %s: %v", tree, err)
		}
		return strings.TrimSpace(string(id))
	}
	carriedBase := commit(base + "^{tree}")
	carriedHead := commit(head+"^{tree}", carriedBase)
	parent := t.TempDir()
	repo := filepath.Join(parent, "carried.git")
	testrepo.Git(t, parent, "init", "-q", "--bare", "--template=", repo)
	testrepo.Git(t, c.dir, "push", "-q", repo, carriedBase+":refs/heads/base", carriedHead+":refs/heads/head")
	testrepo.Git(t, repo, "-c", "pack.threads=1", "-c", "repack.writeBitmaps=false", "repack", "-a", "-d", "-f", "-q")
	nativeClockTar(t, parent, "carried.git", out)
	t.Logf("the carried fixture holds the clock move's map commit %s and its output %s", carriedBase, carriedHead)
}

// nativeClockTar writes to out a tar of dir's entry name, its entries in lexical order with no
// time, owner or group, so the same files give the same bytes.
func nativeClockTar(t *testing.T, dir, name, out string) {
	t.Helper()
	file, err := os.Create(out)
	if err != nil {
		t.Fatal(err)
	}
	writer := tar.NewWriter(file)
	err = filepath.WalkDir(filepath.Join(dir, name), func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		header, err := tar.FileInfoHeader(info, "")
		if err != nil {
			return err
		}
		header.Name, header.Uid, header.Gid, header.Uname, header.Gname = filepath.ToSlash(rel), 0, 0, "", ""
		header.ModTime, header.AccessTime, header.ChangeTime = time.Time{}, time.Time{}, time.Time{}
		header.Format = tar.FormatPAX
		if d.IsDir() {
			header.Name += "/"
		}
		if err := writer.WriteHeader(header); err != nil || !info.Mode().IsRegular() {
			return err
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		_, err = writer.Write(data)
		return err
	})
	if err := errors.Join(err, writer.Close(), file.Close()); err != nil {
		t.Fatal(err)
	}
}

// nativeClockCarriedCheckout checks out the head of the carried fixture at carried, for a shard
// that builds on it, and returns the checkout with the clock move's map commit and its output.
func nativeClockCarriedCheckout(t *testing.T, carried string) (*nativeCheckout, string, string) {
	t.Helper()
	dropPodEnvironment(t)
	testrepo.Isolate(t)
	parent := t.TempDir()
	sealedbazel.Unpack(t, carried, parent)
	dir := filepath.Join(parent, "legion")
	testrepo.Git(t, parent, "init", "-q", "-b", "main", dir)
	testrepo.Git(t, dir, "fetch", "-q", "--no-tags", filepath.Join(parent, "carried.git"), "refs/heads/base:refs/heads/base", "refs/heads/head:refs/heads/head")
	testrepo.Git(t, dir, "checkout", "-q", "-B", "main", "head")
	c := &nativeCheckout{dir: dir, outputBase: filepath.Join(parent, "output-base")}
	t.Cleanup(func() {
		if !c.started {
			return
		}
		if code, _, stderr := c.bazel("clean", "--expunge"); code != 0 {
			t.Errorf("bazel clean --expunge in the test's checkout: exit %d\n%s", code, stderr)
		}
	})
	return c, testrepo.Git(t, dir, "rev-parse", "base"), testrepo.Git(t, dir, "rev-parse", "head")
}

// nativeClockCarriedDifference compares the carried fixture at carried with this run's own carry
// in c, base and head, by their trees' content: it returns the side, base or head, and the first
// path at which they differ, and an empty path where the trees are the same.
func nativeClockCarriedDifference(t *testing.T, c *nativeCheckout, carried, base, head string) (string, string) {
	t.Helper()
	parent := t.TempDir()
	sealedbazel.Unpack(t, carried, parent)
	testrepo.Git(t, c.dir, "fetch", "-q", "--no-tags", filepath.Join(parent, "carried.git"), "+refs/heads/base:refs/carried/base", "+refs/heads/head:refs/carried/head")
	for _, side := range []struct{ name, own string }{{"base", base}, {"head", head}} {
		if paths := strings.Fields(testrepo.Git(t, c.dir, "diff", "--name-only", "--no-renames", side.own, "refs/carried/"+side.name)); len(paths) > 0 {
			return side.name, paths[0]
		}
	}
	return "", ""
}

// nativeClockPrerequisiteControls runs this test again once for each input, with that input left
// out, and requires each run to fail naming the input it lacks, before anything is built.
func nativeClockPrerequisiteControls(t *testing.T) {
	t.Helper()
	for _, input := range nativeClockInputs {
		cmd := exec.Command(os.Args[0], "-test.run", "^TestNativeClockBuild$", "-test.v")
		for _, kv := range os.Environ() {
			if !strings.HasPrefix(kv, input.variable+"=") {
				cmd.Env = append(cmd.Env, kv)
			}
		}
		cmd.Env = append(cmd.Env, nativeClockControl+"=1")
		output, err := cmd.CombinedOutput()
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ExitCode() != 1 || !strings.Contains(string(output), "native clock requires "+input.name+"\n") {
			t.Fatalf("prerequisite control: without %s (%s) the test must fail naming it: %v\n%s", input.name, input.variable, err, output)
		}
		t.Logf("prerequisite control: without %s, the test fails naming it", input.name)
	}
}

// nativeClockWritable gives every directory under dir its owner's write bit, so that its files can
// be removed.
func nativeClockWritable(t *testing.T, dir string) {
	t.Helper()
	err := filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err == nil && d.IsDir() {
			err = os.Chmod(p, 0o755)
		}
		return err
	})
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		t.Error(err)
	}
}

// nativeClockRequireBuilt fails unless the native build's own event stream reports each derived
// target completed successfully with no aspect, so an absent target cannot pass.
func nativeClockRequireBuilt(t *testing.T, bep string, targets []string) {
	t.Helper()
	file, err := os.Open(bep)
	if err != nil {
		t.Fatalf("read the native build's events: %v", err)
	}
	defer file.Close()
	built := map[string]bool{}
	decoder := json.NewDecoder(file)
	for {
		var event struct {
			ID struct {
				TargetCompleted *struct {
					Label  string `json:"label"`
					Aspect string `json:"aspect"`
				} `json:"targetCompleted"`
			} `json:"id"`
			Completed *struct {
				Success bool `json:"success"`
			} `json:"completed"`
		}
		if err := decoder.Decode(&event); err == io.EOF {
			break
		} else if err != nil {
			t.Fatalf("read the native build's events %s: %v", bep, err)
		}
		if event.ID.TargetCompleted != nil && event.ID.TargetCompleted.Aspect == "" && event.Completed != nil && event.Completed.Success {
			built[strings.TrimLeft(event.ID.TargetCompleted.Label, "@")] = true
		}
	}
	var absent []string
	for _, target := range targets {
		if !built[target] {
			absent = append(absent, target)
		}
	}
	if len(absent) > 0 {
		t.Fatalf("the native build's events %s report no successful completion of %d derived targets: %q", bep, len(absent), absent)
	}
}

func nativeClockPatterns(pkgs []string) []string {
	patterns := make([]string, len(pkgs))
	for i, pkg := range pkgs {
		patterns[i] = "//" + pkg + ":all"
	}
	return patterns
}

func nativeClockBuildFiles(pkgs []string) []string {
	files := make([]string, len(pkgs))
	for i, pkg := range pkgs {
		files[i] = pkg + "/BUILD.bazel"
	}
	return files
}

func nativeClockQuery(t *testing.T, c *nativeCheckout, expr string) string {
	t.Helper()
	code, stdout, stderr := c.bazel("query", expr, "--output=label")
	if code != 0 {
		t.Fatalf("native query %s: exit %d\n%s", expr, code, tail(stderr))
	}
	return stdout
}

func nativeClockWrite(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

// nativeClockMap keeps the map m and its patches among the run's evidence.
func nativeClockMap(t *testing.T, c *nativeCheckout, out string, m manifest.Manifest) {
	t.Helper()
	for _, file := range append([]string{"manifest.json"}, m.Patches...) {
		nativeClockWrite(t, filepath.Join(out, "maps", m.ID, file), []byte(testrepo.Read(t, c.dir, manifest.RegistryDir+"/"+m.ID+"/"+file)))
	}
}

// nativeClockSnapshot keeps the checkout's commit, index, status and Bazel and Go configuration at
// one stage of the run among its evidence.
func nativeClockSnapshot(t *testing.T, c *nativeCheckout, out, stage string) {
	t.Helper()
	dir := filepath.Join(out, "states", stage)
	for name, args := range map[string][]string{
		"identity.txt":   {"rev-parse", "HEAD", "HEAD^{tree}"},
		"index-tree.txt": {"write-tree"},
		"status.txt":     {"status", "--porcelain=v1", "--untracked-files=all"},
		"generated.diff": {"diff", "--binary", "--full-index", "HEAD"},
	} {
		code, stdout, stderr := nativeRun(c.dir, "git", args...)
		if code != 0 {
			t.Errorf("record %s/%s: exit %d: %s", stage, name, code, stderr)
		}
		nativeClockWrite(t, filepath.Join(dir, name), []byte(stdout))
	}
	for _, file := range []string{".bazelrc", ".bazelversion", "MODULE.bazel", "MODULE.bazel.lock", "BUILD.bazel", "go.mod", "go.sum", "go.work", "go.work.sum"} {
		data, err := os.ReadFile(filepath.Join(c.dir, file))
		if os.IsNotExist(err) {
			nativeClockWrite(t, filepath.Join(dir, file+".absent"), nil)
			continue
		}
		if err != nil {
			t.Errorf("record %s/%s: %v", stage, file, err)
			continue
		}
		nativeClockWrite(t, filepath.Join(dir, file), data)
	}
}
