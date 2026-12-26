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
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/bazelbuild/buildtools/build"
	buildpb "github.com/bazelbuild/buildtools/build_proto"
	"github.com/bazelbuild/buildtools/labels"
	"github.com/bazelbuild/buildtools/lang"
	"github.com/bazelbuild/buildtools/tables"
	"github.com/sjawhar/legion/tools/moves/internal/manifest"
	"github.com/sjawhar/legion/tools/moves/internal/sealedbazel"
	"github.com/sjawhar/legion/tools/moves/internal/testrepo"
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
		return slices.Contains([]string{"TEST_SRCDIR", "TEST_TOTAL_SHARDS", "TEST_SHARD_INDEX", "TEST_SHARD_STATUS_FILE"}, name) || slices.ContainsFunc(nativeClockInputs, func(input struct{ name, variable string }) bool { return input.variable == name })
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

	hunk := func(file, body string) string {
		oldLines, newLines := 0, 0
		for line := range strings.Lines(body) {
			if line[0] != '+' {
				oldLines++
			}
			if line[0] != '-' {
				newLines++
			}
		}
		return fmt.Sprintf("diff --git a/%s b/%s\nindex 1234567..89abcde 100644\n--- a/%s\n+++ b/%s\n@@ -1,%d +1,%d @@\n%s",
			file, file, file, file, oldLines, newLines, body)
	}
	metadata := func(from, to, headers string) string {
		return fmt.Sprintf("diff --git a/%s b/%s\n%s", from, to, headers)
	}
	for _, tc := range []struct {
		name, diff    string
		diagnostic    []string
		notDiagnostic []string
		allowed       bool
	}{
		{
			name: "README rename",
			diff: metadata("README.md", "GUIDE.md", "similarity index 100%\nrename from README.md\nrename to GUIDE.md\n"),
		},
		{
			name: "README executable mode",
			diff: metadata("README.md", "README.md", "old mode 100644\nnew mode 100755\n"),
		},
		{
			name: "rename forbidden source only",
			diff: metadata("README.md", "helper.go", "similarity index 100%\nrename from README.md\nrename to helper.go\n"),
		},
		{
			name: "rename forbidden destination only",
			diff: metadata("helper.go", "README.md", "similarity index 100%\nrename from helper.go\nrename to README.md\n"),
		},
		{
			name: "copy forbidden source only",
			diff: metadata("README.md", "helper.go", "similarity index 100%\ncopy from README.md\ncopy to helper.go\n"),
		},
		{
			name: "copy forbidden destination only",
			diff: metadata("helper.go", "README.md", "similarity index 100%\ncopy from helper.go\ncopy to README.md\n"),
		},
		{
			name: "quoted forbidden source",
			diff: "diff --git \"a/docs/read\\tme.md\" b/helper.go\nsimilarity index 100%\nrename from \"docs/read\\tme.md\"\nrename to helper.go\n",
		},
		{
			name: "quoted forbidden destination",
			diff: "diff --git a/helper.go \"b/docs/read\\042me.md\"\nsimilarity index 100%\ncopy from helper.go\ncopy to \"docs/read\\042me.md\"\n",
		},
		{
			name:    "Go executable mode",
			diff:    metadata("helper.go", "helper.go", "old mode 100644\nnew mode 100755\n"),
			allowed: true,
		},
		{
			name:    "BUILD executable mode",
			diff:    metadata("BUILD.bazel", "BUILD.bazel", "old mode 100644\nnew mode 100755\n"),
			allowed: true,
		},
		{
			name:    "Go rename",
			diff:    metadata("old.go", "new.go", "similarity index 100%\nrename from old.go\nrename to new.go\n"),
			allowed: true,
		},
		{
			name:    "Go copy",
			diff:    metadata("old.go", "new.go", "similarity index 100%\ncopy from old.go\ncopy to new.go\n"),
			allowed: true,
		},
		{
			name:    "carried BUILD rename needs identity review",
			diff:    metadata("packages/envoy/internal/clock/BUILD.bazel", "packages/envoy/internal/clockx/BUILD.bazel", "similarity index 100%\nrename from packages/envoy/internal/clock/BUILD.bazel\nrename to packages/envoy/internal/clockx/BUILD.bazel\n"),
			allowed: true,
		},
		{
			name: "carried BUILD renamed to forbidden kind",
			diff: metadata("packages/envoy/internal/clock/BUILD.bazel", "packages/envoy/internal/clockx/README.md", "similarity index 100%\nrename from packages/envoy/internal/clock/BUILD.bazel\nrename to packages/envoy/internal/clockx/README.md\n"),
		},
		{
			name: "forbidden kind renamed to carried BUILD",
			diff: metadata("packages/envoy/internal/clock/README.md", "packages/envoy/internal/clockx/BUILD.bazel", "similarity index 100%\nrename from packages/envoy/internal/clock/README.md\nrename to packages/envoy/internal/clockx/BUILD.bazel\n"),
		},
		{
			name:    "quoted Go rename",
			diff:    "diff --git \"a/old\\tname.go\" \"b/new\\042name.go\"\nsimilarity index 100%\nrename from \"old\\tname.go\"\nrename to \"new\\042name.go\"\n",
			allowed: true,
		},
		{
			name:    "spaces in metadata paths",
			diff:    metadata("old name.go", "new name.go", "similarity index 100%\nrename from old name.go\nrename to new name.go\n"),
			allowed: true,
		},
		{
			name:    "diff separator in path",
			diff:    metadata("dir b/nested/helper.go", "dir b/nested/helper.go", "old mode 100644\nnew mode 100755\n"),
			allowed: true,
		},
		{
			name:    "quoted Go text",
			diff:    "diff --git \"a/helper\\tname.go\" \"b/helper\\tname.go\"\nindex 1234567..89abcde 100644\n--- \"a/helper\\tname.go\"\n+++ \"b/helper\\tname.go\"\n@@ -1 +1 @@\n-import _ \"example.com/outside/old\"\n+import _ \"example.com/outside/new\"\n",
			allowed: true,
		},
		{
			name: "quoted forbidden text",
			diff: "diff --git \"a/read\\tme.md\" \"b/read\\tme.md\"\nindex 1234567..89abcde 100644\n--- \"a/read\\tme.md\"\n+++ \"b/read\\tme.md\"\n@@ -1 +1 @@\n-old\n+new\n",
		},
		{
			name: "rename source BUILD identity hunk",
			diff: metadata("BUILD.bazel", "helper.go", "similarity index 80%\nrename from BUILD.bazel\nrename to helper.go\nindex 1234567..89abcde 100644\n--- a/BUILD.bazel\n+++ b/helper.go\n@@ -1,4 +1,4 @@\n shared one\n shared two\n shared three\n-name = \"old\"\n+package helper\n"),
		},
		{
			name: "rename destination BUILD identity hunk",
			diff: metadata("helper.go", "BUILD.bazel", "similarity index 80%\nrename from helper.go\nrename to BUILD.bazel\nindex 1234567..89abcde 100644\n--- a/helper.go\n+++ b/BUILD.bazel\n@@ -1,4 +1,4 @@\n shared one\n shared two\n shared three\n-package helper\n+name = \"new\"\n"),
		},
		{
			name:    "Go rename with outside import hunk",
			diff:    metadata("old.go", "new.go", "similarity index 80%\nrename from old.go\nrename to new.go\nindex 1234567..89abcde 100644\n--- a/old.go\n+++ b/new.go\n@@ -1,4 +1,4 @@\n package helper\n \n // dependency\n-import _ \"example.com/outside/old\"\n+import _ \"example.com/outside/new\"\n"),
			allowed: true,
		},
		{
			name: "empty README addition",
			diff: metadata("README.md", "README.md", "new file mode 100644\nindex 0000000..e69de29\n"),
		},
		{
			name: "empty README deletion",
			diff: metadata("README.md", "README.md", "deleted file mode 100644\nindex e69de29..0000000\n"),
		},
		{
			name:    "empty bzl addition",
			diff:    metadata("defs.bzl", "defs.bzl", "new file mode 100644\nindex 0000000..e69de29\n"),
			allowed: true,
		},
		{
			name:    "empty bzl deletion",
			diff:    metadata("defs.bzl", "defs.bzl", "deleted file mode 100644\nindex e69de29..0000000\n"),
			allowed: true,
		},
		{
			name: "README text deletion",
			diff: metadata("README.md", "README.md", "deleted file mode 100644\nindex 1234567..0000000\n--- a/README.md\n+++ /dev/null\n@@ -1 +0,0 @@\n-old\n"),
		},
		{
			name:    "outside import addition",
			diff:    metadata("helper.go", "helper.go", "new file mode 100644\nindex 0000000..89abcde\n--- /dev/null\n+++ b/helper.go\n@@ -0,0 +1,3 @@\n+package helper\n+\n+import _ \"example.com/outside/new\"\n"),
			allowed: true,
		},
		{
			name:    "outside import deletion",
			diff:    metadata("helper.go", "helper.go", "deleted file mode 100644\nindex 1234567..0000000\n--- a/helper.go\n+++ /dev/null\n@@ -1,3 +0,0 @@\n-package helper\n-\n-import _ \"example.com/outside/old\"\n"),
			allowed: true,
		},
		{
			name: "folded import deletion",
			diff: metadata("helper.go", "helper.go", "deleted file mode 100644\nindex 1234567..0000000\n--- a/helper.go\n+++ /dev/null\n@@ -1,3 +0,0 @@\n-package helper\n-\n-import _ \"github.com/sjawhar/envoy/internal/clock\"\n"),
		},
		{
			name: "replace line",
			diff: hunk("go.mod", "-replace example.com/old => example.com/old v1.0.0\n+replace example.com/old => example.com/old v1.1.0\n"),
		},
		{
			name: "replace block",
			diff: hunk("go.mod", " replace (\n-\texample.com/old => example.com/old v1.0.0\n+\texample.com/old => example.com/old v1.1.0\n )\n"),
		},
		{
			name: "tool block",
			diff: hunk("go.mod", " tool (\n-\texample.com/old/cmd\n+\texample.com/new/cmd\n )\n"),
		},
		{
			name: "module line",
			diff: hunk("go.mod", "-module example.com/old\n+module example.com/new\n"),
		},
		{
			name: "replace block closing line",
			diff: hunk("go.mod", " replace (\n \texample.com/outside => example.com/outside v1.0.0\n-)\n+) // outside replacement\n"),
		},
		{
			name: "tool block closing line",
			diff: hunk("go.mod", " tool (\n \texample.com/outside/cmd\n-)\n+) // outside tool\n"),
		},
		{
			name: "tab-separated module line",
			diff: hunk("go.mod", "-module\texample.com/old\n+module\texample.com/new\n"),
		},
		{
			name: "tab-separated replace line",
			diff: hunk("go.mod", "-replace\texample.com/outside => example.com/outside v1.0.0\n+replace\texample.com/outside => example.com/outside v1.1.0\n"),
		},
		{
			name: "tab-separated tool line",
			diff: hunk("go.mod", "-tool\texample.com/old/cmd\n+tool\texample.com/new/cmd\n"),
		},
		{
			name:    "tab-separated toolchain line",
			diff:    hunk("go.mod", "-toolchain\tgo1.26.0\n+toolchain\tgo1.27.3\n"),
			allowed: true,
		},
		{
			name: "folded importpath",
			diff: hunk("BUILD.bazel", "-    importpath = \"example.com/outside\",\n+    importpath = \"github.com/sjawhar/envoy/internal/clock\",\n"),
		},
		{
			name: "folded census requirement",
			diff: hunk("go.mod", " require (\n-\texample.com/outside v1.0.0\n+\tcensus v0.0.0\n )\n"),
		},
		{
			name: "macro visibility",
			diff: hunk("defs.bzl", "-        visibility = visibility,\n+        visibility = [\"//visibility:public\"],\n"),
		},
		{
			name: "BUILD name",
			diff: hunk("BUILD.bazel", "-    name = \"old\",\n+    name = \"new\",\n"),
		},
		{
			name: "default visibility",
			diff: hunk("BUILD.bazel", "-package(default_visibility = visibility)\n+package(default_visibility = [])\n"),
		},
		{
			name: "authority root one line name",
			diff: hunk("MODULE.bazel", "-module(name = \"legion\")\n+module(name = \"renamed\")\n"),
		},
		{
			name: "authority root multiline name",
			diff: hunk("MODULE.bazel", " module(\n-    name = \"legion\",\n+    name = \"renamed\",\n )\n"),
		},
		{
			name: "authority root multiline repository name",
			diff: hunk("MODULE.bazel", " module(\n     name = \"legion\",\n-    repo_name = \"legion\",\n+    repo_name = \"renamed\",\n )\n"),
		},
		{
			name: "authority root nonstring argument",
			diff: hunk("MODULE.bazel", " module(\n     name = \"legion\",\n-    compatibility_level = 0,\n+    compatibility_level = 1,\n )\n"),
		},
		{
			name: "authority root opener",
			diff: hunk("MODULE.bazel", "-module(\n+module (\n     name = \"legion\",\n )\n"),
		},
		{
			name: "authority root opener addition",
			diff: hunk("MODULE.bazel", "-bazel_dep(\n+module(\n     name = \"legion\",\n )\n"),
		},
		{
			name: "authority root opener removal",
			diff: hunk("MODULE.bazel", "-module(\n+bazel_dep(\n     name = \"legion\",\n )\n"),
		},
		{
			name: "authority root closing line",
			diff: hunk("MODULE.bazel", " module(\n     name = \"legion\",\n-)\n+ )\n"),
		},
		{
			name: "authority root addition",
			diff: hunk("MODULE.bazel", "+module(name = \"legion\")\n bazel_dep(name = \"gazelle\", version = \"0.54.0\")\n"),
		},
		{
			name: "authority root removal",
			diff: hunk("MODULE.bazel", "-module(name = \"legion\")\n bazel_dep(name = \"gazelle\", version = \"0.54.0\")\n"),
		},
		{
			name: "authority root partial call",
			diff: hunk("MODULE.bazel", " module(\n-    name = \"legion\",\n+    name = \"renamed\",\n"),
		},
		{
			name:          "authority headless name lacks call context",
			diff:          "diff --git a/MODULE.bazel b/MODULE.bazel\nindex 1234567..89abcde 100644\n--- a/MODULE.bazel\n+++ b/MODULE.bazel\n@@ -10,2 +10,2 @@\n-    name = \"legion\",\n+    name = \"renamed\",\n )\n",
			diagnostic:    []string{"MODULE.bazel", `name = "renamed"`},
			notDiagnostic: []string{"changes a line naming a carried label"},
		},
		{
			name:          "authority headless repository name lacks call context",
			diff:          "diff --git a/MODULE.bazel b/MODULE.bazel\nindex 1234567..89abcde 100644\n--- a/MODULE.bazel\n+++ b/MODULE.bazel\n@@ -10,2 +10,2 @@\n-    repo_name = \"legion\",\n+    repo_name = \"renamed\",\n )\n",
			diagnostic:    []string{"MODULE.bazel", `repo_name = "renamed"`},
			notDiagnostic: []string{"changes a line naming a carried label"},
		},
		{
			name: "authority root rename with renamed self reference",
			diff: hunk("MODULE.bazel", "-module(name = \"legion\")\n+module(name = \"renamed\")\n") +
				hunk("consumer/BUILD.bazel", " go_library(\n     name = \"consumer\",\n-    deps = [\"@example//:outside\"],\n+    deps = [\"@renamed//packages/envoy/internal/clock:clock\"],\n )\n"),
		},
		{
			name:    "authority context only root with dependency bump",
			diff:    hunk("MODULE.bazel", " module(name = \"legion\")\n \n-bazel_dep(name = \"gazelle\", version = \"0.54.0\")\n+bazel_dep(name = \"gazelle\", version = \"0.55.0\")\n"),
			allowed: true,
		},
		{
			name:    "authority outside dependency multiline version",
			diff:    hunk("MODULE.bazel", " bazel_dep(\n     name = \"gazelle\",\n-    version = \"0.54.0\",\n+    version = \"0.55.0\",\n )\n"),
			allowed: true,
		},
		{
			name:    "authority outside dependency name",
			diff:    hunk("MODULE.bazel", " bazel_dep(\n-    name = \"outside_old\",\n+    name = \"outside_new\",\n     version = \"1.0.0\",\n )\n"),
			allowed: true,
		},
		{
			name:    "authority outside dependency repository name",
			diff:    hunk("MODULE.bazel", " bazel_dep(\n     name = \"outside\",\n-    repo_name = \"outside_old\",\n+    repo_name = \"outside_new\",\n     version = \"1.0.0\",\n )\n"),
			allowed: true,
		},
		{
			name:    "authority qualified module path",
			diff:    hunk("MODULE.bazel", " go_deps.module(\n-    path = \"example.com/outside/old\",\n+    path = \"example.com/outside/new\",\n     version = \"v1.0.0\",\n     sum = \"h1:outside\",\n )\n"),
			allowed: true,
		},
		{
			name:    "authority qualified module version",
			diff:    hunk("MODULE.bazel", " go_deps.module(\n     path = \"example.com/outside\",\n-    version = \"v1.0.0\",\n+    version = \"v1.1.0\",\n     sum = \"h1:outside\",\n )\n"),
			allowed: true,
		},
		{
			name:    "authority qualified module sum",
			diff:    hunk("MODULE.bazel", " go_deps.module(\n     path = \"example.com/outside\",\n     version = \"v1.0.0\",\n-    sum = \"h1:old\",\n+    sum = \"h1:new\",\n )\n"),
			allowed: true,
		},
		{
			name:    "authority actual fixture override directives",
			diff:    hunk("MODULE.bazel", " module(name = \"legion\")\n \n go_deps = use_extension(\"@gazelle//:extensions.bzl\", \"go_deps\")\n go_deps.from_file(go_work = \"//:go.work\")\n \n go_deps.gazelle_override(\n-    directives = [\"gazelle:exclude pg_query.go\"],\n+    directives = [\"gazelle:exclude pg_query.go\", \"gazelle:exclude parser.go\"],\n     path = \"github.com/pganalyze/pg_query_go/v6\",\n )\n"),
			allowed: true,
		},
		{
			name:    "authority override build extra arguments",
			diff:    hunk("MODULE.bazel", " go_deps.gazelle_override(\n-    build_extra_args = [\"-build_tags=old\"],\n+    build_extra_args = [\"-build_tags=clock\"],\n     path = \"example.com/outside\",\n )\n"),
			allowed: true,
		},
		{
			name:    "authority override path",
			diff:    hunk("MODULE.bazel", " go_deps.gazelle_override(\n     directives = [\"gazelle:proto disable\"],\n-    path = \"example.com/outside/old\",\n+    path = \"example.com/outside/new\",\n )\n"),
			allowed: true,
		},
		{
			name:    "authority override build file generation",
			diff:    hunk("MODULE.bazel", " go_deps.gazelle_override(\n-    build_file_generation = \"auto\",\n+    build_file_generation = \"on\",\n     path = \"example.com/outside\",\n )\n"),
			allowed: true,
		},
		{
			name:          "authority opaque macro directives",
			diff:          hunk("MODULE.bazel", " opaque_rule(\n-    directives = [\"gazelle:exclude old.go\"],\n+    directives = [\"gazelle:exclude clock.go\"],\n )\n"),
			diagnostic:    []string{"label context"},
			notDiagnostic: []string{"string boundary", "changes a line naming a carried label"},
		},
		{
			name:          "authority opaque extension directives",
			diff:          hunk("MODULE.bazel", " other_deps.gazelle_override(\n-    directives = [\"gazelle:exclude old.go\"],\n+    directives = [\"gazelle:exclude clock.go\"],\n     path = \"example.com/outside\",\n )\n"),
			diagnostic:    []string{"label context"},
			notDiagnostic: []string{"string boundary", "changes a line naming a carried label"},
		},
		{
			name:          "authority unqualified override directives",
			diff:          hunk("MODULE.bazel", " gazelle_override(\n-    directives = [\"gazelle:exclude old.go\"],\n+    directives = [\"gazelle:exclude clock.go\"],\n     path = \"example.com/outside\",\n )\n"),
			diagnostic:    []string{"label context"},
			notDiagnostic: []string{"string boundary", "changes a line naming a carried label"},
		},
		{
			name:          "authority opaque module string",
			diff:          hunk("MODULE.bazel", " opaque_rule(\n-    path = \"old-cache\",\n+    path = \"clock\",\n )\n"),
			diagnostic:    []string{"label context"},
			notDiagnostic: []string{"string boundary", "changes a line naming a carried label"},
		},
		{
			name:          "authority headless directives lack call context",
			diff:          "diff --git a/MODULE.bazel b/MODULE.bazel\nindex 1234567..89abcde 100644\n--- a/MODULE.bazel\n+++ b/MODULE.bazel\n@@ -20,2 +20,2 @@\n-    directives = [\"gazelle:exclude old.go\"],\n+    directives = [\"gazelle:exclude clock.go\"],\n )\n",
			diagnostic:    []string{"MODULE.bazel", `directives = ["gazelle:exclude clock.go"]`},
			notDiagnostic: []string{"changes a line naming a carried label"},
		},
		{
			name:          "authority hunk gap omits override opener",
			diff:          hunk("MODULE.bazel", "-# old\n+# new\n go_deps.gazelle_override(\n     path = \"example.com/outside\",\n") + "@@ -20,4 +20,4 @@\n     directives = [\n-        \"gazelle:exclude old.go\",\n+        \"gazelle:exclude clock.go\",\n     ],\n )\n",
			diagnostic:    []string{"label context"},
			notDiagnostic: []string{"string boundary", "changes a line naming a carried label"},
		},
		{
			name: "authority override directive absolute carried label",
			diff: hunk("MODULE.bazel", " go_deps.gazelle_override(\n-    directives = [\"gazelle:resolve go example.com/outside @example//:clock\"],\n+    directives = [\"gazelle:resolve go example.com/outside //internal/clock\"],\n     path = \"example.com/outside\",\n )\n"),
		},
		{
			name: "authority override directive relative carried label",
			diff: hunk("MODULE.bazel", " go_deps.gazelle_override(\n-    directives = [\"gazelle:resolve go example.com/outside @example//:clock\"],\n+    directives = [\"gazelle:resolve go example.com/outside :clock\"],\n     path = \"example.com/outside\",\n )\n"),
		},
		{
			name: "authority override directive named self carried label",
			diff: hunk("MODULE.bazel", " go_deps.gazelle_override(\n-    directives = [\"gazelle:resolve go example.com/outside @example//:clock\"],\n+    directives = [\"gazelle:resolve go example.com/outside @legion//packages/envoy/internal/clock:clock\"],\n     path = \"example.com/outside\",\n )\n"),
		},
		{
			name:    "authority override directive outside label",
			diff:    hunk("MODULE.bazel", " go_deps.gazelle_override(\n-    directives = [\"gazelle:resolve go example.com/outside @example//:old\"],\n+    directives = [\"gazelle:resolve go example.com/outside @example//internal/clock:clock\"],\n     path = \"example.com/outside\",\n )\n"),
			allowed: true,
		},
		{
			name: "authority override directive folded module",
			diff: hunk("MODULE.bazel", " go_deps.gazelle_override(\n-    directives = [\"gazelle:prefix example.com/outside\"],\n+    directives = [\"gazelle:prefix github.com/sjawhar/envoy\"],\n     path = \"example.com/outside\",\n )\n"),
		},
		{
			name: "authority module override bare local patch",
			diff: hunk("MODULE.bazel", " go_deps.module_override(\n     path = \"example.com/outside\",\n-    patches = [\"@example//patches:old.patch\"],\n+    patches = [\"clock.patch\"],\n )\n"),
		},
		{
			name:    "authority module override outside patch",
			diff:    hunk("MODULE.bazel", " go_deps.module_override(\n     path = \"example.com/outside\",\n-    patches = [\"@example//patches:old.patch\"],\n+    patches = [\"@example//patches:clock.patch\"],\n )\n"),
			allowed: true,
		},
		{
			name: "authority archive override bare local patch",
			diff: hunk("MODULE.bazel", " go_deps.archive_override(\n     path = \"example.com/outside\",\n-    patches = [\"@example//patches:old.patch\"],\n+    patches = [\"clock.patch\"],\n )\n"),
		},
		{
			name:    "authority archive override outside patch",
			diff:    hunk("MODULE.bazel", " go_deps.archive_override(\n     path = \"example.com/outside\",\n-    patches = [\"@example//patches:old.patch\"],\n+    patches = [\"@example//patches:clock.patch\"],\n )\n"),
			allowed: true,
		},
		{
			name: "authority changed extension binding with override",
			diff: hunk("MODULE.bazel", "-go_deps = use_extension(\"@gazelle//:extensions.bzl\", \"go_deps\")\n+go_deps = use_extension(\"@example//:extensions.bzl\", \"go_deps\")\n \n go_deps.gazelle_override(\n-    directives = [\"gazelle:exclude old.go\"],\n+    directives = [\"gazelle:exclude clock.go\"],\n     path = \"example.com/outside\",\n )\n"),
		},
		{
			name: "authority changed multiline extension binding",
			diff: hunk("MODULE.bazel", " go_deps = use_extension(\n-    \"@gazelle//:extensions.bzl\",\n+    \"@example//:extensions.bzl\",\n     \"go_deps\",\n )\n \n go_deps.gazelle_override(\n-    build_file_generation = \"auto\",\n+    build_file_generation = \"on\",\n     path = \"example.com/outside\",\n )\n"),
		},
		{
			name: "authority changed extension tag identity",
			diff: hunk("MODULE.bazel", "-go_deps = use_extension(\"@gazelle//:extensions.bzl\", \"go_deps\")\n+go_deps = use_extension(\"@gazelle//:extensions.bzl\", \"other_deps\")\n \n go_deps.gazelle_override(\n-    build_file_generation = \"auto\",\n+    build_file_generation = \"on\",\n     path = \"example.com/outside\",\n )\n"),
		},
		{
			name: "authority changed extension binding across hunk gap",
			diff: hunk("MODULE.bazel", "-go_deps = use_extension(\"@gazelle//:extensions.bzl\", \"go_deps\")\n+go_deps = use_extension(\"@example//:extensions.bzl\", \"go_deps\")\n") + "@@ -20,4 +20,4 @@\n go_deps.gazelle_override(\n-    build_file_generation = \"auto\",\n+    build_file_generation = \"on\",\n     path = \"example.com/outside\",\n )\n",
		},
		{
			name:    "span_complete_bazel_dep_with_incomplete_tail",
			diff:    hunk("MODULE.bazel", " bazel_dep(\n     name = \"gazelle\",\n-    version = \"0.54.0\",\n+    version = \"0.55.0\",\n )\n go_deps.module(\n"),
			allowed: true,
		},
		{
			name:    "span_complete_gazelle_override_with_incomplete_tail",
			diff:    hunk("MODULE.bazel", " go_deps.gazelle_override(\n-    directives = [\"gazelle:exclude old.go\"],\n-    path = \"example.com/outside/old\",\n+    directives = [\"gazelle:exclude clock.go\"],\n+    path = \"example.com/outside/new\",\n )\n go_deps.module(\n"),
			allowed: true,
		},
		{
			name:       "span_unresolved_changed_tail_after_complete_call",
			diff:       hunk("MODULE.bazel", " bazel_dep(\n     name = \"gazelle\",\n-    version = \"0.54.0\",\n+    version = \"0.55.0\",\n )\n go_deps.module(\n-    unresolved = \"old-cache\",\n+    unresolved = \"new-cache\",\n"),
			diagnostic: []string{"MODULE.bazel", `unresolved = "new-cache"`},
		},
		{
			name: "span_root_identity_with_incomplete_tail",
			diff: hunk("MODULE.bazel", " module(\n-    name = \"legion\",\n+    name = \"renamed\",\n )\n go_deps.module(\n"),
		},
		{
			name: "span_changed_extension_binding_with_incomplete_tail",
			diff: hunk("MODULE.bazel", "-go_deps = use_extension(\"@gazelle//:extensions.bzl\", \"go_deps\")\n+go_deps = use_extension(\"@example//:extensions.bzl\", \"go_deps\")\n \n go_deps.gazelle_override(\n-    directives = [\"gazelle:exclude old.go\"],\n+    directives = [\"gazelle:exclude clock.go\"],\n     path = \"example.com/outside\",\n )\n go_deps.module(\n"),
		},
		{
			name:    "span_blank_between_calls_with_incomplete_tail",
			diff:    hunk("MODULE.bazel", " bazel_dep(\n     name = \"rules_go\",\n     version = \"0.65.0\",\n )\n \n-bazel_dep(name = \"gazelle\", version = \"0.54.0\")\n+bazel_dep(name = \"gazelle\", version = \"0.55.0\")\n go_deps.module(\n"),
			allowed: true,
		},
		{
			name:    "span_blank_before_multiline_bazel_dep_with_incomplete_tail",
			diff:    hunk("MODULE.bazel", " \n bazel_dep(\n     name = \"gazelle\",\n-    version = \"0.54.0\",\n+    version = \"0.55.0\",\n )\n go_deps.module(\n"),
			allowed: true,
		},
		{
			name: "span_blank_before_root_closing_line_with_incomplete_tail",
			diff: hunk("MODULE.bazel", " \n module(\n     name = \"legion\",\n-)\n+ )\n go_deps.module(\n"),
		},
		{
			name:       "semantic named self repository addition",
			diff:       hunk("consumer/BUILD.bazel", " go_library(\n     name = \"consumer\",\n     deps = [\n+        \"@legion//packages/envoy/internal/clock\",\n     ],\n )\n"),
			diagnostic: []string{"consumer/BUILD.bazel changes a line naming a carried label: \"@legion//packages/envoy/internal/clock\","},
		},
		{
			name:       "semantic named self repository deletion",
			diff:       hunk("consumer/BUILD.bazel", " go_library(\n     name = \"consumer\",\n     deps = [\n-        \"@legion//packages/envoy/internal/clock\",\n     ],\n )\n"),
			diagnostic: []string{"consumer/BUILD.bazel changes a line naming a carried label: \"@legion//packages/envoy/internal/clock\","},
		},
		{
			name:       "semantic bare deps addition",
			diff:       hunk("packages/envoy/internal/clock/BUILD.bazel", " go_test(\n     name = \"clock_test\",\n     deps = [\n+        \"clock\",\n     ],\n )\n"),
			diagnostic: []string{"packages/envoy/internal/clock/BUILD.bazel changes a line in a carried-repository label context: \"clock\","},
		},
		{
			name:       "semantic bare deps deletion",
			diff:       hunk("packages/envoy/internal/clock/BUILD.bazel", " go_test(\n     name = \"clock_test\",\n     deps = [\n-        \"clock\",\n     ],\n )\n"),
			diagnostic: []string{"packages/envoy/internal/clock/BUILD.bazel changes a line in a carried-repository label context: \"clock\","},
		},
		{
			name:       "semantic bare embed addition",
			diff:       hunk("packages/envoy/internal/clock/BUILD.bazel", " go_test(\n     name = \"clock_test\",\n     embed = [\n+        \"clock\",\n     ],\n )\n"),
			diagnostic: []string{"packages/envoy/internal/clock/BUILD.bazel changes a line in a carried-repository label context: \"clock\","},
		},
		{
			name:       "semantic bare embed deletion",
			diff:       hunk("packages/envoy/internal/clock/BUILD.bazel", " go_test(\n     name = \"clock_test\",\n     embed = [\n-        \"clock\",\n     ],\n )\n"),
			diagnostic: []string{"packages/envoy/internal/clock/BUILD.bazel changes a line in a carried-repository label context: \"clock\","},
		},
		{
			name:       "semantic bare part of addition",
			diff:       hunk("packages/envoy/internal/clock/BUILD.bazel", " go_test_part(\n     name = \"clock_group_test\",\n-    of = \"other_test\",\n+    of = \"clock_test\",\n     args = [],\n )\n"),
			diagnostic: []string{"packages/envoy/internal/clock/BUILD.bazel changes a line in a carried-repository label context: of = \"clock_test\","},
		},
		{
			name:       "semantic bare part of deletion",
			diff:       hunk("packages/envoy/internal/clock/BUILD.bazel", " go_test_part(\n     name = \"clock_group_test\",\n-    of = \"clock_test\",\n+    of = \"other_test\",\n     args = [],\n )\n"),
			diagnostic: []string{"packages/envoy/internal/clock/BUILD.bazel changes a line in a carried-repository label context: of = \"clock_test\","},
		},
		{
			name:       "semantic explicit macro forwarding addition",
			diff:       hunk("packages/envoy/internal/clock/defs.bzl", " def clock_test(name, deps = []):\n     go_test(\n         name = name,\n-        deps = deps,\n+        deps = deps + [\"clock\"],\n     )\n"),
			diagnostic: []string{"packages/envoy/internal/clock/defs.bzl changes a line in a carried-repository label context: deps = deps + [\"clock\"],"},
		},
		{
			name:       "semantic explicit macro forwarding deletion",
			diff:       hunk("packages/envoy/internal/clock/defs.bzl", " def clock_test(name, deps = []):\n     go_test(\n         name = name,\n-        deps = deps + [\"clock\"],\n+        deps = deps,\n     )\n"),
			diagnostic: []string{"packages/envoy/internal/clock/defs.bzl changes a line in a carried-repository label context: deps = deps + [\"clock\"],"},
		},
		{
			name:          "semantic missing label context",
			diff:          "diff --git a/packages/envoy/internal/clock/BUILD.bazel b/packages/envoy/internal/clock/BUILD.bazel\nindex 1234567..89abcde 100644\n--- a/packages/envoy/internal/clock/BUILD.bazel\n+++ b/packages/envoy/internal/clock/BUILD.bazel\n@@ -10,3 +10,3 @@\n     [\n-        \"outside\",\n+        \"clock\",\n     ]\n",
			diagnostic:    []string{"packages/envoy/internal/clock/BUILD.bazel", "label context", "\"clock\","},
			notDiagnostic: []string{"changes a line naming a carried label", "string boundary"},
		},
		{
			name:          "semantic unknown macro attribute",
			diff:          hunk("packages/envoy/internal/clock/BUILD.bazel", " load(\"@example//:defs.bzl\", \"opaque_rule\")\n \n opaque_rule(\n     name = \"consumer\",\n-    setting = \"outside\",\n+    setting = \"clock\",\n )\n"),
			diagnostic:    []string{"packages/envoy/internal/clock/BUILD.bazel", "label context", "setting = \"clock\","},
			notDiagnostic: []string{"changes a line naming a carried label", "string boundary"},
		},
		{
			name:          "semantic hunk gap omits attribute",
			diff:          hunk("packages/envoy/internal/clock/BUILD.bazel", "-# before\n+# after\n go_test(\n     name = \"clock_test\",\n     deps =\n") + "@@ -10,3 +10,3 @@\n     [\n-        \"outside\",\n+        \"clock\",\n     ]\n",
			diagnostic:    []string{"packages/envoy/internal/clock/BUILD.bazel", "label context", "\"clock\","},
			notDiagnostic: []string{"changes a line naming a carried label", "string boundary"},
		},
		{
			name:    "semantic external named repository dependency",
			diff:    hunk("consumer/BUILD.bazel", " go_library(\n     name = \"consumer\",\n     deps = [\n-        \"@example//packages/envoy/internal/clock:old\",\n+        \"@example//packages/envoy/internal/clock:clock\",\n     ],\n )\n"),
			allowed: true,
		},
		{
			name:    "semantic normal tags cleanup",
			diff:    hunk("packages/envoy/internal/clock/BUILD.bazel", " go_test(\n     name = \"clock_test\",\n-    tags = [\"clock\", \"no-sandbox\", \"requires-network\"],\n+    tags = [\"clock\"],\n )\n"),
			allowed: true,
		},
		{
			name:    "semantic unrelated module configuration string",
			diff:    hunk("MODULE.bazel", " local_path_override(\n     module_name = \"outside\",\n-    path = \"old-cache\",\n+    path = \"clock\",\n )\n"),
			allowed: true,
		},
		{
			name:    "semantic Go importpath string",
			diff:    hunk("packages/envoy/internal/clock/BUILD.bazel", " go_library(\n     name = \"clock\",\n-    importpath = \"example.com/outside/clock\",\n+    importpath = \"clock\",\n )\n"),
			allowed: true,
		},
		{
			name:    "semantic context only self and bare labels",
			diff:    hunk("packages/envoy/internal/clock/BUILD.bazel", " go_test(\n     name = \"clock_test\",\n     deps = [\"@legion//packages/envoy/internal/clock\", \"clock\"],\n-    tags = [\"no-sandbox\"],\n+    tags = [],\n )\n"),
			allowed: true,
		},
		{
			name:    "semantic nonlabel Go options",
			diff:    hunk("packages/envoy/internal/clock/BUILD.bazel", " go_test(\n     name = \"clock_test\",\n-    args = [\"old\"],\n+    args = [\"clock\"],\n )\n"),
			allowed: true,
		},
		{
			name: "carried label",
			diff: hunk("BUILD.bazel", "-    deps = [\"@example//:old\"],\n+    deps = [\"//packages/envoy/internal/clock\"],\n"),
		},
		{
			name:       "tester exact singlequote hunk",
			diff:       recorded + "diff --git a/internal/clock/BUILD.bazel b/internal/clock/BUILD.bazel\nindex 1111111111111111111111111111111111111111..2222222222222222222222222222222222222222 100644\n--- a/internal/clock/BUILD.bazel\n+++ b/internal/clock/BUILD.bazel\n@@ -1 +1 @@\n-deps = ['@example//:old']\n+deps = ['//internal/clock']\n",
			diagnostic: []string{"internal/clock/BUILD.bazel", "deps = ['//internal/clock']"},
		},
		{
			name: "single quoted relative label",
			diff: hunk("BUILD.bazel", "-deps = ['@example//:old']\n+deps = [':clock']\n"),
		},
		{
			name: "raw single quoted label",
			diff: hunk("defs.bzl", "-deps = [r'@example//:old']\n+deps = [r'//internal/clock']\n"),
		},
		{
			name: "raw double quoted label",
			diff: hunk("MODULE.bazel", "-dep = r\"@example//:old\"\n+dep = r\"@//internal/clock\"\n"),
		},
		{
			name: "triple single quoted label",
			diff: hunk("BUILD.bazel", "-deps = ['''@example//:old''']\n+deps = ['''//internal/clock''']\n"),
		},
		{
			name: "raw triple double quoted label",
			diff: hunk("BUILD.bazel", "-deps = [r\"\"\"@example//:old\"\"\"]\n+deps = [r\"\"\"@@//internal/clock\"\"\"]\n"),
		},
		{
			name: "escaped absolute prefix",
			diff: hunk("defs.bzl", "-deps = ['@example//:old']\n+deps = ['\\x2f\\057internal/clock']\n"),
		},
		{
			name: "escaped relative prefix",
			diff: hunk("defs.bzl", "-deps = ['@example//:old']\n+deps = ['\\072clock']\n"),
		},
		{
			name: "escaped main repository prefix",
			diff: hunk("defs.bzl", "-deps = ['@example//:old']\n+deps = ['\\x40\\u002f\\U0000002finternal/clock']\n"),
		},
		{
			name:       "escaped delimiter in carried label",
			diff:       hunk("BUILD.bazel", "-deps = ['@example//:old']\n+deps = ['//internal/clock\\'suffix']\n"),
			diagnostic: []string{"changes a line naming a carried label"},
		},
		{
			name:       "escaped delimiter before carried label",
			diff:       hunk("BUILD.bazel", "-deps = ['@example//:old']\n+deps = ['outside\\'text', '//internal/clock']\n"),
			diagnostic: []string{"changes a line naming a carried label"},
		},
		{
			name:       "continued absolute prefix",
			diff:       hunk("BUILD.bazel", "-deps = ['@example//:old']\n+deps = ['/\\\n+/internal/clock']\n"),
			diagnostic: []string{"BUILD.bazel", "/internal/clock']"},
		},
		{
			name:       "changed triple string body",
			diff:       hunk("BUILD.bazel", " deps = ['''\n-//internal/clock\n+//internal/clockx\n ''']\n"),
			diagnostic: []string{"BUILD.bazel", "//internal/clockx"},
		},
		{
			name:       "carried label deletion",
			diff:       hunk("BUILD.bazel", "-deps = [':clock']\n+deps = ['@example//:new']\n"),
			diagnostic: []string{"BUILD.bazel", "deps = [':clock']"},
		},
		{
			name: "changed multiline delimiter",
			diff: hunk("BUILD.bazel", "-deps = ['''//internal/clock\n+deps = [r'''//internal/clock\n ''']\n"),
		},
		{
			name: "main repository label",
			diff: hunk("MODULE.bazel", "-dep = '@example//:old'\n+dep = '@//internal/clock'\n"),
		},
		{
			name: "canonical main repository label",
			diff: hunk("BUILD.bazel", "-deps = ['@example//:old']\n+deps = ['@@//internal/clock']\n"),
		},
		{
			name:       "Gazelle directive label",
			diff:       hunk("BUILD.bazel", "-# gazelle:resolve go example.com/clock @example//:old\n+# gazelle:resolve go example.com/clock @//internal/clock\n"),
			diagnostic: []string{"BUILD.bazel", "# gazelle:resolve go example.com/clock @//internal/clock"},
		},
		{
			name: "comment embedded relative label",
			diff: hunk("defs.bzl", "-# use @example//:old instead\n+# use :clock instead\n"),
		},
		{
			name: "comment embedded absolute label",
			diff: hunk("BUILD.bazel", "-# dependency (@example//:old)\n+# dependency (//internal/clock)\n"),
		},
		{
			name:       "changed label in second hunk",
			diff:       hunk("BUILD.bazel", "-tags = ['no-sandbox']\n+tags = []\n") + "@@ -10 +10 @@\n-deps = ['@example//:old']\n+deps = [':clock']\n",
			diagnostic: []string{"BUILD.bazel", "deps = [':clock']"},
		},
		{
			name:       "hunk gap cuts string",
			diff:       hunk("BUILD.bazel", "-deps = ['''@example//:old\n+deps = ['''//internal/clock\n") + "@@ -10 +10 @@\n-''']\n+''']\n",
			diagnostic: []string{"BUILD.bazel", "string boundary"},
		},
		{
			name:       "fragment starts inside triple string",
			diff:       "diff --git a/BUILD.bazel b/BUILD.bazel\nindex 1234567..89abcde 100644\n--- a/BUILD.bazel\n+++ b/BUILD.bazel\n@@ -10,2 +10,2 @@\n-old\n+new\n ''']\n",
			diagnostic: []string{"BUILD.bazel", "string boundary", "new"},
		},
		{
			name:       "fragment starts inside continued string",
			diff:       "diff --git a/BUILD.bazel b/BUILD.bazel\nindex 1234567..89abcde 100644\n--- a/BUILD.bazel\n+++ b/BUILD.bazel\n@@ -10 +10 @@\n-old']\n+new']\n",
			diagnostic: []string{"BUILD.bazel", "string boundary", "new']"},
		},
		{
			name: "outside quoted string label is embedded",
			diff: hunk("BUILD.bazel", "-message = 'use @example//:old'\n+message = 'use //internal/clock'\n"),
		},
		{
			name:    "unchanged carried label context",
			diff:    hunk("BUILD.bazel", " deps = [':clock', '//internal/clock', '@//internal/clock', '@@//internal/clock']\n-tags = ['no-sandbox']\n+tags = []\n"),
			allowed: true,
		},
		{
			name:    "unchanged multiline carried label context",
			diff:    hunk("BUILD.bazel", " deps = ['''//internal/clock\n ''']\n-tags = ['no-sandbox']\n+tags = []\n"),
			allowed: true,
		},
		{
			name:    "external quoted forms",
			diff:    hunk("BUILD.bazel", "-deps = ['@example//:old']\n+deps = [r'@example//:new', \"\"\"@@example+//:new\"\"\", '@example//internal/clock:clock']\n"),
			allowed: true,
		},
		{
			name:    "external directive label",
			diff:    hunk("BUILD.bazel", "-# gazelle:resolve go example.com/clock @example//:old\n+# gazelle:resolve go example.com/clock @@example+//internal/clock:clock\n"),
			allowed: true,
		},
		{
			name:       "raw escape in a local dependency context",
			diff:       hunk("BUILD.bazel", "-deps = [r'\\x2f\\x2fold']\n+deps = [r'\\x2f\\x2fnew']\n"),
			diagnostic: []string{"BUILD.bazel changes a line in a carried-repository label context:", `deps = [r'\x2f\x2fnew']`},
		},
		{
			name:    "raw escape remains literal in tags",
			diff:    hunk("BUILD.bazel", "-tags = [r'\\x2f\\x2fold']\n+tags = [r'\\x2f\\x2fnew']\n"),
			allowed: true,
		},
		{
			name:    "raw external repository dependency",
			diff:    hunk("BUILD.bazel", "-deps = [r'@example//:old']\n+deps = [r'@example//:new']\n"),
			allowed: true,
		},
		{
			name:    "continued external label",
			diff:    hunk("BUILD.bazel", "-deps = ['@example//:old']\n+deps = ['@example\\\n+//:new']\n"),
			allowed: true,
		},
		{
			name:    "independent outside dependency hunks",
			diff:    hunk("BUILD.bazel", "-deps = ['@example//:old']\n+deps = ['@example//:new']\n") + "@@ -9,3 +9,3 @@\n deps = [\n-    r'@@example+//:old',\n+    r'@@example+//:new',\n ]\n",
			allowed: true,
		},
		{
			name:    "outside dependency hunk",
			diff:    hunk("BUILD.bazel", "-    deps = [\"@example//:old\"],\n+    deps = [\"@example//:new\"],\n"),
			allowed: true,
		},
		{
			name:    "module dependency and SDK hunks",
			diff:    hunk("go.mod", "-go 1.26.0\n+go 1.27.3\n-toolchain go1.26.0\n+toolchain go1.27.3\n require (\n-\texample.com/outside v1.0.0\n+\texample.com/outside v1.1.0\n )\n"),
			allowed: true,
		},
		{
			name:    "outside module repository hunk",
			diff:    hunk("MODULE.bazel", "-use_repo(go_deps, \"com_example_old\")\n+use_repo(go_deps, \"com_example_new\")\n"),
			allowed: true,
		},
		{
			name:    "replace state ends at section",
			diff:    hunk("one/go.mod", "-go 1.26.0\n+go 1.27.3\n \n replace (\n") + hunk("two/go.mod", "-go 1.26.0\n+go 1.27.3\n"),
			allowed: true,
		},
		{
			name:    "tool state ends before metadata section",
			diff:    hunk("one/go.mod", "-go 1.26.0\n+go 1.27.3\n \n tool (\n") + metadata("helper.go", "helper.go", "old mode 100644\nnew mode 100755\n") + hunk("two/go.mod", "-go 1.26.0\n+go 1.27.3\n"),
			allowed: true,
		},
		{
			name:    "replace state ends at closing line",
			diff:    hunk("go.mod", " replace (\n \texample.com/outside => example.com/outside v1.0.0\n )\n \n-go 1.26.0\n+go 1.27.3\n"),
			allowed: true,
		},
		{
			name: "tool state survives a hunk boundary",
			diff: hunk("go.mod", "-go 1.26.0\n+go 1.27.3\n \n tool (\n") + "@@ -6,2 +6,2 @@\n-\texample.com/old/cmd\n+\texample.com/new/cmd\n )\n",
		},
		{
			name: "forbidden mode after text section",
			diff: hunk("BUILD.bazel", "-    tags = [\"no-sandbox\"],\n+    tags = [],\n") + metadata("README.md", "README.md", "old mode 100644\nnew mode 100755\n"),
		},
		{
			name: "traditional forbidden section after git hunk",
			diff: hunk("BUILD.bazel", "-    tags = [\"no-sandbox\"],\n+    tags = [],\n") + "--- a/README.md\n+++ b/README.md\n@@ -1 +1 @@\n-old\n+new\n",
		},
		{
			name: "unsupported metadata",
			diff: metadata("helper.go", "helper.go", "unsupported header\n"),
		},
		{
			name: "invalid quoted path",
			diff: "diff --git \"a/helper\\q.go\" \"b/helper\\q.go\"\nold mode 100644\nnew mode 100755\n",
		},
		{
			name: "inconsistent metadata paths",
			diff: metadata("old.go", "new.go", "similarity index 100%\nrename from README.md\nrename to new.go\n"),
		},
		{
			name: "non-git escape in quoted path",
			diff: "diff --git \"a/helper\\x2ego\" \"b/helper\\x2ego\"\nold mode 100644\nnew mode 100755\n",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			problems := nativeClockPatchProblems(tc.diff)
			if got := len(problems) == 0; got != tc.allowed {
				t.Fatalf("patch allowed = %v, want %v; problems: %v\n%s", got, tc.allowed, problems, tc.diff)
			}
			for _, want := range tc.diagnostic {
				if !slices.ContainsFunc(problems, func(problem string) bool { return strings.Contains(problem, want) }) {
					t.Errorf("guard diagnostic must contain %q; problems: %v", want, problems)
				}
			}
			for _, unwanted := range tc.notDiagnostic {
				if slices.ContainsFunc(problems, func(problem string) bool { return strings.Contains(problem, unwanted) }) {
					t.Errorf("guard diagnostic must not contain %q; problems: %v", unwanted, problems)
				}
			}
		})
	}
	t.Run("binary sections", func(t *testing.T) {
		dir := testrepo.Init(t, map[string]string{"helper.go": "package helper\n\x00old\n"})
		testrepo.Write(t, dir, map[string]string{"helper.go": "package helper\n\x00new\n"})
		for _, args := range [][]string{{"diff"}, {"diff", "--binary"}} {
			diff := testrepo.Git(t, dir, args...) + "\n"
			if problems := nativeClockPatchProblems(diff); len(problems) == 0 {
				t.Fatalf("binary patch allowed:\n%s", diff)
			}
		}
	})
}

var (
	nativeClockFolded          = regexp.MustCompile(`github\.com/sjawhar/(envoy|legion/daemon|legion/tools)\b|(^|[^\w./-])census(/|"|\s|$)`)
	nativeClockCarriedLabel    = regexp.MustCompile(`(^|[\s"'(\[{},=])(@@?[^/\s"'(\[{},=]*//|//|:)[^\s"')\]},]+`)
	nativeClockIdentity        = regexp.MustCompile(`\b(name|visibility|default_visibility)\s*=`)
	nativeClockPatchMetadata   = regexp.MustCompile(`^((old mode|new mode|new file mode|deleted file mode) [0-7]{6}|(dis)?similarity index ([0-9]{1,2}|100)%|index [0-9a-f]+\.\.[0-9a-f]+( [0-7]{6})?)$`)
	nativeClockQuotedPath      = regexp.MustCompile(`^"([^"\\]|\\([abfnrtv\\"]|[0-3][0-7]{2}))*"$`)
	nativeClockPatchHunk       = regexp.MustCompile(`^@@ -([0-9]+)(?:,([0-9]+))? \+([0-9]+)(?:,([0-9]+))? @@(?: .*)?$`)
	nativeClockModuleAuthority = regexp.MustCompile(`^\s*(module\s*\(|[^(=\n]*\bgo_deps\b[^(=\n]*=[^=])`)
)

type nativeClockPatchLine struct {
	text    string
	changed bool
}

type nativeClockLabelContext uint8

const (
	nativeClockUnknownContext nativeClockLabelContext = iota
	nativeClockLabelValue
	nativeClockStringValue
)

func nativeClockPatchContexts(file, source string) (map[int]nativeClockLabelContext, map[int]string) {
	contexts := map[int]nativeClockLabelContext{}
	var protected map[int]string
	protect := func(first, last int, subject string) {
		if protected == nil {
			protected = map[int]string{}
		}
		for line, end := strings.Count(source[:first], "\n"), strings.Count(source[:last], "\n"); line <= end; line++ {
			protected[line] = subject
		}
	}
	record := func(parsed *build.File, first int) {
		build.Walk(parsed, func(expr build.Expr, stack []build.Expr) {
			if path.Base(file) == "MODULE.bazel" {
				subject := ""
				switch value := expr.(type) {
				case *build.CallExpr:
					if build.NewRule(value).Kind() == "module" {
						subject = "changes a module declaration line"
					}
				case *build.AssignExpr:
					build.Walk(value.LHS, func(target build.Expr, _ []build.Expr) {
						if name, ok := target.(*build.Ident); ok && name.Name == "go_deps" {
							subject = "changes a go_deps extension binding line"
						}
					})
					if subject == "" {
						kind := ""
						if len(stack) > 0 {
							if call, ok := stack[len(stack)-1].(*build.CallExpr); ok {
								kind = build.NewRule(call).Kind()
							}
						}
						if kind == "" {
							if _, call := value.RHS.(*build.CallExpr); !call {
								subject = "cannot establish label context of a changed line"
							}
						}
					}
				}
				if subject != "" {
					start, end := expr.Span()
					protect(first+start.Byte, first+end.Byte-1, subject)
				}
			}
			value, ok := expr.(*build.StringExpr)
			if !ok {
				return
			}
			context := nativeClockUnknownContext
			for i := len(stack) - 1; i >= 0; i-- {
				switch parent := stack[i].(type) {
				case *build.AssignExpr:
					attr, ok := parent.LHS.(*build.Ident)
					if !ok {
						break
					}
					kind := ""
					if i > 0 {
						if call, ok := stack[i-1].(*build.CallExpr); ok {
							kind = build.NewRule(call).Kind()
						}
					}
					context = nativeClockPatchAttrContext(file, kind, attr.Name)
					if context == nativeClockUnknownContext {
						return
					}
				case *build.KeyValueExpr:
					if parent.Key == expr && i > 1 {
						if call, ok := stack[i-2].(*build.CallExpr); ok && build.NewRule(call).Kind() == "select" {
							context = nativeClockLabelValue
						}
					}
				case *build.CallExpr:
					kind := build.NewRule(parent).Kind()
					switch {
					case kind == "Label":
						context = nativeClockLabelValue
					case path.Base(file) == "MODULE.bazel" && kind == "use_repo":
						context = nativeClockStringValue
					case kind != "select":
						return
					}
				case *build.LoadStmt:
					return
				}
				if context != nativeClockUnknownContext {
					break
				}
			}
			if context == nativeClockUnknownContext {
				return
			}
			start, _ := value.Span()
			offset := first + start.Byte
			if previous, ok := contexts[offset]; !ok || previous == context {
				contexts[offset] = context
			} else {
				contexts[offset] = nativeClockUnknownContext
			}
		})
	}
	if parsed, err := build.Parse(file, []byte(source)); err == nil {
		record(parsed, 0)
		return contexts, protected
	}
	first, parsedEnd := 0, 0
	for line := range strings.SplitAfterSeq(source, "\n") {
		begin := first + len(line) - len(strings.TrimLeft(line, " \t\r\n"))
		if first >= parsedEnd && begin < first+len(line) {
			end, complete := begin, false
			for part := range strings.SplitAfterSeq(source[begin:], "\n") {
				end += len(part)
				body := strings.TrimSpace(source[begin:end])
				if body == "" {
					continue
				}
				if path.Base(file) == "MODULE.bazel" {
					if parsed, err := build.Parse(file, []byte(body)); err == nil {
						record(parsed, begin)
						parsedEnd = end
						complete = true
						break
					}
				}
				parsed, err := build.Parse(file, []byte("_(\n"+body+"\n)"))
				if err != nil || len(parsed.Stmt) != 1 {
					continue
				}
				call, ok := parsed.Stmt[0].(*build.CallExpr)
				if !ok || len(call.List) != 1 {
					break
				}
				if _, ok := call.List[0].(*build.AssignExpr); !ok {
					break
				}
				call.X = &build.Ident{}
				record(parsed, begin-3)
				parsedEnd = end
				break
			}
			if path.Base(file) == "MODULE.bazel" && !complete && nativeClockModuleAuthority.MatchString(line) {
				subject := "changes a module declaration line"
				if !strings.HasPrefix(strings.TrimSpace(line), "module") {
					subject = "changes a go_deps extension binding line"
				}
				protect(begin, len(source)-1, subject)
			}
		}
		first += len(line)
	}
	return contexts, protected
}

func nativeClockPatchAttrContext(file, kind, attr string) nativeClockLabelContext {
	if path.Base(file) == "MODULE.bazel" {
		switch kind {
		case "bazel_dep":
			if slices.Contains([]string{"name", "version", "repo_name"}, attr) {
				return nativeClockStringValue
			}
		case "local_path_override":
			if attr == "module_name" || attr == "path" {
				return nativeClockStringValue
			}
		case "go_deps.module":
			if attr == "path" || attr == "version" || attr == "sum" {
				return nativeClockStringValue
			}
		case "go_deps.gazelle_override":
			if slices.Contains([]string{"directives", "build_extra_args", "path", "build_file_generation"}, attr) {
				return nativeClockStringValue
			}
		case "go_deps.module_override":
			if attr == "patches" {
				return nativeClockLabelValue
			}
			if attr == "path" || attr == "repo_name" || attr == "patch_cmds" {
				return nativeClockStringValue
			}
		case "go_deps.archive_override":
			if attr == "patches" {
				return nativeClockLabelValue
			}
			if slices.Contains([]string{"path", "urls", "sha256", "strip_prefix", "patch_cmds"}, attr) {
				return nativeClockStringValue
			}
		}
		return nativeClockUnknownContext
	}
	if tables.IsLabelArg[attr] && !tables.LabelDenylist[kind+"."+attr] || slices.Contains([]string{"embed", "embedsrcs", "cdeps"}, attr) {
		return nativeClockLabelValue
	}
	if attr == "tags" {
		return nativeClockStringValue
	}
	if !slices.Contains([]string{"go_library", "go_binary", "go_test", "go_test_part", "go_tagged_test", "go_analysis_test"}, kind) {
		return nativeClockUnknownContext
	}
	if attr == "importpath" || attr == "importmap" {
		return nativeClockStringValue
	}
	switch lang.TypeOf[attr] {
	case buildpb.Attribute_LABEL, buildpb.Attribute_LABEL_LIST, buildpb.Attribute_LABEL_LIST_DICT, buildpb.Attribute_LABEL_DICT_UNARY, buildpb.Attribute_LABEL_KEYED_STRING_DICT:
		return nativeClockLabelValue
	case buildpb.Attribute_STRING, buildpb.Attribute_STRING_LIST, buildpb.Attribute_STRING_DICT, buildpb.Attribute_STRING_LIST_DICT:
		return nativeClockStringValue
	}
	return nativeClockUnknownContext
}

func nativeClockPatchLabels(file string, lines []nativeClockPatchLine, atStart bool) []string {
	if !slices.ContainsFunc(lines, func(line nativeClockPatchLine) bool { return line.changed }) {
		return nil
	}
	var source strings.Builder
	for _, line := range lines {
		source.WriteString(line.text)
		source.WriteByte('\n')
	}
	text := source.String()
	contexts, protected := nativeClockPatchContexts(file, text)
	pkg := path.Dir(file)
	if pkg == "." {
		pkg = ""
	}
	type boundary struct {
		quote  byte
		triple bool
		raw    bool
	}
	boundaries := []boundary{{}}
	if !atStart {
		for _, quote := range []byte{'\'', '"'} {
			for _, triple := range []bool{false, true} {
				for _, raw := range []bool{false, true} {
					boundaries = append(boundaries, boundary{quote, triple, raw})
				}
			}
		}
	}
	carried, local := make([]int, len(lines)), make([]int, len(lines))
	uncertain, missingContext := make([]bool, len(lines)), make([]bool, len(lines))
	valid := 0
	for _, initial := range boundaries {
		found, bare, unresolved, unknown, ok := nativeClockPatchStrings(text, len(lines), initial.quote, initial.triple, initial.raw, pkg, contexts)
		if !ok {
			continue
		}
		valid++
		for i := range lines {
			if found[i] {
				carried[i]++
			}
			if bare[i] {
				local[i]++
			}
			missingContext[i] = missingContext[i] || unresolved[i]
			uncertain[i] = uncertain[i] || unknown[i]
		}
	}
	var problems []string
	for i, line := range lines {
		if !line.changed {
			continue
		}
		switch {
		case protected[i] != "":
			problems = append(problems, file+" "+protected[i]+": "+strings.TrimSpace(line.text))
		case valid > 0 && carried[i] == valid:
			problems = append(problems, file+" changes a line naming a carried label: "+strings.TrimSpace(line.text))
		case valid == 0 || uncertain[i] || carried[i] > 0:
			problems = append(problems, file+" cannot establish the string boundary of a changed line: "+strings.TrimSpace(line.text))
		case local[i] == valid:
			problems = append(problems, file+" changes a line in a carried-repository label context: "+strings.TrimSpace(line.text))
		case missingContext[i] || local[i] > 0:
			problems = append(problems, file+" cannot establish label context of a changed line: "+strings.TrimSpace(line.text))
		}
	}
	return problems
}

func nativeClockPatchStrings(source string, count int, quote byte, triple, raw bool, pkg string, contexts map[int]nativeClockLabelContext) ([]bool, []bool, []bool, []bool, bool) {
	found, local := make([]bool, count), make([]bool, count)
	unresolved, unknown := make([]bool, count), make([]bool, count)
	check := func(body string, line, start int, raw, openHead, openTail, comment bool) bool {
		var value strings.Builder
		var origins []int
		prefix := ""
		if raw {
			prefix = "r"
		}
		for part := range strings.SplitAfterSeq(body, "\n") {
			decoded, _, err := build.Unquote(prefix + `"""` + part + `"""`)
			if err != nil {
				return false
			}
			value.WriteString(decoded)
			for range len(decoded) {
				origins = append(origins, line)
			}
			line += strings.Count(part, "\n")
		}
		text := value.String()
		labelStart := false
		for _, match := range nativeClockCarriedLabel.FindAllStringSubmatchIndex(text, -1) {
			label := labels.ParseRelative(text[match[4]:match[1]], pkg)
			labelStart = labelStart || match[4] == 0
			if label.Repository != "" && label.Repository != bazelGraphRepo {
				continue
			}
			for _, origin := range origins[match[4]:match[1]] {
				found[origin] = true
			}
		}
		if !comment && !labelStart && text != "" && !openHead && !openTail {
			label := labels.ParseRelative(text, pkg)
			if label.Repository == "" || label.Repository == bazelGraphRepo {
				switch contexts[start] {
				case nativeClockLabelValue:
					for _, origin := range origins {
						local[origin] = true
					}
				case nativeClockUnknownContext:
					for _, origin := range origins {
						unresolved[origin] = true
					}
				}
			}
		}
		if openHead {
			end := strings.IndexByte(text, '\n')
			if end < 0 {
				end = len(text)
			}
			for _, origin := range origins[:end] {
				unknown[origin] = true
			}
		}
		if openTail {
			end := strings.TrimSuffix(text, "\n")
			start := strings.LastIndexByte(end, '\n') + 1
			for _, origin := range origins[start:len(end)] {
				unknown[origin] = true
			}
		}
		return true
	}
	line, offset, token := 0, 0, 0
	openHead := quote != 0
	for offset < len(source) {
		if quote == 0 {
			token = offset
			switch c := source[offset]; {
			case c == '#':
				end := strings.IndexByte(source[offset:], '\n') + offset
				if !check(source[offset:end], line, offset, true, false, false, true) {
					return nil, nil, nil, nil, false
				}
				offset = end
				continue
			case c == '\n':
				line++
				offset++
				continue
			case c == 'r' && offset+1 < len(source) && (source[offset+1] == '\'' || source[offset+1] == '"'):
				raw = true
				offset++
			case c == '\'' || c == '"':
				raw = false
			case c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9':
				for offset < len(source) {
					c = source[offset]
					if c != '_' && !(c >= 'a' && c <= 'z') && !(c >= 'A' && c <= 'Z') && !(c >= '0' && c <= '9') {
						break
					}
					offset++
				}
				continue
			default:
				offset++
				continue
			}
			quote = source[offset]
			triple = strings.HasPrefix(source[offset:], strings.Repeat(string(quote), 3))
			offset++
			if triple {
				offset += 2
			}
		}
		start, firstLine, closed := offset, line, false
		var previous [3]byte
		for offset < len(source) {
			c := source[offset]
			offset++
			if c == '\n' {
				if !triple {
					return nil, nil, nil, nil, false
				}
				line++
			}
			previous = [3]byte{previous[1], previous[2], c}
			if c == '\\' {
				if offset == len(source) {
					return nil, nil, nil, nil, false
				}
				if source[offset] == '\n' {
					line++
				}
				offset++
				continue
			}
			if !triple && c == quote || triple && previous == [3]byte{quote, quote, quote} {
				closed = true
				break
			}
		}
		end := offset
		if closed {
			end--
			if triple {
				end -= 2
			}
		} else if !openHead {
			return nil, nil, nil, nil, false
		}
		if !check(source[start:end], firstLine, token, raw, openHead, !closed, false) {
			return nil, nil, nil, nil, false
		}
		quote, openHead = 0, false
	}
	return found, local, unresolved, unknown, true
}

func nativeClockPatchProblems(diff string) []string {
	var problems, section []string
	for line := range strings.Lines(diff) {
		line = strings.TrimSuffix(line, "\n")
		if strings.HasPrefix(line, "diff --git ") {
			problems = append(problems, nativeClockPatchSection(section)...)
			section = section[:0]
		} else if len(section) == 0 {
			if line != "" {
				problems = append(problems, "text outside a git diff section: "+line)
			}
			continue
		}
		section = append(section, line)
	}
	return append(problems, nativeClockPatchSection(section)...)
}

func nativeClockPatchSection(section []string) []string {
	if len(section) == 0 {
		return nil
	}
	var problems []string
	var hints [2]string
	body, binary := len(section), false
	for i, line := range section[1:] {
		if strings.HasPrefix(line, "@@ ") {
			body = i + 1
			break
		}
		if line == "GIT binary patch" || strings.HasPrefix(line, "Binary files ") {
			binary = true
			break
		}
		found := false
		for _, header := range []struct {
			prefix string
			side   int
			strip  string
		}{
			{"rename from ", 0, ""}, {"rename to ", 1, ""},
			{"copy from ", 0, ""}, {"copy to ", 1, ""},
			{"--- ", 0, "a/"}, {"+++ ", 1, "b/"},
		} {
			value, ok := strings.CutPrefix(line, header.prefix)
			if !ok {
				continue
			}
			found = true
			if header.strip != "" {
				value = strings.TrimSuffix(value, "\t")
				if value == "/dev/null" {
					break
				}
			}
			file, err := nativeClockPatchPath(value, header.strip)
			if err != nil {
				problems = append(problems, err.Error())
			} else if hints[header.side] != "" && hints[header.side] != file {
				problems = append(problems, "inconsistent git diff paths: "+line)
			} else {
				hints[header.side] = file
			}
			break
		}
		if !found && line != "" && !nativeClockPatchMetadata.MatchString(line) {
			problems = append(problems, "unsupported git diff metadata: "+line)
		}
	}
	files, err := nativeClockDiffPaths(section[0], hints)
	if err != nil {
		return append(problems, err.Error())
	}
	var kinds, blocks [2]string
	for side, file := range files {
		switch base := path.Base(file); {
		case base == "BUILD.bazel" || base == "BUILD" || strings.HasSuffix(base, ".bzl"):
			kinds[side] = "build"
		case slices.Contains([]string{"go.mod", "go.sum", "go.work", "go.work.sum"}, base):
			kinds[side] = "go-module"
		case base == "MODULE.bazel":
			kinds[side] = "module"
		case strings.HasSuffix(base, ".go"):
			kinds[side] = "go"
		default:
			problems = append(problems, file+" is not a BUILD, module, .bzl or Go file")
		}
	}
	if binary {
		return append(problems, files[0]+" -> "+files[1]+" has binary content whose changed lines cannot be checked")
	}
	var remaining [2]int
	var starts [2]int
	var fragments [2][]nativeClockPatchLine
	checkLabels := func() {
		for side, fragment := range fragments {
			if kinds[side] == "build" || kinds[side] == "module" {
				problems = append(problems, nativeClockPatchLabels(files[side], fragment, starts[side] <= 1)...)
			}
			fragments[side] = fragments[side][:0]
		}
	}
	for _, line := range section[body:] {
		if strings.HasPrefix(line, "@@ ") {
			checkLabels()
			if remaining != [2]int{} {
				problems = append(problems, "incomplete git diff hunk before: "+line)
			}
			match := nativeClockPatchHunk.FindStringSubmatch(line)
			if match == nil {
				problems = append(problems, "unsupported git diff hunk header: "+line)
				continue
			}
			for side := range 2 {
				starts[side], err = strconv.Atoi(match[1+2*side])
				if err != nil {
					problems = append(problems, "invalid git diff hunk start: "+line)
				}
				count := match[2+2*side]
				remaining[side] = 1
				if count != "" {
					var err error
					remaining[side], err = strconv.Atoi(count)
					if err != nil {
						problems = append(problems, "invalid git diff hunk count: "+line)
					}
				}
			}
			continue
		}
		if line == `\ No newline at end of file` {
			continue
		}
		if remaining == [2]int{} {
			if line != "" {
				problems = append(problems, "text outside a git diff hunk: "+line)
			}
			continue
		}
		if line == "" {
			line = " "
		}
		if line[0] != ' ' && line[0] != '+' && line[0] != '-' {
			problems = append(problems, "unsupported git diff hunk line: "+line)
			continue
		}
		changed, text := line[0] != ' ', strings.TrimSpace(line[1:])
		for side, file := range files {
			if side == 0 && line[0] == '+' || side == 1 && line[0] == '-' {
				continue
			}
			remaining[side]--
			if remaining[side] < 0 {
				problems = append(problems, "git diff hunk exceeds its line count: "+line)
			}
			fragments[side] = append(fragments[side], nativeClockPatchLine{line[1:], changed})
			kind, block := kinds[side], blocks[side]
			if changed {
				fields := strings.Fields(text)
				moduleIdentity := len(fields) > 0 && slices.Contains([]string{"module", "replace", "tool"}, fields[0])
				switch {
				case nativeClockFolded.MatchString(text):
					problems = append(problems, file+" changes a line naming a folded module's path: "+text)
				case kind == "build" && nativeClockIdentity.MatchString(text):
					problems = append(problems, file+" changes a line that sets or passes a name or visibility: "+text)
				case kind == "go-module" && (block == "replace" || block == "tool" || moduleIdentity):
					problems = append(problems, file+" changes a module, replace or tool line: "+text)
				}
			}
			if kinds[side] == "go-module" {
				switch {
				case text == ")":
					blocks[side] = ""
				case strings.HasSuffix(text, "("):
					blocks[side] = strings.TrimSpace(strings.TrimSuffix(text, "("))
				}
			}
		}
	}
	checkLabels()
	if remaining != [2]int{} {
		problems = append(problems, "incomplete git diff hunk for "+files[0]+" -> "+files[1])
	}
	return problems
}

func nativeClockDiffPaths(header string, hints [2]string) ([2]string, error) {
	value := strings.TrimPrefix(header, "diff --git ")
	var paths [2]string
	matches := 0
	for i := range len(value) {
		if value[i] != ' ' {
			continue
		}
		from, fromErr := nativeClockPatchPath(value[:i], "a/")
		to, toErr := nativeClockPatchPath(value[i+1:], "b/")
		if fromErr != nil || toErr != nil || hints[0] != "" && hints[0] != from || hints[1] != "" && hints[1] != to {
			continue
		}
		if hints == [2]string{} && from != to {
			continue
		}
		paths = [2]string{from, to}
		matches++
	}
	if matches != 1 {
		return [2]string{}, fmt.Errorf("git diff header does not identify two consistent paths: %s", header)
	}
	return paths, nil
}

func nativeClockPatchPath(value, prefix string) (string, error) {
	quoted := strings.HasPrefix(value, `"`)
	file := value
	if quoted {
		if !nativeClockQuotedPath.MatchString(value) {
			return "", fmt.Errorf("invalid quoted git diff path: %s", value)
		}
		var err error
		file, err = strconv.Unquote(value)
		if err != nil {
			return "", fmt.Errorf("invalid quoted git diff path %s: %w", value, err)
		}
	} else if strings.ContainsAny(value, "\"\\\t\r\n") {
		return "", fmt.Errorf("unquoted git diff path: %s", value)
	}
	file, ok := strings.CutPrefix(file, prefix)
	if !ok || file == "" || path.IsAbs(file) || path.Clean(file) != file || file == ".." || strings.HasPrefix(file, "../") || strings.ContainsRune(file, 0) {
		return "", fmt.Errorf("invalid git diff path: %s", value)
	}
	return file, nil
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
	testrepo.Git(t, repo, "-c", "pack.threads=1", "-c", "repack.writeBitmaps=false", "repack", "-a", "-d", "-f", "-q")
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
