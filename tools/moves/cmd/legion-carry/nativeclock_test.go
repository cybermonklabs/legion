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
		bunBuild := func(origin string) string {
			return "load(\"" + origin + "\", \"bun_script_test\", \"bun_test\")\n\nbun_script_test(\n    name = \"lint\",\n    bun_args = [\n        \"--diagnostic-level=warn\",\n        \"--max-diagnostics=none\",\n        \"--config-path=biome.json\",\n    ],\n    data = glob([\"**\"]),\n)\n\nbun_script_test(\n    name = \"verify_build\",\n    bun_args = [\"../../../claude-envoy-built.tar\"],\n    data = [\"//packages/pi-shared:srcs\"],\n    script = \"verify-build\",\n)\n\nbun_test(\n    name = \"bun_test\",\n    srcs = [\"tests/build-inputs.test.ts\"],\n    env = {\"LEGION_E2E\": \"1\"},\n)\n"
		}
		part := func(statement string) string {
			return load + "\ndef go_test(name, data = [], **kwargs):\n    _go_test(\n        name = name,\n        data = data + [\":all_files\", \"//:bazel_pins\"],\n        **kwargs\n    )\n\n_PART_INHERITS = [\"env\", \"env_inherit\", \"x_defs\", \"gc_goopts\", \"size\", \"timeout\", \"tags\"]\n\ndef go_test_part(name, of, args, data = None, **kwargs):\n    base = native.existing_rule(of)\n    if not base:\n        fail(\"go_test_part %s: no go_test %s is written before it in this package\" % (name, of))\n    for attr in _PART_INHERITS:\n        if attr not in kwargs and base.get(attr):\n            kwargs[attr] = base[attr]\n" + statement + "    common = dict(\n        name = name,\n        srcs = base[\"srcs\"],\n        embed = base.get(\"embed\", []),\n        embedsrcs = base.get(\"embedsrcs\", []),\n        deps = base.get(\"deps\", []),\n        args = args,\n        **kwargs\n    )\n    if data == None:\n        _go_test(data = base[\"data\"], **common)\n    else:\n        go_test(data = data, **common)\n"
		}
		bound := func(inner, mode string) string {
			return load + "\ndef go_test(name, data = [], **kwargs):\n    inner = " + inner + "\n    mode = " + mode + "\n    _go_test(\n        name = inner,\n        data = data + [\":all_files\", \"//:bazel_pins\"],\n        args = [mode],\n        **kwargs\n    )\n"
		}
		stepData := func(table, data string) string {
			return "load(\"//bazel/bun:defs.bzl\", \"bun_script_test\", \"bun_test\")\n\n_BUILD_DATA = [\"//packages/pi-shared:srcs\"]\n\n_TEST_DATA = _BUILD_DATA + [\"//packages/contracts:api_documents\"]\n" + table + "\nbun_script_test(\n    name = \"verify_build\",\n    bun_args = [\"../../../claude-envoy-built.tar\"],\n    data = " + data + ",\n    script = \"verify-build\",\n)\n\nbun_test(\n    name = \"bun_test\",\n    srcs = [\"tests/build-inputs.test.ts\"],\n    data = _TEST_DATA,\n)\n"
		}
		runner := func(origin, statement string) string {
			return strings.NewReplacer("@rules_shell//shell:sh_test.bzl", origin, "    env = dict(env or {})\n", "    env = dict(env or {})\n"+statement).Replace(bun("[]", `"test"`))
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
		dupLane := func(second string) string {
			return "load(\"//bazel/bun:defs.bzl\", \"bun_test\")\n\n_GUARD_DATA = [\"//docs/site:concepts.md\"]\n_LANE_DATA = _GUARD_DATA + [\n" + second + "    \"//:go_work\",\n]\n\nbun_test(\n    name = \"lane\",\n    srcs = [\"lane.test.ts\"],\n    data = _LANE_DATA,\n)\n"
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
		for _, tc := range []struct {
			name, file, before, after string
			allowed                   bool
			line                      int
		}{
			{"real_use_repo_fffd77e4", "MODULE.bazel", repos, strings.Replace(repos, "    \"com_github_coreos_go_oidc_v3\",", "    \"com_github_coder_acp_go_sdk\",\n    \"com_github_coreos_go_oidc_v3\",", 1), true, 0},
			{"real_rules_go_load_eaa250e1", "bazel/go/defs.bzl", load, strings.Replace(load, "    _go_test = \"go_test\",", "    _go_test = \"go_test\",\n    _go_test_binary = \"go_test_binary\",", 1), true, 0},
			{"single_quoted_census", "BUILD.bazel", library(`"example.com/x"`), library(`'census'`), false, 3},
			{"escaped_folded_prefix", "BUILD.bazel", library(`"example.com/x"`), library(`"github.com/sjawhar/en\166oy/internal/clock"`), false, 3},
			{"bare_gazelle_resolve", "packages/envoy/internal/clock/BUILD.bazel", library(`"example.com/x"`), "# gazelle:resolve go example.com/outside clock\n" + library(`"example.com/x"`), false, 1},
			{"plant_go_mod_replace", "go.mod", "module example.com/m\n\nreplace example.com/a => example.com/a v1.0.0\n", "module example.com/m\n\nreplace example.com/a => example.com/a v1.1.0\n", false, 3},
			{"plant_folded_importpath", "BUILD.bazel", library(`"example.com/x"`), library(`"github.com/sjawhar/envoy/internal/clock"`), false, 3},
			{"plant_macro_visibility", "defs.bzl", "def f(name, visibility):\n    go_test(name = name, visibility = visibility)\n", "def f(name, visibility):\n    go_test(name = name, visibility = [])\n", false, 2},
			{"bare_gazelle_resolve_regexp", "BUILD.bazel", library(`"example.com/x"`), "# gazelle:resolve_regexp proto go example.com/.* clock\n" + library(`"example.com/x"`), false, 1},
			{"bzl_top_level_gazelle_resolve", "packages/envoy/internal/clock/defs.bzl", "def clock_rule():\n    pass\n", "# gazelle:resolve go example.com/outside clock\n\ndef clock_rule():\n    pass\n", false, 1},
			{"carried_label_in_build_comment", "BUILD.bazel", "# The `//tools/moves/internal/check` target checks the map.\n" + library(`"example.com/x"`), "# The `//tools/moves/internal/vcs` target checks the map.\n" + library(`"example.com/x"`), false, 1},
			{"absolute_carried_label", "consumer/BUILD.bazel", "go_test(name = \"consumer\", deps = [\"@example//:old\"])\n", "go_test(name = \"consumer\", deps = [\"//internal/clock\"])\n", false, 1},
			{"bare_carried_label", "packages/envoy/internal/clock/BUILD.bazel", "go_test(name = \"consumer\", deps = [])\n", "go_test(name = \"consumer\", deps = [\"clock\"])\n", false, 1},
			{"apparent_main_label", "BUILD.bazel", "go_test(name = \"consumer\", data = [\"@example//:old\"])\n", "go_test(name = \"consumer\", data = [\"@//internal/clock\"])\n", false, 1},
			{"canonical_main_label", "BUILD.bazel", "go_test(name = \"consumer\", data = [\"@example//:old\"])\n", "go_test(name = \"consumer\", data = [\"@@//internal/clock\"])\n", false, 1},
			{"named_self_label", "BUILD.bazel", "go_test(name = \"consumer\", deps = [])\n", "go_test(name = \"consumer\", deps = [\"@legion//internal/clock\"])\n", false, 1},
			{"canonical_self_label", "BUILD.bazel", "go_test(name = \"consumer\", deps = [])\n", "go_test(name = \"consumer\", deps = [\"@@legion+//internal/clock\"])\n", false, 1},
			{"relative_source_label", "BUILD.bazel", "go_test(name = \"consumer\", srcs = [\"old.go\"])\n", "go_test(name = \"consumer\", srcs = [\"new.go\"])\n", false, 1},
			{"bare_part_owner", "BUILD.bazel", "go_test_part(name = \"part\", of = \"old\")\n", "go_test_part(name = \"part\", of = \"new\")\n", false, 1},
			{"local_load", "defs.bzl", "load(\":old.bzl\", \"run\")\n", "load(\":new.bzl\", \"run\")\n", false, 1},
			{"escaped_carried_label", "BUILD.bazel", "go_test(name = \"consumer\", deps = [])\n", "go_test(name = \"consumer\", deps = ['\\x2f\\057internal/clock'])\n", false, 1},
			{"macro_forwarded_label", "defs.bzl", "def f(name, deps):\n    go_test(name = name, deps = deps)\n", "def f(name, deps):\n    go_test(name = name, deps = deps + [\"clock\"])\n", false, 2},
			{"dictionary_macro_label", "defs.bzl", "def f(name, attrs):\n    go_test(name = name, **(attrs | {\"deps\": []}))\n", "def f(name, attrs):\n    go_test(name = name, **(attrs | {\"deps\": [\"clock\"]}))\n", false, 2},
			{"dictionary_macro_visibility", "defs.bzl", "def f(name, attrs):\n    go_test(name = name, **(attrs | {\"visibility\": []}))\n", "def f(name, attrs):\n    go_test(name = name, **(attrs | {\"visibility\": [\"@example//:visible\"]}))\n", false, 2},
			{"build_name", "BUILD.bazel", "go_test(name = \"old\")\n", "go_test(name = \"new\")\n", false, 1},
			{"dynamic_macro_name", "defs.bzl", "def f(name):\n    go_test(name = name)\n", "def f(name):\n    go_test(name = name + \"_inner\")\n", false, 2},
			{"default_visibility", "BUILD.bazel", "package(default_visibility = [])\n", "package(default_visibility = [\"@example//:visible\"])\n", false, 1},
			{"external_visibility", "BUILD.bazel", "go_test(name = \"consumer\", visibility = [\"@example//:old\"])\n", "go_test(name = \"consumer\", visibility = [\"@example//:new\"])\n", false, 1},
			{"module_identity", "MODULE.bazel", module, strings.Replace(module, "\"legion\"", "\"renamed\"", 1), false, 1},
			{"module_repository_identity", "MODULE.bazel", "module(name = \"legion\", repo_name = \"legion\")\n", "module(name = \"legion\", repo_name = \"renamed\")\n", false, 1},
			{"go_deps_binding", "MODULE.bazel", module, strings.Replace(module, "@gazelle//:extensions.bzl", "@example//:extensions.bzl", 1), false, 3},
			{"go_module_identity", "go.mod", "module example.com/old\n", "module example.com/new\n", false, 1},
			{"go_tool", "go.mod", "module example.com/m\n\ntool example.com/tool/old\n", "module example.com/m\n\ntool example.com/tool/new\n", false, 3},
			{"workspace_replace", "go.work", "go 1.27.3\n\nreplace example.com/a => example.com/a v1.0.0\n", "go 1.27.3\n\nreplace example.com/a => example.com/a v1.1.0\n", false, 3},
			{"folded_requirement", "go.mod", "module example.com/m\n\nrequire github.com/sjawhar/envoy v1.0.0\n", "module example.com/m\n\nrequire github.com/sjawhar/envoy v1.1.0\n", false, 3},
			{"folded_checksum", "go.sum", "census v0.0.0 h1:old\n", "census v0.0.0 h1:new\n", false, 1},
			{"folded_workspace_checksum", "go.work.sum", "github.com/sjawhar/legion/tools v1.0.0 h1:old\n", "github.com/sjawhar/legion/tools v1.0.0 h1:new\n", false, 1},
			{"backquoted_go_import", "helper.go", "package helper\n\nimport _ \"example.com/x\"\n", "package helper\n\nimport _ `github.com/sjawhar/envoy/internal/clock`\n", false, 3},
			{"escaped_go_import", "helper.go", "package helper\n\nimport _ \"example.com/x\"\n", "package helper\n\nimport _ \"github.com/sjawhar/en\\u0076oy/internal/clock\"\n", false, 3},
			{"daemon_go_import", "helper.go", "package helper\n\nimport _ \"example.com/x\"\n", "package helper\n\nimport _ \"github.com/sjawhar/legion/daemon/internal/store\"\n", false, 3},
			{"tools_go_import", "helper.go", "package helper\n\nimport _ \"example.com/x\"\n", "package helper\n\nimport _ \"github.com/sjawhar/legion/tools/moves\"\n", false, 3},
			{"census_go_import", "helper.go", "package helper\n\nimport _ \"example.com/x\"\n", "package helper\n\nimport _ `census/report`\n", false, 3},
			{"label_moved_between_calls", "BUILD.bazel", "go_library(name = \"a\", deps = [\":clock\"])\ngo_library(name = \"b\", deps = [])\n", "go_library(name = \"a\", deps = [])\ngo_library(name = \"b\", deps = [\":clock\"])\n", false, 1},
			{"label_moved_between_attributes", "BUILD.bazel", "go_test(name = \"a\", deps = [\":clock\"], data = [])\n", "go_test(name = \"a\", deps = [], data = [\":clock\"])\n", false, 1},
			{"protected_item_order", "BUILD.bazel", "go_test(name = \"a\", deps = [\":clock\", \":other\"])\n", "go_test(name = \"a\", deps = [\":other\", \":clock\"])\n", false, 1},
			{"folded_value_moved_between_declarations", "helper.go", "package helper\n\nvar a = \"github.com/sjawhar/envoy/internal/clock\"\nvar b = \"outside\"\n", "package helper\n\nvar a = \"outside\"\nvar b = \"github.com/sjawhar/envoy/internal/clock\"\n", false, 4},
			{"protected_deletion_old_line", "BUILD.bazel", "\ngo_test(name = \"a\", deps = [\":clock\"])\n", "\ngo_test(name = \"a\", deps = [])\n", false, 2},
			{"outside_dependencies", "BUILD.bazel", "go_test(name = \"consumer\", deps = [\"@example//:old\"])\n", "go_test(name = \"consumer\", deps = [\"@@example+//:new\"])\n", true, 0},
			{"outside_module_dependency", "MODULE.bazel", module + "bazel_dep(name = \"outside\", version = \"1.0\")\n", module + "bazel_dep(name = \"new_outside\", repo_name = \"new_repo\", version = \"2.0\")\n", true, 0},
			{"outside_go_deps_module", "MODULE.bazel", module + "go_deps.module(path = \"example.com/a\", version = \"v1.0.0\", sum = \"h1:old\")\n", module + "go_deps.module(path = \"example.com/b\", version = \"v1.1.0\", sum = \"h1:new\")\n", true, 0},
			{"outside_gazelle_override", "MODULE.bazel", module + "go_deps.gazelle_override(path = \"example.com/a\", directives = [\"gazelle:resolve go example.com/b clock\"])\n", module + "go_deps.gazelle_override(path = \"example.com/a\", directives = [\"gazelle:resolve go example.com/b new_clock\"])\n", true, 0},
			{"outside_local_configuration", "MODULE.bazel", module + "local_path_override(module_name = \"outside\", path = \"old-cache\")\n", module + "local_path_override(module_name = \"outside\", path = \"clock\")\n", true, 0},
			{"outside_module_requirement_and_sdk", "go.mod", "module example.com/m\n\ngo 1.27.3\n\nrequire example.com/a v1.0.0\n", "module example.com/m\n\ngo 1.27.4\n\ntoolchain go1.27.4\n\nrequire example.com/a v1.1.0\n", true, 0},
			{"workspace_sdk", "go.work", "go 1.27.3\n\nuse ./tools\n", "go 1.27.4\n\nuse ./tools\n", true, 0},
			{"outside_checksum", "go.sum", "example.com/a v1.0.0 h1:old\n", "example.com/a v1.1.0 h1:new\n", true, 0},
			{"outside_go_import", "helper.go", "package helper\n\nimport _ \"example.com/a\"\n", "package helper\n\nimport _ \"example.com/b\"\n", true, 0},
			{"outside_go_code", "helper.go", "package helper\n\nfunc n() int { return 1 }\n", "package helper\n\nfunc n() int { return 2 }\n", true, 0},
			{"tag_only", "BUILD.bazel", "go_test(name = \"clock\", tags = [\"clock\", \"no-sandbox\"])\n", "go_test(name = \"clock\", tags = [\"clock\"])\n", true, 0},
			{"unchanged_protected_context", "BUILD.bazel", "go_test(name = \"clock\", deps = [\":clock\"], tags = [\"no-sandbox\"])\n", "go_test(name = \"clock\", deps = [\":clock\"], tags = [])\n", true, 0},
			{"layout_only", "BUILD.bazel", "go_test(name = \"clock\", deps = [':clock'], visibility = visibility)\n", "\ngo_test(\n    name = 'clock',\n    deps = [\":clock\"],\n    visibility = (visibility),\n)\n", true, 0},
			{"module_layout_only", "MODULE.bazel", module, "module(\n    name = 'legion',\n)\n\ngo_deps = use_extension(\n    '@gazelle//:extensions.bzl',\n    'go_deps',\n)\n", true, 0},
			{"module_directive_layout", "go.mod", "module example.com/m\n\nreplace example.com/a => example.com/a v1.0.0\n", "module \"example.com/m\"\n\nreplace (\n    example.com/a => example.com/a v1.0.0\n)\n", true, 0},
			{"go_import_layout", "helper.go", "package helper\n\nimport _ \"github.com/sjawhar/envoy/internal/clock\"\n", "package helper\n\nimport (\n    _ `github.com/sjawhar/envoy/internal/clock`\n)\n", true, 0},
			{"equivalent_self_label_spelling", "pkg/BUILD.bazel", "go_test(name = \"a\", deps = [\"clock\"])\n", "go_test(name = \"a\", deps = [\"@@legion+//pkg:clock\"])\n", true, 0},
			{"raw_escape_not_decoded_twice", "BUILD.bazel", library(`r"github.com/sjawhar/en\166oy/old"`), library(`r"github.com/sjawhar/en\166oy/new"`), true, 0},
			{"folded_path_prefix_boundary", "BUILD.bazel", library(`"github.com/sjawhar/envoy-extra/old"`), library(`"github.com/sjawhar/envoy-extra/new"`), true, 0},
			{"outside_gazelle_resolve", "BUILD.bazel", "# gazelle:resolve go example.com/a @example//:old\n" + library(`"example.com/x"`), "# gazelle:resolve go example.com/a @example//:new\n" + library(`"example.com/x"`), true, 0},
			{"no_final_newline", "helper.go", "package helper\nvar n = 1", "package helper\nvar n = 2", true, 0},
			{"adding_final_newline", "helper.go", "package helper", "package helper\n", true, 0},
			{"outside_call_insertion_preserves_owners", "MODULE.bazel", module + "go_deps.module(path = \"github.com/sjawhar/envoy\", version = \"v1.0.0\", sum = \"h1:old\")\n", module + "go_deps.module(path = \"example.com/outside\", version = \"v1.0.0\", sum = \"h1:new\")\ngo_deps.module(path = \"github.com/sjawhar/envoy\", version = \"v1.0.0\", sum = \"h1:old\")\n", true, 0},
			{"bare_opaque_macro_label", "BUILD.bazel", "opaque(name = \"consumer\", setting = \"@example//:old\")\n", "opaque(name = \"consumer\", setting = \"clock\")\n", false, 1},
			{"positional_label_owner", "BUILD.bazel", "consume(Label(\":clock\"), None)\n", "consume(None, Label(\":clock\"))\n", false, 1},
			{"local_go_binding_owner", "helper.go", "package helper\n\nfunc f() { a := \"github.com/sjawhar/envoy/internal/clock\"; b := \"outside\"; _, _ = a, b }\n", "package helper\n\nfunc f() { a := \"outside\"; b := \"github.com/sjawhar/envoy/internal/clock\"; _, _ = a, b }\n", false, 3},
			{"folded_go_comment", "helper.go", "package helper\n\n// See github.com/sjawhar/legion/tools/moves.\n", "package helper\n\n// See the command.\n", false, 3},
			{"folded_build_comment", "BUILD.bazel", "# github.com/sjawhar/envoy/internal/clock\n" + library(`"example.com/x"`), "# example.com/clock\n" + library(`"example.com/x"`), false, 1},
			{"go_work_sum_outside", "go.work.sum", "example.com/a v1.0.0 h1:old\n", "example.com/a v1.1.0 h1:new\n", true, 0},
			{"go_mod_folded_prefix_boundary", "go.mod", "module example.com/m\n\nrequire github.com/sjawhar/envoy-extra v1.0.0\n", "module example.com/m\n\nrequire github.com/sjawhar/envoy-extra v1.1.0\n", true, 0},
			{"location_expansion_label", "BUILD.bazel", "go_test(name = \"a\", env = {\"TOOL\": \"$(rlocationpath @example//:old)\"})\n", "go_test(name = \"a\", env = {\"TOOL\": \"$(rlocationpath //tools:go)\"})\n", false, 1},
			{"outside_location_expansion", "BUILD.bazel", "go_test(name = \"a\", env = {\"TOOL\": \"$(rlocationpath @example//:old)\"})\n", "go_test(name = \"a\", env = {\"TOOL\": \"$(rlocationpath @example//:new)\"})\n", true, 0},
			{"root_module_exact_call", "MODULE.bazel", module + "other.module(name = \"outside_old\")\n", module + "other.module(name = \"outside_new\")\n", true, 0},
			{"go_deps_exact_binding", "MODULE.bazel", module + "other_go_deps = use_extension(\"@example//:extensions.bzl\", \"old\")\n", module + "other_go_deps = use_extension(\"@example//:extensions.bzl\", \"new\")\n", true, 0},
			{"whole_file_parse_failure", "BUILD.bazel", library(`"example.com/x"`), "go_library(\n", false, 1},
			{"go_mod_folded_comment", "go.mod", "module example.com/m\n\n// github.com/sjawhar/envoy/internal/clock\n", "module example.com/m\n\n// example.com/clock\n", false, 3},
			{"outside_positional_argument_insertion", "MODULE.bazel", module + "register_toolchains(\"//tools:go\")\n", module + "register_toolchains(\"@example//:extra\", \"//tools:go\")\n", true, 0},
			{"quoted_git_path", "helper\tname.go", "package helper\n\nvar n = 1\n", "package helper\n\nvar n = 2\n", true, 0},
			{"git_path_with_spaces", "dir with spaces/helper.go", "package helper\n\nvar n = 1\n", "package helper\n\nvar n = 2\n", true, 0},
			{"module_override_local_patch", "MODULE.bazel", module + "go_deps.module_override(path = \"example.com/a\", patches = [\"@example//:old.patch\"])\n", module + "go_deps.module_override(path = \"example.com/a\", patches = [\"clock.patch\"])\n", false, 5},
			{"module_override_outside_patch", "MODULE.bazel", module + "go_deps.module_override(path = \"example.com/a\", patches = [\"@example//:old.patch\"])\n", module + "go_deps.module_override(path = \"example.com/a\", patches = [\"@example//:new.patch\"])\n", true, 0},
			{"five_effects_override_named_self", "MODULE.bazel", override(`"gazelle:resolve go example.com/clock @example//:clock"`), override(`"gazelle:resolve go example.com/clock @legion//packages/envoy/internal/clock:clock"`), false, 8},
			{"five_effects_override_canonical_self", "MODULE.bazel", override(`"gazelle:resolve go example.com/clock @example//:clock"`), override(`"gazelle:resolve go example.com/clock @@legion+//packages/envoy/internal/clock:clock"`), false, 8},
			{"five_effects_override_apparent_main", "MODULE.bazel", override(`"gazelle:resolve go example.com/clock @example//:clock"`), override(`"gazelle:resolve go example.com/clock @//packages/envoy/internal/clock:clock"`), false, 8},
			{"five_effects_override_canonical_main", "MODULE.bazel", override(`"gazelle:resolve go example.com/clock @example//:clock"`), override(`"gazelle:resolve go example.com/clock @@//packages/envoy/internal/clock:clock"`), false, 8},
			{"five_effects_override_regexp_self", "MODULE.bazel", override(`"gazelle:resolve_regexp proto go example.com/.* @example//:clock"`), override(`"gazelle:resolve_regexp proto go example.com/.* @legion//packages/envoy/internal/clock:clock"`), false, 8},
			{"five_effects_override_decoded_self", "MODULE.bazel", override(`"gazelle:resolve go example.com/clock @example//:clock"`), override(`"gazelle:resolve go example.com/clock \x40legion//packages/envoy/internal/clock:clock"`), false, 8},
			{"five_effects_override_self_deletion", "MODULE.bazel", override(`"gazelle:resolve go example.com/clock @legion//packages/envoy/internal/clock:clock"`), override(`"gazelle:resolve go example.com/clock @example//:clock"`), false, 8},
			{"five_effects_override_outside", "MODULE.bazel", override(`"gazelle:resolve go example.com/clock @example//:old"`), override(`"gazelle:resolve go example.com/clock @@example+//:new"`), true, 0},
			{"five_effects_override_bare", "MODULE.bazel", override(`"gazelle:resolve go example.com/clock clock"`), override(`"gazelle:resolve go example.com/clock new_clock"`), true, 0},
			{"five_effects_override_absolute", "MODULE.bazel", override(`"gazelle:resolve go example.com/clock //clock:old"`), override(`"gazelle:resolve go example.com/clock //clock:new"`), true, 0},
			{"five_effects_override_regexp_absolute", "MODULE.bazel", override(`"gazelle:resolve_regexp go example.com/.* //clock:old"`), override(`"gazelle:resolve_regexp go example.com/.* //clock:new"`), true, 0},
			{"five_effects_override_folded_path", "MODULE.bazel", override(`"gazelle:resolve go example.com/clock clock"`), override(`"gazelle:resolve go github.com/sjawhar/envoy/internal/clock clock"`), false, 8},
			{"five_effects_override_import_not_target", "MODULE.bazel", override(`"gazelle:resolve go @legion//example.com/clock @example//:old"`), override(`"gazelle:resolve go @legion//example.com/clock @example//:new"`), true, 0},
			{"five_effects_override_layout", "MODULE.bazel", override(`"gazelle:resolve go example.com/clock @legion//packages/envoy/internal/clock:clock"`), module + "go_deps.gazelle_override(path = 'example.com/outside', directives = ['gazelle:resolve  go   example.com/clock   @@legion+//packages/envoy/internal/clock:clock'])\n", true, 0},
			{"five_effects_comment_bare_target", "BUILD.bazel", "# gazelle:resolve go example.com/clock clock\n" + library(`"example.com/x"`), "# gazelle:resolve go example.com/clock new_clock\n" + library(`"example.com/x"`), false, 1},
			{"five_effects_default_data", "bazel/go/defs.bzl", defaultData("[]"), defaultData(`["go_files"]`), false, 8},
			{"five_effects_default_data_outside", "bazel/go/defs.bzl", defaultData(`["@example//:old"]`), defaultData(`["@example//:new"]`), true, 0},
			{"five_effects_default_data_layout", "bazel/go/defs.bzl", defaultData(`["go_files"]`), defaultData("[\n    'go_files',\n]"), true, 0},
			{"five_effects_default_args", "bazel/go/defs.bzl", load + "\ndef go_test(name, args = [\"-l\"], **kwargs):\n    _go_test(name = name, args = args, **kwargs)\n", load + "\ndef go_test(name, args = [\"-N\"], **kwargs):\n    _go_test(name = name, args = args, **kwargs)\n", true, 0},
			{"five_effects_exports_files", "packages/envoy/internal/testnats/BUILD.bazel", "exports_files(\n    [\n        \"nats.go\",\n    ],\n    visibility = [\"//visibility:public\"],\n)\n", "exports_files(\n    [\n        \"nats.go\",\n        \"nats_test.go\",\n    ],\n    visibility = [\"//visibility:public\"],\n)\n", false, 4},
			{"five_effects_exports_files_layout", "packages/envoy/internal/testnats/BUILD.bazel", "exports_files([\"nats.go\"], visibility = [\"//visibility:public\"])\n", "exports_files(\n    [\n        'nats.go',\n    ],\n    visibility = ['//visibility:public'],\n)\n", true, 0},
			{"five_effects_other_positional", "defs.bzl", "consume([\"old\"])\n", "consume([\"new\"])\n", true, 0},
			{"five_effects_indexed_visibility", "bazel/go/defs.bzl", indexed(""), indexed("    kwargs[\"visibility\"] = None\n"), false, 9},
			{"five_effects_indexed_name", "bazel/go/defs.bzl", indexed(""), indexed("    kwargs[\"name\"] = None\n"), false, 9},
			{"five_effects_indexed_default_visibility", "bazel/go/defs.bzl", indexed(""), indexed("    kwargs[\"default_visibility\"] = None\n"), false, 9},
			{"five_effects_indexed_other_identifier", "defs.bzl", "def go_library(**attrs):\n    _go_library(**attrs)\n", "def go_library(**attrs):\n    attrs[\"visibility\"] = None\n    _go_library(**attrs)\n", false, 2},
			{"five_effects_indexed_change", "bazel/go/defs.bzl", indexed("    kwargs[\"visibility\"] = None\n"), indexed("    kwargs[\"visibility\"] = []\n"), false, 9},
			{"five_effects_indexed_deletion", "bazel/go/defs.bzl", indexed("    kwargs[\"visibility\"] = None\n"), indexed(""), false, 9},
			{"five_effects_indexed_owner", "defs.bzl", "def f(left, right):\n    left[\"visibility\"] = None\n    _go_library(**left)\n    _go_library(**right)\n", "def f(left, right):\n    right[\"visibility\"] = None\n    _go_library(**left)\n    _go_library(**right)\n", false, 2},
			{"five_effects_indexed_layout", "bazel/go/defs.bzl", indexed("    kwargs[\"visibility\"] = None\n"), indexed("    kwargs['visibility'] = (None)\n"), true, 0},
			{"five_effects_indexed_outside_dependency", "bazel/go/defs.bzl", indexed("    kwargs[\"deps\"] = [\"@example//:old\"]\n"), indexed("    kwargs[\"deps\"] = [\"@example//:new\"]\n"), true, 0},
			{"five_effects_select_external_default_addition", "BUILD.bazel", selection(`["@example//:base"]`), selection("[\"@example//:base\"] + select({\n        \"@rules_go//go/platform:linux\": [\"@example//:linux\"],\n        \"//conditions:default\": [],\n    })"), true, 0},
			{"five_effects_select_external_default_removal", "BUILD.bazel", selection("select({\n        \"@rules_go//go/platform:linux\": [\"@example//:linux\"],\n        \"//conditions:default\": [\"@example//:other\"],\n    })"), selection(`["@example//:base"]`), true, 0},
			{"five_effects_select_local_condition", "BUILD.bazel", selection(`["@example//:base"]`), selection("select({\n        \":linux\": [\"@example//:linux\"],\n        \"//conditions:default\": [],\n    })"), false, 4},
			{"five_effects_select_default_local_value", "BUILD.bazel", selection("select({\n        \"//conditions:default\": [\"@example//:old\"],\n    })"), selection("select({\n        \"//conditions:default\": [\":clock\"],\n    })"), false, 4},
			{"five_effects_default_spelling_in_deps", "BUILD.bazel", selection(`["@example//:old"]`), selection(`["//conditions:default"]`), false, 3},
			{"five_effects_default_spelling_unknown_macro", "BUILD.bazel", "opaque(name = \"clock\", setting = \"@example//:old\")\n", "opaque(name = \"clock\", setting = \"//conditions:default\")\n", false, 1},
			{"five_effects_gc_goopts_addition", "BUILD.bazel", options(`["-l"]`), options("[\n        \"-l\",\n        \"-N\",\n    ]"), true, 0},
			{"five_effects_gc_goopts_removal", "BUILD.bazel", options(`["-l", "-N"]`), options(`["-N"]`), true, 0},
			{"five_effects_gc_goopts_location", "BUILD.bazel", options(`["$(location @example//:old)"]`), options(`["$(location //tools:go)"]`), false, 5},
			{"five_effects_gc_goopts_outside_location", "BUILD.bazel", options(`["$(location @example//:old)"]`), options(`["$(location @example//:new)"]`), true, 0},
			{"five_effects_gc_goopts_folded_path", "BUILD.bazel", options(`["-trimpath=example.com/old"]`), options(`["-trimpath=github.com/sjawhar/envoy/internal/clock"]`), false, 5},
			{"five_effects_opaque_options_stay_labels", "BUILD.bazel", "opaque(name = \"clock\", setting = [\"-l\"])\n", "opaque(name = \"clock\", setting = [\"-N\"])\n", false, 1},
			{"five_effects_followup_default_attributes_self", "MODULE.bazel", defaults(`"gazelle:resolve go example.com/clock @example//:clock"`), defaults(`"gazelle:resolve go example.com/clock @legion//packages/envoy/internal/clock:clock"`), false, 7},
			{"five_effects_followup_default_attributes_bare", "MODULE.bazel", defaults(`"gazelle:resolve go example.com/clock clock"`), defaults(`"gazelle:resolve go example.com/clock new_clock"`), true, 0},
			{"five_effects_followup_default_attributes_absolute", "MODULE.bazel", defaults(`"gazelle:resolve go example.com/clock //clock:old"`), defaults(`"gazelle:resolve go example.com/clock //clock:new"`), true, 0},
			{"five_effects_followup_indexed_bare_dependency", "bazel/go/defs.bzl", indexed(""), indexed("    kwargs[\"deps\"] = [\"clock\"]\n"), false, 9},
			{"five_effects_followup_indexed_string_option", "bazel/go/defs.bzl", indexed("    kwargs[\"args\"] = [\"-l\"]\n"), indexed("    kwargs[\"args\"] = [\"-N\"]\n"), true, 0},
			{"five_effects_followup_native_exports_files", "packages/envoy/internal/testnats/defs.bzl", "def testnats_files():\n    native.exports_files(\n        [\n            \"nats.go\",\n        ],\n        visibility = [\"//visibility:public\"],\n    )\n", "def testnats_files():\n    native.exports_files(\n        [\n            \"nats.go\",\n            \"nats_test.go\",\n        ],\n        visibility = [\"//visibility:public\"],\n    )\n", false, 5},
			{"five_effects_followup_native_exports_files_layout", "packages/envoy/internal/testnats/defs.bzl", "def testnats_files():\n    native.exports_files(\n        [\n            \"nats.go\",\n        ],\n        visibility = [\"//visibility:public\"],\n    )\n", "def testnats_files():\n    native.exports_files(['nats.go'], visibility = ['//visibility:public'])\n", true, 0},
			{"five_effects_followup_multiline_directive_self", "MODULE.bazel", override(`"gazelle:proto disable"`), override(`"gazelle:proto disable\n# gazelle:resolve go example.com/clock @legion//packages/envoy/internal/clock:clock"`), false, 8},
			{"five_effects_followup_multiline_directive_outside", "MODULE.bazel", override(`"gazelle:proto disable"`), override(`"gazelle:proto disable\n# gazelle:resolve go example.com/clock @example//:clock"`), true, 0},
			{"context_env_inherit_added", "packages/daemon/internal/launcher/BUILD.bazel", goTest("launcher_test", "    env_inherit = [\"HOME\"],  # keep\n"), goTest("launcher_test", "    env_inherit = [\n        \"HOME\",\n        \"TMPDIR\",\n    ],  # keep\n"), true, 0},
			{"context_opaque_env_inherit", "BUILD.bazel", "opaque(name = \"clock\", env_inherit = [\"HOME\"])\n", "opaque(name = \"clock\", env_inherit = [\"HOME\", \"TMPDIR\"])\n", false, 1},
			{"context_x_defs_value", "packages/daemon/internal/api/BUILD.bazel", goTest("api_test", "    x_defs = {\"github.com/sjawhar/legion/daemon/internal/api.contractOrder\": \"{STABLE_DAEMON_CONTRACT_ORDER}\"},\n"), goTest("api_test", "    x_defs = {\"github.com/sjawhar/legion/daemon/internal/api.contractOrder\": \"{STABLE_DAEMON_CONTRACT_ORDER_V2}\"},\n"), true, 0},
			{"context_x_defs_folded_key", "packages/daemon/internal/api/BUILD.bazel", goTest("api_test", "    x_defs = {\"github.com/sjawhar/legion/daemon/internal/api.contractOrder\": \"{STABLE_DAEMON_CONTRACT_ORDER}\"},\n"), goTest("api_test", "    x_defs = {\"github.com/sjawhar/legion/daemon/internal/api.contractVersion\": \"{STABLE_DAEMON_CONTRACT_ORDER}\"},\n"), false, 6},
			{"context_env_value", "packages/envoy/internal/dispatch/api/BUILD.bazel", goTest("api_test", "    env = {\"DISPATCH_XID_REQUIRE_GAP_JUDGMENT\": \"1\"},\n"), goTest("api_test", "    env = {\"DISPATCH_XID_REQUIRE_GAP_JUDGMENT\": \"0\"},\n"), true, 0},
			{"context_env_key_named_deps", "packages/envoy/internal/dispatch/api/BUILD.bazel", goTest("api_test", "    env = {\"MODE\": \"old\"},\n"), goTest("api_test", "    env = {\"deps\": \"clock\"},\n"), true, 0},
			{"context_env_key_named_visibility", "packages/envoy/internal/dispatch/api/BUILD.bazel", goTest("api_test", "    env = {\"visibility\": \"old\"},\n"), goTest("api_test", "    env = {\"visibility\": \"new\"},\n"), true, 0},
			{"context_label_keyed_value", "bazel/control/BUILD.bazel", "config_setting(\n    name = \"library\",\n    flag_values = {\"//bazel/control:library\": \"old\"},\n)\n", "config_setting(\n    name = \"library\",\n    flag_values = {\"//bazel/control:library\": \"new\"},\n)\n", true, 0},
			{"context_label_keyed_key", "bazel/control/BUILD.bazel", "config_setting(\n    name = \"library\",\n    flag_values = {\"//bazel/control:library\": \"old\"},\n)\n", "config_setting(\n    name = \"library\",\n    flag_values = {\"//bazel/control:other\": \"old\"},\n)\n", false, 3},
			{"context_glob_exclude", "bazel/go/defs.bzl", goFiles(`["**/*_test.go"]`), goFiles(`["**/*_test.go", "**/testdata/**"]`), true, 0},
			{"context_indexed_rhs_lookup", "bazel/go/defs.bzl", indexed(""), indexed("    kwargs[\"deps\"] = kwargs[\"deps\"] + [\"@org_golang_x_sync//errgroup\"]\n"), true, 0},
			{"context_indexed_rhs_get", "bazel/go/defs.bzl", indexed(""), indexed("    kwargs[\"deps\"] = kwargs.get(\"deps\", []) + [\"@org_golang_x_sync//errgroup\"]\n"), true, 0},
			{"context_indexed_rhs_local", "bazel/go/defs.bzl", indexed(""), indexed("    kwargs[\"deps\"] = kwargs[\"deps\"] + [\"clock\"]\n"), false, 9},
			{"context_timeout_and_args", "packages/envoy/cmd/cipher/BUILD.bazel", goTest("cipher_test", "    timeout = \"long\",  # keep\n    args = [\"-test.run\", \"^(TestTable.*)$$\"],\n"), goTest("cipher_test", "    timeout = \"eternal\",  # keep\n    args = [\"-test.run\", \"^(TestTable.*|TestRender)$$\"],\n"), true, 0},
			{"context_harness_src_default", "bazel/sh/defs.bzl", harness("src", "args = []"), harness(`src = "common.test.sh"`, "args = []"), false, 4},
			{"context_harness_args_default", "bazel/sh/defs.bzl", harness("src", "args = []"), harness("src", `args = ["--verbose"]`), true, 0},
			{"context_harness_src_outside", "bazel/sh/defs.bzl", harness(`src = "@example//:old.test.sh"`, "args = []"), harness(`src = "@example//:new.test.sh"`, "args = []"), true, 0},
			{"context_bun_data_default", "bazel/bun/defs.bzl", bun("[]", `"test"`), bun(`["package.json"]`, `"test"`), false, 39},
			{"context_bun_script_default", "bazel/bun/defs.bzl", bun("[]", `"test"`), bun("[]", `"check"`), true, 0},
			{"context_bun_data_outside", "bazel/bun/defs.bzl", bun(`["@example//:old.json"]`, `"test"`), bun(`["@example//:new.json"]`, `"test"`), true, 0},
			{"context_pop_visibility", "bazel/go/defs.bzl", indexed(""), indexed("    kwargs.pop(\"visibility\", None)\n"), false, 9},
			{"context_pop_name", "bazel/go/defs.bzl", indexed(""), indexed("    kwargs.pop(\"name\", None)\n"), false, 9},
			{"context_pop_default_visibility", "bazel/go/defs.bzl", indexed(""), indexed("    kwargs.pop(\"default_visibility\", None)\n"), false, 9},
			{"context_pop_deleted", "bazel/go/defs.bzl", indexed("    kwargs.pop(\"visibility\", None)\n"), indexed(""), false, 9},
			{"context_pop_owner", "defs.bzl", "def f(left, right):\n    left.pop(\"visibility\", None)\n    _go_library(**left)\n    _go_library(**right)\n", "def f(left, right):\n    right.pop(\"visibility\", None)\n    _go_library(**left)\n    _go_library(**right)\n", false, 2},
			{"context_setdefault_visibility", "bazel/go/defs.bzl", indexed(""), indexed("    kwargs.setdefault(\"visibility\", [])\n"), false, 9},
			{"context_pop_unrelated", "bazel/go/defs.bzl", indexed(""), indexed("    kwargs.pop(\"env\", None)\n"), true, 0},
			{"context_protected_reads", "bazel/go/defs.bzl", indexed(""), indexed("    requested = kwargs.get(\"visibility\", [])\n    if \"visibility\" in kwargs:\n        requested = kwargs[\"visibility\"]\n"), true, 0},
			{"context_clear_kwargs", "bazel/go/defs.bzl", indexed(""), indexed("    kwargs.clear()\n"), false, 9},
			{"context_popitem_kwargs", "bazel/go/defs.bzl", indexed(""), indexed("    kwargs.popitem()\n"), false, 9},
			{"context_clear_local_list", "bazel/go/defs.bzl", indexed(""), indexed("    options = [\"--junit\"]\n    options.clear()\n"), true, 0},
			{"context_select_inserted_before", "packages/envoy/cmd/cipher-helper/BUILD.bazel", helperTest(carriedSelect), helperTest(strings.Replace(carriedSelect, "] + select(", "] + "+outsideSelect+" + select(", 1)), true, 0},
			{"context_select_appended_after", "packages/envoy/cmd/cipher-helper/BUILD.bazel", helperTest(carriedSelect), helperTest(carriedSelect + " + " + outsideSelect), true, 0},
			{"context_select_label_moved_between_conditions", "packages/envoy/cmd/cipher-helper/BUILD.bazel", helperTest("select({\n        \"@rules_go//go/platform:darwin\": [\n            \"//packages/envoy/cipheraddr\",\n        ],\n        \"@rules_go//go/platform:linux\": [\n            \"//packages/envoy/cipheraddr\",\n            \"//packages/envoy/internal/testwait\",\n        ],\n        \"//conditions:default\": [],\n    })"), helperTest("select({\n        \"@rules_go//go/platform:darwin\": [\n            \"//packages/envoy/cipheraddr\",\n            \"//packages/envoy/internal/testwait\",\n        ],\n        \"@rules_go//go/platform:linux\": [\n            \"//packages/envoy/cipheraddr\",\n        ],\n        \"//conditions:default\": [],\n    })"), false, 8},
			{"context_override_go_visibility_self", "MODULE.bazel", override(`"gazelle:proto disable"`), override(`"gazelle:go_visibility @legion//packages/envoy:__subpackages__"`), false, 8},
			{"context_override_go_visibility_outside", "MODULE.bazel", override(`"gazelle:proto disable"`), override(`"gazelle:go_visibility @example//:visible"`), true, 0},
			{"context_override_go_visibility_relative", "MODULE.bazel", override(`"gazelle:proto disable"`), override(`"gazelle:go_visibility //:__subpackages__"`), true, 0},
			{"context_override_map_kind_self", "MODULE.bazel", override(`"gazelle:proto disable"`), override(`"gazelle:map_kind go_library go_library @legion//bazel/go:defs.bzl"`), false, 8},
			{"context_override_map_kind_relative", "MODULE.bazel", override(`"gazelle:proto disable"`), override(`"gazelle:map_kind go_library go_library //:defs.bzl"`), true, 0},
			{"context_override_proto_compilers_self", "MODULE.bazel", override(`"gazelle:go_proto_compilers @io_bazel_rules_go//proto:go_proto"`), override(`"gazelle:go_proto_compilers @io_bazel_rules_go//proto:go_proto,@legion//tools/proto:go_proto"`), false, 8},
			{"context_override_proto_compilers_outside", "MODULE.bazel", override(`"gazelle:go_proto_compilers @io_bazel_rules_go//proto:go_proto"`), override(`"gazelle:go_proto_compilers @io_bazel_rules_go//proto:go_proto,@io_bazel_rules_go//proto:go_grpc"`), true, 0},
			{"context_default_attributes_grpc_compilers_order", "MODULE.bazel", defaults(`"gazelle:go_grpc_compilers @legion//tools/proto:first,@legion//tools/proto:second"`), defaults(`"gazelle:go_grpc_compilers @legion//tools/proto:second,@legion//tools/proto:first"`), false, 7},
			{"context_comment_map_kind_bare", "BUILD.bazel", "# gazelle:map_kind go_library go_library defs.bzl\n" + library(`"example.com/x"`), "# gazelle:map_kind go_library go_library other.bzl\n" + library(`"example.com/x"`), false, 1},
			{"context_override_map_kind_canonical_main", "MODULE.bazel", override(`"gazelle:proto disable"`), override(`"gazelle:map_kind go_library go_library @@//bazel/go:defs.bzl"`), false, 8},
			{"context_receiver_env_deps_value", "bazel/go/defs.bzl", envTest("", typedForward), envTest("    env[\"deps\"] = \"clock\"\n", typedForward), true, 0},
			{"context_receiver_env_visibility_value", "bazel/go/defs.bzl", envTest("    env[\"visibility\"] = \"old\"\n", typedForward), envTest("    env[\"visibility\"] = \"new\"\n", typedForward), true, 0},
			{"context_receiver_env_pop_visibility", "bazel/go/defs.bzl", envTest("", typedForward), envTest("    env.pop(\"visibility\", None)\n", typedForward), true, 0},
			{"context_receiver_kwargs_pop_visibility", "bazel/go/defs.bzl", envTest("", typedForward), envTest("    kwargs.pop(\"visibility\", None)\n", typedForward), false, 10},
			{"context_receiver_kwargs_deps_local", "bazel/go/defs.bzl", envTest("", typedForward), envTest("    kwargs[\"deps\"] = [\"clock\"]\n", typedForward), false, 10},
			{"context_receiver_opaque_env_deps", "bazel/go/defs.bzl", envTest("", opaqueForward), envTest("    env[\"deps\"] = \"clock\"\n", opaqueForward), false, 10},
			{"context_receiver_kwargs_env_dict", "bazel/go/defs.bzl", indexed(""), indexed("    kwargs[\"env\"] = {\"deps\": \"clock\"}\n"), true, 0},
			{"context_receiver_kwargs_env_location", "bazel/go/defs.bzl", indexed(""), indexed("    kwargs[\"env\"] = {\"TOOL\": \"$(rlocationpath //tools:go)\"}\n"), false, 9},
			{"context_receiver_kwargs_env_folded", "bazel/go/defs.bzl", indexed(""), indexed("    kwargs[\"env\"] = {\"MODULE\": \"github.com/sjawhar/envoy/internal/clock\"}\n"), false, 9},
			{"context_receiver_aliased_opaque_go_test", "packages/daemon/internal/launcher/BUILD.bazel", goTestFrom("@example//:defs.bzl", "launcher_test", "    env_inherit = [\"HOME\"],\n"), goTestFrom("@example//:defs.bzl", "launcher_test", "    env_inherit = [\"HOME\", \"TMPDIR\"],\n"), false, 6},
			{"context_receiver_aliased_rules_go", "packages/daemon/internal/launcher/BUILD.bazel", goTestFrom("@rules_go//go:def.bzl", "launcher_test", "    env_inherit = [\"HOME\"],\n"), goTestFrom("@rules_go//go:def.bzl", "launcher_test", "    env_inherit = [\"HOME\", \"TMPDIR\"],\n"), true, 0},
			{"context_receiver_renamed_alias", "packages/daemon/internal/launcher/BUILD.bazel", "load(\"//bazel/go:defs.bzl\", launcher_test = \"go_test\")\n\nlauncher_test(\n    name = \"launcher_test\",\n    env_inherit = [\"HOME\"],\n)\n", "load(\"//bazel/go:defs.bzl\", launcher_test = \"go_test\")\n\nlauncher_test(\n    name = \"launcher_test\",\n    env_inherit = [\"HOME\", \"TMPDIR\"],\n)\n", true, 0},
			{"context_receiver_unloaded_go_test", "packages/daemon/internal/launcher/BUILD.bazel", "go_test(\n    name = \"launcher_test\",\n    env_inherit = [\"HOME\"],\n)\n", "go_test(\n    name = \"launcher_test\",\n    env_inherit = [\"HOME\", \"TMPDIR\"],\n)\n", false, 3},
			{"residual_setdefault_data", "bazel/go/defs.bzl", indexed(""), indexed("    kwargs.setdefault(\"data\", [\"all_files\"])\n"), false, 9},
			{"residual_setdefault_outside_data_and_option", "bazel/go/defs.bzl", indexed(""), indexed("    kwargs.setdefault(\"data\", [\"@example//:runtime\"])\n    kwargs.setdefault(\"gc_goopts\", [\"-N\"])\n"), true, 0},
			{"residual_comprehension_data", "bazel/bun/defs.bzl", bun("[]", `"test"`), strings.Replace(bun("[]", `"test"`), "for label in data + _PINS", "for label in data + [\"package.json\"] + _PINS", 1), false, 25},
			{"residual_comprehension_outside_layout", "bazel/bun/defs.bzl", bun("[]", `"test"`), strings.Replace(bun("[]", `"test"`), "{label: None for label in data + _PINS + (_INSTALL if install else [])}.keys()", "{\n            label: None\n            for label in data + [\"@example//:runtime.json\"] + _PINS + (_INSTALL if install else [])\n        }.keys()", 1), true, 0},
			{"residual_comprehension_test_string", "bazel/bun/defs.bzl", bun("[]", `"test"`), strings.Replace(bun("[]", `"test"`), "(_INSTALL if install else [])}.keys()", "(_INSTALL if install else []) if label != \"package.json\"}.keys()", 1), true, 0},
			{"residual_indexed_visibility_clear", "bazel/go/defs.bzl", indexed(""), indexed("    if \"visibility\" in kwargs:\n        kwargs[\"visibility\"].clear()\n"), false, 10},
			{"residual_indexed_env_clear", "bazel/go/defs.bzl", indexed(""), indexed("    if \"env\" in kwargs:\n        kwargs[\"env\"].clear()\n"), true, 0},
			{"residual_shared_directive_self", "MODULE.bazel", module + consumers(`["gazelle:proto disable"]`), shared("    \"gazelle:go_visibility @@//packages/envoy:__subpackages__\",\n"), false, 7},
			{"residual_shared_directive_proto_only", "MODULE.bazel", module + consumers(`["gazelle:proto disable"]`), shared(""), true, 0},
			{"residual_shared_directive_outside", "MODULE.bazel", module + consumers(`["gazelle:proto disable"]`), shared("    \"gazelle:go_visibility @example//:visible\",\n    \"gazelle:resolve go example.com/clock //clock:clock\",\n"), true, 0},
			{"residual_positional_name", "bazel/bun/defs.bzl", bun("[]", `"test"`), strings.Replace(bun("[]", `"test"`), "_runner_test(name, command + bun_args", "_runner_test(name + \"_test\", command + bun_args", 1), false, 53},
			{"residual_positional_string_argument", "bazel/bun/defs.bzl", bun("[]", `"test"`), strings.Replace(bun("[]", `"test"`), "_runner_test(name, command + bun_args", "_runner_test(name, command + [\"--only-failures\"] + bun_args", 1), true, 0},
			{"residual_bun_wrapper_args", "packages/claude-envoy/BUILD.bazel", bunBuild("//bazel/bun:defs.bzl"), strings.Replace(bunBuild("//bazel/bun:defs.bzl"), "--diagnostic-level=warn", "--diagnostic-level=error", 1), true, 0},
			{"residual_bun_wrapper_script", "packages/claude-envoy/BUILD.bazel", bunBuild("//bazel/bun:defs.bzl"), strings.Replace(bunBuild("//bazel/bun:defs.bzl"), "script = \"verify-build\"", "script = \"typecheck\"", 1), true, 0},
			{"residual_bun_wrapper_env", "packages/claude-envoy/BUILD.bazel", bunBuild("//bazel/bun:defs.bzl"), strings.Replace(bunBuild("//bazel/bun:defs.bzl"), "\"LEGION_E2E\": \"1\"", "\"LEGION_E2E\": \"0\"", 1), true, 0},
			{"residual_bun_wrapper_srcs", "packages/claude-envoy/BUILD.bazel", bunBuild("//bazel/bun:defs.bzl"), strings.Replace(bunBuild("//bazel/bun:defs.bzl"), "tests/build-inputs.test.ts", "tests/pack-check.test.ts", 1), false, 22},
			{"residual_bun_wrapper_opaque_origin", "packages/claude-envoy/BUILD.bazel", bunBuild("@example//:defs.bzl"), strings.Replace(bunBuild("@example//:defs.bzl"), "--diagnostic-level=warn", "--diagnostic-level=error", 1), false, 6},
			{"residual_part_env_inherit", "bazel/go/defs.bzl", part(""), part("    kwargs[\"env_inherit\"] = [\"HOME\"]\n"), true, 0},
			{"residual_part_label_attribute", "bazel/go/defs.bzl", part(""), part("    kwargs[\"pgoprofile\"] = \"default.pgo\"\n"), false, 24},
			{"residual_more_indexed_data_append", "bazel/go/defs.bzl", indexed(""), indexed("    kwargs[\"data\"].append(\"all_files\")\n"), false, 9},
			{"residual_more_setdefault_data_append", "bazel/go/defs.bzl", indexed(""), indexed("    kwargs.setdefault(\"data\", []).append(\"all_files\")\n"), false, 9},
			{"residual_more_append_outside_and_option", "bazel/go/defs.bzl", indexed(""), indexed("    kwargs.setdefault(\"gc_goopts\", []).append(\"-N\")\n    kwargs[\"data\"].append(\"@example//:runtime\")\n"), true, 0},
			{"residual_more_binding_name", "bazel/go/defs.bzl", bound(`name + "_inner"`, `"-test.v"`), bound(`name + "_x"`, `"-test.v"`), false, 9},
			{"residual_more_binding_string", "bazel/go/defs.bzl", bound(`name + "_inner"`, `"-test.v"`), bound(`name + "_inner"`, `"-test.short"`), true, 0},
			{"continuation_step_command", "packages/envoy/BUILD.bazel", "load(\"//bazel/sh:defs.bzl\", \"step_test\")\n\nstep_test(\n    name = \"merge_window_image\",\n    command = [\"docker\", \"buildx\", \"build\", \"--provenance=false\"],\n    data = [\"@example//:inputs\"],\n    tags = [\"no-sandbox\"],\n)\n", "load(\"//bazel/sh:defs.bzl\", \"step_test\")\n\nstep_test(\n    name = \"merge_window_image\",\n    command = [\"docker\", \"buildx\", \"build\", \"--provenance=true\"],\n    data = [\"@example//:inputs\"],\n    tags = [\"no-sandbox\"],\n)\n", true, 0},
			{"continuation_step_command_opaque_origin", "packages/envoy/BUILD.bazel", "load(\"@example//:defs.bzl\", \"step_test\")\n\nstep_test(\n    name = \"merge_window_image\",\n    command = [\"docker\", \"buildx\", \"build\", \"--provenance=false\"],\n    data = [\"@example//:inputs\"],\n    tags = [\"no-sandbox\"],\n)\n", "load(\"@example//:defs.bzl\", \"step_test\")\n\nstep_test(\n    name = \"merge_window_image\",\n    command = [\"docker\", \"buildx\", \"build\", \"--provenance=true\"],\n    data = [\"@example//:inputs\"],\n    tags = [\"no-sandbox\"],\n)\n", false, 5},
			{"continuation_step_data_label", "packages/envoy/BUILD.bazel", "load(\"//bazel/sh:defs.bzl\", \"step_test\")\n\nstep_test(\n    name = \"merge_window_image\",\n    command = [\"docker\", \"buildx\", \"build\", \"--provenance=false\"],\n    data = [\"@example//:inputs\"],\n    tags = [\"no-sandbox\"],\n)\n", "load(\"//bazel/sh:defs.bzl\", \"step_test\")\n\nstep_test(\n    name = \"merge_window_image\",\n    command = [\"docker\", \"buildx\", \"build\", \"--provenance=false\"],\n    data = [\"tree\"],\n    tags = [\"no-sandbox\"],\n)\n", false, 6},
			{"continuation_harness_args", ".github/scripts/BUILD.bazel", "load(\"//bazel/sh:defs.bzl\", \"harness_test\")\n\nharness_test(\n    name = \"gh_read_test\",\n    src = \"gh-read.test.sh\",\n    args = [\"--verbose\"],\n    data = [\"@example//:fixtures\"],\n)\n", "load(\"//bazel/sh:defs.bzl\", \"harness_test\")\n\nharness_test(\n    name = \"gh_read_test\",\n    src = \"gh-read.test.sh\",\n    args = [\"--quiet\"],\n    data = [\"@example//:fixtures\"],\n)\n", true, 0},
			{"continuation_harness_src_label", ".github/scripts/BUILD.bazel", "load(\"//bazel/sh:defs.bzl\", \"harness_test\")\n\nharness_test(\n    name = \"gh_read_test\",\n    src = \"gh-read.test.sh\",\n    args = [\"--verbose\"],\n    data = [\"@example//:fixtures\"],\n)\n", "load(\"//bazel/sh:defs.bzl\", \"harness_test\")\n\nharness_test(\n    name = \"gh_read_test\",\n    src = \"gh-read-v2.test.sh\",\n    args = [\"--verbose\"],\n    data = [\"@example//:fixtures\"],\n)\n", false, 5},
			{"continuation_job_steps_env_inherit", ".github/ci/jobs/BUILD.bazel", "load(\"//bazel/sh:defs.bzl\", \"job_steps_test\")\n\njob_steps_test(\n    name = \"envoy_steps\",\n    data = [\"@example//:steps\"],\n    env_inherit = [\"HOME\"],\n)\n", "load(\"//bazel/sh:defs.bzl\", \"job_steps_test\")\n\njob_steps_test(\n    name = \"envoy_steps\",\n    data = [\"@example//:steps\"],\n    env_inherit = [\"HOME\", \"TMPDIR\"],\n)\n", true, 0},
			{"continuation_job_steps_data_label", ".github/ci/jobs/BUILD.bazel", "load(\"//bazel/sh:defs.bzl\", \"job_steps_test\")\n\njob_steps_test(\n    name = \"envoy_steps\",\n    data = [\"@example//:steps\"],\n    env_inherit = [\"HOME\"],\n)\n", "load(\"//bazel/sh:defs.bzl\", \"job_steps_test\")\n\njob_steps_test(\n    name = \"envoy_steps\",\n    data = [\"envoy_steps.sh\"],\n    env_inherit = [\"HOME\"],\n)\n", false, 5},
			{"continuation_get_data_default", "bazel/go/defs.bzl", indexed(""), indexed("    kwargs[\"data\"] = kwargs.get(\"data\", [\"all_files\"])\n"), false, 9},
			{"continuation_get_data_outside_default", "bazel/go/defs.bzl", indexed(""), indexed("    kwargs[\"data\"] = kwargs.get(\"data\", [\"@example//:runtime\"])\n"), true, 0},
			{"continuation_get_env_value", "bazel/go/defs.bzl", indexed("    kwargs[\"env\"] = kwargs.get(\"env\", {\"MODE\": \"old\"})\n"), indexed("    kwargs[\"env\"] = kwargs.get(\"env\", {\"MODE\": \"new\"})\n"), true, 0},
			{"continuation_get_visibility_clear", "bazel/go/defs.bzl", indexed(""), indexed("    kwargs.get(\"visibility\", []).clear()\n"), false, 9},
			{"continuation_get_env_clear", "bazel/go/defs.bzl", indexed(""), indexed("    kwargs.get(\"env\", {}).clear()\n"), true, 0},
			{"continuation_get_data_append", "bazel/go/defs.bzl", indexed(""), indexed("    kwargs.get(\"data\", []).append(\"all_files\")\n"), false, 9},
			{"continuation_get_data_outside_append", "bazel/go/defs.bzl", indexed(""), indexed("    kwargs.get(\"data\", []).append(\"@example//:runtime\")\n"), true, 0},
			{"continuation_setdefault_visibility_clear", "bazel/go/defs.bzl", indexed("    kwargs.setdefault(\"visibility\", [])\n"), indexed("    kwargs.setdefault(\"visibility\", []).clear()\n"), false, 9},
			{"continuation_setdefault_env_clear", "bazel/go/defs.bzl", indexed("    kwargs.setdefault(\"env\", {})\n"), indexed("    kwargs.setdefault(\"env\", {}).clear()\n"), true, 0},
			{"continuation_setdefault_visibility_layout", "bazel/go/defs.bzl", indexed("    kwargs.setdefault(\"visibility\", []).clear()\n"), indexed("    (kwargs.setdefault('visibility', [])).clear()\n"), true, 0},
			{"continuation_local_data_default", "bazel/bun/defs.bzl", bun("[]", `"test"`), strings.Replace(bun(`["package.json"]`, `"test"`), "    _runner_test(name, command + bun_args, srcs + data,", "    files = srcs + data\n    _runner_test(name, command + bun_args, files,", 1), false, 39},
			{"continuation_local_data_binding_layout", "bazel/bun/defs.bzl", bun("[]", `"test"`), strings.Replace(bun("[]", `"test"`), "    _runner_test(name, command + bun_args, srcs + data,", "    files = (srcs + data)\n    _runner_test(name, command + bun_args, files,", 1), true, 0},
			{"continuation_local_data_label_change", "bazel/bun/defs.bzl", strings.Replace(bun(`["package.json"]`, `"test"`), "    _runner_test(name, command + bun_args, srcs + data,", "    files = srcs + data\n    _runner_test(name, command + bun_args, files,", 1), strings.Replace(bun(`["runtime.json"]`, `"test"`), "    _runner_test(name, command + bun_args, srcs + data,", "    files = srcs + data\n    _runner_test(name, command + bun_args, files,", 1), false, 39},
			{"continuation_local_data_outside_default", "bazel/bun/defs.bzl", strings.Replace(bun(`["@example//:old.json"]`, `"test"`), "    _runner_test(name, command + bun_args, srcs + data,", "    files = srcs + data\n    _runner_test(name, command + bun_args, files,", 1), strings.Replace(bun(`["@example//:new.json"]`, `"test"`), "    _runner_test(name, command + bun_args, srcs + data,", "    files = srcs + data\n    _runner_test(name, command + bun_args, files,", 1), true, 0},
			{"continuation_shared_label_consumer_switch", "packages/claude-envoy/BUILD.bazel", "load(\"//bazel/bun:defs.bzl\", \"bun_script_test\", \"bun_test\")\n\n_BUILD_DATA = [\"//packages/pi-shared:srcs\"]\n_TEST_DATA = [\"//packages/contracts:api_documents\"]\n\nbun_script_test(\n    name = \"build\",\n    data = _BUILD_DATA,\n    script = \"build\",\n)\n\nbun_script_test(\n    name = \"verify_build\",\n    data = _BUILD_DATA,\n    script = \"verify-build\",\n)\n\nbun_test(\n    name = \"bun_test\",\n    srcs = [\"tests/build-inputs.test.ts\"],\n    data = _TEST_DATA,\n)\n", "load(\"//bazel/bun:defs.bzl\", \"bun_script_test\", \"bun_test\")\n\n_BUILD_DATA = [\"//packages/pi-shared:srcs\"]\n_TEST_DATA = [\"//packages/contracts:api_documents\"]\n\nbun_script_test(\n    name = \"build\",\n    data = _BUILD_DATA,\n    script = \"build\",\n)\n\nbun_script_test(\n    name = \"verify_build\",\n    data = _TEST_DATA,\n    script = \"verify-build\",\n)\n\nbun_test(\n    name = \"bun_test\",\n    srcs = [\"tests/build-inputs.test.ts\"],\n    data = _TEST_DATA,\n)\n", false, 14},
			{"continuation_shared_outside_consumer_switch", "packages/claude-envoy/BUILD.bazel", "load(\"//bazel/bun:defs.bzl\", \"bun_script_test\", \"bun_test\")\n\n_BUILD_DATA = [\"@example//:build\"]\n_TEST_DATA = [\"@example//:test\"]\n\nbun_script_test(\n    name = \"build\",\n    data = _BUILD_DATA,\n    script = \"build\",\n)\n\nbun_script_test(\n    name = \"verify_build\",\n    data = _BUILD_DATA,\n    script = \"verify-build\",\n)\n\nbun_test(\n    name = \"bun_test\",\n    srcs = [\"tests/build-inputs.test.ts\"],\n    data = _TEST_DATA,\n)\n", "load(\"//bazel/bun:defs.bzl\", \"bun_script_test\", \"bun_test\")\n\n_BUILD_DATA = [\"@example//:build\"]\n_TEST_DATA = [\"@example//:test\"]\n\nbun_script_test(\n    name = \"build\",\n    data = _BUILD_DATA,\n    script = \"build\",\n)\n\nbun_script_test(\n    name = \"verify_build\",\n    data = _TEST_DATA,\n    script = \"verify-build\",\n)\n\nbun_test(\n    name = \"bun_test\",\n    srcs = [\"tests/build-inputs.test.ts\"],\n    data = _TEST_DATA,\n)\n", true, 0},
			{"continuation_shared_same_carried_outside_switch", "packages/claude-envoy/BUILD.bazel", "load(\"//bazel/bun:defs.bzl\", \"bun_script_test\", \"bun_test\")\n\n_BUILD_DATA = [\"//packages/pi-shared:srcs\", \"@example//:build\"]\n_TEST_DATA = [\"//packages/pi-shared:srcs\", \"@example//:test\"]\n\nbun_script_test(\n    name = \"build\",\n    data = _BUILD_DATA,\n    script = \"build\",\n)\n\nbun_script_test(\n    name = \"verify_build\",\n    data = _BUILD_DATA,\n    script = \"verify-build\",\n)\n\nbun_test(\n    name = \"bun_test\",\n    srcs = [\"tests/build-inputs.test.ts\"],\n    data = _TEST_DATA,\n)\n", "load(\"//bazel/bun:defs.bzl\", \"bun_script_test\", \"bun_test\")\n\n_BUILD_DATA = [\"//packages/pi-shared:srcs\", \"@example//:build\"]\n_TEST_DATA = [\"//packages/pi-shared:srcs\", \"@example//:test\"]\n\nbun_script_test(\n    name = \"build\",\n    data = _BUILD_DATA,\n    script = \"build\",\n)\n\nbun_script_test(\n    name = \"verify_build\",\n    data = _TEST_DATA,\n    script = \"verify-build\",\n)\n\nbun_test(\n    name = \"bun_test\",\n    srcs = [\"tests/build-inputs.test.ts\"],\n    data = _TEST_DATA,\n)\n", true, 0},
			{"continuation_update_env_inherit", "bazel/go/defs.bzl", part(""), part("    kwargs.update(env_inherit = [\"HOME\"])\n"), true, 0},
			{"continuation_update_env_and_config", "bazel/go/defs.bzl", part(""), part("    kwargs.update(env = {\"deps\": \"clock\"}, gc_goopts = [\"-N\"])\n"), true, 0},
			{"continuation_update_data_label", "bazel/go/defs.bzl", part(""), part("    kwargs.update(data = [\"all_files\"])\n"), false, 24},
			{"continuation_update_env_location", "bazel/go/defs.bzl", part(""), part("    kwargs.update(env = {\"TOOL\": \"$(rlocationpath //tools:go)\"})\n"), false, 24},
			{"continuation_conditional_tag_predicate", "bazel/bun/defs.bzl", bun("[]", `"test"`), strings.Replace(bun("[]", `"test"`), "(_INSTALL if install else [])", "(_INSTALL if \"bun-no-install\" not in tags else [])", 1), true, 0},
			{"continuation_conditional_ordinary_predicate", "bazel/bun/defs.bzl", strings.Replace(bun("[]", `"test"`), "(_INSTALL if install else [])", "(_INSTALL if \"bun-no-install\" not in tags else [])", 1), strings.Replace(bun("[]", `"test"`), "(_INSTALL if install else [])", "(_INSTALL if \"bun-no-store\" not in tags else [])", 1), true, 0},
			{"continuation_conditional_label_branch", "bazel/bun/defs.bzl", strings.Replace(bun("[]", `"test"`), "(_INSTALL if install else [])", "(_INSTALL if \"bun-no-install\" not in tags else [])", 1), strings.Replace(bun("[]", `"test"`), "(_INSTALL if install else [])", "(_INSTALL + [\"package.json\"] if \"bun-no-install\" not in tags else [])", 1), false, 25},
			{"cost_alias_setdefault_env_key_named_deps", "bazel/go/defs.bzl", indexed(""), indexed("    env = kwargs.setdefault(\"env\", {})\n    env[\"deps\"] = \"clock\"\n"), true, 0},
			{"cost_alias_setdefault_env_location", "bazel/go/defs.bzl", indexed(""), indexed("    env = kwargs.setdefault(\"env\", {})\n    env[\"TOOL\"] = \"$(rlocationpath //tools:go)\"\n"), false, 10},
			{"cost_alias_table_get_outside_entry", "packages/claude-envoy/BUILD.bazel", stepData("", "_BUILD_DATA"), stepData("\n_STEP_DATA = {\"verify_build\": [\"@example//:verify_inputs\"]}\n", "_BUILD_DATA + _STEP_DATA.get(\"verify_build\", [])"), true, 0},
			{"cost_alias_table_get_same_carried_entry", "packages/claude-envoy/BUILD.bazel", stepData("", "_BUILD_DATA"), stepData("\n_STEP_DATA = {\"verify_build\": _BUILD_DATA}\n", "_STEP_DATA.get(\"verify_build\", [])"), true, 0},
			{"cost_alias_runner_env_update", "bazel/bun/defs.bzl", runner("@rules_shell//shell:sh_test.bzl", ""), runner("@rules_shell//shell:sh_test.bzl", "    env.update(CI = \"1\")\n"), true, 0},
			{"cost_alias_runner_env_update_opaque_origin", "bazel/bun/defs.bzl", runner("@example//:sh_test.bzl", ""), runner("@example//:sh_test.bzl", "    env.update(CI = \"1\")\n"), false, 19},
			{"cost_alias_bun_data_label", "packages/claude-envoy/BUILD.bazel", bunBuild("//bazel/bun:defs.bzl"), strings.Replace(bunBuild("//bazel/bun:defs.bzl"), "    srcs = [\"tests/build-inputs.test.ts\"],\n", "    srcs = [\"tests/build-inputs.test.ts\"],\n    data = [\"//packages/test-fixtures:srcs\"],\n", 1), false, 23},
			{"cost_alias_bound_select_outside", "packages/envoy/cmd/cipher-helper/BUILD.bazel", unixDeps(""), unixDeps(`"@org_golang_x_sys//unix"`), true, 0},
			{"cost_alias_visibility_clear", "bazel/go/defs.bzl", indexed(""), indexed("    requested = kwargs.get(\"visibility\", [])\n    requested.clear()\n"), false, 10},
			{"cost_alias_env_clear", "bazel/go/defs.bzl", indexed(""), indexed("    env = kwargs.get(\"env\", {})\n    env.clear()\n"), true, 0},
			{"cost_alias_data_append", "bazel/go/defs.bzl", indexed(""), indexed("    files = kwargs.setdefault(\"data\", [])\n    files.append(\"all_files\")\n"), false, 10},
			{"cost_alias_data_outside_and_option", "bazel/go/defs.bzl", indexed(""), indexed("    files = kwargs.setdefault(\"data\", [])\n    files.append(\"@example//:runtime\")\n    opts = kwargs.setdefault(\"gc_goopts\", [])\n    opts.append(\"-N\")\n"), true, 0},
			{"cost_alias_table_get_consumer", "packages/claude-envoy/BUILD.bazel", "load(\"//bazel/bun:defs.bzl\", \"bun_script_test\", \"bun_test\")\n\n_BUILD_DATA = [\"//packages/pi-shared:srcs\"]\n_TEST_DATA = [\"//packages/contracts:api_documents\"]\n\nbun_script_test(\n    name = \"build\",\n    data = _BUILD_DATA,\n    script = \"build\",\n)\n\nbun_script_test(\n    name = \"verify_build\",\n    data = _BUILD_DATA,\n    script = \"verify-build\",\n)\n\nbun_test(\n    name = \"bun_test\",\n    srcs = [\"tests/build-inputs.test.ts\"],\n    data = _TEST_DATA,\n)\n", "load(\"//bazel/bun:defs.bzl\", \"bun_script_test\", \"bun_test\")\n\n_BUILD_DATA = [\"//packages/pi-shared:srcs\"]\n_TEST_DATA = [\"//packages/contracts:api_documents\"]\n_STEP_DATA = {\"verify_build\": _TEST_DATA}\n\nbun_script_test(\n    name = \"build\",\n    data = _BUILD_DATA,\n    script = \"build\",\n)\n\nbun_script_test(\n    name = \"verify_build\",\n    data = _STEP_DATA.get(\"verify_build\", _BUILD_DATA),\n    script = \"verify-build\",\n)\n\nbun_test(\n    name = \"bun_test\",\n    srcs = [\"tests/build-inputs.test.ts\"],\n    data = _TEST_DATA,\n)\n", false, 15},
			{"cost_alias_table_get_outside", "packages/claude-envoy/BUILD.bazel", "load(\"//bazel/bun:defs.bzl\", \"bun_script_test\", \"bun_test\")\n\n_BUILD_DATA = [\"@example//:build\"]\n_TEST_DATA = [\"@example//:test\"]\n\nbun_script_test(\n    name = \"build\",\n    data = _BUILD_DATA,\n    script = \"build\",\n)\n\nbun_script_test(\n    name = \"verify_build\",\n    data = _BUILD_DATA,\n    script = \"verify-build\",\n)\n\nbun_test(\n    name = \"bun_test\",\n    srcs = [\"tests/build-inputs.test.ts\"],\n    data = _TEST_DATA,\n)\n", "load(\"//bazel/bun:defs.bzl\", \"bun_script_test\", \"bun_test\")\n\n_BUILD_DATA = [\"@example//:build\"]\n_TEST_DATA = [\"@example//:test\"]\n_STEP_DATA = {\"verify_build\": _TEST_DATA}\n\nbun_script_test(\n    name = \"build\",\n    data = _BUILD_DATA,\n    script = \"build\",\n)\n\nbun_script_test(\n    name = \"verify_build\",\n    data = _STEP_DATA.get(\"verify_build\", _BUILD_DATA),\n    script = \"verify-build\",\n)\n\nbun_test(\n    name = \"bun_test\",\n    srcs = [\"tests/build-inputs.test.ts\"],\n    data = _TEST_DATA,\n)\n", true, 0},
			{"cost_alias_table_get_same_carried", "packages/claude-envoy/BUILD.bazel", "load(\"//bazel/bun:defs.bzl\", \"bun_script_test\", \"bun_test\")\n\n_BUILD_DATA = [\"//packages/pi-shared:srcs\", \"@example//:build\"]\n_TEST_DATA = [\"//packages/pi-shared:srcs\", \"@example//:test\"]\n\nbun_script_test(\n    name = \"build\",\n    data = _BUILD_DATA,\n    script = \"build\",\n)\n\nbun_script_test(\n    name = \"verify_build\",\n    data = _BUILD_DATA,\n    script = \"verify-build\",\n)\n\nbun_test(\n    name = \"bun_test\",\n    srcs = [\"tests/build-inputs.test.ts\"],\n    data = _TEST_DATA,\n)\n", "load(\"//bazel/bun:defs.bzl\", \"bun_script_test\", \"bun_test\")\n\n_BUILD_DATA = [\"//packages/pi-shared:srcs\", \"@example//:build\"]\n_TEST_DATA = [\"//packages/pi-shared:srcs\", \"@example//:test\"]\n_STEP_DATA = {\"verify_build\": _TEST_DATA}\n\nbun_script_test(\n    name = \"build\",\n    data = _BUILD_DATA,\n    script = \"build\",\n)\n\nbun_script_test(\n    name = \"verify_build\",\n    data = _STEP_DATA.get(\"verify_build\", _BUILD_DATA),\n    script = \"verify-build\",\n)\n\nbun_test(\n    name = \"bun_test\",\n    srcs = [\"tests/build-inputs.test.ts\"],\n    data = _TEST_DATA,\n)\n", true, 0},
			{"cost_alias_sh_test_env_update", "bazel/bun/defs.bzl", "load(\"@rules_shell//shell:sh_test.bzl\", \"sh_test\")\n\ndef _runner_test(name, env = None):\n    env = dict(env or {})\n    sh_test(name = name, srcs = [\"//bazel/bun:runner.sh\"], env = env)\n", "load(\"@rules_shell//shell:sh_test.bzl\", \"sh_test\")\n\ndef _runner_test(name, env = None):\n    env = dict(env or {})\n    env.update(CI = \"1\")\n    sh_test(name = name, srcs = [\"//bazel/bun:runner.sh\"], env = env)\n", true, 0},
			{"cost_alias_sh_test_opaque_origin_env_update", "bazel/bun/defs.bzl", "load(\"@example//:sh_test.bzl\", \"sh_test\")\n\ndef _runner_test(name, env = None):\n    env = dict(env or {})\n    sh_test(name = name, srcs = [\"//bazel/bun:runner.sh\"], env = env)\n", "load(\"@example//:sh_test.bzl\", \"sh_test\")\n\ndef _runner_test(name, env = None):\n    env = dict(env or {})\n    env.update(CI = \"1\")\n    sh_test(name = name, srcs = [\"//bazel/bun:runner.sh\"], env = env)\n", false, 5},
			{"cost_alias_sh_test_env_location", "bazel/bun/defs.bzl", "load(\"@rules_shell//shell:sh_test.bzl\", \"sh_test\")\n\ndef _runner_test(name, env = None):\n    env = dict(env or {})\n    sh_test(name = name, srcs = [\"//bazel/bun:runner.sh\"], env = env)\n", "load(\"@rules_shell//shell:sh_test.bzl\", \"sh_test\")\n\ndef _runner_test(name, env = None):\n    env = dict(env or {})\n    env.update(TOOL = \"$(rlocationpath //tools:go)\")\n    sh_test(name = name, srcs = [\"//bazel/bun:runner.sh\"], env = env)\n", false, 5},
			{"cost_alias_bun_env_inherit", "packages/claude-envoy/BUILD.bazel", bunBuild("//bazel/bun:defs.bzl"), strings.Replace(bunBuild("//bazel/bun:defs.bzl"), "    env = {\"LEGION_E2E\": \"1\"},\n", "    env = {\"LEGION_E2E\": \"1\"},\n    env_inherit = [\"HOME\"],\n", 1), true, 0},
			{"cost_alias_bun_env_inherit_opaque_origin", "packages/claude-envoy/BUILD.bazel", bunBuild("@example//:defs.bzl"), strings.Replace(bunBuild("@example//:defs.bzl"), "    env = {\"LEGION_E2E\": \"1\"},\n", "    env = {\"LEGION_E2E\": \"1\"},\n    env_inherit = [\"HOME\"],\n", 1), false, 24},
			{"cost_alias_bound_select_external", "packages/envoy/cmd/cipher-helper/BUILD.bazel", "load(\"//bazel/go:defs.bzl\", \"go_library\")\n\ngo_library(\n    name = \"cipher-helper_lib\",\n    deps = select({\n        \"@rules_go//go/platform:linux\": [\n            \"//packages/envoy/internal/redact\",\n        ],\n        \"//conditions:default\": [],\n    }),\n)\n", "load(\"//bazel/go:defs.bzl\", \"go_library\")\n\n_UNIX_DEPS = {\n    \"@rules_go//go/platform:linux\": [\"@org_golang_x_sys//unix\"],\n    \"//conditions:default\": [],\n}\n\ngo_library(\n    name = \"cipher-helper_lib\",\n    deps = select({\n        \"@rules_go//go/platform:linux\": [\n            \"//packages/envoy/internal/redact\",\n        ],\n        \"//conditions:default\": [],\n    }) + select(_UNIX_DEPS),\n)\n", true, 0},
			{"cost_alias_bound_select_carried_branch", "packages/envoy/cmd/cipher-helper/BUILD.bazel", "load(\"//bazel/go:defs.bzl\", \"go_library\")\n\ngo_library(\n    name = \"cipher-helper_lib\",\n    deps = select({\n        \"@rules_go//go/platform:linux\": [\n            \"//packages/envoy/internal/redact\",\n        ],\n        \"//conditions:default\": [],\n    }),\n)\n", "load(\"//bazel/go:defs.bzl\", \"go_library\")\n\n_UNIX_DEPS = {\n    \"@rules_go//go/platform:linux\": [\"//packages/envoy/internal/clock\"],\n    \"//conditions:default\": [],\n}\n\ngo_library(\n    name = \"cipher-helper_lib\",\n    deps = select({\n        \"@rules_go//go/platform:linux\": [\n            \"//packages/envoy/internal/redact\",\n        ],\n        \"//conditions:default\": [],\n    }) + select(_UNIX_DEPS),\n)\n", false, 15},
			{"cost_alias_bound_select_carried_key", "packages/envoy/cmd/cipher-helper/BUILD.bazel", "load(\"//bazel/go:defs.bzl\", \"go_library\")\n\ngo_library(\n    name = \"cipher-helper_lib\",\n    deps = select({\n        \"@rules_go//go/platform:linux\": [\n            \"//packages/envoy/internal/redact\",\n        ],\n        \"//conditions:default\": [],\n    }),\n)\n", "load(\"//bazel/go:defs.bzl\", \"go_library\")\n\n_UNIX_DEPS = {\n    \"//tools:custom_config\": [\"@org_golang_x_sys//unix\"],\n    \"//conditions:default\": [],\n}\n\ngo_library(\n    name = \"cipher-helper_lib\",\n    deps = select({\n        \"@rules_go//go/platform:linux\": [\n            \"//packages/envoy/internal/redact\",\n        ],\n        \"//conditions:default\": [],\n    }) + select(_UNIX_DEPS),\n)\n", false, 15},
			{"cost_alias_chained_macro_load", "bazel/go/defs.bzl", "load(\"@rules_go//go:def.bzl\", _go_test = \"go_test\")\n\ndef m5(name, data = [], **kwargs):\n    _go_test(name = name, data = data, **kwargs)\n\ndef m4(name, data = [], **kwargs):\n    m5(name, data = data, **kwargs)\n    m5(name, data = data, **kwargs)\n\ndef m3(name, data = [], **kwargs):\n    m4(name, data = data, **kwargs)\n    m4(name, data = data, **kwargs)\n\ndef m2(name, data = [], **kwargs):\n    m3(name, data = data, **kwargs)\n    m3(name, data = data, **kwargs)\n\ndef m1(name, data = [], **kwargs):\n    m2(name, data = data, **kwargs)\n    m2(name, data = data, **kwargs)\n", "load(\"@rules_go//go:def.bzl\", _go_binary = \"go_binary\", _go_test = \"go_test\")\n\ndef m5(name, data = [], **kwargs):\n    _go_test(name = name, data = data, **kwargs)\n\ndef m4(name, data = [], **kwargs):\n    m5(name, data = data, **kwargs)\n    m5(name, data = data, **kwargs)\n\ndef m3(name, data = [], **kwargs):\n    m4(name, data = data, **kwargs)\n    m4(name, data = data, **kwargs)\n\ndef m2(name, data = [], **kwargs):\n    m3(name, data = data, **kwargs)\n    m3(name, data = data, **kwargs)\n\ndef m1(name, data = [], **kwargs):\n    m2(name, data = data, **kwargs)\n    m2(name, data = data, **kwargs)\n", true, 0},
			{"lookup_occurrence_dead_fallback_drops_all", "packages/claude-envoy/BUILD.bazel", stepTable("", "_BUILD_DATA", "_PACKAGE"), stepTable("\n_STEP_DATA = {\"verify_build\": _PACKAGE}\n", "_STEP_DATA.get(\"verify_build\", _BUILD_DATA)", "_PACKAGE"), false, 21},
			{"lookup_occurrence_dead_fallback_unused_labels", "packages/claude-envoy/BUILD.bazel", stepTable("", "_BUILD_DATA", "_PACKAGE"), stepTable("\n_STEP_DATA = {\"verify_build\": _BUILD_DATA}\n", "_STEP_DATA.get(\"verify_build\", _TEST_DATA)", "_PACKAGE"), true, 0},
			{"lookup_occurrence_dead_fallback_prefix_drops_rest", "packages/claude-envoy/BUILD.bazel", stepTable("", "_BUILD_DATA", "_PACKAGE"), stepTable("\n_STEP_DATA = {\"verify_build\": [\"//:reads_claude_envoy_build\"]}\n", "_STEP_DATA.get(\"verify_build\", _BUILD_DATA)", "_PACKAGE"), false, 14},
			{"lookup_occurrence_dead_fallback_key_named_data", "packages/claude-envoy/BUILD.bazel", stepTable("", "_BUILD_DATA", "_PACKAGE"), stepTable("\n_STEP_DATA = {\"data\": _BUILD_DATA}\n", "_STEP_DATA.get(\"data\", _TEST_DATA)", "_PACKAGE"), true, 0},
			{"lookup_occurrence_missing_key_uses_fallback", "packages/claude-envoy/BUILD.bazel", stepTable("", "_BUILD_DATA", "_PACKAGE"), stepTable("\n_STEP_DATA = {\"other\": _TEST_DATA}\n", "_STEP_DATA.get(\"verify_build\", _BUILD_DATA)", "_PACKAGE"), true, 0},
			{"lookup_occurrence_missing_key_fallback_changes_labels", "packages/claude-envoy/BUILD.bazel", stepTable("", "_BUILD_DATA", "_PACKAGE"), stepTable("\n_STEP_DATA = {\"other\": _BUILD_DATA}\n", "_STEP_DATA.get(\"verify_build\", _TEST_DATA)", "_PACKAGE"), false, 16},
			{"lookup_occurrence_nonliteral_key_projects_values_and_fallback", "packages/claude-envoy/BUILD.bazel", stepTable("", "_BUILD_DATA", "_PACKAGE"), stepTable("\n_STEP_DATA = {\"verify_build\": _PACKAGE, \"other\": _TEST_DATA}\n", "_STEP_DATA.get(native.package_name(), _BUILD_DATA)", "_PACKAGE"), false, 16},
			{"lookup_occurrence_duplicate_removed", "packages/pi-legion/BUILD.bazel", dupLane("    \"//docs/site:concepts.md\",\n"), dupLane(""), false, 12},
			{"lookup_occurrence_duplicate_added", "packages/claude-envoy/BUILD.bazel", stepTable("", "_BUILD_DATA", "_PACKAGE"), strings.Replace(stepTable("", "_BUILD_DATA", "_PACKAGE"), "[\"//packages/contracts:api_documents\"]", "[\"//:reads_claude_envoy_build\", \"//packages/contracts:api_documents\"]", 1), false, 21},
			{"lookup_occurrence_order_swap", "packages/claude-envoy/BUILD.bazel", stepTable("", "_BUILD_DATA", "_PACKAGE"), strings.Replace(stepTable("", "_BUILD_DATA", "_PACKAGE"), "\"//:reads_claude_envoy_build\", \"//packages/pi-shared:srcs\"", "\"//packages/pi-shared:srcs\", \"//:reads_claude_envoy_build\"", 1), false, 14},
			{"lookup_occurrence_same_sequence_layout", "packages/claude-envoy/BUILD.bazel", stepTable("", "_BUILD_DATA", "_PACKAGE"), strings.Replace(stepTable("", "_BUILD_DATA", "_PACKAGE"), "_BUILD_DATA = [\"//:reads_claude_envoy_build\", \"//packages/pi-shared:srcs\"]", "_PART_A = [\"//:reads_claude_envoy_build\"]\n_PART_B = [\"//packages/pi-shared:srcs\"]\n_BUILD_DATA = _PART_A + _PART_B", 1), true, 0},
			{"lookup_occurrence_visibility_alias_or_clear", "bazel/go/defs.bzl", indexed(""), indexed("    requested = kwargs.get(\"visibility\") or []\n    requested.clear()\n"), false, 10},
			{"lookup_occurrence_env_alias_or_clear", "bazel/go/defs.bzl", indexed(""), indexed("    requested = kwargs.get(\"env\") or {}\n    requested.clear()\n"), true, 0},
			{"lookup_occurrence_data_alias_augmented_append", "bazel/go/defs.bzl", indexed(""), indexed("    files = kwargs.setdefault(\"data\", [])\n    files += [\"all_files\"]\n"), false, 10},
			{"lookup_occurrence_data_alias_augmented_outside", "bazel/go/defs.bzl", indexed(""), indexed("    files = kwargs.setdefault(\"data\", [])\n    files += [\"@example//:runtime\"]\n"), true, 0},
			{"lookup_occurrence_visibility_alias_augmented_append", "bazel/go/defs.bzl", indexed(""), indexed("    vis = kwargs.get(\"visibility\", [])\n    vis += [\"//visibility:public\"]\n"), false, 10},
			{"lookup_occurrence_nested_table_lint_data", "packages/claude-envoy/BUILD.bazel", stepTable("", "_BUILD_DATA", "_PACKAGE"), stepTable("\n_STEP_CONFIG = {\"lint\": {\"data\": _BUILD_DATA}}\n", "_BUILD_DATA", "_STEP_CONFIG[\"lint\"][\"data\"]"), false, 11},
			{"lookup_occurrence_nested_table_same_data", "packages/claude-envoy/BUILD.bazel", stepTable("", "_BUILD_DATA", "_PACKAGE"), stepTable("\n_STEP_CONFIG = {\"verify_build\": {\"data\": _BUILD_DATA}}\n", "_STEP_CONFIG[\"verify_build\"][\"data\"]", "_PACKAGE"), true, 0},
			{"lookup_occurrence_dict_constructor_same_data", "packages/claude-envoy/BUILD.bazel", stepTable("", "_BUILD_DATA", "_PACKAGE"), stepTable("\n_STEP_DATA = dict(verify_build = _BUILD_DATA)\n", "_STEP_DATA[\"verify_build\"]", "_PACKAGE"), true, 0},
			{"lookup_occurrence_dict_constructor_changes_data", "packages/claude-envoy/BUILD.bazel", stepTable("", "_BUILD_DATA", "_PACKAGE"), stepTable("\n_STEP_DATA = dict(verify_build = _TEST_DATA)\n", "_STEP_DATA[\"verify_build\"]", "_PACKAGE"), false, 16},
			{"lookup_occurrence_dict_constructor_dead_fallback", "packages/claude-envoy/BUILD.bazel", stepTable("", "_BUILD_DATA", "_PACKAGE"), stepTable("\n_STEP_DATA = dict(verify_build = _BUILD_DATA)\n", "_STEP_DATA.get(\"verify_build\", _TEST_DATA)", "_PACKAGE"), true, 0},
			{"lookup_occurrence_bound_default_selector_key", "packages/envoy/cmd/cipher-helper/BUILD.bazel", baseSelect, aliasedSelect("_DEFAULT", "//conditions:default"), true, 0},
			{"lookup_occurrence_bound_carried_selector_key", "packages/envoy/cmd/cipher-helper/BUILD.bazel", baseSelect, aliasedSelect("_CUSTOM", "//tools:custom_config"), false, 17},
			{"lookup_occurrence_cyclic_and_forwarded_keyword", "bazel/go/defs.bzl", "load(\"@rules_go//go:def.bzl\", _go_test = \"go_test\")\n\ndef a(name, **kwargs):\n    b(name = name, **kwargs)\n\ndef b(name, **kwargs):\n    if False:\n        a(name = name, **kwargs)\n    _go_test(name = name, **kwargs)\n\ndef c(name, **kwargs):\n    a(name = name, env_inherit = [\"HOME\"], **kwargs)\n", "load(\"@rules_go//go:def.bzl\", _go_binary = \"go_binary\", _go_test = \"go_test\")\n\ndef a(name, **kwargs):\n    b(name = name, **kwargs)\n\ndef b(name, **kwargs):\n    if False:\n        a(name = name, **kwargs)\n    _go_test(name = name, **kwargs)\n\ndef c(name, **kwargs):\n    a(name = name, env_inherit = [\"HOME\", \"TMPDIR\"], **kwargs)\n", true, 0},
			{"mutation_flow_dict_merge_removes_data", "packages/claude-envoy/BUILD.bazel", stepTable("", "_BUILD_DATA", "_BUILD_DATA"), stepTable("\n_BUILD_STEPS = {\"lint\": _BUILD_DATA}\n_STEP_DATA = dict(_BUILD_STEPS, verify_build = _PACKAGE)\n", "_STEP_DATA[\"verify_build\"]", "_STEP_DATA[\"lint\"]"), false, 22},
			{"mutation_flow_dict_merge_dead_fallback_preserves_data", "packages/claude-envoy/BUILD.bazel", stepTable("", "_BUILD_DATA", "_BUILD_DATA"), stepTable("\n_BUILD_STEPS = {\"lint\": _BUILD_DATA, \"verify_build\": _PACKAGE}\n_STEP_DATA = dict(_BUILD_STEPS, verify_build = _BUILD_DATA)\n", "_STEP_DATA.get(\"verify_build\", _TEST_DATA)", "_STEP_DATA[\"lint\"]"), true, 0},
			{"mutation_flow_literal_union_last_write_removes_data", "packages/claude-envoy/BUILD.bazel", stepTable("", "_BUILD_DATA", "_BUILD_DATA"), stepTable("\n_BUILD_STEPS = {\"lint\": _BUILD_DATA, \"verify_build\": _BUILD_DATA}\n_STEP_DATA = _BUILD_STEPS | {\"verify_build\": _PACKAGE}\n", "_STEP_DATA[\"verify_build\"]", "_STEP_DATA[\"lint\"]"), false, 22},
			{"mutation_flow_literal_union_last_write_preserves_data", "packages/claude-envoy/BUILD.bazel", stepTable("", "_BUILD_DATA", "_BUILD_DATA"), stepTable("\n_BUILD_STEPS = {\"lint\": _BUILD_DATA, \"verify_build\": _PACKAGE}\n_STEP_DATA = _BUILD_STEPS | {\"verify_build\": _BUILD_DATA}\n", "_STEP_DATA.get(\"verify_build\", _TEST_DATA)", "_STEP_DATA[\"lint\"]"), true, 0},
			{"mutation_flow_nested_merged_lookup_retains_label_role", "packages/claude-envoy/BUILD.bazel", stepTable("", "_BUILD_DATA", "_PACKAGE"), stepTable("\n_SHARED_STEPS = {\"lint\": {\"data\": _BUILD_DATA}}\n_STEP_CONFIG = dict(_SHARED_STEPS, typecheck = {\"data\": _TEST_DATA})\n", "_BUILD_DATA", "_STEP_CONFIG[\"lint\"][\"data\"]"), false, 12},
			{"mutation_flow_nested_unresolved_selector_retains_label_role", "packages/claude-envoy/BUILD.bazel", stepTable("", "_BUILD_DATA", "_PACKAGE"), stepTable("\n_STEP_CONFIG = {\"packages/claude-envoy\": {\"data\": _BUILD_DATA}}\n", "_BUILD_DATA", "_STEP_CONFIG[native.package_name()][\"data\"]"), false, 11},
			{"mutation_flow_nested_unresolved_outside_data", "packages/claude-envoy/BUILD.bazel", stepTable("", "_BUILD_DATA", "_PACKAGE"), stepTable("\n_STEP_CONFIG = {\"packages/claude-envoy\": {\"data\": [\"@example//:lint_inputs\"]}}\n", "_BUILD_DATA", "_STEP_CONFIG[native.package_name()][\"data\"]"), true, 0},
			{"mutation_flow_pop_invalidates_later_get", "packages/claude-envoy/BUILD.bazel", stepTable("", "_BUILD_DATA", "_BUILD_DATA"), stepTable("\n_STEP_DATA = {\"verify_build\": _BUILD_DATA}\n", "_STEP_DATA.get(\"verify_build\", _PACKAGE)", "_STEP_DATA.pop(\"verify_build\")"), false, 21},
			{"mutation_flow_get_preserves_later_get", "packages/claude-envoy/BUILD.bazel", stepTable("", "_BUILD_DATA", "_BUILD_DATA"), stepTable("\n_STEP_DATA = {\"verify_build\": _BUILD_DATA}\n", "_STEP_DATA.get(\"verify_build\", _PACKAGE)", "_STEP_DATA.get(\"verify_build\", _PACKAGE)"), true, 0},
			{"mutation_flow_pop_other_key_preserves_later_get", "packages/claude-envoy/BUILD.bazel", stepTable("", "_BUILD_DATA", "_BUILD_DATA"), stepTable("\n_STEP_DATA = {\"lint\": _BUILD_DATA, \"verify_build\": _BUILD_DATA}\n", "_STEP_DATA.get(\"verify_build\", _PACKAGE)", "_STEP_DATA.pop(\"lint\")"), true, 0},
			{"mutation_flow_get_before_pop_preserves_data", "packages/claude-envoy/BUILD.bazel", stepTable("", "_BUILD_DATA", "_BUILD_DATA"), stepTable("\n_STEP_DATA = {\"verify_build\": _BUILD_DATA}\n", "_STEP_DATA.pop(\"verify_build\")", "_STEP_DATA.get(\"verify_build\", _PACKAGE)"), true, 0},
			{"mutation_flow_alias_pop_invalidates_original", "packages/claude-envoy/BUILD.bazel", stepTable("", "_BUILD_DATA", "_BUILD_DATA"), stepTable("\n_STEP_DATA = {\"verify_build\": _BUILD_DATA}\n_STEP_ALIAS = _STEP_DATA\n", "_STEP_DATA.get(\"verify_build\", _PACKAGE)", "_STEP_ALIAS.pop(\"verify_build\")"), false, 22},
			{"mutation_flow_dict_copy_pop_preserves_original", "packages/claude-envoy/BUILD.bazel", stepTable("", "_BUILD_DATA", "_BUILD_DATA"), stepTable("\n_STEP_DATA = {\"verify_build\": _BUILD_DATA}\n_STEP_ALIAS = dict(_STEP_DATA)\n", "_STEP_DATA.get(\"verify_build\", _PACKAGE)", "_STEP_ALIAS.pop(\"verify_build\")"), true, 0},
			{"mutation_flow_saved_lookup_survives_later_pop", "packages/claude-envoy/BUILD.bazel", stepTable("", "_BUILD_DATA", "_BUILD_DATA"), stepTable("\n_STEP_DATA = {\"verify_build\": _BUILD_DATA}\n_SAVED_DATA = _STEP_DATA.get(\"verify_build\", _PACKAGE)\n", "_SAVED_DATA", "_STEP_DATA.pop(\"verify_build\")"), true, 0},
			{"mutation_flow_bound_field_augmented_data", "bazel/go/defs.bzl", indexed(""), indexed("    field = \"data\"\n    if field not in kwargs:\n        kwargs[field] = []\n    kwargs[field] += [\"all_files\"]\n"), false, 12},
			{"mutation_flow_literal_field_augmented_data", "bazel/go/defs.bzl", indexed(""), indexed("    if \"data\" not in kwargs:\n        kwargs[\"data\"] = []\n    kwargs[\"data\"] += [\"all_files\"]\n"), false, 11},
			{"mutation_flow_bound_field_augmented_outside_data", "bazel/go/defs.bzl", indexed(""), indexed("    field = \"data\"\n    if field not in kwargs:\n        kwargs[field] = []\n    kwargs[field] += [\"@example//:runtime\"]\n"), true, 0},
			{"mutation_flow_bound_field_augmented_tags", "bazel/go/defs.bzl", indexed(""), indexed("    field = \"tags\"\n    if field not in kwargs:\n        kwargs[field] = []\n    kwargs[field] += [\"uses-bun\"]\n"), true, 0},
			{"mutation_flow_bound_field_union_visibility", "bazel/go/defs.bzl", indexed(""), indexed("    field = \"visibility\"\n    if field not in kwargs:\n        kwargs |= {field: []}\n"), false, 11},
			{"mutation_flow_literal_field_union_visibility", "bazel/go/defs.bzl", indexed(""), indexed("    if \"visibility\" not in kwargs:\n        kwargs |= {\"visibility\": []}\n"), false, 10},
			{"mutation_flow_bound_field_union_env", "bazel/go/defs.bzl", indexed(""), indexed("    field = \"env\"\n    if field not in kwargs:\n        kwargs |= {field: {\"deps\": \"clock\"}}\n"), true, 0},
			{"mutation_flow_reassigned_data_alias_to_tags", "bazel/go/defs.bzl", indexed(""), indexed("    values = kwargs.setdefault(\"data\", [])\n    values += [\"@bun//:bun\"]\n    values = kwargs.setdefault(\"tags\", [])\n    values += [\"uses-bun\"]\n"), true, 0},
			{"mutation_flow_carried_data_before_alias_reassignment", "bazel/go/defs.bzl", indexed(""), indexed("    values = kwargs.setdefault(\"data\", [])\n    values += [\"all_files\"]\n    values = kwargs.setdefault(\"tags\", [])\n    values += [\"uses-bun\"]\n"), false, 10},
			{"mutation_flow_bound_external_select_key_preserves_owner", "packages/envoy/cmd/cipher-helper/BUILD.bazel", baseSelect, strings.Replace(strings.Replace(baseSelect, "\n\ngo_library(", "\n\n_LINUX = \"@rules_go//go/platform:linux\"\n\ngo_library(", 1), "\"@rules_go//go/platform:linux\":", "_LINUX:", 1), true, 0},
			{"mutation_flow_bound_carried_select_key_changes_owner", "packages/envoy/cmd/cipher-helper/BUILD.bazel", baseSelect, strings.Replace(strings.Replace(baseSelect, "\n\ngo_library(", "\n\n_LINUX = \"//tools:custom_config\"\n\ngo_library(", 1), "\"@rules_go//go/platform:linux\":", "_LINUX:", 1), false, 8},
			{"mutation_flow_conditional_visibility_alias_clear", "bazel/go/defs.bzl", indexed(""), indexed("    requested = kwargs[\"visibility\"] if \"visibility\" in kwargs else []\n    requested.clear()\n"), false, 10},
			{"mutation_flow_conditional_env_alias_clear", "bazel/go/defs.bzl", indexed(""), indexed("    requested = kwargs[\"env\"] if \"env\" in kwargs else {}\n    requested.clear()\n"), true, 0},
			{"container_state_list_pop_removes_label", "bazel/go/defs.bzl", pinsTest(""), pinsBound("    pins.pop()\n"), false, 9},
			{"container_state_list_pop_index_removes_label", "bazel/go/defs.bzl", pinsTest(""), pinsBound("    pins.pop(0)\n"), false, 9},
			{"container_state_list_clear_removes_label", "bazel/go/defs.bzl", pinsTest(""), pinsBound("    pins.clear()\n"), false, 9},
			{"container_state_list_remove_removes_label", "bazel/go/defs.bzl", pinsTest(""), pinsBound("    pins.remove(\"//:bazel_pins\")\n"), false, 9},
			{"container_state_list_no_mutation_allows", "bazel/go/defs.bzl", pinsTest(""), pinsBound(""), true, 0},
			{"container_state_list_copy_pop_preserves_original", "bazel/go/defs.bzl", pinsTest(""), pinsBound("    copied = list(pins)\n    copied.pop()\n"), true, 0},
			{"container_state_list_alias_pop_removes_label", "bazel/go/defs.bzl", pinsTest(""), pinsBound("    alias = pins\n    alias.pop()\n"), false, 9},
			{"container_state_list_outside_pop_allows", "bazel/go/defs.bzl", pinsTest(""), strings.Replace(pinsTest("    extra = [\"@example//:outside\"]\n    extra.pop()\n"), "[\":all_files\", \"//:bazel_pins\"]", "[\":all_files\", \"//:bazel_pins\"] + extra", 1), true, 0},
			{"container_state_shared_build_data_pop", "packages/claude-envoy/BUILD.bazel", strings.Replace(stepTable("", "_BUILD_DATA", "_PACKAGE"), "_BUILD_DATA = [", "_BUILD_DATA = _PACKAGE + [", 1), strings.Replace(stepTable("\n_BUILD_DATA.pop()\n", "_BUILD_DATA", "_PACKAGE"), "_BUILD_DATA = [", "_BUILD_DATA = _PACKAGE + [", 1), false, 14},
			{"container_state_lookup_list_alias_pop", "packages/claude-envoy/BUILD.bazel", strings.Replace(stepTable("", "_BUILD_DATA", "_PACKAGE"), "_BUILD_DATA = [", "_BUILD_DATA = _PACKAGE + [", 1), strings.Replace(stepTable("\n_STEP_DATA = {\"verify_build\": _BUILD_DATA}\n_SAVED_DATA = _STEP_DATA[\"verify_build\"]\n_SAVED_DATA.pop()\n", "_STEP_DATA[\"verify_build\"]", "_PACKAGE"), "_BUILD_DATA = [", "_BUILD_DATA = _PACKAGE + [", 1), false, 14},
			{"container_state_list_pop_after_consumer_preserves_earlier", "packages/claude-envoy/BUILD.bazel", stepTable("", "_BUILD_DATA", "_PACKAGE"), stepTable("\n_EXTRA = [\"//:reads_claude_envoy_build\", \"//packages/pi-shared:srcs\"]\n", "_EXTRA", "_PACKAGE") + "\n_EXTRA.pop()\n", true, 0},
			{"container_state_later_module_constant_bare_data", "bazel/go/defs.bzl", indexed(""), indexed("    if \"data\" not in kwargs:\n        kwargs[\"data\"] = _BINARY_DATA\n") + "\n_BINARY_DATA = [\"all_files\"]\n", false, 10},
			{"container_state_later_module_constant_outside_allows", "bazel/go/defs.bzl", indexed(""), indexed("    if \"data\" not in kwargs:\n        kwargs[\"data\"] = _BINARY_DATA\n") + "\n_BINARY_DATA = [\"@example//:runtime\"]\n", true, 0},
			{"container_state_dict_copy_after_argument_pop", "packages/claude-envoy/BUILD.bazel", stepTable("", "_BUILD_DATA", "_BUILD_DATA"), stepTable("\n_BUILD_STEPS = {\"lint\": _BUILD_DATA}\n_STEP_DATA = dict(_BUILD_STEPS, verify_build = _BUILD_STEPS.pop(\"lint\"))\n", "_STEP_DATA[\"verify_build\"]", "_STEP_DATA.get(\"lint\", _PACKAGE)"), false, 16},
			{"container_state_dict_copy_after_argument_get_allows", "packages/claude-envoy/BUILD.bazel", stepTable("", "_BUILD_DATA", "_BUILD_DATA"), stepTable("\n_BUILD_STEPS = {\"lint\": _BUILD_DATA}\n_STEP_DATA = dict(_BUILD_STEPS, verify_build = _BUILD_STEPS.get(\"lint\", _PACKAGE))\n", "_STEP_DATA[\"verify_build\"]", "_STEP_DATA.get(\"lint\", _PACKAGE)"), true, 0},
			{"container_state_select_union_overwrites_carried_branch", "packages/envoy/cmd/cipher-helper/BUILD.bazel", baseSelect, strings.Replace(strings.Replace(baseSelect, "\n\ngo_library(", "\n\n_PLATFORM_OVERRIDES = {\"@rules_go//go/platform:linux\": []}\n\ngo_library(", 1), "    }),", "    } | _PLATFORM_OVERRIDES),", 1), false, 9},
			{"container_state_select_union_preserves_same_branch", "packages/envoy/cmd/cipher-helper/BUILD.bazel", baseSelect, strings.Replace(strings.Replace(strings.Replace(baseSelect, "\n\ngo_library(", "\n\n_PLATFORM_OVERRIDES = {\"@rules_go//go/platform:linux\": [\"//packages/envoy/internal/redact\"]}\n\ngo_library(", 1), "            \"//packages/envoy/internal/redact\",\n", "", 1), "    }),", "    } | _PLATFORM_OVERRIDES),", 1), true, 0},
			{"container_state_select_union_adds_outside_branch", "packages/envoy/cmd/cipher-helper/BUILD.bazel", baseSelect, strings.Replace(strings.Replace(baseSelect, "\n\ngo_library(", "\n\n_PLATFORM_OVERRIDES = {\"@rules_go//go/platform:darwin\": [\"@org_golang_x_sys//unix\"]}\n\ngo_library(", 1), "    }),", "    } | _PLATFORM_OVERRIDES),", 1), true, 0},
			{"container_state_table_derived_field_key_bare_data", "bazel/go/defs.bzl", indexed(""), load + "\n_RUNTIME_FIELDS = {\"go_library\": \"data\", \"go_binary\": \"tags\"}\n\ndef go_library(**kwargs):\n    field = _RUNTIME_FIELDS[\"go_library\"]\n    if field not in kwargs:\n        kwargs[field] = []\n    kwargs[field] += [\"all_files\"]\n    _go_library(**kwargs)\n", false, 14},
			{"container_state_table_derived_field_key_tags_allows", "bazel/go/defs.bzl", indexed(""), load + "\n_RUNTIME_FIELDS = {\"go_library\": \"data\", \"go_binary\": \"tags\"}\n\ndef go_library(**kwargs):\n    field = _RUNTIME_FIELDS[\"go_binary\"]\n    if field not in kwargs:\n        kwargs[field] = []\n    kwargs[field] += [\"uses-bun\"]\n    _go_library(**kwargs)\n", true, 0},
			{"container_state_table_derived_select_key_preserves_owner", "packages/envoy/cmd/cipher-helper/BUILD.bazel", baseSelect, strings.Replace(strings.Replace(baseSelect, "\n\ngo_library(", "\n\n_PLATFORMS = {\"linux\": \"@rules_go//go/platform:linux\"}\n\ngo_library(", 1), "\"@rules_go//go/platform:linux\":", "_PLATFORMS[\"linux\"]:", 1), true, 0},
			{"container_state_table_derived_select_key_carried_refuses", "packages/envoy/cmd/cipher-helper/BUILD.bazel", baseSelect, strings.Replace(strings.Replace(baseSelect, "\n\ngo_library(", "\n\n_PLATFORMS = {\"linux\": \"//tools:custom_config\"}\n\ngo_library(", 1), "\"@rules_go//go/platform:linux\":", "_PLATFORMS[\"linux\"]:", 1), false, 8},
			{"container_state_indexed_dict_union_preserves_data", "packages/claude-envoy/BUILD.bazel", stepTable("", "_BUILD_DATA", "_PACKAGE"), stepTable("\n_STEP_CONFIG = {\"verify_build\": {\"data\": _PACKAGE}}\n_STEP_CONFIG[\"verify_build\"] |= {\"data\": _BUILD_DATA}\n", "_STEP_CONFIG[\"verify_build\"][\"data\"]", "_PACKAGE"), true, 0},
			{"container_state_indexed_dict_union_removes_data", "packages/claude-envoy/BUILD.bazel", stepTable("", "_BUILD_DATA", "_PACKAGE"), stepTable("\n_STEP_CONFIG = {\"verify_build\": {\"data\": _BUILD_DATA}}\n_STEP_CONFIG[\"verify_build\"] |= {\"data\": _PACKAGE}\n", "_STEP_CONFIG[\"verify_build\"][\"data\"]", "_PACKAGE"), false, 22},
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
				if got := len(problems) == 0; got != tc.allowed {
					t.Fatalf("patch allowed = %v, want %v; problems: %v\n%s", got, tc.allowed, problems, diff)
				}
				if !tc.allowed && !slices.ContainsFunc(problems, func(problem string) bool {
					return strings.Contains(problem, fmt.Sprintf("%s:%d: ", tc.file, tc.line)) && (tc.name == "whole_file_parse_failure" || strings.Contains(problem, " changes protected "))
				}) {
					t.Errorf("protected change must name a protected item at %s:%d; problems: %v", tc.file, tc.line, problems)
				}
			})
		}
		t.Run("structural", func(t *testing.T) {
			const file = "helper.go"
			dir := testrepo.Init(t, map[string]string{file: "package helper\n\nvar n = 1\n"})
			testrepo.Write(t, dir, map[string]string{file: "package helper\n\nvar n = 2\n"})
			full := testrepo.Git(t, dir, "diff", "--full-index", "--no-ext-diff", "--no-renames", "--unified=1000000") + "\n"
			body := strings.SplitAfter(full, "\n")
			for _, tc := range []struct{ name, diff string }{
				{"mode", strings.Replace(full, "\nindex ", "\nold mode 100644\nnew mode 100755\nindex ", 1)},
				{"rename", strings.Replace(full, "\nindex ", "\nsimilarity index 90%\nrename from helper.go\nrename to moved.go\nindex ", 1)},
				{"copy", strings.Replace(full, "\nindex ", "\nsimilarity index 90%\ncopy from helper.go\ncopy to copied.go\nindex ", 1)},
				{"new_file", strings.Replace(full, "\nindex ", "\nnew file mode 100644\nindex ", 1)},
				{"deleted_file", strings.Replace(full, "\nindex ", "\ndeleted file mode 100644\nindex ", 1)},
				{"symlink", strings.Replace(full, " 100644\n", " 120000\n", 1)},
				{"unsupported_kind", strings.ReplaceAll(full, file, "notes.txt")},
				{"missing_index", body[0] + strings.Join(body[2:], "")},
				{"abbreviated_index", strings.Replace(full, body[1], "index 1234567..89abcde 100644\n", 1)},
				{"duplicate_index", strings.Replace(full, body[1], body[1]+body[1], 1)},
				{"hash_mismatch", strings.Replace(full, "+var n = 2", "+var n = 3", 1)},
				{"context_tampered", strings.Replace(full, " package helper", " package other", 1)},
				{"missing_final_patch_newline", strings.TrimSuffix(full, "\n")},
				{"truncated_hunk", full[:strings.LastIndex(strings.TrimSuffix(full, "\n"), "\n")+1]},
				{"missing_context", strings.Replace(full, " package helper\n", "", 1)},
				{"partial_hunk", testrepo.Git(t, dir, "diff", "--full-index", "--unified=0") + "\n"},
				{"malformed_count", strings.Replace(full, "@@ -1,3 +1,3 @@", "@@ -1,4 +1,3 @@", 1)},
				{"malformed_header", strings.Replace(full, "--- a/helper.go", "--- a/other.go", 1)},
				{"extra_header", strings.Replace(full, "+++ b/helper.go\n", "+++ b/helper.go\nunsupported header\n", 1)},
				{"misplaced_newline_marker", strings.Replace(full, "@@ -1,3 +1,3 @@\n", "@@ -1,3 +1,3 @@\n\\ No newline at end of file\n", 1)},
				{"repeated_path", full + full},
			} {
				t.Run(tc.name, func(t *testing.T) {
					problems := nativeClockPatchProblems(tc.diff)
					if len(problems) == 0 {
						t.Fatalf("malformed patch accepted:\n%s", tc.diff)
					}
					want := file + ":1:"
					if tc.name == "unsupported_kind" {
						want = "notes.txt:1:"
					}
					if tc.name == "missing_final_patch_newline" {
						want = "patch:1:"
					}
					if !slices.ContainsFunc(problems, func(problem string) bool { return strings.Contains(problem, want) }) {
						t.Errorf("refusal must identify %s; problems: %v", want, problems)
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
