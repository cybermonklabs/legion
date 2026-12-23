//go:build nativeclock

package main

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/moves/internal/manifest"
	"github.com/sjawhar/legion/tools/moves/internal/testrepo"
	"golang.org/x/mod/modfile"
)

// TestNativeClockBuild compiles the complete moved clock closure and every native-query
// importer, including the infra SDK. Only .github/scripts/prove-carry-native-clock.sh supplies its
// receipt setup.
func TestNativeClockBuild(t *testing.T) {
	out := os.Getenv("CARRY_NATIVE_CLOCK_OUTPUTS")
	tools := os.Getenv("CARRY_NATIVE_CLOCK_TOOLS")
	// Each missing required input is named, and none skips. The unit's missing-prerequisite
	// controls run this stage with exactly one input absent, before any build, and require
	// that input's name alone.
	var missing []string
	for _, name := range []string{"git", "go", "bazel", "buildozer", "buildifier"} {
		if _, err := exec.LookPath(name); err != nil {
			missing = append(missing, "native clock requires "+name+" on PATH")
		}
	}
	if os.Getenv(bazelGraphSource) == "" {
		missing = append(missing, "native clock requires LEGION_TEST_BAZEL_GRAPH: fixture source is not set")
	}
	runnerRC, cachePolicy, err := nativeClockCacheConfiguration()
	if err != nil {
		missing = append(missing, "native clock requires cache configuration: "+err.Error())
	}
	outputRoot := os.Getenv("CARRY_NATIVE_CLOCK_OUTPUT_ROOT")
	if out == "" || tools == "" || outputRoot == "" || os.Getenv("CARRY_NATIVE_CLOCK_RECORDER") == "" || os.Getenv("CARRY_NATIVE_CLOCK_POLICY") == "" {
		missing = append(missing, "native clock requires .github/scripts/prove-carry-native-clock.sh's receipt setup")
	}
	for _, message := range missing {
		t.Error(message)
	}
	if len(missing) > 0 {
		t.FailNow()
	}
	nativeClockWrite(t, filepath.Join(out, "runner-bazelrc.sha256"),
		[]byte(fmt.Sprintf("%x  %s\n", sha256.Sum256(runnerRC), filepath.Join(os.Getenv("HOME"), ".bazelrc"))))
	nativeClockWrite(t, filepath.Join(out, "cache-policy.txt"), []byte(cachePolicy))

	c := newNative(t)
	// newNative builds the CLI from this test's source directory. Record that binary before
	// routing CLI calls through the same child recorder as its native tools.
	c.tool(t, "go", "version", "-m", c.bin)
	c.tool(t, "sha256sum", c.bin)
	nativeClockWrite(t, filepath.Join(tools, "legion-carry"), []byte(c.bin+"\n"))
	c.bin = os.Getenv("CARRY_NATIVE_CLOCK_RECORDER")
	c.started = true // every Bazel server cleaned here belongs to this fixture, never the outer unit
	t.Cleanup(func() { nativeClockSnapshot(t, c, out, "final") })
	nativeClockSnapshot(t, c, out, "source")
	// The launcher selects Bazel from the frozen fixture's own .bazelversion. Record that
	// selected backend's release and install identity, and refuse any other release.
	c.tool(t, "bazel", "version")
	code, backend, stderr := c.bazel("info", "release", "install_base", "output_base", "repository_cache")
	if code != 0 {
		t.Fatalf("bazel info release install_base output_base repository_cache in the fixture: exit %d\n%s", code, tail(stderr))
	}
	nativeClockWrite(t, filepath.Join(out, "native-bazel.txt"), []byte(backend))
	pinned := strings.TrimSpace(testrepo.Read(t, c.dir, ".bazelversion"))
	if !slices.Contains(strings.Split(backend, "\n"), "release: release "+pinned) {
		t.Fatalf("the native Bazel backend is not the fixture's .bazelversion %s:\n%s", pinned, backend)
	}
	info := map[string]string{}
	for line := range strings.Lines(backend) {
		if key, value, ok := strings.Cut(strings.TrimSuffix(line, "\n"), ": "); ok {
			info[key] = value
		}
	}
	// The script's cleanup removes its scratch directory on every exit, and the nested output
	// root with it, only while each nested server keeps its output base under that root.
	nestedRoot, nestedBase := nativeClockResolved(outputRoot), nativeClockResolved(info["output_base"])
	if !strings.HasPrefix(nestedBase, nestedRoot+string(filepath.Separator)) {
		t.Fatalf("the nested Bazel's output base %q is not under CARRY_NATIVE_CLOCK_OUTPUT_ROOT %s:\n%s", nestedBase, nestedRoot, backend)
	}
	// The fixture's repositories come from the runner's repository cache, so its home rc must
	// apply beside the policy rc.
	want := nativeClockResolved(strings.TrimSuffix(strings.TrimPrefix(cachePolicy, "common --repository_cache="), "\n"))
	if got := nativeClockResolved(info["repository_cache"]); got != want {
		t.Fatalf("the nested Bazel's repository cache %q is not the runner's %s:\n%s", got, want, backend)
	}
	// Read Bazelisk's version/platform-to-content mapping, the same standard download cache
	// setup-bazel fills. This identity belongs to the fixture-selected version, not the outer
	// checkout's backend. Bazelisk remains responsible for acquiring the selected release.
	machine := runtime.GOARCH
	if machine == "amd64" {
		machine = "x86_64"
	}
	metadataPath := filepath.Join(os.Getenv("BAZELISK_HOME"), "downloads", "metadata", "bazelbuild", "bazel-"+pinned+"-"+runtime.GOOS+"-"+machine)
	metadata, err := os.ReadFile(metadataPath)
	if err != nil {
		t.Fatalf("read the selected native Bazel backend identity: %v", err)
	}
	digest := strings.TrimSpace(string(metadata))
	if len(digest) != 64 || strings.Trim(digest, "0123456789abcdef") != "" {
		t.Fatalf("the native Bazel download metadata holds no SHA256: %s", metadataPath)
	}
	backendBinary := filepath.Join(os.Getenv("BAZELISK_HOME"), "downloads", "sha256", digest, "bin", "bazel")
	code, backendHash, stderr := nativeRun(c.dir, "sha256sum", backendBinary)
	if code != 0 || !strings.HasPrefix(backendHash, digest+" ") {
		t.Fatalf("the selected native Bazel backend does not match its download identity: exit %d\n%s%s", code, backendHash, stderr)
	}
	nativeClockWrite(t, filepath.Join(out, "native-bazel.sha256"), []byte(backendHash))
	nativeClockWrite(t, filepath.Join(out, "native-bazel-metadata.txt"), []byte(metadataPath+"\n"+digest+"\n"+backendBinary+"\n"))
	if got := testrepo.Git(t, c.dir, "rev-parse", "HEAD", "HEAD^{tree}"); got != bazelGraph+"\nc087f3433b31a19255e02bfdd625106ca2c80292" {
		t.Fatalf("fixture is not the complete pinned tree: %s", got)
	}
	c.requireGazelleClean(t)
	// As the frozen proof made the root: rootModule without format applies the kind-only map
	// and records the full-index configuration diff over it. The root itself is the composed
	// module_merge and patch map, with no bazel_format, applied once by the CLI to the kind-only
	// map's commit, and it must equal the kind output plus that recorded diff.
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
	nativeClockSnapshot(t, c, out, "root-module-input")
	patchCLI(t, c.dir, c.bin, 0, "apply", "-C", c.dir, root.ID)
	rootOutput := testrepo.Commit(t, c.dir, nil, nil, "root module (legion-carry apply)")
	if code, stat, stderr := nativeRun(c.dir, "git", "diff", "--stat", "--exit-code", prepared, rootOutput, "--", ".", ":(exclude)"+manifest.RegistryDir); code != 0 {
		t.Fatalf("the composed CLI root differs from the kind output plus its recorded diff: exit %d\n%s%s", code, stat, stderr)
	}
	nativeClockSnapshot(t, c, out, "root-module")
	c.requireGazelleClean(t)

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
	nativeClockSnapshot(t, c, out, "move-input")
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

	// The original native method: one-deep reverse dependencies union changed Go directories,
	// excluding moved packages, then all go_library/go_test/go_binary rules in those packages.
	patterns := nativeClockPatterns(moved)
	rdeps := nativeClockQuery(t, c, "rdeps(//..., set("+strings.Join(patterns, " ")+"), 1)")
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
	var importers []string
	for dir := range dirs {
		if !slices.Contains(moved, dir) {
			importers = append(importers, dir)
		}
	}
	slices.Sort(importers)
	// Measurement branch only: build one shard of the importer packages.
	if expr := os.Getenv("CLOCK_SHARD_INCLUDE"); expr != "" {
		importers = slices.DeleteFunc(importers, func(p string) bool { return !regexp.MustCompile(expr).MatchString(p) })
	}
	if expr := os.Getenv("CLOCK_SHARD_EXCLUDE"); expr != "" {
		importers = slices.DeleteFunc(importers, regexp.MustCompile(expr).MatchString)
	}
	slices.Sort(emptied)
	changedDirs := slices.Sorted(maps.Keys(changed))
	nativeClockWrite(t, filepath.Join(out, "targets", "importer-rdeps.txt"), []byte(rdeps))
	nativeClockWrite(t, filepath.Join(out, "targets", "changed-go-directories.txt"), []byte(strings.Join(changedDirs, "\n")+"\n"))
	nativeClockWrite(t, filepath.Join(out, "targets", "emptied-go-directories.txt"), []byte(strings.Join(slices.Compact(emptied), "\n")+"\n"))
	nativeClockWrite(t, filepath.Join(out, "targets", "importer-packages.txt"), []byte(strings.Join(importers, "\n")+"\n"))
	if len(importers) == 0 {
		t.Fatal("incomplete derivation: the native query found no importer package of the moved packages")
	}
	// The sets are derived from this transformed tree; the frozen clock proof's counts on the same
	// pinned tree are a recorded baseline, kept beside each derived count and not a gate.
	type derivedGroup struct {
		Group              string         `json:"group"`
		Targets            int            `json:"targets"`
		TargetFile         string         `json:"target_file"`
		BEP                string         `json:"bep"`
		HistoricalBaseline int            `json:"historical_baseline"`
		Difference         int            `json:"difference_from_baseline"`
		ByPackage          map[string]int `json:"targets_by_package"`
	}
	derivation := struct {
		Note   string         `json:"note"`
		Groups []derivedGroup `json:"groups"`
	}{Note: "historical_baseline is the count the frozen clock proof recorded for the group on the same pinned tree (10 moved/model and 300 importer targets): context, not a gate. " +
		"targets_by_package with importer-rdeps.txt, changed-go-directories.txt and importer-packages.txt give each derived target's source, which explains any difference."}
	for _, group := range []struct {
		name     string
		pkgs     []string
		baseline int
	}{
		{"moved-and-model", append(slices.Clone(moved), model), 10},
		{"importers", importers, 300},
	} {
		targets := strings.Fields(nativeClockQuery(t, c, `kind("go_(library|test|binary) rule", set(`+strings.Join(nativeClockPatterns(group.pkgs), " ")+"))"))
		slices.Sort(targets)
		byPackage := map[string]int{}
		for _, pkg := range group.pkgs {
			byPackage[pkg] = 0
		}
		for _, label := range targets {
			pkg, _, _ := strings.Cut(strings.TrimPrefix(label, "//"), ":")
			byPackage[pkg]++
		}
		patternFile := filepath.Join(out, "targets", "clock-build-"+group.name+".txt")
		bep := filepath.Join(out, "clock-build-"+group.name+".bep.json")
		nativeClockWrite(t, patternFile, []byte(strings.Join(targets, "\n")+"\n"))
		derivation.Groups = append(derivation.Groups, derivedGroup{Group: group.name, Targets: len(targets),
			TargetFile: "targets/clock-build-" + group.name + ".txt", BEP: "clock-build-" + group.name + ".bep.json",
			HistoricalBaseline: group.baseline, Difference: len(targets) - group.baseline, ByPackage: byPackage})
		receipt, err := json.MarshalIndent(derivation, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		nativeClockWrite(t, filepath.Join(out, "targets", "derivation.json"), append(receipt, '\n'))
		if len(targets) == 0 {
			t.Fatalf("incomplete derivation: the native query gave %s no Go target", group.name)
		}
		if group.name == "moved-and-model" {
			for _, pkg := range group.pkgs {
				if byPackage[pkg] == 0 {
					t.Fatalf("incomplete derivation: %s has no Go target", pkg)
				}
			}
		}
		nativeClockSnapshot(t, c, out, "before-build-"+group.name)
		c.tool(t, "bazel", "build", "--keep_going", "--target_pattern_file="+patternFile, "--build_event_json_file="+bep)
		nativeClockSnapshot(t, c, out, "after-build-"+group.name)
		nativeClockRequireBuilt(t, bep, targets)
	}
	// Retain actual native SDK executable identities, selected against the fixture's own
	// module version and native platform, not the host tool's requested version alone.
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
	wantVersion := "go version go" + module.Go.Version + " " + runtime.GOOS + "/" + runtime.GOARCH
	seen := map[string]bool{}
	var selected []string
	for _, sdk := range sdks {
		resolved, err := filepath.EvalSymlinks(sdk)
		if err != nil {
			t.Fatal(err)
		}
		if seen[resolved] {
			continue
		}
		seen[resolved] = true
		nativeClockWrite(t, filepath.Join(tools, "native-go"), []byte(resolved+"\n"))
		code, version, stderr := nativeRun(c.dir, filepath.Join(filepath.Dir(c.bin), "native-go"), "version")
		if code != 0 {
			t.Fatalf("read native SDK %s: exit %d: %s", sdk, code, stderr)
		}
		c.tool(t, "go", "version", "-m", resolved)
		c.tool(t, "sha256sum", resolved)
		if strings.TrimSpace(version) == wantVersion {
			selected = append(selected, resolved)
		}
	}
	nativeClockWrite(t, filepath.Join(out, "native-sdk.txt"), []byte(strings.Join(selected, "\n")+"\n"))
	if len(selected) == 0 {
		t.Fatalf("no loaded native SDK matches the fixture's %s; inspected %q", wantVersion, sdks)
	}

	// Compare every moved package's names with a fresh native Gazelle generation, then restore
	// exactly the CLI output. Neither generated BUILD content nor native lock changes are hidden.
	for _, pkg := range moved {
		if err := os.Remove(filepath.Join(c.dir, pkg, "BUILD.bazel")); err != nil {
			t.Fatal(err)
		}
	}
	c.tool(t, "bazel", append([]string{"run", "//:gazelle", "--"}, moved...)...)
	for i, pkg := range moved {
		if got := lines(c.print(t, "//"+pkg+":all", "kind name"), "go_"); !slices.Equal(got, lines(names[i], "go_")) {
			t.Errorf("%s's names differ from fresh native Gazelle: %q", pkg, got)
		}
	}
	nativeClockSnapshot(t, c, out, "fresh-gazelle")
	c.tool(t, "git", append([]string{"restore", "--source=" + head, "--worktree", "--"}, nativeClockBuildFiles(moved)...)...)
	c.requireGazelleClean(t)
	nativeClockDiscover(t, c, out)
}

// nativeClockDiscover (discovery branch only) records every repository the scenario's Bazel
// fetched, with the definition `bazel mod show_repo` gives, and every Go module file the
// repositories downloaded.
func nativeClockDiscover(t *testing.T, c *nativeCheckout, out string) {
	code, base, stderr := c.bazel("info", "output_base")
	if code != 0 {
		t.Fatalf("output_base: %s", stderr)
	}
	external := filepath.Join(strings.TrimSpace(base), "external")
	entries, err := os.ReadDir(external)
	if err != nil {
		t.Fatal(err)
	}
	var repos []string
	for _, e := range entries {
		if e.IsDir() {
			repos = append(repos, "@@"+e.Name())
		}
	}
	nativeClockWrite(t, filepath.Join(out, "discover", "repos.txt"), []byte(strings.Join(repos, "\n")+"\n"))
	for i := 0; i < len(repos); i += 50 {
		end := min(i+50, len(repos))
		code, stdout, stderr := c.bazel(append([]string{"mod", "show_repo"}, repos[i:end]...)...)
		nativeClockWrite(t, filepath.Join(out, "discover", fmt.Sprintf("show_repo-%03d.txt", i)), []byte(fmt.Sprintf("exit %d\n%s\n--- stderr\n%s", code, stdout, stderr)))
	}
	var modules []string
	filepath.WalkDir(external, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.Type()&os.ModeSymlink != 0 {
			return nil
		}
		if !d.IsDir() && strings.Contains(p, "/cache/download/") && (strings.HasSuffix(p, ".zip") || strings.HasSuffix(p, ".mod")) {
			modules = append(modules, strings.TrimPrefix(p, external+"/"))
		}
		return nil
	})
	nativeClockWrite(t, filepath.Join(out, "discover", "module-files.txt"), []byte(strings.Join(modules, "\n")+"\n"))
	if gomodcache := os.Getenv("GOMODCACHE"); gomodcache != "" {
		var host []string
		filepath.WalkDir(filepath.Join(gomodcache, "cache", "download"), func(p string, d os.DirEntry, err error) error {
			if err == nil && !d.IsDir() && (strings.HasSuffix(p, ".zip") || strings.HasSuffix(p, ".mod")) {
				host = append(host, strings.TrimPrefix(p, gomodcache+"/"))
			}
			return nil
		})
		nativeClockWrite(t, filepath.Join(out, "discover", "host-module-files.txt"), []byte(strings.Join(host, "\n")+"\n"))
	}
}

// nativeClockCacheConfiguration reads the runner's own .bazelrc, which setup-bazel writes and the
// native Bazel commands read through the preserved HOME. It must give the shared repository cache
// by absolute path; setup-bazel sets no disk cache, and any remote-cache lines it adds reach the
// nested Bazel through the same file. It returns the file, for its hash, and that one line alone:
// a runner's .bazelrc may hold authentication options, so nothing else of it is published.
func nativeClockCacheConfiguration() ([]byte, string, error) {
	home := os.Getenv("HOME")
	if home == "" {
		return nil, "", fmt.Errorf("HOME is not set")
	}
	path := filepath.Join(home, ".bazelrc")
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, "", fmt.Errorf("%s must set common --repository_cache: %w", path, err)
	}
	for line := range strings.Lines(string(data)) {
		fields := strings.Fields(line)
		if len(fields) != 2 || fields[0] != "common" {
			continue
		}
		if value, ok := strings.CutPrefix(fields[1], "--repository_cache="); ok && filepath.IsAbs(value) {
			return data, "common " + fields[1] + "\n", nil
		}
	}
	return nil, "", fmt.Errorf("%s sets no common --repository_cache=<absolute path>", path)
}

// nativeClockResolved is p cleaned, with the symlinks of its longest existing prefix resolved:
// Bazel prints resolved paths, a configured path can pass through a symlink, and a directory
// Bazel has not made yet is no mismatch.
func nativeClockResolved(p string) string {
	if p == "" {
		return ""
	}
	p = filepath.Clean(p)
	for dir, rest := p, ""; ; dir, rest = filepath.Dir(dir), filepath.Join(filepath.Base(dir), rest) {
		if resolved, err := filepath.EvalSymlinks(dir); err == nil {
			return filepath.Join(resolved, rest)
		}
		if filepath.Dir(dir) == dir {
			return p
		}
	}
}

// nativeClockRequireBuilt fails unless the native build's own event stream reports each derived
// base target completed successfully with no aspect, so an absent target cannot pass.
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

func nativeClockMap(t *testing.T, c *nativeCheckout, out string, m manifest.Manifest) {
	t.Helper()
	for _, file := range append([]string{"manifest.json"}, m.Patches...) {
		data, err := os.ReadFile(filepath.Join(c.dir, manifest.RegistryDir, m.ID, file))
		if err != nil {
			t.Fatal(err)
		}
		nativeClockWrite(t, filepath.Join(out, "maps", m.ID, file), data)
	}
}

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
