package main

import (
	"archive/tar"
	"bufio"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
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
	// builds them all.
	nativeClockShard = "NATIVE_CLOCK_SHARD"
	// nativeClockCPUs is the CPUs the nested build runs on, the test target's cpu tag.
	nativeClockCPUs = "2"
)

// nativeClockShardOf is the shard that builds importer package pkg: each package is in exactly one,
// so the shards together build every importer the scenario derives. The dispatch packages build
// in two shards, split at the first letter of the path below internal/dispatch: in one, they take
// most of a large test's 900 s on a CI runner.
func nativeClockShardOf(pkg string) string {
	const dispatch = "packages/envoy/internal/dispatch"
	if rest, under := strings.CutPrefix(pkg, dispatch+"/"); under || pkg == dispatch {
		if rest < "g" {
			return "dispatch-a-f"
		}
		return "dispatch-g-z"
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
// package that the run's shard holds.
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
	if len(runfiles) == 0 && os.Getenv(nativeClockControl) == "" {
		t.Skip("run //tools/moves/cmd/legion-carry:native_clock_*_test, which gives this test its Bazel, fixture, repository cache, Go SDK and modules, buildozer and buildifier")
	}
	for _, name := range missing {
		t.Errorf("native clock requires %s", name)
	}
	if len(missing) > 0 || os.Getenv(nativeClockControl) != "" {
		t.FailNow()
	}
	nativeClockPrerequisiteControls(t)
	start := time.Now()
	stage := func(name string) {
		t.Logf("%s: %s after the scenario's start", name, time.Since(start).Round(time.Second))
	}

	out := filepath.Join(os.Getenv("TEST_UNDECLARED_OUTPUTS_DIR"), "native-clock")
	work := t.TempDir()
	// The carry runs go with GOFLAGS empty, so the module cache it fills is read-only.
	t.Cleanup(func() { nativeClockWritable(t, filepath.Join(work, "go-mod-cache")) })
	cache := filepath.Join(work, "repository-cache")
	nativeClockRepositoryCache(t, runfiles["the repository cache"], cache)
	declaredCache := filepath.Join(filepath.Dir(runfiles["the repository cache"]), "repository-cache")
	sdk := filepath.Join(declaredCache, strings.TrimSpace(testrepo.Read(t, filepath.Dir(runfiles["the Go SDK"]), filepath.Base(runfiles["the Go SDK"]))))
	nativeClockExtract(t, sdk, filepath.Join(work, "go-sdk"))
	fixture := filepath.Join(work, "fixture")
	nativeClockExtract(t, runfiles["the fixture"], fixture)
	tools := filepath.Join(work, "tools")
	if err := os.MkdirAll(tools, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, program := range []string{"bazel", "buildozer", "buildifier"} {
		if err := os.Symlink(runfiles[program], filepath.Join(tools, program)); err != nil {
			t.Fatal(err)
		}
	}
	// The carry's go commands, go mod tidy among them, run the fixture's own Go.
	t.Setenv("PATH", strings.Join([]string{tools, filepath.Join(work, "go-sdk", "go", "bin"), os.Getenv("PATH")}, string(os.PathListSeparator)))
	t.Setenv("GOROOT", "")
	modules := "file://" + runfiles["the Go modules"]
	// The fixture's @bun_deps runs bun install against npm's registry. No Go target of the
	// scenario reads an npm package, and the query loads the repository only for the
	// package.json label of the Bun tests, so a repository that exports that one file stands in.
	bunDeps := filepath.Join(work, "bun-deps")
	testrepo.Write(t, bunDeps, map[string]string{
		"REPO.bazel":   "",
		"BUILD.bazel":  "exports_files([\"package.json\"], visibility = [\"//visibility:public\"])\n",
		"package.json": "{}\n",
	})
	home := filepath.Join(work, "home")
	testrepo.Write(t, home, map[string]string{".bazelrc": strings.Join([]string{
		"startup --host_jvm_args=-Xmx3g",
		"common --repository_cache=" + cache,
		"common --repo_env=GOPROXY=" + modules,
		"common --repo_env=GOSUMDB=off",
		"common --override_repository=bun_deps=" + bunDeps,
		// A download the cache cannot answer fails, naming its URL, also where the network is
		// open.
		"common --repository_disable_download",
		// http_archive keys a download in the repository cache by its URLs as well as by its
		// digest, unless this variable is 0 (@bazel_tools//tools/build_defs/repo:cache.bzl,
		// get_default_canonical_id), and the declared cache holds each file by its digest alone.
		"common --repo_env=BAZEL_HTTP_RULES_URLS_AS_DEFAULT_CANONICAL_ID=0",
		"build --local_resources=cpu=" + nativeClockCPUs,
		// The carry runs Gazelle in a scratch checkout of its own, as tools/moves/README.md says,
		// whose Bazel then reuses the Gazelle the fixture's checkout built.
		"build --disk_cache=" + filepath.Join(work, "disk-cache"),
		"",
	}, "\n")})
	t.Setenv("HOME", home)
	t.Setenv(bazelGraphSource, filepath.Join(fixture, "fixture.git"))
	for name, value := range map[string]string{"GOPROXY": modules, "GOSUMDB": "off", "GOWORK": "off", "GOTOOLCHAIN": "local", "GOENV": "off",
		"GOFLAGS": "-modcacherw -p=" + nativeClockCPUs, "GOMAXPROCS": nativeClockCPUs, "GOMODCACHE": filepath.Join(work, "go-mod-cache"), "GOCACHE": filepath.Join(work, "go-cache")} {
		t.Setenv(name, value)
	}
	cached := nativeClockCached(t, cache)

	c := newNative(t)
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
	if got := testrepo.Git(t, c.dir, "rev-parse", "HEAD", "HEAD^{tree}"); got != bazelGraph+"\nc087f3433b31a19255e02bfdd625106ca2c80292" {
		t.Fatalf("fixture is not the complete pinned tree: %s", got)
	}
	c.requireGazelleClean(t)
	stage("the fixture is as Gazelle writes it")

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
	c.requireGazelleClean(t)
	stage("the root module is as Gazelle writes it")

	const model = "packages/envoy/internal/dispatch/model"
	old := []string{"packages/envoy/internal/clock", "packages/envoy/internal/clock/clocktest", "packages/envoy/internal/testwait", "packages/envoy/internal/logtest"}
	moved := []string{"internal/clock", "internal/clock/clocktest", "internal/testkit/testwait", "internal/testkit/logtest"}
	names := make([]string, len(old))
	for i, pkg := range old {
		names[i] = c.print(t, "//"+pkg+":all", "kind name")
	}
	modelRules := c.print(t, "//"+model+":all", "kind name visibility")
	m := manifest.Manifest{ID: "20261208160000-clock-closure", Kind: manifest.FileRename,
		Sources: []string{old[0], old[2], old[3]}, Destinations: []string{moved[0], moved[2], moved[3]},
		Reads: []string{"**/*.go"}, NonGoTargets: []string{"**/BUILD.bazel", "**/*.bzl"},
		Writes: []string{"**/*.go", "**/BUILD.bazel", "**/*.bzl"}, BazelFormat: true}
	c.commitMap(t, m, nil, "clock closure map")
	base := testrepo.Git(t, c.dir, "rev-parse", "HEAD")
	nativeClockMap(t, c, out, m)
	patchCLI(t, c.dir, c.bin, 0, "apply", "-C", c.dir, m.ID)
	head := testrepo.Commit(t, c.dir, nil, nil, "clock closure output")
	nativeClockSnapshot(t, c, out, "move-output")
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
	c.requireGazelleClean(t)
	stage("the clock move is as Gazelle writes it")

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
	shard := os.Getenv(nativeClockShard)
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
	// The sets are derived from this transformed tree; the counts of the frozen clock proof on the
	// same pinned tree are a baseline, logged beside each derived count and not a gate.
	for _, group := range []struct {
		name           string
		pkgs, built    []string
		baseline       int
		requireTargets bool
	}{
		{"moved-and-model", append(slices.Clone(moved), model), append(slices.Clone(moved), model), 10, true},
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

	if added := slices.DeleteFunc(nativeClockCached(t, cache), func(f string) bool { return slices.Contains(cached, f) }); len(added) > 0 {
		t.Fatalf("the nested Bazel downloaded into its repository cache: %q", added)
	}
	t.Logf("the nested Bazel downloaded nothing: its repository cache holds the %d files it was given", len(cached))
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

// nativeClockRepositoryCache copies each file the listing names, a path under the declared
// repository cache beside it, into dir, where Bazel may write.
func nativeClockRepositoryCache(t *testing.T, listing, dir string) {
	t.Helper()
	declared := filepath.Join(filepath.Dir(listing), "repository-cache")
	files := map[string]string{}
	for _, p := range strings.Fields(testrepo.Read(t, filepath.Dir(listing), filepath.Base(listing))) {
		files[p] = testrepo.Read(t, declared, p)
	}
	if len(files) == 0 {
		t.Fatalf("the repository cache's listing %s names no file", listing)
	}
	testrepo.Write(t, dir, files)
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

// nativeClockCached lists the files of the repository cache's content-addressed store, each by its
// path there: a download adds one.
func nativeClockCached(t *testing.T, cache string) []string {
	t.Helper()
	var files []string
	store := filepath.Join(cache, "content_addressable")
	err := filepath.WalkDir(store, func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			files = append(files, strings.TrimPrefix(p, store+string(filepath.Separator)))
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

// nativeClockExtract unpacks the tar archive at archive, gzipped where its first bytes say so, into
// dir, with each file's mode.
func nativeClockExtract(t *testing.T, archive, dir string) {
	t.Helper()
	file, err := os.Open(archive)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	buffered := bufio.NewReader(file)
	var stream io.Reader = buffered
	if magic, err := buffered.Peek(2); err == nil && magic[0] == 0x1f && magic[1] == 0x8b {
		if stream, err = gzip.NewReader(buffered); err != nil {
			t.Fatalf("read %s: %v", archive, err)
		}
	}
	reader := tar.NewReader(stream)
	for {
		header, err := reader.Next()
		if err == io.EOF {
			return
		}
		if err != nil {
			t.Fatalf("read %s: %v", archive, err)
		}
		target := filepath.Join(dir, filepath.FromSlash(header.Name))
		if !strings.HasPrefix(target, dir+string(filepath.Separator)) {
			t.Fatalf("%s holds %q, outside the directory it unpacks into", archive, header.Name)
		}
		switch header.Typeflag {
		case tar.TypeDir:
			err = os.MkdirAll(target, 0o755)
		case tar.TypeReg:
			var data []byte
			if data, err = io.ReadAll(reader); err == nil {
				if err = os.MkdirAll(filepath.Dir(target), 0o755); err == nil {
					err = os.WriteFile(target, data, header.FileInfo().Mode().Perm()|0o200)
				}
			}
		default:
			err = fmt.Errorf("%s holds %q of type %c, which is no file or directory", archive, header.Name, header.Typeflag)
		}
		if err != nil {
			t.Fatal(err)
		}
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
