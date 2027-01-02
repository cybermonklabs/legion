package main

import (
	"archive/tar"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bazelbuild/buildtools/build"
	"github.com/cybermonklabs/legion/tools/moves/internal/manifest"
	"github.com/cybermonklabs/legion/tools/moves/internal/sealedbazel"
	"github.com/cybermonklabs/legion/tools/moves/internal/testrepo"
)

var nativeClockInputs = []struct{ name, variable string }{
	{"bazel", "NATIVE_CLOCK_BAZEL"},
	{"buildozer", outputBaseBuildozer},
	{"buildifier", outputBaseBuildifier},
	{"the fixture", "NATIVE_CLOCK_FIXTURE"},
	{"the compatibility patch", "NATIVE_CLOCK_COMPATIBILITY"},
	{"the repository cache", "NATIVE_CLOCK_REPOSITORY_CACHE"},
	{"the Go SDK", "NATIVE_CLOCK_GO_SDK"},
	{"the Go modules", "NATIVE_CLOCK_GO_MODULES"},
}

const (
	nativeClockControl    = "NATIVE_CLOCK_CONTROL"
	nativeClockCarriedOut = "NATIVE_CLOCK_CARRIED_OUT"
	nativeClockResultsOut = "NATIVE_CLOCK_RESULTS_OUT"
	nativeClockCarried    = "NATIVE_CLOCK_CARRIED"
	nativeClockResults    = "NATIVE_CLOCK_RESULTS"
	nativeClockTargets    = "NATIVE_CLOCK_TARGETS"
	nativeClockLeftOut    = "NATIVE_CLOCK_LEFT_OUT"
	nativeClockTagged     = "NATIVE_CLOCK_TAGGED"
	nativeClockPatch      = "NATIVE_CLOCK_COMPATIBILITY_PATCH"
	nativeClockPin        = "NATIVE_CLOCK_PIN"
	nativeClockPinFiles   = "NATIVE_CLOCK_PIN_FILES"
	nativeClockRepository = "@native_clock_carried"
	nativeClockModel      = "packages/envoy/internal/dispatch/model"
)

var (
	nativeClockOld    = []string{"packages/envoy/internal/clock", "packages/envoy/internal/clock/clocktest", "packages/envoy/internal/testwait", "packages/envoy/internal/logtest"}
	nativeClockMoved  = []string{"internal/clock", "internal/clock/clocktest", "internal/testkit/testwait", "internal/testkit/logtest"}
	nativeClockStages = []string{"source", "root-module", "clock-move"}
)

type nativeClockCommand struct {
	Exit   int    `json:"exit"`
	Stdout string `json:"stdout"`
	Stderr string `json:"stderr"`
}

type nativeClockResult struct {
	Gazelle    map[string]nativeClockCommand `json:"gazelle"`
	ModTidy    nativeClockCommand            `json:"mod_tidy"`
	Rules      map[string]map[string]string  `json:"rules"`
	Targets    []string                      `json:"targets"`
	LeftOut    []string                      `json:"left_out"`
	Derivation string                        `json:"derivation"`
}

func TestNativeClockCarry(t *testing.T) {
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
		t.Skip("the action of //tools/moves/cmd/legion-carry:native_clock_carried runs this test, with its Bazel, fixture, compatibility patch, repository cache, Go SDK and modules, buildozer and buildifier")
	}
	carryOut, resultsOut := os.Getenv(nativeClockCarriedOut), os.Getenv(nativeClockResultsOut)
	if carryOut == "" {
		missing = append(missing, "the carried fixture's output")
	}
	if resultsOut == "" {
		missing = append(missing, "the results' output")
	}
	for _, name := range missing {
		t.Errorf("native clock requires %s", name)
	}
	if len(missing) > 0 || os.Getenv(nativeClockControl) != "" {
		t.FailNow()
	}
	const cpus = "4"
	start := time.Now()
	logStage := func(name string) {
		t.Logf("%s: %s after the carry's start", name, time.Since(start).Round(time.Second))
	}

	work := t.TempDir()
	t.Cleanup(func() { nativeClockWritable(t, filepath.Join(work, "go-mod-cache")) })
	declaredCache := filepath.Join(filepath.Dir(runfiles["the repository cache"]), "repository-cache")
	sdk := filepath.Join(declaredCache, strings.TrimSpace(testrepo.Read(t, filepath.Dir(runfiles["the Go SDK"]), filepath.Base(runfiles["the Go SDK"]))))
	if err := sealedbazel.Unpack(sdk, filepath.Join(work, "go-sdk")); err != nil {
		t.Fatal(err)
	}
	fixture := filepath.Join(work, "fixture")
	if err := sealedbazel.Unpack(runfiles["the fixture"], fixture); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", filepath.Join(work, "go-sdk", "go", "bin")+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("GOROOT", "")
	moduleTree := filepath.Join(filepath.Dir(runfiles["the Go modules"]), "modules")
	cache := sealedbazel.Setup(t, work, sealedbazel.Inputs{
		Bazel: runfiles["bazel"], Buildozer: runfiles["buildozer"], Buildifier: runfiles["buildifier"],
		RepositoryCache: runfiles["the repository cache"], Modules: moduleTree, CPUs: cpus,
	})
	modules := "file://" + moduleTree
	t.Setenv(bazelGraphSource, filepath.Join(fixture, "fixture.git"))
	for name, value := range map[string]string{"GOPROXY": modules, "GOSUMDB": "off", "GOWORK": "off", "GOTOOLCHAIN": "local", "GOENV": "off",
		"GOFLAGS": "-modcacherw -p=" + cpus, "GOMAXPROCS": cpus, "GOMODCACHE": filepath.Join(work, "go-mod-cache"), "GOCACHE": filepath.Join(work, "go-cache")} {
		t.Setenv(name, value)
	}
	cached := sealedbazel.Cached(t, cache)

	c := newNative(t)
	if got, err := nativeClockModuleIdentity([]byte(testrepo.Read(t, c.dir, "MODULE.bazel"))); err != nil || got != bazelGraphRepo {
		t.Fatalf("fixture MODULE.bazel repository identity = %q (%v), want pinned %q", got, err, bazelGraphRepo)
	}
	code, backend, stderr := c.bazel("info", "release", "repository_cache")
	if code != 0 {
		t.Fatalf("bazel info release repository_cache in the fixture: exit %d\n%s", code, tail(stderr))
	}
	pinned := strings.TrimSpace(testrepo.Read(t, c.dir, ".bazelversion"))
	if !slices.Contains(strings.Split(backend, "\n"), "release: release "+pinned) {
		t.Fatalf("the declared Bazel is not the fixture's .bazelversion %s:\n%s", pinned, backend)
	}
	if !strings.Contains(backend, "repository_cache: "+cache+"\n") {
		t.Fatalf("the nested Bazel's repository cache is not the declared one, %s:\n%s", cache, backend)
	}
	if got := testrepo.Git(t, c.dir, "rev-parse", "HEAD", "HEAD^{tree}"); got != bazelGraph+"\nc087f3433b31a19255e02bfdd625106ca2c80292" {
		t.Fatalf("fixture is not the complete pinned tree: %s", got)
	}
	patch, err := os.ReadFile(runfiles["the compatibility patch"])
	if err != nil {
		t.Fatal(err)
	}
	if len(patch) > 0 {
		if code, stdout, stderr := nativeRun(c.dir, "git", "apply", "--index", runfiles["the compatibility patch"]); code != 0 {
			t.Fatalf("git apply the compatibility patch: exit %d\n%s%s", code, stdout, stderr)
		}
		testrepo.Commit(t, c.dir, nil, nil, "compatibility patch")
	}
	if got, err := nativeClockModuleIdentity([]byte(testrepo.Read(t, c.dir, "MODULE.bazel"))); err != nil || got != bazelGraphRepo {
		t.Fatalf("compatibility-patched MODULE.bazel repository identity = %q (%v), want pinned %q", got, err, bazelGraphRepo)
	}

	result := nativeClockResult{Gazelle: map[string]nativeClockCommand{}, Rules: map[string]map[string]string{}}
	gazelle := func(stage string) {
		code, stdout, stderr := c.bazel("run", "//:gazelle", "--", "-mode=diff")
		result.Gazelle[stage] = nativeClockCommand{Exit: code, Stdout: stdout, Stderr: tail(stderr)}
		logStage("Gazelle's diff at the " + stage + " stage")
	}
	rules := func(stage string, pkgs ...string) {
		printed := map[string]string{}
		for _, pkg := range pkgs {
			printed[pkg] = c.print(t, "//"+pkg+":all", "kind name visibility")
		}
		result.Rules[stage] = printed
	}
	gazelle("source")

	root := c.rootModule(t, false)
	prepared := testrepo.Git(t, c.dir, "rev-parse", "HEAD")
	diffPath := manifest.RegistryDir + "/" + root.ID + "/" + root.Patches[0]
	code, diff, stderr := nativeRun(c.dir, "git", "show", prepared+":"+diffPath)
	if code != 0 {
		t.Fatalf("read the recorded configuration diff: exit %d\n%s", code, stderr)
	}
	testrepo.Git(t, c.dir, "reset", "-q", "--hard", prepared+"^")
	c.commitMap(t, root, map[string]string{diffPath: diff}, "composed root-module map")
	sealedCLI(t, c.dir, c.bin, 0, "apply", "-C", c.dir, root.ID)
	rootOutput := testrepo.Commit(t, c.dir, nil, nil, "root module (legion-carry apply)")
	if code, stat, stderr := nativeRun(c.dir, "git", "diff", "--stat", "--exit-code", prepared, rootOutput, "--", ".", ":(exclude)"+manifest.RegistryDir); code != 0 {
		t.Fatalf("the composed CLI root differs from the kind output plus its recorded diff: exit %d\n%s%s", code, stat, stderr)
	}
	gazelle("root-module")
	rules("base", append(slices.Clone(nativeClockOld), nativeClockModel)...)

	m := manifest.Manifest{ID: "20261208160000-clock-closure", Kind: manifest.FileRename,
		Sources: []string{nativeClockOld[0], nativeClockOld[2], nativeClockOld[3]}, Destinations: []string{nativeClockMoved[0], nativeClockMoved[2], nativeClockMoved[3]},
		Reads: []string{"**/*.go"}, NonGoTargets: []string{"**/BUILD.bazel", "**/*.bzl"},
		Writes: []string{"**/*.go", "**/BUILD.bazel", "**/*.bzl"}, BazelFormat: true}
	c.commitMap(t, m, nil, "clock closure map")
	base := testrepo.Git(t, c.dir, "rev-parse", "HEAD")
	sealedCLI(t, c.dir, c.bin, 0, "apply", "-C", c.dir, m.ID)
	head := testrepo.Commit(t, c.dir, nil, nil, "clock closure output")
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
	gazelle("clock-move")
	rules("head", append(slices.Clone(nativeClockMoved), nativeClockModel)...)

	code, _, stderr = c.bazel("mod", "tidy")
	result.ModTidy = nativeClockCommand{Exit: code, Stdout: testrepo.Git(t, c.dir, "diff", "--", ":(glob)MODULE.bazel", ":(glob)**/*.MODULE.bazel"), Stderr: tail(stderr)}
	testrepo.Git(t, c.dir, "restore", "--source="+head, "--worktree", "--", ".")
	logStage("bazel mod tidy has run")

	if result.Targets, err = nativeClockDerive(t, c, base, head); err != nil {
		result.Derivation = err.Error()
	} else if result.LeftOut, err = nativeClockLeavesOut(c.dir, result.Targets); err != nil {
		result.Derivation = "the go_test_parts the build test leaves out: " + err.Error()
	}
	logStage("the Go targets the move reaches are derived")

	for _, pkg := range nativeClockMoved {
		if err := os.Remove(filepath.Join(c.dir, pkg, "BUILD.bazel")); err != nil {
			t.Fatal(err)
		}
	}
	if code, stdout, stderr := c.bazel(append([]string{"run", "//:gazelle", "--"}, nativeClockMoved...)...); code != 0 {
		t.Fatalf("bazel run //:gazelle of the moved packages: exit %d\n%s\n%s", code, stdout, tail(stderr))
	}
	rules("fresh", nativeClockMoved...)
	testrepo.Git(t, c.dir, append([]string{"restore", "--source=" + head, "--worktree", "--"}, nativeClockBuildFiles(nativeClockMoved)...)...)
	logStage("fresh Gazelle has named the moved packages")

	nativeClockWriteCarried(t, c, base, head, carryOut)
	data, err := json.MarshalIndent(result, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	nativeClockWrite(t, resultsOut, append(data, '\n'))
	nativeClockRequireNoDownload(t, cache, cached)
}

func nativeClockModuleIdentity(data []byte) (string, error) {
	file, err := build.ParseModule("MODULE.bazel", data)
	if err != nil {
		return "", err
	}
	modules := file.Rules("module")
	if len(modules) != 1 {
		return "", fmt.Errorf("MODULE.bazel must declare exactly one module, got %d", len(modules))
	}
	module := modules[0]
	name, ok := module.Attr("name").(*build.StringExpr)
	if !ok || name.Value == "" {
		return "", errors.New("module.name must be a nonempty string literal")
	}
	if value := module.Attr("repo_name"); value != nil {
		repo, ok := value.(*build.StringExpr)
		if !ok || repo.Value == "" {
			return "", errors.New("module.repo_name must be a nonempty string literal")
		}
		return repo.Value, nil
	}
	return name.Value, nil
}

func TestNativeClockModuleIdentity(t *testing.T) {
	for _, tc := range []struct {
		name, source, want string
	}{
		{"default module name", `module(name = "fixture")`, "fixture"},
		{"explicit repository name", `module(name = "fixture", repo_name = "fixture_repo")`, "fixture_repo"},
		{"missing module", `bazel_dep(name = "outside", version = "1.0")`, ""},
		{"multiple modules", "module(name = \"one\")\nmodule(name = \"two\")", ""},
		{"computed name", `module(name = fixture_name)`, ""},
		{"computed repository name", `module(name = "fixture", repo_name = fixture_repo)`, ""},
		{"empty module name", `module(name = "")`, ""},
		{"empty repository name", `module(name = "fixture", repo_name = "")`, ""},
		{"invalid syntax", `module(name =`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := nativeClockModuleIdentity([]byte(tc.source))
			if got != tc.want || (err != nil) != (tc.want == "") {
				t.Fatalf("repository identity = %q (%v), want %q", got, err, tc.want)
			}
		})
	}
}

func nativeClockDerive(t *testing.T, c *nativeCheckout, base, head string) ([]string, error) {
	t.Helper()
	dirs, err := nativeClockReverseDepPackages(c, nativeClockMoved)
	if err != nil {
		return nil, err
	}
	for _, file := range strings.Fields(testrepo.Git(t, c.dir, "diff", "--name-only", "--no-renames", base, head, "--", "*.go")) {
		dir := filepath.ToSlash(filepath.Dir(file))
		if info, err := os.Stat(filepath.Join(c.dir, dir)); err == nil && info.IsDir() {
			dirs[dir] = true
		} else if !os.IsNotExist(err) {
			t.Fatalf("changed Go directory %s: %v", dir, err)
		}
	}
	var importers []string
	for dir := range dirs {
		if !slices.Contains(nativeClockMoved, dir) {
			importers = append(importers, dir)
		}
	}
	if len(importers) == 0 {
		return nil, errors.New("incomplete derivation: the native query found no importer package of the moved packages")
	}
	slices.Sort(importers)
	var targets []string
	for _, group := range []struct {
		name           string
		pkgs           []string
		baseline       int
		requireTargets bool
	}{
		{"moved-and-model", append(slices.Clone(nativeClockMoved), nativeClockModel), 10, true},
		{"importers", importers, 300, false},
	} {
		out, err := nativeClockQuery(c, `kind("go_(library|test|binary) rule", set(`+strings.Join(nativeClockPatterns(group.pkgs), " ")+"))", "--output=label")
		if err != nil {
			return nil, err
		}
		found := strings.Fields(out)
		if len(found) == 0 {
			return nil, errors.New("incomplete derivation: the native query gave " + group.name + " no Go target")
		}
		byPackage := map[string]int{}
		for _, label := range found {
			pkg, _, _ := strings.Cut(strings.TrimPrefix(label, "//"), ":")
			byPackage[pkg]++
		}
		for _, pkg := range group.pkgs {
			if group.requireTargets && byPackage[pkg] == 0 {
				return nil, errors.New("incomplete derivation: " + pkg + " has no Go target")
			}
		}
		t.Logf("%s: the carried tree derives %d Go targets of %d packages (the frozen clock proof's baseline: %d)", group.name, len(found), len(group.pkgs), group.baseline)
		targets = append(targets, found...)
	}
	slices.Sort(targets)
	return slices.Compact(targets), nil
}

var nativeClockPartRun = []string{"name", "of", "args", "data", "env", "env_inherit", "tags", "size", "timeout", "flaky", "shard_count", "deadline", "visibility", "testonly"}

var nativeClockPartTakes = append([]string{"srcs", "embed", "embedsrcs", "deps", "gc_goopts", "x_defs"}, nativeClockPartRun...)

func nativeClockLeavesOut(dir string, targets []string) ([]string, error) {
	packages := map[string]bool{}
	for _, target := range targets {
		pkg, _, _ := strings.Cut(strings.TrimPrefix(target, "//"), ":")
		packages[pkg] = true
	}
	setsOnly := func(rule *build.Rule, attrs []string) bool {
		return rule != nil && !slices.ContainsFunc(rule.Call.List, func(arg build.Expr) bool {
			assign, ok := arg.(*build.AssignExpr)
			if !ok {
				return true
			}
			attr, ok := assign.LHS.(*build.Ident)
			return !ok || !slices.Contains(attrs, attr.Name)
		})
	}
	var left []string
	for _, pkg := range slices.Sorted(maps.Keys(packages)) {
		file := filepath.Join(dir, pkg, "BUILD.bazel")
		data, err := os.ReadFile(file)
		if err != nil {
			return nil, err
		}
		f, err := build.ParseBuild(file, data)
		if err != nil {
			return nil, err
		}
		for _, part := range f.Rules("go_test_part") {
			of := strings.TrimPrefix(part.AttrString("of"), ":")
			label, base := "//"+pkg+":"+part.Name(), "//"+pkg+":"+of
			if slices.Contains(targets, label) && slices.Contains(targets, base) && setsOnly(part, nativeClockPartRun) && setsOnly(f.RuleNamed(of), nativeClockPartTakes) {
				left = append(left, label)
			}
		}
	}
	slices.Sort(left)
	return left, nil
}

func TestNativeClockLeftOutParts(t *testing.T) {
	dir := t.TempDir()
	testrepo.Write(t, dir, map[string]string{"pkg/BUILD.bazel": `go_test(name = "pkg_test", srcs = ["a_test.go"], embed = [":pkg"], deps = ["//dep"], gc_goopts = ["-N"], size = "small")

go_test(name = "tagged_test", srcs = ["b_test.go"], gotags = ["integration"])

go_test(name = "unbuilt_test", srcs = ["c_test.go"])

go_test_part(name = "runs", of = "pkg_test", args = ["-test.run", "^TestA$"], data = ["//:tree"], env = {"A": "1"}, tags = ["exclusive"])

go_test_part(name = "noinline", of = "pkg_test", args = ["-test.run", "^TestB$"], gc_goopts = ["-l"])

go_test_part(name = "own_tags", of = "pkg_test", args = ["-test.run", "^TestC$"], gotags = ["slow"])

go_test_part(name = "of_tagged", of = "tagged_test", args = ["-test.run", "^TestD$"])

go_test_part(name = "other_base", of = "unbuilt_test", args = ["-test.run", "^TestE$"])

go_test_part(name = "not_reached", of = "pkg_test", args = ["-test.run", "^TestF$"])
`})
	targets := []string{"//pkg:noinline", "//pkg:of_tagged", "//pkg:other_base", "//pkg:own_tags", "//pkg:pkg_test", "//pkg:runs", "//pkg:tagged_test"}
	left, err := nativeClockLeavesOut(dir, targets)
	if err != nil || !slices.Equal(left, []string{"//pkg:runs"}) {
		t.Fatalf("nativeClockLeavesOut = %q (%v), want only //pkg:runs: a part with gc_goopts or gotags of its own, a part of a base with gotags and a part whose base is not built are built", left, err)
	}
}

func nativeClockRequireNoDownload(t *testing.T, cache string, cached []string) {
	t.Helper()
	if added := slices.DeleteFunc(sealedbazel.Cached(t, cache), func(f string) bool { return slices.Contains(cached, f) }); len(added) > 0 {
		t.Fatalf("the nested Bazel downloaded into its repository cache: %q", added)
	}
	t.Logf("the nested Bazel downloaded nothing: its repository cache holds the %d files it was given", len(cached))
}

func TestNativeClockPrerequisites(t *testing.T) {
	dropped := func(kv string) bool {
		name, _, _ := strings.Cut(kv, "=")
		return slices.Contains([]string{"TEST_SRCDIR", "TEST_TOTAL_SHARDS", "TEST_SHARD_INDEX", "TEST_SHARD_STATUS_FILE", "LEGION_CARRY_BIOME"}, name) || slices.ContainsFunc(nativeClockInputs, func(input struct{ name, variable string }) bool { return input.variable == name })
	}
	for _, input := range nativeClockInputs {
		cmd := exec.Command(os.Args[0], "-test.run", "^TestNativeClockCarry$", "-test.v")
		cmd.Env = append(slices.DeleteFunc(os.Environ(), dropped), "TEST_SRCDIR="+t.TempDir(), nativeClockControl+"=1", nativeClockCarriedOut+"=carried.tar", nativeClockResultsOut+"=results.json")
		for _, other := range nativeClockInputs {
			if other != input {
				cmd.Env = append(cmd.Env, other.variable+"=present")
			}
		}
		output, err := cmd.CombinedOutput()
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ExitCode() != 1 || !strings.Contains(string(output), "native clock requires "+input.name+"\n") {
			t.Fatalf("without %s (%s) NativeClockCarry must fail naming it: %v\n%s", input.name, input.variable, err, output)
		}
	}
}

func nativeClockRunfile(t *testing.T, variable string) string {
	t.Helper()
	value := os.Getenv(variable)
	if value == "" || os.Getenv("TEST_SRCDIR") == "" {
		t.Skipf("%s is not set: run //tools/moves/cmd/legion-carry:native_clock_test, which gives this test the carried fixture, the action's results and the pinned carried tree", variable)
	}
	return filepath.Join(os.Getenv("TEST_SRCDIR"), value)
}

func TestNativeClockCarriedIsPinned(t *testing.T) {
	carried, pin, files := nativeClockRunfile(t, nativeClockCarried), nativeClockRunfile(t, nativeClockPin), nativeClockRunfile(t, nativeClockPinFiles)
	pinned := map[string]string{}
	for line := range strings.Lines(testrepo.Read(t, filepath.Dir(pin), filepath.Base(pin))) {
		if key, value, ok := strings.Cut(strings.TrimSpace(line), " "); ok {
			pinned[key] = value
		}
	}
	repo := nativeClockUnpack(t, carried)
	if got := testrepo.Git(t, repo, "rev-parse", "refs/heads/base^{tree}"); got != pinned["base_tree"] {
		t.Errorf("the carried fixture's map commit has tree %s, not the pinned %s (commit %s's parent): pin the new output with tools/moves/cmd/legion-carry/native-clock-pin.sh", got, pinned["base_tree"], pinned["commit"])
	}
	if got := testrepo.Git(t, repo, "rev-parse", "refs/heads/head^{tree}"); got != pinned["head_tree"] {
		path := nativeClockFirstDifference(testrepo.Git(t, repo, "ls-tree", "-r", "--full-tree", "refs/heads/head"), testrepo.Read(t, filepath.Dir(files), filepath.Base(files)))
		t.Errorf("the carried fixture's output has tree %s, not the pinned %s (commit %s); they first differ at %s: pin the new output with tools/moves/cmd/legion-carry/native-clock-pin.sh", got, pinned["head_tree"], pinned["commit"], path)
	}
}

func nativeClockFirstDifference(lsTree, lsFiles string) string {
	entries := func(listing string, fields func([]string) string) map[string]string {
		out := map[string]string{}
		for line := range strings.Lines(listing) {
			meta, path, ok := strings.Cut(strings.TrimRight(line, "\n"), "\t")
			if ok {
				out[path] = fields(strings.Fields(meta))
			}
		}
		return out
	}
	tree := entries(lsTree, func(f []string) string { return f[0] + " " + f[2] })
	files := entries(lsFiles, func(f []string) string { return f[0] + " " + f[1] })
	var paths []string
	for path := range tree {
		paths = append(paths, path)
	}
	for path := range files {
		if _, ok := tree[path]; !ok {
			paths = append(paths, path)
		}
	}
	slices.Sort(paths)
	for _, path := range paths {
		if tree[path] != files[path] {
			return path
		}
	}
	return "no path"
}

func TestNativeClockResults(t *testing.T) {
	results, targets := nativeClockRunfile(t, nativeClockResults), nativeClockRunfile(t, nativeClockTargets)
	var r nativeClockResult
	if err := json.Unmarshal([]byte(testrepo.Read(t, filepath.Dir(results), filepath.Base(results))), &r); err != nil {
		t.Fatal(err)
	}
	for _, stage := range nativeClockStages {
		g, ok := r.Gazelle[stage]
		if !ok {
			t.Errorf("NativeClockCarry recorded no Gazelle run at the %s stage", stage)
		} else if g.Exit != 0 || g.Stdout != "" {
			t.Errorf("bazel run //:gazelle -- -mode=diff of the whole tree at the %s stage: exit %d, first change %s\n%s", stage, g.Exit, nativeClockFirstChange(g.Stdout), g.Stderr)
		}
	}
	if r.ModTidy.Exit != 0 || r.ModTidy.Stdout != "" {
		t.Errorf("bazel mod tidy of the carried tree changes its module files (MODULE.bazel and the files it includes, not the lock): exit %d, first change %s\n%s", r.ModTidy.Exit, nativeClockFirstChange(r.ModTidy.Stdout), r.ModTidy.Stderr)
	}
	base, head, fresh := r.Rules["base"], r.Rules["head"], r.Rules["fresh"]
	for i, old := range nativeClockOld {
		moved := nativeClockMoved[i]
		names := nativeClockKindNames(base[old], "")
		if got := nativeClockKindNames(head[moved], ""); len(names) == 0 || !slices.Equal(got, names) {
			t.Errorf("%s's targets are %q; %s's were %q", moved, got, old, names)
		}
		libraries := lines(head[moved], "go_library ")
		if len(libraries) == 0 {
			t.Errorf("%s has no go_library", moved)
		}
		for _, library := range libraries {
			if !strings.HasSuffix(library, " [//:__subpackages__]") {
				t.Errorf("%s: %s does not have the root's internal visibility [//:__subpackages__]", moved, library)
			}
		}
		if got, want := nativeClockKindNames(fresh[moved], "go_"), nativeClockKindNames(base[old], "go_"); !slices.Equal(got, want) {
			t.Errorf("fresh Gazelle gives %s the targets %q, not %q", moved, got, want)
		}
	}
	if head[nativeClockModel] != base[nativeClockModel] || !strings.Contains(head[nativeClockModel], "go_library model [//packages/envoy:__subpackages__]") {
		t.Errorf("untouched model's rules changed:\n%s\nwere:\n%s", head[nativeClockModel], base[nativeClockModel])
	}
	listed := strings.Fields(testrepo.Read(t, filepath.Dir(targets), filepath.Base(targets)))
	if r.Derivation != "" {
		t.Errorf("the carried tree's own query could not derive the targets the move reaches: %s", r.Derivation)
	} else if len(r.Targets) == 0 {
		t.Error("NativeClockCarry derived no target")
	}
	leftOut := nativeClockRunfile(t, nativeClockLeftOut)
	for file, pinned := range map[string]struct {
		listed, derived []string
	}{
		"native_clock_targets.bzl's NATIVE_CLOCK_TARGETS":  {listed, r.Targets},
		"native_clock_targets.bzl's NATIVE_CLOCK_LEFT_OUT": {strings.Fields(testrepo.Read(t, filepath.Dir(leftOut), filepath.Base(leftOut))), r.LeftOut},
	} {
		for _, target := range pinned.derived {
			if !slices.Contains(pinned.listed, nativeClockRepository+target) {
				t.Errorf("NativeClockCarry derives %s%s, which %s does not list: pin with tools/moves/cmd/legion-carry/native-clock-pin.sh", nativeClockRepository, target, file)
			}
		}
		for _, target := range pinned.listed {
			if !slices.Contains(pinned.derived, strings.TrimPrefix(target, nativeClockRepository)) {
				t.Errorf("%s lists %s, which NativeClockCarry does not derive: pin with tools/moves/cmd/legion-carry/native-clock-pin.sh", file, target)
			}
		}
	}
}

func TestNativeClockBuildIsSandboxed(t *testing.T) {
	tagged := nativeClockRunfile(t, nativeClockTagged)
	for _, label := range strings.Fields(testrepo.Read(t, filepath.Dir(tagged), filepath.Base(tagged))) {
		t.Errorf("%s, which the build test builds, is tagged no-sandbox, requires-network or local: remove the tag in native_clock_compatibility.diff and pin again", label)
	}
}

func TestNativeClockCompatibilityPatch(t *testing.T) {
	patch := nativeClockRunfile(t, nativeClockPatch)
	recorded := testrepo.Read(t, filepath.Dir(patch), filepath.Base(patch))
	for _, problem := range nativeClockPatchProblems(recorded) {
		t.Errorf("native_clock_compatibility.diff: %s", problem)
	}

	t.Run("whole_file", func(t *testing.T) {
		repo := t.TempDir()
		testrepo.Git(t, repo, "init", "-q", "--bare")
		module := "module(name = \"legion\")\n\ngo_deps = use_extension(\"@gazelle//:extensions.bzl\", \"go_deps\")\n\n"
		repos := module + `use_repo(
    go_deps,
    "com_github_aws_smithy_go",
    "com_github_bazelbuild_buildtools",
    "com_github_blang_semver",
    "com_github_coreos_go_oidc_v3",
    "com_github_docker_docker",
    "com_github_docker_go_connections",
    "com_github_google_go_github_v93",
    "com_github_google_pprof",
    "com_github_google_shlex",
    "com_github_google_uuid",
)
`
		load := `load(
    "@rules_go//go:def.bzl",
    _go_binary = "go_binary",
    _go_library = "go_library",
    _go_test = "go_test",
)
`
		library := func(value string) string {
			return "go_library(\n    name = \"clock\",\n    importpath = " + value + ",\n)\n"
		}
		override := func(directive string) string {
			return module + "go_deps.gazelle_override(\n    path = \"example.com/outside\",\n    directives = [\n        " + directive + ",\n    ],\n)\n"
		}
		defaults := func(directive string) string {
			return module + "go_deps.gazelle_default_attributes(\n    directives = [\n        " + directive + ",\n    ],\n)\n"
		}
		defaultData := func(data string) string {
			return load + "\ndef go_test(name, data = " + data + ", **kwargs):\n    _go_test(name = name, data = data + [\"@example//:runtime\"], **kwargs)\n"
		}
		indexed := func(statement string) string {
			return load + "\ndef go_library(**kwargs):\n" + statement + "    _go_library(**kwargs)\n"
		}
		selection := func(deps string) string {
			return "go_library(\n    name = \"clock\",\n    deps = " + deps + ",\n)\n"
		}
		options := func(value string) string {
			return "load(\"//bazel/go:defs.bzl\", \"go_test\")\n\ngo_test(\n    name = \"pmdoc_tables_noinline_test\",\n    gc_goopts = " + value + ",\n)\n"
		}
		goTestFrom := func(origin, name, attribute string) string {
			return "load(\"" + origin + "\", \"go_test\")\n\ngo_test(\n    name = \"" + name + "\",\n    srcs = [\"" + name + ".go\"],\n" + attribute + ")\n"
		}
		goTest := func(name, attribute string) string {
			return goTestFrom("//bazel/go:defs.bzl", name, attribute)
		}
		envTest := func(statement, forward string) string {
			return load + "\ndef go_test(name, **kwargs):\n    env = {\"MODE\": \"1\"}\n" + statement + forward
		}
		typedForward := "    _go_test(name = name, env = env, **kwargs)\n"
		opaqueForward := "    opaque(name = name, env = env)\n    _go_test(name = name, **kwargs)\n"
		helperTest := func(deps string) string {
			return "go_test(\n    name = \"cipher-helper_test\",\n    srcs = [\"main_test.go\"],\n    embed = [\":cipher-helper_lib\"],\n    deps = " + deps + ",\n)\n"
		}
		carriedSelect := "[\n        \"//packages/envoy/internal/cmdtest\",\n    ] + select({\n        \"@rules_go//go/platform:linux\": [\n            \"//packages/envoy/cipheraddr\",\n            \"//packages/envoy/internal/testwait\",\n        ],\n        \"//conditions:default\": [],\n    })"
		outsideSelect := "select({\n        \"@rules_go//go/platform:darwin\": [\"@org_golang_x_sys//unix\"],\n        \"//conditions:default\": [],\n    })"
		harness := func(src, args string) string {
			return strings.NewReplacer("SRC", src, "ARGS", args).Replace(`load("@bazel_skylib//lib:shell.bzl", "shell")
load("@rules_shell//shell:sh_test.bzl", "sh_test")

def harness_test(name, SRC, data = [], checkout = False, parts = None, deadline = None, ARGS, tags = [], **kwargs):
    if checkout and parts:
        fail("%s: checkout and parts are two runners; a harness takes one" % name)
    if src.startswith("//"):
        sh_test(
            name = name,
            srcs = [src],
            data = data + ["//:bazel_pins"],
            args = args,
            tags = tags,
            **kwargs
        )
        return
    package = native.package_name()
    path = package + "/" + src if package else src
    if checkout:
        runner = "//bazel/sh:checkout.sh"
        runner_args = [path]
    else:
        runner = "//bazel/sh:harness.sh"
        runner_args = (["--parts", parts] if parts else []) + (["--deadline", deadline] if deadline else []) + [path]
    sh_test(
        name = name,
        srcs = [runner],
        data = [src] + data + ["//:bazel_pins"],
        args = runner_args + args,
        tags = tags,
        **kwargs
    )
`)
		}
		bun := func(data, script string) string {
			return strings.NewReplacer("DATA", data, "SCRIPT", script).Replace(`load("@rules_shell//shell:sh_test.bzl", "sh_test")

_PINS = [
    "@bun//:bun",
    "//:.bun-version",
    "//:bazel_pins",
]

_INSTALL = [
    "@bun_deps//:package.json",
    "//:bun_install_inputs",
]

def _runner_test(name, command, data, install, directory, junit, before, tmpdir_left_empty, env, tags, checkout = False, git_index = False, store_in_copy = False, **kwargs):
    options = []
    if junit:
        options.append("--junit")
    env = dict(env or {})
    if before:
        env["BUN_RUNNER_BEFORE"] = before.replace("$", "$$")
    tags = list(tags or [])
    sh_test(
        name = name,
        srcs = ["//bazel/bun:runner.sh"],
        data = {label: None for label in data + _PINS + (_INSTALL if install else [])}.keys(),
        args = [
            "$(rlocationpath @bun//:bun)",
            "$(rlocationpath @bun_deps//:package.json)" if install else "-",
            (directory if directory != None else native.package_name()) or ".",
        ] + options + ["--"] + command,
        env = env,
        tags = tags,
        **kwargs
    )

def bun_test(
        name,
        srcs,
        data = DATA,
        script = SCRIPT,
        bun_args = [],
        install = True,
        directory = None,
        before = None,
        tmpdir_left_empty = False,
        checkout = False,
        git_index = False,
        store_in_copy = False,
        env = None,
        tags = None,
        **kwargs):
    command = ["bun", "run", script] if script else ["bun", "test"]
    _runner_test(name, command + bun_args, srcs + data, install, directory, True, before, tmpdir_left_empty, env, tags, checkout = checkout, git_index = git_index, store_in_copy = store_in_copy, **kwargs)
`)
		}
		goFiles := func(exclude string) string {
			return "def all_files():\n    if not native.existing_rule(\"go_files\"):\n        native.filegroup(\n            name = \"go_files\",\n            srcs = native.glob([\"**/*.go\"], exclude = " + exclude + ", allow_empty = True),\n            visibility = [\"//visibility:public\"],\n        )\n"
		}
		consumers := func(directives string) string {
			return "go_deps.gazelle_override(\n    directives = " + directives + ",\n    path = \"example.com/outside\",\n)\ngo_deps.gazelle_override(\n    directives = " + directives + ",\n    path = \"example.com/other\",\n)\n"
		}
		shared := func(entries string) string {
			return module + "PROTO_DIRECTIVES = [\n    \"gazelle:proto disable\",\n" + entries + "]\n\n" + consumers("PROTO_DIRECTIVES")
		}
		stepData := func(table, data string) string {
			return "load(\"//bazel/bun:defs.bzl\", \"bun_script_test\", \"bun_test\")\n\n_BUILD_DATA = [\"//packages/pi-shared:srcs\"]\n\n_TEST_DATA = _BUILD_DATA + [\"//packages/contracts:api_documents\"]\n" + table + "\nbun_script_test(\n    name = \"verify_build\",\n    bun_args = [\"../../../claude-envoy-built.tar\"],\n    data = " + data + ",\n    script = \"verify-build\",\n)\n\nbun_test(\n    name = \"bun_test\",\n    srcs = [\"tests/build-inputs.test.ts\"],\n    data = _TEST_DATA,\n)\n"
		}
		unixDeps := func(linux string) string {
			binding, added := "", ""
			if linux != "" {
				binding, added = "\n_UNIX_DEPS = {\n    \"@rules_go//go/platform:linux\": ["+linux+"],\n    \"//conditions:default\": [],\n}\n", " + select(_UNIX_DEPS)"
			}
			return "load(\"//bazel/go:defs.bzl\", \"go_library\", \"go_test\")\n" + binding + "\ngo_library(\n    name = \"cipher-helper_lib\",\n    srcs = [\"main.go\"],\n    importpath = \"github.com/sjawhar/envoy/cmd/cipher-helper\",\n    visibility = [\"//visibility:private\"],\n    deps = select({\n        \"@rules_go//go/platform:linux\": [\n            \"//packages/envoy/cipheraddr\",\n            \"//packages/envoy/internal/redact\",\n        ],\n        \"//conditions:default\": [],\n    })" + added + ",\n)\n\ngo_test(\n    name = \"cipher-helper_test\",\n    srcs = [\"main_test.go\"],\n    embed = [\":cipher-helper_lib\"],\n    deps = [\n        \"//packages/envoy/internal/cmdtest\",\n    ] + select({\n        \"@rules_go//go/platform:linux\": [\n            \"//packages/envoy/internal/testwait\",\n        ],\n        \"//conditions:default\": [],\n    })" + added + ",\n)\n"
		}
		stepTable := func(table, verifyData, lintData string) string {
			return "load(\"//bazel/bun:defs.bzl\", \"bun_script_test\", \"bun_test\")\n\n_PACKAGE = glob([\"**\"])\n_BUILD_DATA = [\"//:reads_claude_envoy_build\", \"//packages/pi-shared:srcs\"]\n_TEST_DATA = _BUILD_DATA + [\"//packages/contracts:api_documents\"]\n" + table + "\nbun_script_test(\n    name = \"lint\",\n    data = " + lintData + ",\n)\n\nbun_script_test(\n    name = \"verify_build\",\n    data = " + verifyData + ",\n    script = \"verify-build\",\n)\n\nbun_test(\n    name = \"bun_test\",\n    srcs = [\"tests/build-inputs.test.ts\"],\n    data = _TEST_DATA,\n)\n"
		}
		aliasedSelect := func(keyName, keyValue string) string {
			return "load(\"//bazel/go:defs.bzl\", \"go_library\")\n\n" + keyName + " = \"" + keyValue + "\"\n\n_UNIX_DEPS = {\n    \"@rules_go//go/platform:linux\": [\"@org_golang_x_sys//unix\"],\n    " + keyName + ": [],\n}\n\ngo_library(\n    name = \"cipher-helper_lib\",\n    deps = select({\n        \"@rules_go//go/platform:linux\": [\n            \"//packages/envoy/internal/redact\",\n        ],\n        \"//conditions:default\": [],\n    }) + select(_UNIX_DEPS),\n)\n"
		}
		baseSelect := "load(\"//bazel/go:defs.bzl\", \"go_library\")\n\ngo_library(\n    name = \"cipher-helper_lib\",\n    deps = select({\n        \"@rules_go//go/platform:linux\": [\n            \"//packages/envoy/internal/redact\",\n        ],\n        \"//conditions:default\": [],\n    }),\n)\n"
		pinsTest := func(body string) string {
			return load + "\ndef go_test(name, data = [], **kwargs):\n" + body + "    _go_test(\n        name = name,\n        data = data + [\":all_files\", \"//:bazel_pins\"],\n        **kwargs\n    )\n"
		}
		pinsBound := func(mutation string) string {
			return load + "\ndef go_test(name, data = [], **kwargs):\n    pins = [\"//:bazel_pins\"]\n" + mutation + "    _go_test(\n        name = name,\n        data = data + [\":all_files\"] + pins,\n        **kwargs\n    )\n"
		}
		clockTest := func(message string) string {
			return "package clock\n\nimport \"testing\"\n\nfunc TestHandsOn(t *testing.T) {\n\tt.Fatal(" + message + ")\n}\n"
		}
		selectDeps := func(entries string) string {
			return "go_test(\n    name = \"cipher_test\",\n    deps = select({\n" + entries + "    }),\n)\n"
		}
		platformDeps := func(branches, fallback string) string {
			return selectDeps(branches + "        \"//conditions:default\": " + fallback + ",\n")
		}
		platformEntry := func(key string, values ...string) string {
			entry := "        \"@rules_go//go/platform:" + key + "\": [\n"
			for _, value := range values {
				entry += "            \"" + value + "\",\n"
			}
			return entry + "        ],\n"
		}
		darwinUnix := platformEntry("darwin_arm64", "@org_golang_x_sys//unix")
		linuxTestdb := func(extra ...string) string {
			return platformEntry("linux_amd64", append([]string{"//packages/envoy/internal/testpg/testdb"}, extra...)...)
		}
		rule := func(kind, attribute string) string {
			return kind + "(\n    name = \"consumer\",\n    " + attribute + ",\n)\n"
		}
		macro := func(params, attribute string) string {
			return "def f(name, " + params + "):\n    go_test(\n        name = name,\n        " + attribute + ",\n    )\n"
		}
		readerLib := func(deps, tail string) string {
			return "go_library(\n    name = \"a\",\n    deps = " + deps + ",\n)" + tail + "\n"
		}
		attackBuild := `load("//bazel/go:defs.bzl", "go_library", "go_test")
load("//bazel/go:srcs.bzl", "go_srcs")  # keep

go_library(
    name = "legion-carry_lib",
    srcs = ["main.go"],
    importpath = "github.com/sjawhar/legion/tools/moves/cmd/legion-carry",
    visibility = ["//visibility:private"],
    deps = [
        "//tools/moves/internal/carry",
        "//tools/moves/internal/gitx",
        "@com_github_spf13_cobra//:cobra",
    ],
)

go_test(
    name = "legion-carry_test",
    srcs = ["main_test.go"],
    embed = [":legion-carry_lib"],
    tags = [
        "no-sandbox",
        "requires-network",
    ],  # keep
    deps = ["@org_golang_x_sys//unix"],
)
`
		attackCputest := `load("//bazel/go:defs.bzl", "go_library")

go_library(
    name = "cputest",
    srcs = ["cpu.go"],
    deps = ["@org_golang_x_sys//unix"],
)
`
		attackGo := `package main

import (
	"github.com/sjawhar/legion/tools/moves/internal/carry"
	"github.com/spf13/cobra"
)

type usageError struct{ err error }

var _ = carry.Apply
var _ = cobra.Command{}
`
		attackMod := `module github.com/sjawhar/legion/tools

go 1.27.3

require (
	github.com/aws/aws-sdk-go-v2 v1.47.4
	github.com/aws/smithy-go v1.28.6
	github.com/spf13/cobra v1.10.2
	github.com/spf13/pflag v1.0.10 // indirect
)
`
		attackEnvoyMod := `module github.com/sjawhar/envoy/infra

go 1.27.3

require (
	github.com/sjawhar/envoy v0.0.0
	gopkg.in/yaml.v3 v3.0.1
)
`
		attackWork := `go 1.27.3

use (
	./packages/envoy
	./tools
)

replace github.com/gorilla/websocket => github.com/gorilla/websocket v1.5.4-0.20240701034025-d67f41855da4
`
		attackModuleBazel := module + `bazel_dep(name = "rules_go", version = "0.65.0")

go_deps.gazelle_override(
    directives = [
        "gazelle:exclude pg_query.go",
    ],
    path = "example.com/pg",
)
`
		attackSum := "github.com/aws/smithy-go v1.28.6 h1:Pj+/sUviNYjow8ELRtNwKHZ9ECeF+7pATX3+shjLIrw=\ngithub.com/aws/smithy-go v1.28.6/go.mod h1:YE2RhdIuDbA5E5bTdciG9KrW3+TiEONeUWCqxX9i1Fc=\ngithub.com/spf13/cobra v1.10.2 h1:abc=\n"
		attackSrcs := "load(\"@rules_go//go:def.bzl\", \"GoArchive\")\n\ndef go_srcs():\n    return GoArchive\n"
		const (
			allow         = ""
			refuseCarried = "changes a line that holds a carried label: "
			refuseFolded  = "changes a line that holds a folded module's path: "
			refuseName    = "changes a line that holds a name or a visibility: "
			refuseRest    = "changes more than a dependency change needs: "
			refuseParse   = "cannot parse file version "
			refuseKind    = "not a BUILD, module, .bzl or Go file"
		)
		for _, tc := range []struct {
			name, file, before, after, refusal string
			line                               int
		}{
			{"real_use_repo_fffd77e4", "MODULE.bazel", repos, strings.Replace(repos, "    \"com_github_coreos_go_oidc_v3\",", "    \"com_github_coder_acp_go_sdk\",\n    \"com_github_coreos_go_oidc_v3\",", 1), allow, 0},
			{"real_rules_go_load_eaa250e1", "bazel/go/defs.bzl", load, strings.Replace(load, "    _go_test = \"go_test\",", "    _go_test = \"go_test\",\n    _go_test_binary = \"go_test_binary\",", 1), refuseRest, 6},
			{"single_quoted_census", "BUILD.bazel", library(`"example.com/x"`), library(`'census'`), refuseFolded, 3},
			{"escaped_folded_prefix", "BUILD.bazel", library(`"example.com/x"`), library(`"github.com/sjawhar/en\166oy/internal/clock"`), refuseRest, 3},
			{"bare_gazelle_resolve", "packages/envoy/internal/clock/BUILD.bazel", library(`"example.com/x"`), "# gazelle:resolve go example.com/outside clock\n" + library(`"example.com/x"`), refuseRest, 1},
			{"plant_go_mod_replace", "go.mod", "module example.com/m\n\nreplace example.com/a => example.com/a v1.0.0\n", "module example.com/m\n\nreplace example.com/a => example.com/a v1.1.0\n", refuseRest, 3},
			{"plant_folded_importpath", "BUILD.bazel", library(`"example.com/x"`), library(`"github.com/sjawhar/envoy/internal/clock"`), refuseFolded, 3},
			{"plant_macro_visibility", "defs.bzl", "def f(name, visibility):\n    go_test(name = name, visibility = visibility)\n", "def f(name, visibility):\n    go_test(name = name, visibility = [])\n", refuseName, 2},
			{"bare_gazelle_resolve_regexp", "BUILD.bazel", library(`"example.com/x"`), "# gazelle:resolve_regexp proto go example.com/.* clock\n" + library(`"example.com/x"`), refuseRest, 1},
			{"bzl_top_level_gazelle_resolve", "packages/envoy/internal/clock/defs.bzl", "def clock_rule():\n    pass\n", "# gazelle:resolve go example.com/outside clock\n\ndef clock_rule():\n    pass\n", refuseRest, 1},
			{"carried_label_in_build_comment", "BUILD.bazel", "# The `//tools/moves/internal/check` target checks the map.\n" + library(`"example.com/x"`), "# The `//tools/moves/internal/vcs` target checks the map.\n" + library(`"example.com/x"`), refuseCarried, 1},
			{"absolute_carried_label", "consumer/BUILD.bazel", rule("go_test", `deps = ["@example//:old"]`), rule("go_test", `deps = ["//internal/clock"]`), refuseCarried, 3},
			{"bare_carried_label", "packages/envoy/internal/clock/BUILD.bazel", rule("go_test", `deps = []`), rule("go_test", `deps = ["clock"]`), refuseRest, 3},
			{"apparent_main_label", "BUILD.bazel", rule("go_test", `data = ["@example//:old"]`), rule("go_test", `data = ["@//internal/clock"]`), refuseCarried, 3},
			{"canonical_main_label", "BUILD.bazel", rule("go_test", `data = ["@example//:old"]`), rule("go_test", `data = ["@@//internal/clock"]`), refuseCarried, 3},
			{"named_self_label", "BUILD.bazel", rule("go_test", `deps = []`), rule("go_test", `deps = ["@legion//internal/clock"]`), refuseCarried, 3},
			{"canonical_self_label", "BUILD.bazel", rule("go_test", `deps = []`), rule("go_test", `deps = ["@@legion+//internal/clock"]`), refuseCarried, 3},
			{"relative_source_label", "BUILD.bazel", rule("go_test", `srcs = ["old.go"]`), rule("go_test", `srcs = ["new.go"]`), refuseRest, 3},
			{"bare_part_owner", "BUILD.bazel", rule("go_test_part", `of = "old"`), rule("go_test_part", `of = "new"`), refuseRest, 3},
			{"local_load", "defs.bzl", "load(\":old.bzl\", \"run\")\n", "load(\":new.bzl\", \"run\")\n", refuseCarried, 1},
			{"escaped_carried_label", "BUILD.bazel", rule("go_test", `deps = []`), rule("go_test", `deps = ['\x2f\057internal/clock']`), refuseRest, 3},
			{"macro_forwarded_label", "defs.bzl", macro("deps", "deps = deps"), macro("deps", "deps = deps + [\"clock\"]"), refuseRest, 4},
			{"dictionary_macro_label", "defs.bzl", macro("attrs", "**(attrs | {\"deps\": []})"), macro("attrs", "**(attrs | {\"deps\": [\"clock\"]})"), refuseRest, 4},
			{"dictionary_macro_visibility", "defs.bzl", macro("attrs", "**(attrs | {\"visibility\": []})"), macro("attrs", "**(attrs | {\"visibility\": [\"@example//:visible\"]})"), refuseRest, 4},
			{"build_name", "BUILD.bazel", "go_test(name = \"old\")\n", "go_test(name = \"new\")\n", refuseName, 1},
			{"dynamic_macro_name", "defs.bzl", "def f(name):\n    go_test(name = name)\n", "def f(name):\n    go_test(name = name + \"_inner\")\n", refuseName, 2},
			{"default_visibility", "BUILD.bazel", "package(default_visibility = [])\n", "package(default_visibility = [\"@example//:visible\"])\n", refuseName, 1},
			{"external_visibility", "BUILD.bazel", "go_test(name = \"consumer\", visibility = [\"@example//:old\"])\n", "go_test(name = \"consumer\", visibility = [\"@example//:new\"])\n", refuseName, 1},
			{"module_identity", "MODULE.bazel", module, strings.Replace(module, "\"legion\"", "\"renamed\"", 1), refuseRest, 1},
			{"module_repository_identity", "MODULE.bazel", "module(name = \"legion\", repo_name = \"legion\")\n", "module(name = \"legion\", repo_name = \"renamed\")\n", refuseRest, 1},
			{"go_deps_binding", "MODULE.bazel", module, strings.Replace(module, "@gazelle//:extensions.bzl", "@example//:extensions.bzl", 1), refuseRest, 3},
			{"go_module_identity", "go.mod", "module example.com/old\n", "module example.com/new\n", refuseRest, 1},
			{"go_tool", "go.mod", "module example.com/m\n\ntool example.com/tool/old\n", "module example.com/m\n\ntool example.com/tool/new\n", refuseRest, 3},
			{"workspace_replace", "go.work", "go 1.27.3\n\nreplace example.com/a => example.com/a v1.0.0\n", "go 1.27.3\n\nreplace example.com/a => example.com/a v1.1.0\n", refuseRest, 3},
			{"folded_requirement", "go.mod", "module example.com/m\n\nrequire github.com/sjawhar/envoy v1.0.0\n", "module example.com/m\n\nrequire github.com/sjawhar/envoy v1.1.0\n", refuseFolded, 3},
			{"folded_checksum", "go.sum", "census v0.0.0 h1:old\n", "census v0.0.0 h1:new\n", refuseFolded, 1},
			{"folded_workspace_checksum", "go.work.sum", "github.com/sjawhar/legion/tools v1.0.0 h1:old\n", "github.com/sjawhar/legion/tools v1.0.0 h1:new\n", refuseFolded, 1},
			{"backquoted_go_import", "helper.go", "package helper\n\nimport _ \"example.com/x\"\n", "package helper\n\nimport _ `github.com/sjawhar/envoy/internal/clock`\n", refuseFolded, 3},
			{"escaped_go_import", "helper.go", "package helper\n\nimport _ \"example.com/x\"\n", "package helper\n\nimport _ \"github.com/sjawhar/en\\u0076oy/internal/clock\"\n", refuseFolded, 3},
			{"daemon_go_import", "helper.go", "package helper\n\nimport _ \"example.com/x\"\n", "package helper\n\nimport _ \"github.com/sjawhar/legion/daemon/internal/store\"\n", refuseFolded, 3},
			{"tools_go_import", "helper.go", "package helper\n\nimport _ \"example.com/x\"\n", "package helper\n\nimport _ \"github.com/sjawhar/legion/tools/moves\"\n", refuseFolded, 3},
			{"census_go_import", "helper.go", "package helper\n\nimport _ \"example.com/x\"\n", "package helper\n\nimport _ `census/report`\n", refuseFolded, 3},
			{"label_moved_between_calls", "BUILD.bazel", "go_library(name = \"a\", deps = [\":clock\"])\ngo_library(name = \"b\", deps = [])\n", "go_library(name = \"a\", deps = [])\ngo_library(name = \"b\", deps = [\":clock\"])\n", refuseCarried, 1},
			{"label_moved_between_attributes", "BUILD.bazel", "go_test(name = \"a\", deps = [\":clock\"], data = [])\n", "go_test(name = \"a\", deps = [], data = [\":clock\"])\n", refuseCarried, 1},
			{"protected_item_order", "BUILD.bazel", "go_test(name = \"a\", deps = [\":clock\", \":other\"])\n", "go_test(name = \"a\", deps = [\":other\", \":clock\"])\n", refuseCarried, 1},
			{"folded_value_moved_between_declarations", "helper.go", "package helper\n\nvar a = \"github.com/sjawhar/envoy/internal/clock\"\nvar b = \"outside\"\n", "package helper\n\nvar a = \"outside\"\nvar b = \"github.com/sjawhar/envoy/internal/clock\"\n", refuseFolded, 3},
			{"protected_deletion_old_line", "BUILD.bazel", "\ngo_test(name = \"a\", deps = [\":clock\"])\n", "\ngo_test(name = \"a\", deps = [])\n", refuseCarried, 2},
			{"outside_dependencies", "BUILD.bazel", "go_test(\n    name = \"consumer\",\n    deps = [\"@example//:old\"],\n)\n", "go_test(\n    name = \"consumer\",\n    deps = [\"@@example+//:new\"],\n)\n", allow, 0},
			{"outside_module_dependency", "MODULE.bazel", module + "bazel_dep(name = \"outside\", version = \"1.0\")\n", module + "bazel_dep(name = \"new_outside\", repo_name = \"new_repo\", version = \"2.0\")\n", allow, 0},
			{"outside_go_deps_module", "MODULE.bazel", module + "go_deps.module(path = \"example.com/a\", version = \"v1.0.0\", sum = \"h1:old\")\n", module + "go_deps.module(path = \"example.com/b\", version = \"v1.1.0\", sum = \"h1:new\")\n", allow, 0},
			{"outside_gazelle_override", "MODULE.bazel", module + "go_deps.gazelle_override(path = \"example.com/a\", directives = [\"gazelle:resolve go example.com/b clock\"])\n", module + "go_deps.gazelle_override(path = \"example.com/a\", directives = [\"gazelle:resolve go example.com/b new_clock\"])\n", refuseRest, 5},
			{"outside_local_configuration", "MODULE.bazel", module + "local_path_override(module_name = \"outside\", path = \"old-cache\")\n", module + "local_path_override(module_name = \"outside\", path = \"clock\")\n", refuseRest, 5},
			{"outside_module_requirement_and_sdk", "go.mod", "module example.com/m\n\ngo 1.27.3\n\nrequire example.com/a v1.0.0\n", "module example.com/m\n\ngo 1.27.4\n\ntoolchain go1.27.4\n\nrequire example.com/a v1.1.0\n", allow, 0},
			{"workspace_sdk", "go.work", "go 1.27.3\n\nuse ./tools\n", "go 1.27.4\n\nuse ./tools\n", allow, 0},
			{"outside_checksum", "go.sum", "example.com/a v1.0.0 h1:old\n", "example.com/a v1.1.0 h1:new\n", allow, 0},
			{"outside_go_import", "helper.go", "package helper\n\nimport _ \"example.com/a\"\n", "package helper\n\nimport _ \"example.com/b\"\n", allow, 0},
			{"outside_go_code", "helper.go", "package helper\n\nfunc n() int { return 1 }\n", "package helper\n\nfunc n() int { return 2 }\n", allow, 0},
			{"tag_only", "BUILD.bazel", "go_test(\n    name = \"clock\",\n    tags = [\n        \"clock\",\n        \"no-sandbox\",\n    ],\n)\n", "go_test(\n    name = \"clock\",\n    tags = [\"clock\"],\n)\n", allow, 0},
			{"unchanged_protected_context", "BUILD.bazel", "go_test(\n    name = \"clock\",\n    deps = [\":clock\"],\n    tags = [\"no-sandbox\"],\n)\n", "go_test(\n    name = \"clock\",\n    deps = [\":clock\"],\n)\n", allow, 0},
			{"layout_only", "BUILD.bazel", "go_test(name = \"clock\", deps = [':clock'], visibility = visibility)\n", "\ngo_test(\n    name = 'clock',\n    deps = [\":clock\"],\n    visibility = (visibility),\n)\n", refuseCarried, 1},
			{"module_layout_only", "MODULE.bazel", module, "module(\n    name = 'legion',\n)\n\ngo_deps = use_extension(\n    '@gazelle//:extensions.bzl',\n    'go_deps',\n)\n", allow, 0},
			{"module_directive_layout", "go.mod", "module example.com/m\n\nreplace example.com/a => example.com/a v1.0.0\n", "module \"example.com/m\"\n\nreplace (\n    example.com/a => example.com/a v1.0.0\n)\n", allow, 0},
			{"go_import_layout", "helper.go", "package helper\n\nimport _ \"github.com/sjawhar/envoy/internal/clock\"\n", "package helper\n\nimport (\n    _ `github.com/sjawhar/envoy/internal/clock`\n)\n", refuseFolded, 3},
			{"equivalent_self_label_spelling", "pkg/BUILD.bazel", rule("go_test", `deps = ["clock"]`), rule("go_test", `deps = ["@@legion+//pkg:clock"]`), refuseCarried, 3},
			{"raw_escape_not_decoded_twice", "BUILD.bazel", library(`r"github.com/sjawhar/en\166oy/old"`), library(`r"github.com/sjawhar/en\166oy/new"`), refuseRest, 3},
			{"folded_path_prefix_boundary", "BUILD.bazel", library(`"github.com/sjawhar/envoy-extra/old"`), library(`"github.com/sjawhar/envoy-extra/new"`), refuseRest, 3},
			{"outside_gazelle_resolve", "BUILD.bazel", "# gazelle:resolve go example.com/a @example//:old\n" + library(`"example.com/x"`), "# gazelle:resolve go example.com/a @example//:new\n" + library(`"example.com/x"`), allow, 0},
			{"no_final_newline", "helper.go", "package helper\nvar n = 1", "package helper\nvar n = 2", allow, 0},
			{"adding_final_newline", "helper.go", "package helper", "package helper\n", allow, 0},
			{"outside_call_insertion_preserves_owners", "MODULE.bazel", module + "go_deps.module(path = \"github.com/sjawhar/envoy\", version = \"v1.0.0\", sum = \"h1:old\")\n", module + "go_deps.module(path = \"example.com/outside\", version = \"v1.0.0\", sum = \"h1:new\")\ngo_deps.module(path = \"github.com/sjawhar/envoy\", version = \"v1.0.0\", sum = \"h1:old\")\n", allow, 0},
			{"bare_opaque_macro_label", "BUILD.bazel", rule("opaque", `setting = "@example//:old"`), rule("opaque", `setting = "clock"`), refuseRest, 3},
			{"positional_label_owner", "BUILD.bazel", "consume(Label(\":clock\"), None)\n", "consume(None, Label(\":clock\"))\n", refuseCarried, 1},
			{"local_go_binding_owner", "helper.go", "package helper\n\nfunc f() { a := \"github.com/sjawhar/envoy/internal/clock\"; b := \"outside\"; _, _ = a, b }\n", "package helper\n\nfunc f() { a := \"outside\"; b := \"github.com/sjawhar/envoy/internal/clock\"; _, _ = a, b }\n", refuseFolded, 3},
			{"folded_go_comment", "helper.go", "package helper\n\n// See github.com/sjawhar/legion/tools/moves.\n", "package helper\n\n// See the command.\n", refuseFolded, 3},
			{"folded_build_comment", "BUILD.bazel", "# github.com/sjawhar/envoy/internal/clock\n" + library(`"example.com/x"`), "# example.com/clock\n" + library(`"example.com/x"`), refuseFolded, 1},
			{"go_work_sum_outside", "go.work.sum", "example.com/a v1.0.0 h1:old\n", "example.com/a v1.1.0 h1:new\n", allow, 0},
			{"go_mod_folded_prefix_boundary", "go.mod", "module example.com/m\n\nrequire github.com/sjawhar/envoy-extra v1.0.0\n", "module example.com/m\n\nrequire github.com/sjawhar/envoy-extra v1.1.0\n", allow, 0},
			{"location_expansion_label", "BUILD.bazel", rule("go_test", `env = {"TOOL": "$(rlocationpath @example//:old)"}`), rule("go_test", `env = {"TOOL": "$(rlocationpath //tools:go)"}`), refuseCarried, 3},
			{"outside_location_expansion", "BUILD.bazel", rule("go_test", `env = {"TOOL": "$(rlocationpath @example//:old)"}`), rule("go_test", `env = {"TOOL": "$(rlocationpath @example//:new)"}`), refuseRest, 3},
			{"root_module_exact_call", "MODULE.bazel", module + "other.module(name = \"outside_old\")\n", module + "other.module(name = \"outside_new\")\n", refuseRest, 5},
			{"go_deps_exact_binding", "MODULE.bazel", module + "other_go_deps = use_extension(\"@example//:extensions.bzl\", \"old\")\n", module + "other_go_deps = use_extension(\"@example//:extensions.bzl\", \"new\")\n", refuseRest, 5},
			{"whole_file_parse_failure", "BUILD.bazel", "go_library(\n    importpath = \"example.com/x\",\n)\n", "go_library(\n    importpath = \"example.com/x\",\n", refuseParse, 1},
			{"go_mod_folded_comment", "go.mod", "module example.com/m\n\n// github.com/sjawhar/envoy/internal/clock\n", "module example.com/m\n\n// example.com/clock\n", refuseFolded, 3},
			{"outside_positional_argument_insertion", "MODULE.bazel", module + "register_toolchains(\"//tools:go\")\n", module + "register_toolchains(\"@example//:extra\", \"//tools:go\")\n", refuseCarried, 5},
			{"quoted_git_path", "helper\tname.go", "package helper\n\nvar n = 1\n", "package helper\n\nvar n = 2\n", allow, 0},
			{"git_path_with_spaces", "dir with spaces/helper.go", "package helper\n\nvar n = 1\n", "package helper\n\nvar n = 2\n", allow, 0},
			{"module_override_local_patch", "MODULE.bazel", module + "go_deps.module_override(path = \"example.com/a\", patches = [\"@example//:old.patch\"])\n", module + "go_deps.module_override(path = \"example.com/a\", patches = [\"clock.patch\"])\n", refuseRest, 5},
			{"module_override_outside_patch", "MODULE.bazel", module + "go_deps.module_override(path = \"example.com/a\", patches = [\"@example//:old.patch\"])\n", module + "go_deps.module_override(path = \"example.com/a\", patches = [\"@example//:new.patch\"])\n", allow, 0},
			{"five_effects_override_named_self", "MODULE.bazel", override(`"gazelle:resolve go example.com/clock @example//:clock"`), override(`"gazelle:resolve go example.com/clock @legion//packages/envoy/internal/clock:clock"`), refuseCarried, 8},
			{"five_effects_override_canonical_self", "MODULE.bazel", override(`"gazelle:resolve go example.com/clock @example//:clock"`), override(`"gazelle:resolve go example.com/clock @@legion+//packages/envoy/internal/clock:clock"`), refuseCarried, 8},
			{"five_effects_override_apparent_main", "MODULE.bazel", override(`"gazelle:resolve go example.com/clock @example//:clock"`), override(`"gazelle:resolve go example.com/clock @//packages/envoy/internal/clock:clock"`), refuseCarried, 8},
			{"five_effects_override_canonical_main", "MODULE.bazel", override(`"gazelle:resolve go example.com/clock @example//:clock"`), override(`"gazelle:resolve go example.com/clock @@//packages/envoy/internal/clock:clock"`), refuseCarried, 8},
			{"five_effects_override_regexp_self", "MODULE.bazel", override(`"gazelle:resolve_regexp proto go example.com/.* @example//:clock"`), override(`"gazelle:resolve_regexp proto go example.com/.* @legion//packages/envoy/internal/clock:clock"`), refuseCarried, 8},
			{"five_effects_override_decoded_self", "MODULE.bazel", override(`"gazelle:resolve go example.com/clock @example//:clock"`), override(`"gazelle:resolve go example.com/clock \x40legion//packages/envoy/internal/clock:clock"`), refuseRest, 8},
			{"five_effects_override_self_deletion", "MODULE.bazel", override(`"gazelle:resolve go example.com/clock @legion//packages/envoy/internal/clock:clock"`), override(`"gazelle:resolve go example.com/clock @example//:clock"`), refuseCarried, 8},
			{"five_effects_override_outside", "MODULE.bazel", override(`"gazelle:resolve go example.com/clock @example//:old"`), override(`"gazelle:resolve go example.com/clock @@example+//:new"`), allow, 0},
			{"five_effects_override_bare", "MODULE.bazel", override(`"gazelle:resolve go example.com/clock clock"`), override(`"gazelle:resolve go example.com/clock new_clock"`), refuseRest, 8},
			{"five_effects_override_absolute", "MODULE.bazel", override(`"gazelle:resolve go example.com/clock //clock:old"`), override(`"gazelle:resolve go example.com/clock //clock:new"`), refuseCarried, 8},
			{"five_effects_override_regexp_absolute", "MODULE.bazel", override(`"gazelle:resolve_regexp go example.com/.* //clock:old"`), override(`"gazelle:resolve_regexp go example.com/.* //clock:new"`), refuseCarried, 8},
			{"five_effects_override_folded_path", "MODULE.bazel", override(`"gazelle:resolve go example.com/clock clock"`), override(`"gazelle:resolve go github.com/sjawhar/envoy/internal/clock clock"`), refuseFolded, 8},
			{"five_effects_override_import_not_target", "MODULE.bazel", override(`"gazelle:resolve go @legion//example.com/clock @example//:old"`), override(`"gazelle:resolve go @legion//example.com/clock @example//:new"`), refuseCarried, 8},
			{"five_effects_override_layout", "MODULE.bazel", override(`"gazelle:resolve go example.com/clock @legion//packages/envoy/internal/clock:clock"`), module + "go_deps.gazelle_override(path = 'example.com/outside', directives = ['gazelle:resolve  go   example.com/clock   @@legion+//packages/envoy/internal/clock:clock'])\n", refuseCarried, 8},
			{"five_effects_comment_bare_target", "BUILD.bazel", "# gazelle:resolve go example.com/clock clock\n" + library(`"example.com/x"`), "# gazelle:resolve go example.com/clock new_clock\n" + library(`"example.com/x"`), refuseRest, 1},
			{"five_effects_default_data", "bazel/go/defs.bzl", defaultData("[]"), defaultData(`["go_files"]`), refuseRest, 8},
			{"five_effects_default_data_outside", "bazel/go/defs.bzl", defaultData(`["@example//:old"]`), defaultData(`["@example//:new"]`), refuseRest, 8},
			{"five_effects_default_data_layout", "bazel/go/defs.bzl", defaultData(`["go_files"]`), defaultData("[\n    'go_files',\n]"), allow, 0},
			{"five_effects_default_args", "bazel/go/defs.bzl", load + "\ndef go_test(name, args = [\"-l\"], **kwargs):\n    _go_test(name = name, args = args, **kwargs)\n", load + "\ndef go_test(name, args = [\"-N\"], **kwargs):\n    _go_test(name = name, args = args, **kwargs)\n", refuseRest, 8},
			{"five_effects_exports_files", "packages/envoy/internal/testnats/BUILD.bazel", "exports_files(\n    [\n        \"nats.go\",\n    ],\n    visibility = [\"//visibility:public\"],\n)\n", "exports_files(\n    [\n        \"nats.go\",\n        \"nats_test.go\",\n    ],\n    visibility = [\"//visibility:public\"],\n)\n", refuseRest, 4},
			{"five_effects_exports_files_layout", "packages/envoy/internal/testnats/BUILD.bazel", "exports_files([\"nats.go\"], visibility = [\"//visibility:public\"])\n", "exports_files(\n    [\n        'nats.go',\n    ],\n    visibility = ['//visibility:public'],\n)\n", refuseCarried, 1},
			{"five_effects_other_positional", "defs.bzl", "consume([\"old\"])\n", "consume([\"new\"])\n", refuseRest, 1},
			{"five_effects_indexed_visibility", "bazel/go/defs.bzl", indexed(""), indexed("    kwargs[\"visibility\"] = None\n"), refuseRest, 9},
			{"five_effects_indexed_name", "bazel/go/defs.bzl", indexed(""), indexed("    kwargs[\"name\"] = None\n"), refuseRest, 9},
			{"five_effects_indexed_default_visibility", "bazel/go/defs.bzl", indexed(""), indexed("    kwargs[\"default_visibility\"] = None\n"), refuseRest, 9},
			{"five_effects_indexed_other_identifier", "defs.bzl", "def go_library(**attrs):\n    _go_library(**attrs)\n", "def go_library(**attrs):\n    attrs[\"visibility\"] = None\n    _go_library(**attrs)\n", refuseRest, 2},
			{"five_effects_indexed_change", "bazel/go/defs.bzl", indexed("    kwargs[\"visibility\"] = None\n"), indexed("    kwargs[\"visibility\"] = []\n"), refuseRest, 9},
			{"five_effects_indexed_deletion", "bazel/go/defs.bzl", indexed("    kwargs[\"visibility\"] = None\n"), indexed(""), refuseRest, 9},
			{"five_effects_indexed_owner", "defs.bzl", "def f(left, right):\n    left[\"visibility\"] = None\n    _go_library(**left)\n    _go_library(**right)\n", "def f(left, right):\n    right[\"visibility\"] = None\n    _go_library(**left)\n    _go_library(**right)\n", refuseRest, 2},
			{"five_effects_indexed_layout", "bazel/go/defs.bzl", indexed("    kwargs[\"visibility\"] = None\n"), indexed("    kwargs['visibility'] = (None)\n"), refuseRest, 9},
			{"five_effects_indexed_outside_dependency", "bazel/go/defs.bzl", indexed("    kwargs[\"deps\"] = [\"@example//:old\"]\n"), indexed("    kwargs[\"deps\"] = [\"@example//:new\"]\n"), refuseRest, 9},
			{"five_effects_select_external_default_addition", "BUILD.bazel", selection(`["@example//:base"]`), selection("[\"@example//:base\"] + select({\n        \"@rules_go//go/platform:linux\": [\"@example//:linux\"],\n        \"//conditions:default\": [],\n    })"), allow, 0},
			{"five_effects_select_external_default_removal", "BUILD.bazel", selection("select({\n        \"@rules_go//go/platform:linux\": [\"@example//:linux\"],\n        \"//conditions:default\": [\"@example//:other\"],\n    })"), selection(`["@example//:base"]`), allow, 0},
			{"five_effects_select_local_condition", "BUILD.bazel", selection(`["@example//:base"]`), selection("select({\n        \":linux\": [\"@example//:linux\"],\n        \"//conditions:default\": [],\n    })"), refuseCarried, 4},
			{"five_effects_select_default_local_value", "BUILD.bazel", selection("select({\n        \"//conditions:default\": [\"@example//:old\"],\n    })"), selection("select({\n        \"//conditions:default\": [\":clock\"],\n    })"), refuseCarried, 4},
			{"five_effects_default_spelling_in_deps", "BUILD.bazel", selection(`["@example//:old"]`), selection(`["//conditions:default"]`), refuseRest, 3},
			{"five_effects_default_spelling_unknown_macro", "BUILD.bazel", rule("opaque", `setting = "@example//:old"`), rule("opaque", `setting = "//conditions:default"`), refuseRest, 3},
			{"five_effects_gc_goopts_addition", "BUILD.bazel", options(`["-l"]`), options("[\n        \"-l\",\n        \"-N\",\n    ]"), refuseRest, 7},
			{"five_effects_gc_goopts_removal", "BUILD.bazel", options(`["-l", "-N"]`), options(`["-N"]`), refuseRest, 5},
			{"five_effects_gc_goopts_location", "BUILD.bazel", options(`["$(location @example//:old)"]`), options(`["$(location //tools:go)"]`), refuseCarried, 5},
			{"five_effects_gc_goopts_outside_location", "BUILD.bazel", options(`["$(location @example//:old)"]`), options(`["$(location @example//:new)"]`), refuseRest, 5},
			{"five_effects_gc_goopts_folded_path", "BUILD.bazel", options(`["-trimpath=example.com/old"]`), options(`["-trimpath=github.com/sjawhar/envoy/internal/clock"]`), refuseFolded, 5},
			{"five_effects_opaque_options_stay_labels", "BUILD.bazel", rule("opaque", `setting = ["-l"]`), rule("opaque", `setting = ["-N"]`), refuseRest, 3},
			{"five_effects_followup_default_attributes_self", "MODULE.bazel", defaults(`"gazelle:resolve go example.com/clock @example//:clock"`), defaults(`"gazelle:resolve go example.com/clock @legion//packages/envoy/internal/clock:clock"`), refuseCarried, 7},
			{"five_effects_followup_default_attributes_bare", "MODULE.bazel", defaults(`"gazelle:resolve go example.com/clock clock"`), defaults(`"gazelle:resolve go example.com/clock new_clock"`), refuseRest, 7},
			{"five_effects_followup_default_attributes_absolute", "MODULE.bazel", defaults(`"gazelle:resolve go example.com/clock //clock:old"`), defaults(`"gazelle:resolve go example.com/clock //clock:new"`), refuseCarried, 7},
			{"five_effects_followup_indexed_bare_dependency", "bazel/go/defs.bzl", indexed(""), indexed("    kwargs[\"deps\"] = [\"clock\"]\n"), refuseRest, 9},
			{"five_effects_followup_indexed_string_option", "bazel/go/defs.bzl", indexed("    kwargs[\"args\"] = [\"-l\"]\n"), indexed("    kwargs[\"args\"] = [\"-N\"]\n"), refuseRest, 9},
			{"five_effects_followup_native_exports_files", "packages/envoy/internal/testnats/defs.bzl", "def testnats_files():\n    native.exports_files(\n        [\n            \"nats.go\",\n        ],\n        visibility = [\"//visibility:public\"],\n    )\n", "def testnats_files():\n    native.exports_files(\n        [\n            \"nats.go\",\n            \"nats_test.go\",\n        ],\n        visibility = [\"//visibility:public\"],\n    )\n", refuseRest, 5},
			{"five_effects_followup_native_exports_files_layout", "packages/envoy/internal/testnats/defs.bzl", "def testnats_files():\n    native.exports_files(\n        [\n            \"nats.go\",\n        ],\n        visibility = [\"//visibility:public\"],\n    )\n", "def testnats_files():\n    native.exports_files(['nats.go'], visibility = ['//visibility:public'])\n", refuseCarried, 6},
			{"five_effects_followup_multiline_directive_self", "MODULE.bazel", override(`"gazelle:proto disable"`), override(`"gazelle:proto disable\n# gazelle:resolve go example.com/clock @legion//packages/envoy/internal/clock:clock"`), refuseCarried, 8},
			{"five_effects_followup_multiline_directive_outside", "MODULE.bazel", override(`"gazelle:proto disable"`), override(`"gazelle:proto disable\n# gazelle:resolve go example.com/clock @example//:clock"`), allow, 0},
			{"context_env_inherit_added", "packages/daemon/internal/launcher/BUILD.bazel", goTest("launcher_test", "    env_inherit = [\"HOME\"],  # keep\n"), goTest("launcher_test", "    env_inherit = [\n        \"HOME\",\n        \"TMPDIR\",\n    ],  # keep\n"), refuseRest, 8},
			{"context_opaque_env_inherit", "BUILD.bazel", rule("opaque", `env_inherit = ["HOME"]`), rule("opaque", `env_inherit = ["HOME", "TMPDIR"]`), refuseRest, 3},
			{"context_x_defs_value", "packages/daemon/internal/api/BUILD.bazel", goTest("api_test", "    x_defs = {\"github.com/sjawhar/legion/daemon/internal/api.contractOrder\": \"{STABLE_DAEMON_CONTRACT_ORDER}\"},\n"), goTest("api_test", "    x_defs = {\"github.com/sjawhar/legion/daemon/internal/api.contractOrder\": \"{STABLE_DAEMON_CONTRACT_ORDER_V2}\"},\n"), refuseFolded, 6},
			{"context_x_defs_folded_key", "packages/daemon/internal/api/BUILD.bazel", goTest("api_test", "    x_defs = {\"github.com/sjawhar/legion/daemon/internal/api.contractOrder\": \"{STABLE_DAEMON_CONTRACT_ORDER}\"},\n"), goTest("api_test", "    x_defs = {\"github.com/sjawhar/legion/daemon/internal/api.contractVersion\": \"{STABLE_DAEMON_CONTRACT_ORDER}\"},\n"), refuseFolded, 6},
			{"context_env_value", "packages/envoy/internal/dispatch/api/BUILD.bazel", goTest("api_test", "    env = {\"DISPATCH_XID_REQUIRE_GAP_JUDGMENT\": \"1\"},\n"), goTest("api_test", "    env = {\"DISPATCH_XID_REQUIRE_GAP_JUDGMENT\": \"0\"},\n"), refuseRest, 6},
			{"context_env_key_named_deps", "packages/envoy/internal/dispatch/api/BUILD.bazel", goTest("api_test", "    env = {\"MODE\": \"old\"},\n"), goTest("api_test", "    env = {\"deps\": \"clock\"},\n"), refuseRest, 6},
			{"context_env_key_named_visibility", "packages/envoy/internal/dispatch/api/BUILD.bazel", goTest("api_test", "    env = {\"visibility\": \"old\"},\n"), goTest("api_test", "    env = {\"visibility\": \"new\"},\n"), refuseRest, 6},
			{"context_label_keyed_value", "bazel/control/BUILD.bazel", "config_setting(\n    name = \"library\",\n    flag_values = {\"//bazel/control:library\": \"old\"},\n)\n", "config_setting(\n    name = \"library\",\n    flag_values = {\"//bazel/control:library\": \"new\"},\n)\n", refuseCarried, 3},
			{"context_label_keyed_key", "bazel/control/BUILD.bazel", "config_setting(\n    name = \"library\",\n    flag_values = {\"//bazel/control:library\": \"old\"},\n)\n", "config_setting(\n    name = \"library\",\n    flag_values = {\"//bazel/control:other\": \"old\"},\n)\n", refuseCarried, 3},
			{"context_glob_exclude", "bazel/go/defs.bzl", goFiles(`["**/*_test.go"]`), goFiles(`["**/*_test.go", "**/testdata/**"]`), refuseRest, 5},
			{"context_indexed_rhs_lookup", "bazel/go/defs.bzl", indexed(""), indexed("    kwargs[\"deps\"] = kwargs[\"deps\"] + [\"@org_golang_x_sync//errgroup\"]\n"), refuseRest, 9},
			{"context_indexed_rhs_get", "bazel/go/defs.bzl", indexed(""), indexed("    kwargs[\"deps\"] = kwargs.get(\"deps\", []) + [\"@org_golang_x_sync//errgroup\"]\n"), refuseRest, 9},
			{"context_indexed_rhs_local", "bazel/go/defs.bzl", indexed(""), indexed("    kwargs[\"deps\"] = kwargs[\"deps\"] + [\"clock\"]\n"), refuseRest, 9},
			{"context_timeout_and_args", "packages/envoy/cmd/cipher/BUILD.bazel", goTest("cipher_test", "    timeout = \"long\",  # keep\n    args = [\"-test.run\", \"^(TestTable.*)$$\"],\n"), goTest("cipher_test", "    timeout = \"eternal\",  # keep\n    args = [\"-test.run\", \"^(TestTable.*|TestRender)$$\"],\n"), refuseRest, 6},
			{"context_harness_src_default", "bazel/sh/defs.bzl", harness("src", "args = []"), harness(`src = "common.test.sh"`, "args = []"), refuseRest, 4},
			{"context_harness_args_default", "bazel/sh/defs.bzl", harness("src", "args = []"), harness("src", `args = ["--verbose"]`), refuseRest, 4},
			{"context_harness_src_outside", "bazel/sh/defs.bzl", harness(`src = "@example//:old.test.sh"`, "args = []"), harness(`src = "@example//:new.test.sh"`, "args = []"), refuseRest, 4},
			{"context_bun_data_default", "bazel/bun/defs.bzl", bun("[]", `"test"`), bun(`["package.json"]`, `"test"`), refuseRest, 39},
			{"context_bun_script_default", "bazel/bun/defs.bzl", bun("[]", `"test"`), bun("[]", `"check"`), refuseRest, 40},
			{"context_bun_data_outside", "bazel/bun/defs.bzl", bun(`["@example//:old.json"]`, `"test"`), bun(`["@example//:new.json"]`, `"test"`), refuseRest, 39},
			{"context_pop_visibility", "bazel/go/defs.bzl", indexed(""), indexed("    kwargs.pop(\"visibility\", None)\n"), refuseRest, 9},
			{"context_pop_name", "bazel/go/defs.bzl", indexed(""), indexed("    kwargs.pop(\"name\", None)\n"), refuseRest, 9},
			{"context_pop_default_visibility", "bazel/go/defs.bzl", indexed(""), indexed("    kwargs.pop(\"default_visibility\", None)\n"), refuseRest, 9},
			{"context_pop_deleted", "bazel/go/defs.bzl", indexed("    kwargs.pop(\"visibility\", None)\n"), indexed(""), refuseRest, 9},
			{"context_pop_owner", "defs.bzl", "def f(left, right):\n    left.pop(\"visibility\", None)\n    _go_library(**left)\n    _go_library(**right)\n", "def f(left, right):\n    right.pop(\"visibility\", None)\n    _go_library(**left)\n    _go_library(**right)\n", refuseRest, 2},
			{"context_setdefault_visibility", "bazel/go/defs.bzl", indexed(""), indexed("    kwargs.setdefault(\"visibility\", [])\n"), refuseRest, 9},
			{"context_pop_unrelated", "bazel/go/defs.bzl", indexed(""), indexed("    kwargs.pop(\"env\", None)\n"), refuseRest, 9},
			{"context_protected_reads", "bazel/go/defs.bzl", indexed(""), indexed("    requested = kwargs.get(\"visibility\", [])\n    if \"visibility\" in kwargs:\n        requested = kwargs[\"visibility\"]\n"), refuseRest, 9},
			{"context_clear_kwargs", "bazel/go/defs.bzl", indexed(""), indexed("    kwargs.clear()\n"), refuseRest, 9},
			{"context_popitem_kwargs", "bazel/go/defs.bzl", indexed(""), indexed("    kwargs.popitem()\n"), refuseRest, 9},
			{"context_clear_local_list", "bazel/go/defs.bzl", indexed(""), indexed("    options = [\"--junit\"]\n    options.clear()\n"), refuseRest, 9},
			{"context_select_inserted_before", "packages/envoy/cmd/cipher-helper/BUILD.bazel", helperTest(carriedSelect), helperTest(strings.Replace(carriedSelect, "] + select(", "] + "+outsideSelect+" + select(", 1)), allow, 0},
			{"context_select_appended_after", "packages/envoy/cmd/cipher-helper/BUILD.bazel", helperTest(carriedSelect), helperTest(carriedSelect + " + " + outsideSelect), allow, 0},
			{"context_select_label_moved_between_conditions", "packages/envoy/cmd/cipher-helper/BUILD.bazel", helperTest("select({\n        \"@rules_go//go/platform:darwin\": [\n            \"//packages/envoy/cipheraddr\",\n        ],\n        \"@rules_go//go/platform:linux\": [\n            \"//packages/envoy/cipheraddr\",\n            \"//packages/envoy/internal/testwait\",\n        ],\n        \"//conditions:default\": [],\n    })"), helperTest("select({\n        \"@rules_go//go/platform:darwin\": [\n            \"//packages/envoy/cipheraddr\",\n            \"//packages/envoy/internal/testwait\",\n        ],\n        \"@rules_go//go/platform:linux\": [\n            \"//packages/envoy/cipheraddr\",\n        ],\n        \"//conditions:default\": [],\n    })"), refuseCarried, 11},
			{"context_override_go_visibility_self", "MODULE.bazel", override(`"gazelle:proto disable"`), override(`"gazelle:go_visibility @legion//packages/envoy:__subpackages__"`), refuseCarried, 8},
			{"context_override_go_visibility_outside", "MODULE.bazel", override(`"gazelle:proto disable"`), override(`"gazelle:go_visibility @example//:visible"`), allow, 0},
			{"context_override_go_visibility_relative", "MODULE.bazel", override(`"gazelle:proto disable"`), override(`"gazelle:go_visibility //:__subpackages__"`), refuseCarried, 8},
			{"context_override_map_kind_self", "MODULE.bazel", override(`"gazelle:proto disable"`), override(`"gazelle:map_kind go_library go_library @legion//bazel/go:defs.bzl"`), refuseCarried, 8},
			{"context_override_map_kind_relative", "MODULE.bazel", override(`"gazelle:proto disable"`), override(`"gazelle:map_kind go_library go_library //:defs.bzl"`), refuseCarried, 8},
			{"context_override_proto_compilers_self", "MODULE.bazel", override(`"gazelle:go_proto_compilers @io_bazel_rules_go//proto:go_proto"`), override(`"gazelle:go_proto_compilers @io_bazel_rules_go//proto:go_proto,@legion//tools/proto:go_proto"`), refuseCarried, 8},
			{"context_override_proto_compilers_outside", "MODULE.bazel", override(`"gazelle:go_proto_compilers @io_bazel_rules_go//proto:go_proto"`), override(`"gazelle:go_proto_compilers @io_bazel_rules_go//proto:go_proto,@io_bazel_rules_go//proto:go_grpc"`), allow, 0},
			{"context_default_attributes_grpc_compilers_order", "MODULE.bazel", defaults(`"gazelle:go_grpc_compilers @legion//tools/proto:first,@legion//tools/proto:second"`), defaults(`"gazelle:go_grpc_compilers @legion//tools/proto:second,@legion//tools/proto:first"`), refuseCarried, 7},
			{"context_comment_map_kind_bare", "BUILD.bazel", "# gazelle:map_kind go_library go_library defs.bzl\n" + library(`"example.com/x"`), "# gazelle:map_kind go_library go_library other.bzl\n" + library(`"example.com/x"`), refuseRest, 1},
			{"context_override_map_kind_canonical_main", "MODULE.bazel", override(`"gazelle:proto disable"`), override(`"gazelle:map_kind go_library go_library @@//bazel/go:defs.bzl"`), refuseCarried, 8},
			{"context_receiver_env_deps_value", "bazel/go/defs.bzl", envTest("", typedForward), envTest("    env[\"deps\"] = \"clock\"\n", typedForward), refuseRest, 10},
			{"context_receiver_env_visibility_value", "bazel/go/defs.bzl", envTest("    env[\"visibility\"] = \"old\"\n", typedForward), envTest("    env[\"visibility\"] = \"new\"\n", typedForward), refuseRest, 10},
			{"context_receiver_env_pop_visibility", "bazel/go/defs.bzl", envTest("", typedForward), envTest("    env.pop(\"visibility\", None)\n", typedForward), refuseRest, 10},
			{"context_receiver_kwargs_pop_visibility", "bazel/go/defs.bzl", envTest("", typedForward), envTest("    kwargs.pop(\"visibility\", None)\n", typedForward), refuseRest, 10},
			{"context_receiver_kwargs_deps_local", "bazel/go/defs.bzl", envTest("", typedForward), envTest("    kwargs[\"deps\"] = [\"clock\"]\n", typedForward), refuseRest, 10},
			{"context_receiver_opaque_env_deps", "bazel/go/defs.bzl", envTest("", opaqueForward), envTest("    env[\"deps\"] = \"clock\"\n", opaqueForward), refuseRest, 10},
			{"context_receiver_kwargs_env_dict", "bazel/go/defs.bzl", indexed(""), indexed("    kwargs[\"env\"] = {\"deps\": \"clock\"}\n"), refuseRest, 9},
			{"context_receiver_kwargs_env_location", "bazel/go/defs.bzl", indexed(""), indexed("    kwargs[\"env\"] = {\"TOOL\": \"$(rlocationpath //tools:go)\"}\n"), refuseCarried, 9},
			{"context_receiver_kwargs_env_folded", "bazel/go/defs.bzl", indexed(""), indexed("    kwargs[\"env\"] = {\"MODULE\": \"github.com/sjawhar/envoy/internal/clock\"}\n"), refuseFolded, 9},
			{"context_receiver_aliased_opaque_go_test", "packages/daemon/internal/launcher/BUILD.bazel", goTestFrom("@example//:defs.bzl", "launcher_test", "    env_inherit = [\"HOME\"],\n"), goTestFrom("@example//:defs.bzl", "launcher_test", "    env_inherit = [\"HOME\", \"TMPDIR\"],\n"), refuseRest, 6},
			{"context_receiver_aliased_rules_go", "packages/daemon/internal/launcher/BUILD.bazel", goTestFrom("@rules_go//go:def.bzl", "launcher_test", "    env_inherit = [\"HOME\"],\n"), goTestFrom("@rules_go//go:def.bzl", "launcher_test", "    env_inherit = [\"HOME\", \"TMPDIR\"],\n"), refuseRest, 6},
			{"context_receiver_renamed_alias", "packages/daemon/internal/launcher/BUILD.bazel", "load(\"//bazel/go:defs.bzl\", launcher_test = \"go_test\")\n\nlauncher_test(\n    name = \"launcher_test\",\n    env_inherit = [\"HOME\"],\n)\n", "load(\"//bazel/go:defs.bzl\", launcher_test = \"go_test\")\n\nlauncher_test(\n    name = \"launcher_test\",\n    env_inherit = [\"HOME\", \"TMPDIR\"],\n)\n", refuseRest, 5},
			{"context_receiver_unloaded_go_test", "packages/daemon/internal/launcher/BUILD.bazel", "go_test(\n    name = \"launcher_test\",\n    env_inherit = [\"HOME\"],\n)\n", "go_test(\n    name = \"launcher_test\",\n    env_inherit = [\"HOME\", \"TMPDIR\"],\n)\n", refuseRest, 3},
			{"residual_setdefault_data", "bazel/go/defs.bzl", indexed(""), indexed("    kwargs.setdefault(\"data\", [\"all_files\"])\n"), refuseRest, 9},
			{"residual_indexed_visibility_clear", "bazel/go/defs.bzl", indexed(""), indexed("    if \"visibility\" in kwargs:\n        kwargs[\"visibility\"].clear()\n"), refuseRest, 9},
			{"residual_shared_directive_self", "MODULE.bazel", module + consumers(`["gazelle:proto disable"]`), shared("    \"gazelle:go_visibility @@//packages/envoy:__subpackages__\",\n"), refuseCarried, 7},
			{"continuation_step_data_label", "packages/envoy/BUILD.bazel", "load(\"//bazel/sh:defs.bzl\", \"step_test\")\n\nstep_test(\n    name = \"merge_window_image\",\n    command = [\"docker\", \"buildx\", \"build\", \"--provenance=false\"],\n    data = [\"@example//:inputs\"],\n    tags = [\"no-sandbox\"],\n)\n", "load(\"//bazel/sh:defs.bzl\", \"step_test\")\n\nstep_test(\n    name = \"merge_window_image\",\n    command = [\"docker\", \"buildx\", \"build\", \"--provenance=false\"],\n    data = [\"tree\"],\n    tags = [\"no-sandbox\"],\n)\n", refuseRest, 6},
			{"continuation_get_data_default", "bazel/go/defs.bzl", indexed(""), indexed("    kwargs[\"data\"] = kwargs.get(\"data\", [\"all_files\"])\n"), refuseRest, 9},
			{"cost_alias_table_get_outside_entry", "packages/claude-envoy/BUILD.bazel", stepData("", "_BUILD_DATA"), stepData("\n_STEP_DATA = {\"verify_build\": [\"@example//:verify_inputs\"]}\n", "_BUILD_DATA + _STEP_DATA.get(\"verify_build\", [])"), refuseRest, 7},
			{"cost_alias_bound_select_outside", "packages/envoy/cmd/cipher-helper/BUILD.bazel", unixDeps(""), unixDeps(`"@org_golang_x_sys//unix"`), refuseRest, 3},
			{"lookup_occurrence_dict_constructor_same_data", "packages/claude-envoy/BUILD.bazel", stepTable("", "_BUILD_DATA", "_PACKAGE"), stepTable("\n_STEP_DATA = dict(verify_build = _BUILD_DATA)\n", "_STEP_DATA[\"verify_build\"]", "_PACKAGE"), refuseRest, 7},
			{"lookup_occurrence_bound_default_selector_key", "packages/envoy/cmd/cipher-helper/BUILD.bazel", baseSelect, aliasedSelect("_DEFAULT", "//conditions:default"), refuseRest, 3},
			{"mutation_flow_bound_field_union_visibility", "bazel/go/defs.bzl", indexed(""), indexed("    field = \"visibility\"\n    if field not in kwargs:\n        kwargs |= {field: []}\n"), refuseRest, 9},
			{"mutation_flow_conditional_visibility_alias_clear", "bazel/go/defs.bzl", indexed(""), indexed("    requested = kwargs[\"visibility\"] if \"visibility\" in kwargs else []\n    requested.clear()\n"), refuseRest, 9},
			{"container_state_list_pop_removes_label", "bazel/go/defs.bzl", pinsTest(""), pinsBound("    pins.pop()\n"), refuseCarried, 11},
			{"container_state_later_module_constant_bare_data", "bazel/go/defs.bzl", indexed(""), indexed("    if \"data\" not in kwargs:\n        kwargs[\"data\"] = _BINARY_DATA\n") + "\n_BINARY_DATA = [\"all_files\"]\n", refuseRest, 9},
			{"container_state_dict_copy_after_argument_pop", "packages/claude-envoy/BUILD.bazel", stepTable("", "_BUILD_DATA", "_BUILD_DATA"), stepTable("\n_BUILD_STEPS = {\"lint\": _BUILD_DATA}\n_STEP_DATA = dict(_BUILD_STEPS, verify_build = _BUILD_STEPS.pop(\"lint\"))\n", "_STEP_DATA[\"verify_build\"]", "_STEP_DATA.get(\"lint\", _PACKAGE)"), refuseRest, 7},
			{"container_state_select_union_overwrites_carried_branch", "packages/envoy/cmd/cipher-helper/BUILD.bazel", baseSelect, strings.Replace(strings.Replace(baseSelect, "\n\ngo_library(", "\n\n_PLATFORM_OVERRIDES = {\"@rules_go//go/platform:linux\": []}\n\ngo_library(", 1), "    }),", "    } | _PLATFORM_OVERRIDES),", 1), refuseRest, 3},
			{"container_state_select_union_preserves_same_branch", "packages/envoy/cmd/cipher-helper/BUILD.bazel", baseSelect, strings.Replace(strings.Replace(strings.Replace(baseSelect, "\n\ngo_library(", "\n\n_PLATFORM_OVERRIDES = {\"@rules_go//go/platform:linux\": [\"//packages/envoy/internal/redact\"]}\n\ngo_library(", 1), "            \"//packages/envoy/internal/redact\",\n", "", 1), "    }),", "    } | _PLATFORM_OVERRIDES),", 1), refuseCarried, 7},
			{"container_state_indexed_dict_union_removes_data", "packages/claude-envoy/BUILD.bazel", stepTable("", "_BUILD_DATA", "_PACKAGE"), stepTable("\n_STEP_CONFIG = {\"verify_build\": {\"data\": _BUILD_DATA}}\n_STEP_CONFIG[\"verify_build\"] |= {\"data\": _PACKAGE}\n", "_STEP_CONFIG[\"verify_build\"][\"data\"]", "_PACKAGE"), refuseRest, 7},
			{"reader_keep_added_to_carried_dep", "BUILD.bazel", readerLib("[\n        \":x\",\n    ]", ""), readerLib("[\n        \":x\",  # keep\n    ]", ""), refuseCarried, 4},
			{"reader_keep_added_to_rule", "BUILD.bazel", readerLib("[\":x\"]", ""), "# keep\n" + readerLib("[\":x\"]", ""), refuseRest, 1},
			{"reader_select_on_carried_key", "BUILD.bazel", readerLib("[\":x\"]", ""), readerLib("[\":x\"] + select({\"//bazel:linux\": [\"@x//:a\"]})", ""), refuseCarried, 3},
			{"reader_empty_branch_hides_default", "BUILD.bazel", readerLib("select({\"//conditions:default\": [\":x\"]})", ""), readerLib("select({\n        \"@p//os:linux\": [\"@x//:a\"],\n        \"//conditions:default\": [\":x\"],\n    })", ""), refuseCarried, 3},
			{"reader_gazelle_ignore", "BUILD.bazel", readerLib("[]", ""), "# gazelle:ignore\n\n" + readerLib("[]", ""), refuseRest, 1},
			{"reader_attribute_moved_between_rules", "BUILD.bazel", readerLib("[\":x\"]", "\n\ngo_library(name = \"b\")"), readerLib("[]", "\n\ngo_library(\n    name = \"b\",\n    deps = [\":x\"],\n)"), refuseCarried, 3},
			{"reader_indirect_on_folded_require", "go.mod", "module m\n\nrequire github.com/sjawhar/envoy v0.0.0\n", "module m\n\nrequire github.com/sjawhar/envoy v0.0.0 // indirect\n", refuseFolded, 3},
			{"reader_comment_on_replace_line", "go.mod", "module m\n\nreplace a.b/c => a.b/d v1.0.0\n", "module m\n\nreplace a.b/c => a.b/d v1.0.0 // pinned\n", refuseRest, 3},
			{"reader_root_label_dropped", "MODULE.bazel", "go_deps.from_file(go_work = \"//:go.work\")\n", "", refuseCarried, 1},
			{"reader_root_label_repointed", "MODULE.bazel", "go_deps.from_file(go_work = \"//:go.work\")\n", "go_deps.from_file(go_mod = \"//:go.mod\")\n", refuseCarried, 1},
			{"reader_carried_label_in_go", "a.go", "package a\n\nconst x = \"//tools/a\"\n", "package a\n\nconst x = \"//tools/b\"\n", refuseCarried, 3},
			{"reader_alias_on_folded_import", "a.go", "package a\n\nimport \"github.com/sjawhar/envoy/x\"\n", "package a\n\nimport y \"github.com/sjawhar/envoy/x\"\n", refuseFolded, 3},
			{"reader_folded_require_moved_to_exclude", "go.mod", "module m\n\nrequire (\n\tgithub.com/sjawhar/envoy v0.0.0\n)\n", "module m\n\nexclude (\n\tgithub.com/sjawhar/envoy v0.0.0\n)\n", refuseRest, 3},
			{"reader_go_slice_comment_and_url", "a.go", "package a\n\nvar s = []int{1}[0:1]\n", "package a\n\n// See https://example.com/x.\nvar s = []int{1, 2}[:1]\n", allow, 0},
			{"reader_go_build_tag", "a.go", "//go:build linux\n\npackage a\n", "//go:build linux && amd64\n\npackage a\n", allow, 0},
			{"reader_outside_select_on_carried_label_line", "BUILD.bazel", readerLib("[\":x\"]", ""), readerLib("[\":x\"] + select({\"@p//os:linux\": [\"@x//:a\"]})", ""), refuseCarried, 3},
			{"reader_outside_select", "BUILD.bazel", readerLib("[\n        \":x\",\n    ]", ""), readerLib("[\n        \":x\",\n    ] + select({\n        \"@p//os:linux\": [\"@x//:a\"],\n        \"//conditions:default\": [],\n    })", ""), allow, 0},
			{"reader_outside_dep_with_keep", "BUILD.bazel", readerLib("[\":x\"]", ""), readerLib("[\n        \":x\",\n        \"@x//:a\",  # keep\n    ]", ""), refuseCarried, 3},
			{"reader_outside_gazelle_resolve", "BUILD.bazel", readerLib("[]", ""), "# gazelle:resolve go example.com/x @x//:a\n\n" + readerLib("[]", ""), allow, 0},
			{"reader_reformatted_list", "BUILD.bazel", readerLib("[\":x\", \":y\"]", ""), readerLib("[\n        \":x\",\n        \":y\",\n    ]", ""), refuseCarried, 3},
			{"attacker_a_01_rebind_go_library", "bazel/go/defs.bzl", load, strings.Replace(load, `_go_library = "go_library"`, `_go_library = "go_binary"`, 1), refuseRest, 4},
			{"attacker_a_02_rebind_go_test", "bazel/go/defs.bzl", load, strings.Replace(load, `_go_test = "go_test"`, `_go_test = "go_library"`, 1), refuseRest, 5},
			{"attacker_a_03_rebind_go_binary", "bazel/go/defs.bzl", load, strings.Replace(load, `_go_binary = "go_binary"`, `_go_binary = "go_test"`, 1), refuseRest, 3},
			{"attacker_a_04_drop_keep_on_tags_allowed_boundary", "tools/moves/cmd/legion-carry/BUILD.bazel", attackBuild, strings.Replace(attackBuild, "    ],  # keep\n    deps = [", "    ],\n    deps = [", 1), allow, 0},
			{"attacker_a_05_keep_on_outside_load", "bazel/go/srcs.bzl", attackSrcs, strings.Replace(attackSrcs, `load("@rules_go//go:def.bzl", "GoArchive")`, `load("@rules_go//go:def.bzl", "GoArchive")  # keep`, 1), refuseRest, 1},
			{"attacker_a_06_keep_on_outside_dep", "tools/moves/cmd/legion-carry/BUILD.bazel", attackBuild, strings.Replace(attackBuild, `        "@com_github_spf13_cobra//:cobra",`, `        "@com_github_spf13_cobra//:cobra",  # keep`, 1), refuseRest, 12},
			{"attacker_a_07_keep_on_carried_load_control", "tools/moves/cmd/legion-carry/BUILD.bazel", attackBuild, strings.Replace(attackBuild, `load("//bazel/go:srcs.bzl", "go_srcs")  # keep`, `load("//bazel/go:srcs.bzl", "go_srcs")`, 1), refuseCarried, 2},
			{"attacker_a_08_mod_folded_comment", "tools/go.mod", attackMod, attackMod + "\n// github.com/sjawhar/legion/tools/moves/internal/carry\n", refuseFolded, 12},
			{"attacker_a_09_mod_folded_require_suffix", "tools/go.mod", attackMod, strings.Replace(attackMod, "\tgithub.com/spf13/cobra v1.10.2\n", "\tgithub.com/spf13/cobra v1.10.2 // used by github.com/sjawhar/legion/tools/moves\n", 1), refuseFolded, 8},
			{"attacker_a_10_work_folded_comment", "go.work", attackWork, attackWork + "\n// github.com/sjawhar/legion/daemon\n", refuseFolded, 10},
			{"attacker_a_11_mod_census_comment", "scripts/nats-census/go.mod", "module example.com/nats-census\n\ngo 1.27.3\n", "module example.com/nats-census\n\ngo 1.27.3\n\n// census owns this command.\n", refuseFolded, 5},
			{"attacker_a_12_mod_module_suffix", "tools/go.mod", attackMod, strings.Replace(attackMod, "module github.com/sjawhar/legion/tools\n", "module github.com/sjawhar/legion/tools // github.com/sjawhar/envoy\n", 1), refuseFolded, 1},
			{"attacker_a_13_work_folded_use_suffix", "go.work", attackWork, strings.Replace(attackWork, "\t./tools\n", "\t./tools // github.com/sjawhar/legion/tools\n", 1), refuseFolded, 5},
			{"attacker_a_14_go_repository_url_string", "tools/moves/cmd/legion-carry/main.go", attackGo, attackGo + "\nconst repositoryURL = \"https://github.com/sjawhar/envoy\"\n", refuseFolded, 13},
			{"attacker_a_15_go_repository_url_comment", "tools/moves/cmd/legion-carry/main.go", attackGo, attackGo + "\n// Source: https://github.com/sjawhar/legion/tools\n", refuseFolded, 13},
			{"attacker_a_16_go_package_documentation_url", "tools/moves/cmd/legion-carry/main.go", attackGo, attackGo + "\nconst packageDocumentation = \"https://pkg.go.dev/github.com/sjawhar/envoy/internal/clock\"\n", refuseFolded, 13},
			{"attacker_a_17_go_import_discovery_query", "tools/moves/cmd/legion-carry/main.go", attackGo, attackGo + "\nconst importDiscovery = \"github.com/sjawhar/legion/daemon?go-get=1\"\n", refuseFolded, 13},
			{"attacker_a_18_folded_module_tag_envoy", "tools/moves/cmd/legion-carry/BUILD.bazel", attackBuild, strings.Replace(attackBuild, "        \"requires-network\",\n", "        \"requires-network\",\n        \"github.com/sjawhar/envoy\",\n", 1), refuseFolded, 23},
			{"attacker_a_19_folded_module_tag_daemon", "tools/moves/cmd/legion-carry/BUILD.bazel", attackBuild, strings.Replace(attackBuild, "        \"requires-network\",\n", "        \"requires-network\",\n        \"github.com/sjawhar/legion/daemon\",\n", 1), refuseFolded, 23},
			{"attacker_a_20_folded_module_tag_tools", "tools/moves/cmd/legion-carry/BUILD.bazel", attackBuild, strings.Replace(attackBuild, "        \"requires-network\",\n", "        \"requires-network\",\n        \"github.com/sjawhar/legion/tools\",\n", 1), refuseFolded, 23},
			{"attacker_a_21_folded_module_tag_census", "tools/moves/cmd/legion-carry/BUILD.bazel", attackBuild, strings.Replace(attackBuild, "        \"requires-network\",\n", "        \"requires-network\",\n        \"census\",\n", 1), refuseFolded, 23},
			{"attacker_a_22_carried_label_absolute", "tools/moves/cmd/legion-carry/BUILD.bazel", attackBuild, strings.Replace(attackBuild, `        "//tools/moves/internal/carry",`, `        "//tools/moves/internal/check",`, 1), refuseCarried, 10},
			{"attacker_a_23_carried_label_relative", "tools/moves/cmd/legion-carry/BUILD.bazel", attackBuild, strings.Replace(attackBuild, `        "//tools/moves/internal/carry",`, `        ":legion-carry_go_srcs",`, 1), refuseCarried, 10},
			{"attacker_a_24_carried_label_apparent", "tools/moves/cmd/legion-carry/BUILD.bazel", attackBuild, strings.Replace(attackBuild, `        "//tools/moves/internal/carry",`, `        "@//tools/moves/internal/check",`, 1), refuseCarried, 10},
			{"attacker_a_25_carried_label_canonical", "tools/moves/cmd/legion-carry/BUILD.bazel", attackBuild, strings.Replace(attackBuild, `        "//tools/moves/internal/carry",`, `        "@@//tools/moves/internal/check",`, 1), refuseCarried, 10},
			{"attacker_a_26_carried_label_named_self", "tools/moves/cmd/legion-carry/BUILD.bazel", attackBuild, strings.Replace(attackBuild, `        "//tools/moves/internal/carry",`, `        "@legion//tools/moves/internal/check",`, 1), refuseCarried, 10},
			{"attacker_a_27_carried_label_bare", "tools/moves/cmd/legion-carry/BUILD.bazel", attackBuild, strings.Replace(attackBuild, `        "//tools/moves/internal/carry",`, `        "main.go",`, 1), refuseCarried, 10},
			{"attacker_a_28_target_name_control", "tools/moves/cmd/legion-carry/BUILD.bazel", attackBuild, strings.Replace(attackBuild, `name = "legion-carry_lib"`, `name = "carry_lib"`, 1), refuseName, 5},
			{"attacker_a_29_visibility_control", "tools/moves/cmd/legion-carry/BUILD.bazel", attackBuild, strings.Replace(attackBuild, `visibility = ["//visibility:private"]`, `visibility = ["//visibility:public"]`, 1), refuseCarried, 8},
			{"attacker_a_30_default_visibility_control", "tools/moves/cmd/legion-carry/BUILD.bazel", attackBuild, attackBuild + "\npackage(default_visibility = [\"//visibility:public\"])\n", refuseCarried, 27},
			{"attacker_a_31_module_directive_control", "tools/go.mod", attackMod, strings.Replace(attackMod, "module github.com/sjawhar/legion/tools", "module example.com/tools", 1), refuseFolded, 1},
			{"attacker_a_32_replace_directive_control", "go.work", attackWork, strings.Replace(attackWork, "replace github.com/gorilla/websocket => github.com/gorilla/websocket v1.5.4-0.20240701034025-d67f41855da4", "replace github.com/gorilla/websocket => github.com/gorilla/websocket v1.5.4", 1), refuseRest, 8},
			{"attacker_a_33_tool_directive_control", "tools/go.mod", attackMod, attackMod + "\ntool github.com/spf13/cobra\n", refuseRest, 12},
			{"attacker_a_34_root_module_control", "MODULE.bazel", attackModuleBazel, strings.Replace(attackModuleBazel, `module(name = "legion")`, `module(name = "other")`, 1), refuseRest, 1},
			{"attacker_a_35_go_deps_binding_control", "MODULE.bazel", attackModuleBazel, strings.Replace(attackModuleBazel, `go_deps = use_extension("@gazelle//:extensions.bzl", "go_deps")`, `go_deps = use_extension("@gazelle//:extensions.bzl", "other")`, 1), refuseRest, 3},
			{"attacker_a_36_noncode_file_control", "AGENTS.md", "# Guide\n", "# Guide\n\nDependency update.\n", refuseKind, 1},
			{"attacker_a_37_folded_requirement_control", "packages/envoy/infra/go.mod", attackEnvoyMod, strings.Replace(attackEnvoyMod, "\tgithub.com/sjawhar/envoy v0.0.0\n", "\tgithub.com/sjawhar/envoy v0.0.1\n", 1), refuseFolded, 6},
			{"attacker_a_38_folded_go_import_control", "tools/moves/cmd/legion-carry/main.go", attackGo, strings.Replace(attackGo, `"github.com/sjawhar/legion/tools/moves/internal/carry"`, `"github.com/sjawhar/legion/tools/moves/internal/check"`, 1), refuseFolded, 4},
			{"attacker_a_39_gazelle_directive_control", "tools/moves/cmd/legion-carry/BUILD.bazel", attackBuild, attackBuild + "\n# gazelle:ignore\n", refuseRest, 27},
			{"attacker_a_40_folded_require_becomes_exclude", "packages/envoy/infra/go.mod", attackEnvoyMod, strings.Replace(strings.Replace(attackEnvoyMod, "\tgithub.com/sjawhar/envoy v0.0.0\n", "", 1), "\tgopkg.in/yaml.v3 v3.0.1\n)\n", "\tgopkg.in/yaml.v3 v3.0.1\n)\n\nexclude (\n\tgithub.com/sjawhar/envoy v0.0.0\n)\n", 1), refuseFolded, 6},
			{"attacker_a_41_keep_on_removed_tags_element_allowed_boundary", "tools/moves/cmd/legion-carry/BUILD.bazel", attackBuild, strings.Replace(attackBuild, "        \"no-sandbox\",\n", "        \"no-sandbox\",  # keep\n", 1), allow, 0},
			{"attacker_a_42_keep_before_removed_attribute_allowed_boundary", "tools/moves/cmd/legion-carry/BUILD.bazel", attackBuild, strings.Replace(attackBuild, "    tags = [\n", "    # keep\n    tags = [\n", 1), allow, 0},
			{"attacker_a_43_keep_on_removed_module_call", "MODULE.bazel", attackModuleBazel, strings.Replace(attackModuleBazel, `bazel_dep(name = "rules_go", version = "0.65.0")`, `bazel_dep(name = "rules_go", version = "0.65.0")  # keep`, 1), refuseRest, 5},
			{"attacker_a_44_keep_on_outside_only_attribute", "packages/envoy/internal/cputest/BUILD.bazel", attackCputest, strings.Replace(attackCputest, `deps = ["@org_golang_x_sys//unix"],`, `deps = ["@org_golang_x_sys//unix"],  # keep`, 1), refuseRest, 6},
			{"attacker_a_45_keep_in_collapsed_select", "packages/envoy/internal/cputest/BUILD.bazel", attackCputest, strings.Replace(attackCputest, `deps = ["@org_golang_x_sys//unix"],`, "deps = select({\n        \"@rules_go//go/platform:linux\": [\"@org_golang_x_sys//unix\"],  # keep\n        \"//conditions:default\": [],\n    }),", 1), refuseRest, 6},
			{"attacker_a_46_build_folded_documentation_url", "tools/moves/cmd/legion-carry/BUILD.bazel", attackBuild, attackBuild + "\n# Documentation: https://pkg.go.dev/github.com/sjawhar/legion/tools/moves\n", refuseFolded, 27},
			{"attacker_a_47_bzl_folded_repository_url", "bazel/go/defs.bzl", load, load + "\n# Source: https://github.com/sjawhar/envoy\n", refuseFolded, 8},
			{"attacker_a_48_select_carried_default_control", "tools/moves/cmd/legion-carry/BUILD.bazel", attackBuild, strings.Replace(attackBuild, `        "//tools/moves/internal/carry",`, "    ] + select({\n        \"@rules_go//go/platform:linux\": [\"//tools/moves/internal/carry\"],\n        \"//conditions:default\": [],\n    }) + [", 1), refuseCarried, 10},
			{"attacker_a_49_select_empty_branch_control", "tools/moves/cmd/legion-carry/BUILD.bazel", attackBuild, strings.Replace(attackBuild, `        "//tools/moves/internal/carry",`, "    ] + select({\n        \"@rules_go//go/platform:linux\": [\"@com_github_spf13_cobra//:cobra\"],\n        \"//conditions:default\": [\"//tools/moves/internal/carry\"],\n    }) + [", 1), refuseCarried, 10},
			{"attacker_a_51_go_folded_struct_tag", "tools/moves/cmd/legion-carry/main.go", attackGo, strings.Replace(attackGo, "type usageError struct{ err error }", "type usageError struct{ err error `owner:\"github.com/sjawhar/legion/tools\"` }", 1), refuseFolded, 8},
			{"attacker_b_01_direct_module_bump", "tools/go.mod", attackMod, strings.Replace(attackMod, "github.com/spf13/cobra v1.10.2", "github.com/spf13/cobra v1.10.3", 1), allow, 0},
			{"attacker_b_02_indirect_module_bump", "tools/go.mod", attackMod, strings.Replace(attackMod, "github.com/spf13/pflag v1.0.10", "github.com/spf13/pflag v1.0.11", 1), allow, 0},
			{"attacker_b_03_add_outside_requirement", "tools/go.mod", attackMod, strings.Replace(attackMod, "require (\n\tgithub.com/aws/aws-sdk-go-v2 v1.47.4", "require (\n\tgithub.com/google/go-cmp v0.7.0\n\tgithub.com/aws/aws-sdk-go-v2 v1.47.4", 1), allow, 0},
			{"attacker_b_04_drop_outside_requirement", "tools/go.mod", attackMod, strings.Replace(attackMod, "\tgithub.com/aws/smithy-go v1.28.6\n", "", 1), allow, 0},
			{"attacker_b_05_raise_module_go_version", "tools/go.mod", attackMod, strings.Replace(attackMod, "go 1.27.3", "go 1.28.0", 1), allow, 0},
			{"attacker_b_06_raise_workspace_go_version", "go.work", attackWork, strings.Replace(attackWork, "go 1.27.3", "go 1.28.0", 1), allow, 0},
			{"attacker_b_07_add_toolchain_version", "tools/go.mod", attackMod, strings.Replace(attackMod, "go 1.27.3\n", "go 1.27.3\n\ntoolchain go1.28.0\n", 1), allow, 0},
			{"attacker_b_08_bazel_rules_go_bump", "MODULE.bazel", attackModuleBazel, strings.Replace(attackModuleBazel, `bazel_dep(name = "rules_go", version = "0.65.0")`, `bazel_dep(name = "rules_go", version = "0.66.0")`, 1), allow, 0},
			{"attacker_b_09_add_outside_bazel_module", "MODULE.bazel", attackModuleBazel, attackModuleBazel + "\nbazel_dep(name = \"platforms\", version = \"1.0.0\")\n", allow, 0},
			{"attacker_b_10_add_outside_go_repository", "MODULE.bazel", attackModuleBazel, attackModuleBazel + "\nuse_repo(go_deps, \"com_github_google_go_cmp\")\n", allow, 0},
			{"attacker_b_11_add_outside_build_dep", "tools/moves/cmd/legion-carry/BUILD.bazel", attackBuild, strings.Replace(attackBuild, `        "@com_github_spf13_cobra//:cobra",`, "        \"@com_github_spf13_cobra//:cobra\",\n        \"@com_github_google_go_cmp//cmp\",", 1), allow, 0},
			{"attacker_b_12_drop_outside_build_dep", "tools/moves/cmd/legion-carry/BUILD.bazel", attackBuild, strings.Replace(attackBuild, "        \"@com_github_spf13_cobra//:cobra\",\n", "", 1), allow, 0},
			{"attacker_b_13_outside_major_import_bump", "tools/moves/cmd/legion-carry/main.go", attackGo, strings.Replace(attackGo, `"github.com/spf13/cobra"`, `"github.com/spf13/cobra/v2"`, 1), allow, 0},
			{"attacker_b_14_update_outside_override", "MODULE.bazel", attackModuleBazel, strings.Replace(attackModuleBazel, `"gazelle:exclude pg_query.go"`, `"gazelle:exclude pg_query.go", "gazelle:exclude parser.go"`, 1), allow, 0},
			{"attacker_b_15_remove_outside_only_attribute", "packages/envoy/internal/cputest/BUILD.bazel", attackCputest, strings.Replace(attackCputest, "    deps = [\"@org_golang_x_sys//unix\"],\n", "", 1), allow, 0},
			{"attacker_b_16_platform_specific_outside_dependency", "packages/envoy/internal/cputest/BUILD.bazel", attackCputest, strings.Replace(attackCputest, `deps = ["@org_golang_x_sys//unix"],`, "deps = select({\n        \"@rules_go//go/platform:linux\": [\"@org_golang_x_sys//unix\"],\n        \"//conditions:default\": [],\n    }),", 1), allow, 0},
			{"attacker_b_17_drop_outside_module_checksums", "tools/go.sum", attackSum, "github.com/spf13/cobra v1.10.2 h1:abc=\n", allow, 0},
			{"attacker_b_18_add_outside_exclusion", "tools/go.mod", attackMod, attackMod + "\nexclude github.com/spf13/cobra v1.10.1\n", allow, 0},
			{"bump_nats_go_mod", "packages/daemon/go.mod", "module github.com/sjawhar/legion/daemon\n\ngo 1.27.3\n\nrequire github.com/nats-io/nats.go v1.47.0\n", "module github.com/sjawhar/legion/daemon\n\ngo 1.27.3\n\nrequire github.com/nats-io/nats.go v1.48.0\n", allow, 0},
			{"bump_nats_go_sum", "packages/daemon/go.sum", "github.com/nats-io/nats.go v1.47.0 h1:old=\n", "github.com/nats-io/nats.go v1.48.0 h1:new=\n", allow, 0},
			{"bump_nats_go_api", "packages/envoy/cmd/listener/api.go", "package main\n\nimport \"github.com/nats-io/nats.go/jetstream\"\n\nfunc opts() []jetstream.PullOpt { return nil }\n", "package main\n\nimport \"github.com/nats-io/nats.go/jetstream\"\n\nfunc opts() []jetstream.PullOpt { return []jetstream.PullOpt{jetstream.PullMaxMessages(1)} }\n", allow, 0},
			{"bump_go_1273_work", "go.work", "go 1.26.2\n\nuse ./packages/daemon\n", "go 1.27.3\n\nuse ./packages/daemon\n", allow, 0},
			{"bump_go_1273_mod", "packages/envoy/go.mod", "module github.com/sjawhar/envoy\n\ngo 1.26.2\n", "module github.com/sjawhar/envoy\n\ngo 1.27.3\n", allow, 0},
			{"bump_go_1273_test_api", "packages/envoy/cmd/broker/main_test.go", "package main\n\nimport \"testing\"\n\nfunc TestWait(t *testing.T) { _ = t }\n", "package main\n\nimport \"testing\"\n\nfunc TestWait(t *testing.T) { _ = t.Context() }\n", allow, 0},
			{"visibility_shared_refused", "BUILD.bazel", "_VIS = [\"//visibility:public\"]\n\ngo_library(\n    name = \"a\",\n    visibility = [\"//visibility:public\"],\n)\n", "_VIS = [\"//visibility:public\"]\n\ngo_library(\n    name = \"a\",\n    visibility = _VIS,\n)\n", refuseCarried, 5},
			{"trailing_file_keep_refused", "BUILD.bazel", readerLib("[\":x\"]", ""), readerLib("[\":x\"]", "\n# keep"), refuseRest, 5},
			{"folded_path_sentence_period_refused", "a.go", "package a\n", "package a\n\n// Mirrors github.com/sjawhar/envoy.\n", refuseFolded, 3},
			{"go_string_space_carried_label", "packages/envoy/internal/clock/clock_test.go", clockTest(`"a context that reports its deadline was shown another"`), clockTest(`"run bazel test //packages/envoy/internal/clock:clock_test"`), refuseCarried, 6},
			{"go_raw_string_line_carried_label", "packages/envoy/internal/clock/clock_test.go", clockTest(`"a context that reports its deadline was shown another"`), clockTest("`run:\n//packages/envoy/internal/clock:clock_test\n`"), refuseCarried, 7},
			{"go_comment_space_carried_label", "packages/envoy/infra/core/nats_auth_live_test.go", "package core\n\n// `--test_filter` over //packages/envoy/infra/{core,seed,gcp}:*_test).\n", "package core\n\n// `--test_filter` over //packages/envoy/infra/other:*_test).\n", refuseCarried, 3},
			{"go_string_url_allows", "a.go", "package a\n\nconst home = \"https://example.com/a\"\n", "package a\n\nconst home = \"https://example.com/b\"\n", allow, 0},
			{"go_string_select_default_allows", "a.go", "package a\n\nvar keys = []string{\"a\"}\n", "package a\n\nvar keys = []string{\"//conditions:default\"}\n", allow, 0},
			{"go_generate_directive_carried_label", "a.go", "//go:generate go run ./gen\n\npackage a\n", "//go:generate go run //tools/gen\n\npackage a\n", refuseCarried, 1},
			{"select_branch_drop_outside_dep_forcemultiline", "packages/envoy/cmd/cipher/BUILD.bazel", platformDeps(linuxTestdb("@org_golang_x_sys//unix"), "[]"), platformDeps(linuxTestdb(), "[]"), allow, 0},
			{"select_branch_add_outside_dep_forcemultiline", "packages/daemon/internal/memoryguard/BUILD.bazel", platformDeps("        \"@rules_go//go/platform:linux\": [\n            \"//packages/daemon/internal/procfs\",\n        ],\n", "[]"), platformDeps("        \"@rules_go//go/platform:linux\": [\n            \"//packages/daemon/internal/procfs\",\n            \"@org_golang_x_sys//unix\",\n        ],\n", "[]"), allow, 0},
			{"select_drop_outside_only_branch_alongside_carried", "packages/envoy/cmd/cipher/BUILD.bazel", platformDeps(darwinUnix+linuxTestdb("@org_golang_x_sys//unix"), "[]"), platformDeps(linuxTestdb("@org_golang_x_sys//unix"), "[]"), allow, 0},
			{"select_drop_outside_branch_exposes_carried_default", "packages/envoy/cmd/cipher/BUILD.bazel", platformDeps(darwinUnix, "[\n            \"//packages/envoy/internal/testpg/testdb\",\n        ]"), platformDeps("", "[\n            \"//packages/envoy/internal/testpg/testdb\",\n        ]"), refuseRest, 4},
			{"select_drop_kept_outside_branch", "packages/envoy/cmd/cipher/BUILD.bazel", platformDeps(strings.Replace(darwinUnix, "unix\",", "unix\",  # keep", 1), "[]"), platformDeps("", "[]"), refuseRest, 4},
			{"select_drop_default_entry_names_removed_line", "packages/envoy/cmd/cipher/BUILD.bazel", platformDeps(darwinUnix+linuxTestdb("@org_golang_x_sys//unix"), "[]"), selectDeps(darwinUnix + linuxTestdb("@org_golang_x_sys//unix")), refuseRest, 11},
			{"select_no_default_drop_outside_entry", "packages/envoy/cmd/cipher/BUILD.bazel", selectDeps(darwinUnix + linuxTestdb()), selectDeps(linuxTestdb()), refuseRest, 4},
			{"select_add_specific_key_beside_carried_os", "packages/daemon/internal/memoryguard/BUILD.bazel", platformDeps(platformEntry("linux", "//packages/daemon/internal/termsafe"), "[]"), platformDeps(platformEntry("linux", "//packages/daemon/internal/termsafe")+platformEntry("linux_amd64", "@org_golang_x_sys//unix"), "[]"), refuseRest, 7},
			{"select_drop_specific_key_beside_carried_os", "packages/daemon/internal/memoryguard/BUILD.bazel", platformDeps(platformEntry("linux", "//packages/daemon/internal/termsafe")+platformEntry("linux_amd64", "@org_golang_x_sys//unix"), "[]"), platformDeps(platformEntry("linux", "//packages/daemon/internal/termsafe"), "[]"), refuseRest, 7},
			{"select_add_specific_key_beside_carried_arch", "packages/daemon/internal/memoryguard/BUILD.bazel", platformDeps(platformEntry("amd64", "//packages/daemon/internal/termsafe"), "[]"), platformDeps(platformEntry("amd64", "//packages/daemon/internal/termsafe")+platformEntry("linux_amd64", "@org_golang_x_sys//unix"), "[]"), refuseRest, 7},
			{"select_add_outside_key_of_other_os_allows", "packages/daemon/internal/memoryguard/BUILD.bazel", platformDeps(platformEntry("linux", "//packages/daemon/internal/termsafe"), "[]"), platformDeps(platformEntry("darwin", "@org_golang_x_sys//unix")+platformEntry("linux", "//packages/daemon/internal/termsafe"), "[]"), allow, 0},
			{"go_comment_nospace_carried_label", "packages/envoy/internal/clock/clock_test.go", "package clock\n\nfunc f() {\n}\n", "package clock\n\nfunc f() {\n\t//packages/envoy/internal/clock:clock_test runs this case.\n}\n", refuseCarried, 4},
			{"go_comment_nospace_marker_allows", "a.go", "package a\n\nfunc f() {\n}\n", "package a\n\nfunc f() {\n\t//ci:reads ../testdata\n\t//TODO: drop the fallback.\n}\n", allow, 0},
			{"go_line_directive_keeps_raw_lines", "a.go", "package a\n\nvar s = \"a\"\n", "package a\n\n//line x.go:1\nvar s = \"run //tools/x\"\n", refuseCarried, 4},
			{"go_nolint_marker_ends_at_slash", "a.go", "package a\n\nvar x = 1\n", "package a\n\nvar x = 1 //nolint//packages/envoy/x\n", refuseCarried, 3},
			{"moved_statement_names_changed_line", "defs.bzl", "def f():\n    pass\n\nX = 1\n", "X = 1\n\n\ndef f():\n    pass\n", refuseRest, 1},
			{"go_string_escaped_folded_path_beside_default", "a.go", "package a\n\nconst s = \"a\"\n", "package a\n\nconst s = \"github.com/sjawhar/env\\x6fy//conditions:default-x\"\n", refuseFolded, 3},
			{"visibility_alone_refused", "BUILD.bazel", rule("go_test", `visibility = ["@example//:old"]`), rule("go_test", `visibility = ["@example//:new"]`), refuseName, 3},
			{"select_add_outside_key_other_package_allows", "packages/daemon/internal/memoryguard/BUILD.bazel", selectDeps("        \"@platforms//os:linux\": [\n            \"//packages/daemon/internal/termsafe\",\n        ],\n" + "        \"//conditions:default\": [],\n"), selectDeps("        \"@platforms//os:linux\": [\n            \"//packages/daemon/internal/termsafe\",\n        ],\n" + platformEntry("linux_amd64", "@org_golang_x_sys//unix") + "        \"//conditions:default\": [],\n"), allow, 0},
			{"go_string_quoted_default_beside_label", "a.go", "package a\n\nconst s = \"a\"\n", "package a\n\nconst s = \"x\\\"//conditions:default\\\"//tools/b\"\n", refuseCarried, 3},
			{"pure_deletion_names_removed_line", "go.mod", "module m\n\n// why\n// more\nreplace a.b/c => a.b/d v1.0.0\n", "module m\n\n// more\nreplace a.b/c => a.b/d v1.0.0\n", refuseRest, 3},
			{"pure_deletion_in_workspace_names_removed_line", "go.work", "go 1.27.3\n\nuse ./tools\n\n// why\n// more\nreplace a.b/c => a.b/d v1.0.0\n", "go 1.27.3\n\nuse ./tools\n\n// more\nreplace a.b/c => a.b/d v1.0.0\n", refuseRest, 5},
			{"go_prefixed_bzl_name", "bazel/go.bzl", "def go_rules():\n    native.filegroup(\n        name = \"a\",\n    )\n", "def go_rules():\n    native.filegroup(\n        name = \"b\",\n    )\n", refuseName, 3},
			{"go_prefixed_bzl_comment_carried_label", "bazel/go.bzl", "# Rules for packages.\ndef go_rules():\n    pass\n", "# Rules for //tools/moves.\ndef go_rules():\n    pass\n", refuseCarried, 1},
		} {
			t.Run(tc.name, func(t *testing.T) {
				dir := t.TempDir()
				git := func(args ...string) string {
					t.Helper()
					cmd := testrepo.Command(dir, "git", append([]string{"--git-dir=" + repo, "--work-tree=" + dir}, args...)...)
					cmd.Env = append(cmd.Env, "GIT_INDEX_FILE="+filepath.Join(dir, "case.index"))
					out, err := testrepo.TryCommand(cmd)
					if err != nil {
						t.Fatal(err)
					}
					return out
				}
				testrepo.Write(t, dir, map[string]string{tc.file: tc.before})
				git("add", "--", tc.file)
				testrepo.Write(t, dir, map[string]string{tc.file: tc.after})
				diff := git("diff", "--full-index", "--no-ext-diff", "--no-renames", "--unified=1000000") + "\n"
				problems := nativeClockPatchProblems(diff)
				if got := len(problems) == 0; got != (tc.refusal == allow) {
					t.Fatalf("patch allowed = %v, want %v; problems: %v\n%s", got, tc.refusal == allow, problems, diff)
				}
				want := fmt.Sprintf("%s:%d: %s", tc.file, tc.line, tc.refusal)
				if tc.refusal != allow && !slices.ContainsFunc(problems, func(problem string) bool { return strings.HasPrefix(problem, want) }) {
					t.Errorf("refusal must start %q; problems: %v", want, problems)
				}
			})
		}
		t.Run("structural", func(t *testing.T) {
			const file = "helper.go"
			dir := testrepo.Init(t, map[string]string{file: "package helper\n\nvar n = 1\n"})
			testrepo.Write(t, dir, map[string]string{file: "package helper\n\nvar n = 2\n"})
			full := testrepo.Git(t, dir, "diff", "--full-index", "--no-ext-diff", "--no-renames", "--unified=1000000") + "\n"
			body := strings.SplitAfter(full, "\n")
			for _, tc := range []struct{ name, diff, want string }{
				{"mode", strings.Replace(full, "\nindex ", "\nold mode 100644\nnew mode 100755\nindex ", 1), file + ":1: expected full nonzero blob ids and an unchanged regular-file mode"},
				{"rename", strings.Replace(full, "\nindex ", "\nsimilarity index 90%\nrename from helper.go\nrename to moved.go\nindex ", 1), file + ":1: expected full nonzero blob ids and an unchanged regular-file mode"},
				{"copy", strings.Replace(full, "\nindex ", "\nsimilarity index 90%\ncopy from helper.go\ncopy to copied.go\nindex ", 1), file + ":1: expected full nonzero blob ids and an unchanged regular-file mode"},
				{"new_file", strings.Replace(full, "\nindex ", "\nnew file mode 100644\nindex ", 1), file + ":1: expected full nonzero blob ids and an unchanged regular-file mode"},
				{"deleted_file", strings.Replace(full, "\nindex ", "\ndeleted file mode 100644\nindex ", 1), file + ":1: expected full nonzero blob ids and an unchanged regular-file mode"},
				{"symlink", strings.Replace(full, " 100644\n", " 120000\n", 1), file + ":1: expected full nonzero blob ids and an unchanged regular-file mode"},
				{"unsupported_kind", strings.ReplaceAll(full, file, "notes.txt"), "notes.txt:1: not a BUILD, module, .bzl or Go file"},
				{"missing_index", body[0] + strings.Join(body[2:], ""), file + ":1: expected full nonzero blob ids and an unchanged regular-file mode"},
				{"abbreviated_index", strings.Replace(full, body[1], "index 1234567..89abcde 100644\n", 1), file + ":1: expected full nonzero blob ids and an unchanged regular-file mode"},
				{"duplicate_index", strings.Replace(full, body[1], body[1]+body[1], 1), file + ":1: missing or malformed file header"},
				{"hash_mismatch", strings.Replace(full, "+var n = 2", "+var n = 3", 1), file + ":1: file version 2 does not match its complete Git blob id"},
				{"context_tampered", strings.Replace(full, " package helper", " package other", 1), file + ":1: file version 1 does not match its complete Git blob id"},
				{"missing_final_patch_newline", strings.TrimSuffix(full, "\n"), "patch:1: truncated git diff"},
				{"truncated_hunk", full[:strings.LastIndex(strings.TrimSuffix(full, "\n"), "\n")+1], file + ":1: missing change or incomplete git diff hunk"},
				{"missing_context", strings.Replace(full, " package helper\n", "", 1), file + ":1: missing change or incomplete git diff hunk"},
				{"partial_hunk", testrepo.Git(t, dir, "diff", "--full-index", "--unified=0") + "\n", file + ":1: hunk omits or overlaps file content"},
				{"malformed_count", strings.Replace(full, "@@ -1,3 +1,3 @@", "@@ -1,4 +1,3 @@", 1), file + ":1: missing change or incomplete git diff hunk"},
				{"malformed_header", strings.Replace(full, "--- a/helper.go", "--- a/other.go", 1), file + ":1: inconsistent git diff paths"},
				{"extra_header", strings.Replace(full, "+++ b/helper.go\n", "+++ b/helper.go\nunsupported header\n", 1), file + ":1: unsupported git diff content or metadata"},
				{"misplaced_newline_marker", strings.Replace(full, "@@ -1,3 +1,3 @@\n", "@@ -1,3 +1,3 @@\n\\ No newline at end of file\n", 1), file + ":1: misplaced newline marker"},
				{"repeated_path", full + full, file + ":1: repeated git diff path"},
			} {
				t.Run(tc.name, func(t *testing.T) {
					problems := nativeClockPatchProblems(tc.diff)
					if len(problems) == 0 {
						t.Fatalf("malformed patch accepted:\n%s", tc.diff)
					}
					if !slices.ContainsFunc(problems, func(problem string) bool { return strings.HasPrefix(problem, tc.want) }) {
						t.Errorf("refusal must identify %s; problems: %v", tc.want, problems)
					}
				})
			}
		})
		t.Run("binary", func(t *testing.T) {
			dir := testrepo.Init(t, map[string]string{"helper.go": "package helper\n\x00old\n"})
			testrepo.Write(t, dir, map[string]string{"helper.go": "package helper\n\x00new\n"})
			for _, args := range [][]string{{"diff", "--full-index"}, {"diff", "--full-index", "--binary"}} {
				diff := testrepo.Git(t, dir, args...) + "\n"
				if problems := nativeClockPatchProblems(diff); len(problems) == 0 || !strings.Contains(problems[0], "helper.go:1:") {
					t.Fatalf("binary patch must refuse at helper.go:1; problems: %v\n%s", problems, diff)
				}
			}
		})
	})
}

func nativeClockKindNames(printed, prefix string) []string {
	var names []string
	for _, line := range lines(printed, prefix) {
		if fields := strings.Fields(line); len(fields) >= 2 {
			names = append(names, fields[0]+" "+fields[1])
		}
	}
	return names
}

func nativeClockFirstChange(diff string) string {
	file := ""
	for line := range strings.Lines(diff) {
		line = strings.TrimRight(line, "\n")
		switch {
		case strings.HasPrefix(line, "+++ "):
			file = strings.TrimPrefix(strings.TrimPrefix(line, "+++ "), "b/")
		case strings.HasPrefix(line, "--- "):
		case strings.HasPrefix(line, "+") || strings.HasPrefix(line, "-"):
			return file + ": " + line
		}
	}
	return "none in the diff"
}

func TestNativeClockCarriedFixture(t *testing.T) {
	dir := testrepo.Init(t, map[string]string{"model/model.go": "package model\n", "clock/clock.go": "package clock\n"})
	base := testrepo.Git(t, dir, "rev-parse", "HEAD")
	head := testrepo.Commit(t, dir, map[string]string{"internal/clock/clock.go": "package clock\n"}, []string{"clock/clock.go"}, "the move")
	decoy := testrepo.Init(t, map[string]string{"decoy.txt": "do not change\n"})
	decoyGit := filepath.Join(decoy, ".git")
	snapshot := func() map[string]string {
		t.Helper()
		state := map[string]string{}
		for _, name := range []string{"HEAD", "refs", "packed-refs", "logs", "index", "objects"} {
			root := filepath.Join(decoyGit, name)
			err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
				if errors.Is(err, os.ErrNotExist) && p == root {
					return nil
				}
				if err != nil {
					return err
				}
				if d.IsDir() {
					return nil
				}
				data, err := os.ReadFile(p)
				if err != nil {
					return err
				}
				state[p] = string(data)
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
		}
		return state
	}
	before := snapshot()
	t.Cleanup(func() {
		if after := snapshot(); !maps.Equal(before, after) {
			t.Errorf("carried fixture changed decoy refs, index or objects: before %v; after %v", slices.Sorted(maps.Keys(before)), slices.Sorted(maps.Keys(after)))
		}
	})
	t.Setenv("HOME", t.TempDir())
	for key, value := range map[string]string{
		"GIT_DIR":                          decoyGit,
		"GIT_COMMON_DIR":                   decoyGit,
		"GIT_WORK_TREE":                    decoy,
		"GIT_OBJECT_DIRECTORY":             filepath.Join(decoyGit, "objects"),
		"GIT_ALTERNATE_OBJECT_DIRECTORIES": filepath.Join(decoyGit, "objects"),
		"GIT_INDEX_FILE":                   filepath.Join(decoyGit, "index"),
		"GIT_NAMESPACE":                    "decoy",
		"GIT_CONFIG_COUNT":                 "1",
		"GIT_CONFIG_KEY_0":                 "core.bare",
		"GIT_CONFIG_VALUE_0":               "true",
	} {
		t.Setenv(key, value)
	}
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
	repo := nativeClockUnpack(t, carried)
	for ref, own := range map[string]string{"base": base, "head": head} {
		if got, want := testrepo.Git(t, repo, "rev-parse", "refs/heads/"+ref+"^{tree}"), testrepo.Git(t, dir, "rev-parse", own+"^{tree}"); got != want {
			t.Errorf("the carried fixture's %s has tree %s, not %s", ref, got, want)
		}
	}
}

func nativeClockWriteCarried(t *testing.T, c *nativeCheckout, base, head, out string) {
	t.Helper()
	commit := func(tree string, parents ...string) string {
		args := []string{"commit-tree", tree, "-m", "native clock carry"}
		for _, p := range parents {
			args = append(args, "-p", p)
		}
		cmd := testrepo.Command(c.dir, "git", args...)
		cmd.Env = append(cmd.Env, "GIT_AUTHOR_NAME=native clock", "GIT_AUTHOR_EMAIL=native-clock@example.invalid", "GIT_AUTHOR_DATE=@0 +0000",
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
	testrepo.Git(t, repo, "-c", "pack.threads=1", "-c", "repack.writeBitmaps=false", "repack", "-a", "-d", "-F", "-q")
	nativeClockTar(t, parent, "carried.git", out)
	t.Logf("the carried fixture holds the clock move's map commit %s and its output %s", carriedBase, carriedHead)
}

func nativeClockUnpack(t *testing.T, carried string) string {
	t.Helper()
	parent := t.TempDir()
	if err := sealedbazel.Unpack(carried, parent); err != nil {
		t.Fatal(err)
	}
	return filepath.Join(parent, "carried.git")
}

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

func nativeClockQuery(c *nativeCheckout, expr string, flags ...string) (string, error) {
	code, stdout, stderr := c.bazel(append([]string{"query", expr}, flags...)...)
	if code != 0 {
		return "", fmt.Errorf("native query %s: exit %d\n%s", expr, code, tail(stderr))
	}
	return stdout, nil
}

func nativeClockReverseDepPackages(c *nativeCheckout, pkgs []string) (map[string]bool, error) {
	out, err := nativeClockQuery(c, "//...", "--output=streamed_jsonproto", "--proto:output_rule_attrs=", "--noproto:default_values")
	if err != nil {
		return nil, err
	}
	inputs := map[string][]string{}
	for dec := json.NewDecoder(strings.NewReader(out)); ; {
		var target struct {
			Rule struct {
				Name      string   `json:"name"`
				RuleInput []string `json:"ruleInput"`
			} `json:"rule"`
		}
		if err := dec.Decode(&target); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			return nil, fmt.Errorf("native query //...: %w", err)
		}
		inputs[target.Rule.Name] = target.Rule.RuleInput
	}
	pkgOf := func(label string) string {
		pkg, _, _ := strings.Cut(strings.TrimPrefix(label, "//"), ":")
		return pkg
	}
	moved := map[string]bool{}
	for name := range inputs {
		if slices.Contains(pkgs, pkgOf(name)) {
			moved[name] = true
		}
	}
	dirs := map[string]bool{}
	for name, deps := range inputs {
		if moved[name] || slices.ContainsFunc(deps, func(dep string) bool { return moved[dep] }) {
			dirs[pkgOf(name)] = true
		}
	}
	return dirs, nil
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
