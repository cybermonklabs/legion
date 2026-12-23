package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/moves/internal/check"
	"github.com/sjawhar/legion/tools/moves/internal/manifest"
	"github.com/sjawhar/legion/tools/moves/internal/testrepo"
)

// bazelGraph is the head of cybermonklabs/legion#6877, whose whole tree these tests move and
// carry: its .bazelversion and MODULE.bazel (Gazelle v0.54.0), its root BUILD.bazel with the
// `gazelle` target and its directives, its Bazel support under bazel/, and every BUILD.bazel
// Gazelle wrote for its Go packages. A test fetches the commit from the repository that
// bazelGraphSource names, and runs bazel, buildozer and buildifier from PATH, as the carry does.
const (
	bazelGraph       = "e1d913cca477f8dc94e99aa99fec09691b0d4e78"
	bazelGraphSource = "LEGION_TEST_BAZEL_GRAPH"
)

// nativeCheckout is a git checkout of bazelGraph, on branch main, for one test. Each bazel
// command it runs names outputBase, beside dir, which no rc can send elsewhere.
type nativeCheckout struct {
	dir, bin, outputBase string
	started              bool // a bazel command ran in dir
}

// newNative skips the test, naming what is missing and how to give it, unless bazel, buildozer
// and buildifier are on PATH and bazelGraphSource names a git repository, a directory or a URL,
// that holds bazelGraph. It builds legion-carry, keeps the machine's HOME, where Bazel keeps its
// caches and reads the user's .bazelrc, and fetches bazelGraph into the test's own directory. A
// cleanup stops the Bazel server a test command started there and removes its output base.
func newNative(t *testing.T) *nativeCheckout {
	t.Helper()
	source := os.Getenv(bazelGraphSource)
	var missing []string
	for _, tool := range []string{"bazel", "buildozer", "buildifier"} {
		if _, err := exec.LookPath(tool); err != nil {
			missing = append(missing, tool+" is not on PATH")
		}
	}
	if source == "" {
		missing = append(missing, bazelGraphSource+" is not set")
	}
	if len(missing) > 0 {
		t.Skipf("%s: this test carries the whole tree of cybermonklabs/legion#6877 (%s) with native Bazel; put bazel, buildozer and buildifier on PATH and set %s to a git repository or URL that holds that commit, as tools/moves/README.md, \"Test bazel_format\", says",
			strings.Join(missing, "; "), bazelGraph, bazelGraphSource)
	}
	bin := testrepo.LegionCarry(t, ".")
	dropPodEnvironment(t)
	testrepo.Isolate(t)
	parent := t.TempDir()
	dir := filepath.Join(parent, "legion")
	testrepo.Git(t, parent, "init", "-q", "-b", "main", dir)
	testrepo.Git(t, dir, "fetch", "-q", "--depth=1", "--no-tags", source, bazelGraph)
	testrepo.Git(t, dir, "checkout", "-q", "-B", "main", bazelGraph)
	c := &nativeCheckout{dir: dir, bin: bin, outputBase: filepath.Join(parent, "output-base")}
	t.Cleanup(func() {
		if !c.started {
			return
		}
		if code, _, stderr := c.bazel("clean", "--expunge"); code != 0 {
			t.Errorf("bazel clean --expunge in the test's checkout: exit %d\n%s", code, stderr)
		}
	})
	return c
}

// nativeRun runs program in dir and returns its exit code and its output; a program that cannot
// start answers -1.
func nativeRun(dir, program string, args ...string) (int, string, string) {
	cmd := exec.Command(program, args...)
	cmd.Dir = dir
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	var exit *exec.ExitError
	switch {
	case err == nil:
		return 0, stdout.String(), stderr.String()
	case errors.As(err, &exit):
		return exit.ExitCode(), stdout.String(), stderr.String()
	default:
		return -1, stdout.String(), err.Error()
	}
}

// tail is the end of a tool's diagnostics, for a failure message.
func tail(s string) string {
	if len(s) > 6000 {
		return "…" + s[len(s)-6000:]
	}
	return s
}

func (c *nativeCheckout) bazel(args ...string) (int, string, string) {
	c.started = true
	return nativeRun(c.dir, "bazel", append([]string{"--output_base=" + c.outputBase}, args...)...)
}

// requireGazelleClean runs the checkout's own Gazelle in diff mode over the whole tree, which
// must report no change.
func (c *nativeCheckout) requireGazelleClean(t *testing.T) {
	t.Helper()
	if code, stdout, stderr := c.bazel("run", "//:gazelle", "--", "-mode=diff"); code != 0 || stdout != "" {
		t.Fatalf("bazel run //:gazelle -- -mode=diff: exit %d\n%s\n%s", code, stdout, tail(stderr))
	}
}

// print is buildozer's print of attrs for the rules label names, one rule a line.
func (c *nativeCheckout) print(t *testing.T, label, attrs string) string {
	t.Helper()
	code, stdout, stderr := nativeRun(c.dir, "buildozer", "print "+attrs, label)
	if code != 0 && code != 3 {
		t.Fatalf("buildozer 'print %s' %s: exit %d\n%s", attrs, label, code, stderr)
	}
	return strings.TrimSpace(stdout)
}

// tool runs a standard tool in the checkout, as the test's own step, and fails unless it exits 0.
func (c *nativeCheckout) tool(t *testing.T, program string, args ...string) {
	t.Helper()
	if code, stdout, stderr := nativeRun(c.dir, program, args...); code != 0 {
		t.Fatalf("%s %q: exit %d\n%s\n%s", program, args, code, stdout, tail(stderr))
	}
}

// replace replaces the first old in the work tree's file p with new, failing where p holds no old.
func (c *nativeCheckout) replace(t *testing.T, p, old, new string) {
	t.Helper()
	content := testrepo.Read(t, c.dir, p)
	if !strings.Contains(content, old) {
		t.Fatalf("%s holds no %q", p, old)
	}
	testrepo.Write(t, c.dir, map[string]string{p: strings.Replace(content, old, new, 1)})
}

// commitMap commits m's manifest.json in its registry directory, with files beside it.
func (c *nativeCheckout) commitMap(t *testing.T, m manifest.Manifest, files map[string]string, message string) {
	t.Helper()
	if files == nil {
		files = map[string]string{}
	}
	files[manifest.RegistryDir+"/"+m.ID+"/manifest.json"] = mapJSON(t, m)
	testrepo.Commit(t, c.dir, files, nil, message)
}

// move makes the move m as its author does: the map committed alone, `legion-carry apply`, and
// what it left committed.
func (c *nativeCheckout) move(t *testing.T, m manifest.Manifest) {
	t.Helper()
	c.commitMap(t, m, nil, "map "+m.ID)
	patchCLI(t, c.dir, c.bin, 0, "apply", "-C", c.dir, m.ID)
	testrepo.Commit(t, c.dir, nil, nil, "move "+m.ID)
}

// lines is each line of s that starts with prefix.
func lines(s, prefix string) []string {
	var matched []string
	for line := range strings.Lines(s) {
		if line = strings.TrimSpace(line); strings.HasPrefix(line, prefix) {
			matched = append(matched, line)
		}
	}
	return matched
}

// rootModuleMap folds #6877's Go modules into the root module used by the clock visibility test.
func rootModuleMap() manifest.Manifest {
	return manifest.Manifest{
		ID: "20261208103000-root-module", Kind: manifest.ModuleMerge,
		Sources:      []string{"packages/envoy", "packages/daemon", "packages/envoy/infra", "tools", "scripts/nats-census"},
		Module:       "github.com/cybermonklabs/legion",
		Replace:      []string{"github.com/gorilla/websocket=github.com/gorilla/websocket@v1.5.4-0.20240701034025-d67f41855da4"},
		Ignore:       []string{"./packages/envoy-client/test/fixtures", "./packages/pi-legion/scripts/skill-scenarios", "./docs/research/internet-of-cognition", "node_modules"},
		NonGoTargets: []string{"**/BUILD.bazel", "**/*.bzl"},
		Writes: []string{"**/*.go", "**/BUILD.bazel", "**/*.bzl", "**/go.mod", "**/go.sum", "**/go.work", "**/go.work.sum",
			"go.mod", "go.sum", "go.work", "go.work.sum", "MODULE.bazel"},
	}
}

// rootModule makes the root-module move on the checked-out branch as tools/moves/README.md,
// "Patches after a kind transform", says: the kind-only map applied, then the configuration diff
// recorded against its staged tree, so that MODULE.bazel reads the root go.mod and //:go_work
// holds the root module's files. With format, the map also sets bazel_format, and the whole map
// is applied once to the map's parent; without it, the index already holds the move.
func (c *nativeCheckout) rootModule(t *testing.T, format bool) manifest.Manifest {
	t.Helper()
	m := rootModuleMap()
	c.commitMap(t, m, nil, "kind-only root-module map")
	patchCLI(t, c.dir, c.bin, 0, "apply", "-C", c.dir, m.ID)
	kindTree := testrepo.Git(t, c.dir, "write-tree")
	c.replace(t, "MODULE.bazel", "# Go: the SDK of go.work's go line, and one version of each Go module for the four modules of the\n# root workspace (packages/daemon, packages/envoy, packages/envoy/infra and tools).\n",
		"# Go: the SDK and dependency graph of the merged root module.\n")
	c.replace(t, "MODULE.bazel", `go_sdk.from_file(go_work = "//:go.work")`, `go_sdk.from_file(go_mod = "//:go.mod")`)
	c.replace(t, "MODULE.bazel", `go_deps.from_file(go_work = "//:go.work")`, `go_deps.from_file(go_mod = "//:go.mod")`)
	c.tool(t, "buildozer", "set srcs go.mod go.sum", "//:go_work")
	c.tool(t, "buildifier", "MODULE.bazel", "BUILD.bazel")
	testrepo.Git(t, c.dir, "add", "MODULE.bazel", "BUILD.bazel")
	diff := testrepo.Git(t, c.dir, "diff", "--cached", "--full-index", kindTree, "--", "MODULE.bazel", "BUILD.bazel") + "\n"
	m.Patches, m.PatchesBase, m.BazelFormat = []string{"diffs/configuration.diff"}, bazelGraph, format
	diffs := map[string]string{manifest.RegistryDir + "/" + m.ID + "/" + m.Patches[0]: diff}
	if !format {
		c.commitMap(t, m, diffs, "root module")
		return m
	}
	testrepo.Git(t, c.dir, "restore", "--source=HEAD", "--staged", "--worktree", ".")
	c.commitMap(t, m, diffs, "root-module map")
	patchCLI(t, c.dir, c.bin, 0, "apply", "-C", c.dir, m.ID)
	testrepo.Commit(t, c.dir, nil, nil, "root module")
	return m
}

// On module_merge's root module from #6877, bazel_format's move of packages/envoy/internal/clock to
// internal/clock gives the moved go_library rules the visibility Gazelle writes for the root's
// internal/, keeps every target's name, leaves the untouched model's visibility as it was, and
// leaves the whole tree as native Gazelle writes it.
func TestBazelFormatVisibility(t *testing.T) {
	c := newNative(t)
	c.rootModule(t, false)
	const old, moved, model = "packages/envoy/internal/clock", "internal/clock", "packages/envoy/internal/dispatch/model"
	names := map[string]string{}
	for _, pkg := range []string{old, old + "/clocktest"} {
		names[pkg] = c.print(t, "//"+pkg+":all", "kind name")
	}
	modelRules := c.print(t, "//"+model+":all", "kind name visibility")
	c.move(t, manifest.Manifest{ID: "20261208140000-clock", Kind: manifest.FileRename,
		Sources: []string{old}, Destinations: []string{moved},
		NonGoTargets: []string{"**/BUILD.bazel", "**/*.bzl"},
		Writes:       []string{"**/*.go", "**/BUILD.bazel", "**/*.bzl"}, BazelFormat: true})
	for pkg, before := range names {
		at := moved + strings.TrimPrefix(pkg, old)
		if got := c.print(t, "//"+at+":all", "kind name"); got != before {
			t.Errorf("%s's targets are\n%s\nand were\n%s", at, got, before)
		}
		libraries := lines(c.print(t, "//"+at+":all", "kind name visibility"), "go_library ")
		if len(libraries) == 0 || slices.ContainsFunc(libraries, func(l string) bool { return !strings.HasSuffix(l, " [//:__subpackages__]") }) {
			t.Errorf("%s's libraries do not have the visibility Gazelle writes at their new path: %q", at, libraries)
		}
	}
	if got := c.print(t, "//"+model+":all", "kind name visibility"); got != modelRules || !strings.Contains(got, "go_library model [//packages/envoy:__subpackages__]") {
		t.Errorf("the untouched %s changed:\n%s\nwas\n%s", model, got, modelRules)
	}
	c.requireGazelleClean(t)
}

// Gazelle's own keep rule picks the visibilities bazel_format leaves: one held by `# keep` on
// the attribute or on one of its values stays as it was, and one whose comment only holds the
// word keep is removed, and Gazelle writes it again from the package's new path.
func TestBazelFormatKeep(t *testing.T) {
	c := newNative(t)
	const old, moved = "packages/envoy/internal/clock", "packages/envoy/clock"
	const kept, keptValue = `visibility = ["//packages/envoy:__subpackages__"],  # keep`, `"//packages/envoy:__subpackages__",  # keep`
	c.replace(t, old+"/BUILD.bazel", `visibility = ["//packages/envoy:__subpackages__"],`, kept)
	c.replace(t, old+"/BUILD.bazel", "    name = \"clock_test\",\n", "    name = \"clock_test\",\n    visibility = [\n        "+keptValue+"\n    ],\n")
	c.replace(t, old+"/clocktest/BUILD.bazel", `visibility = ["//packages/envoy:__subpackages__"],`, `visibility = ["//packages/envoy:__subpackages__"],  # we keep this public`)
	testrepo.Commit(t, c.dir, nil, nil, "a kept visibility, and one that only says keep")
	c.move(t, manifest.Manifest{ID: "20261208141000-clock-keep", Kind: manifest.FileRename,
		Sources: []string{old}, Destinations: []string{moved},
		NonGoTargets: []string{"**/BUILD.bazel", "**/*.bzl"},
		Writes:       []string{"packages/envoy"}, BazelFormat: true})
	build := testrepo.Read(t, c.dir, moved+"/BUILD.bazel")
	for _, want := range []string{kept, keptValue} {
		if !strings.Contains(build, want) {
			t.Errorf("%s/BUILD.bazel lost the kept %q:\n%s", moved, want, build)
		}
	}
	if got := c.print(t, "//"+moved+"/clocktest:clocktest", "visibility"); got != "[//visibility:public]" {
		t.Errorf("the visibility whose comment only says keep is %s, not the one Gazelle writes at the new path", got)
	}
	if got := testrepo.Read(t, c.dir, moved+"/clocktest/BUILD.bazel"); strings.Contains(got, "we keep this public") {
		t.Errorf("the visibility whose comment only says keep was not removed:\n%s", got)
	}
	c.requireGazelleClean(t)
}

// A handwritten rule of a moved package, the `# keep` filegroup reads_contracts, keeps its
// visibility and its text, while the package's generated library takes the visibility Gazelle
// writes at its new path.
func TestBazelFormatHandwritten(t *testing.T) {
	c := newNative(t)
	const old, moved, marker = "packages/envoy/internal/contracts", "packages/envoy/contracts", "# The files the Bun tests of //packages/contracts"
	_, handwritten, found := strings.Cut(testrepo.Read(t, c.dir, old+"/BUILD.bazel"), marker)
	if !found {
		t.Fatalf("%s/BUILD.bazel holds no reads_contracts filegroup", old)
	}
	c.move(t, manifest.Manifest{ID: "20261208142000-contracts", Kind: manifest.FileRename,
		Sources: []string{old}, Destinations: []string{moved},
		NonGoTargets: []string{"**/BUILD.bazel", "**/*.bzl"},
		Writes:       []string{"**/*.go", "**/BUILD.bazel", "**/*.bzl"}, BazelFormat: true})
	if _, after, _ := strings.Cut(testrepo.Read(t, c.dir, moved+"/BUILD.bazel"), marker); after != handwritten {
		t.Errorf("the handwritten rules changed:\n%s\nwere\n%s", after, handwritten)
	}
	if got := c.print(t, "//"+moved+":reads_contracts", "visibility"); got != "[//packages/contracts:__pkg__]" {
		t.Errorf("reads_contracts has the visibility %s", got)
	}
	if got := c.print(t, "//"+moved+":contracts", "visibility"); got != "[//visibility:public]" {
		t.Errorf("the generated library has the visibility %s, not the one Gazelle writes at the new path", got)
	}
	c.requireGazelleClean(t)
}

// A basename-changing move must match fresh native Gazelle names even when rule-level keeps
// protect already-correct rules, and a moved package with no Go rules matches the none Gazelle
// writes for it. Explicit renames preserve kept attributes and references, including the
// handwritten go_test_part. A rule-level keep protects edits, not a Go target's name: a kept
// library left on its old name is refused like the missing-library, wrong-binary and
// missing/wrong-test controls; successful moves leave the whole tree as native Gazelle writes it.
func TestBazelFormatRename(t *testing.T) {
	c := newNative(t)
	const old, moved = "packages/envoy/cmd/listener", "packages/envoy/cmd/stream"
	base := testrepo.Git(t, c.dir, "rev-parse", "HEAD")
	renames := map[string]string{"//" + moved + ":listener_lib": "stream_lib", "//" + moved + ":listener": "stream", "//" + moved + ":listener_test": "stream_test"}
	m := manifest.Manifest{ID: "20261208143000-stream", Kind: manifest.FileRename,
		Sources: []string{old}, Destinations: []string{moved},
		NonGoTargets: []string{"**/BUILD.bazel", "**/*.bzl"},
		Writes:       []string{"**/*.go", "**/BUILD.bazel", "**/*.bzl"}, BazelFormat: true}
	t.Run("a package with no Go rules", func(t *testing.T) {
		t.Cleanup(func() {
			testrepo.Git(t, c.dir, "reset", "-q", "--hard", base)
		})
		// Native Gazelle writes no fresh BUILD.bazel for a package it gives no rules, so the
		// fresh-name comparison reads none for this script package's new path.
		const scripts, tooling = "packages/envoy/infra/scripts", "packages/envoy/infra/tooling"
		rules := c.print(t, "//"+scripts+":all", "kind name")
		c.move(t, manifest.Manifest{ID: "20261208142500-tooling", Kind: manifest.FileRename,
			Sources: []string{scripts}, Destinations: []string{tooling},
			NonGoTargets: []string{"**/BUILD.bazel", "**/*.bzl"},
			Writes:       []string{"packages/envoy/infra", "**/BUILD.bazel", "**/*.bzl"}, BazelFormat: true})
		if got := c.print(t, "//"+tooling+":all", "kind name"); got != rules {
			t.Errorf("%s's rules are\n%s\nand were\n%s", tooling, got, rules)
		}
		c.requireGazelleClean(t)
	})
	t.Run("rule-level keeps", func(t *testing.T) {
		t.Cleanup(func() {
			testrepo.Git(t, c.dir, "reset", "-q", "--hard", base)
		})
		c.replace(t, old+"/BUILD.bazel", `visibility = ["//packages/envoy/scripts:__pkg__"],  # keep`, `visibility = ["//packages/envoy/scripts:__pkg__"],`)
		for _, target := range []struct {
			kind, name, renamed string
		}{
			{"go_library", "listener_lib", "stream_lib"},
			{"go_binary", "listener", "stream"},
			{"go_test", "listener_test", "stream_test"},
		} {
			c.tool(t, "buildozer", "set name "+target.renamed, "//"+old+":"+target.name)
			c.tool(t, "buildozer", "set visibility //packages/envoy:__subpackages__", "//"+old+":"+target.renamed)
			c.replace(t, old+"/BUILD.bazel", target.kind+"(\n", "# keep\n"+target.kind+"(\n")
		}
		for range 2 {
			c.replace(t, old+"/BUILD.bazel", `embed = [":listener_lib"],`, `embed = [":stream_lib"],`)
		}
		c.replace(t, old+"/BUILD.bazel", `of = "listener_test",`, `of = "stream_test",`)
		references := strings.NewReplacer(
			`"//`+old+`:listener_lib"`, `"//`+old+`:stream_lib"`,
			`"//`+old+`:listener_test"`, `"//`+old+`:stream_test"`,
			`"//`+old+`:listener"`, `"//`+old+`:stream"`,
			`"//`+old+`"`, `"//`+old+`:stream"`,
		)
		for _, file := range strings.Fields(testrepo.Git(t, c.dir, "ls-files", "--", ":(glob)**/BUILD.bazel", ":(glob)**/*.bzl")) {
			before := testrepo.Read(t, c.dir, file)
			if after := references.Replace(before); after != before {
				testrepo.Write(t, c.dir, map[string]string{file: after})
			}
		}
		testrepo.Commit(t, c.dir, nil, nil, "correctly named rule-level-kept Go targets")
		c.move(t, m)
		build := testrepo.Read(t, c.dir, moved+"/BUILD.bazel")
		for _, target := range []struct {
			kind, name string
		}{
			{"go_library", "stream_lib"},
			{"go_binary", "stream"},
			{"go_test", "stream_test"},
		} {
			if want := "# keep\n" + target.kind + "(\n    name = \"" + target.name + "\","; !strings.Contains(build, want) {
				t.Errorf("%s/BUILD.bazel lost the rule-level-kept %s %s:\n%s", moved, target.kind, target.name, build)
			}
			if got := c.print(t, "//"+moved+":"+target.name, "visibility"); got != "[//packages/envoy:__subpackages__]" {
				t.Errorf("%s's rule-level-kept visibility is %s", target.name, got)
			}
		}
		if got := lines(c.print(t, "//"+moved+":all", "kind name"), "go_"); !slices.Equal(got, []string{"go_library stream_lib", "go_binary stream", "go_test stream_test", "go_test_part listener_group1_test"}) {
			t.Errorf("the moved kept rules are %q", got)
		}
		for _, want := range []string{`of = "stream_test",`, `timeout = "eternal",  # keep`, `],  # keep`, `embed = [":stream_lib"],`} {
			if !strings.Contains(build, want) {
				t.Errorf("%s/BUILD.bazel holds no %q:\n%s", moved, want, build)
			}
		}
		if got := testrepo.Read(t, c.dir, "packages/envoy/scripts/BUILD.bazel"); !strings.Contains(got, `"//`+moved+`:stream_test"`) {
			t.Errorf("packages/envoy/scripts/BUILD.bazel does not name the kept test")
		}
		if got := testrepo.Read(t, c.dir, "packages/envoy/BUILD.bazel"); !strings.Contains(got, `deps = ["//`+moved+`"],`) {
			t.Errorf("packages/envoy/BUILD.bazel does not name the kept binary by its package")
		}
		c.requireGazelleClean(t)
	})
	t.Run("rule-level-kept library keeps its old name", func(t *testing.T) {
		t.Cleanup(func() {
			testrepo.Git(t, c.dir, "reset", "-q", "--hard", base)
		})
		kept := m
		kept.BazelRenames = nil
		c.replace(t, old+"/BUILD.bazel", `visibility = ["//packages/envoy/scripts:__pkg__"],  # keep`, `visibility = ["//packages/envoy/scripts:__pkg__"],`)
		for _, target := range []struct {
			kind, name, renamed string
		}{
			{"go_binary", "listener", "stream"},
			{"go_test", "listener_test", "stream_test"},
		} {
			c.tool(t, "buildozer", "set name "+target.renamed, "//"+old+":"+target.name)
			c.tool(t, "buildozer", "set visibility //packages/envoy:__subpackages__", "//"+old+":"+target.renamed)
			c.replace(t, old+"/BUILD.bazel", target.kind+"(\n", "# keep\n"+target.kind+"(\n")
		}
		c.tool(t, "buildozer", "set visibility //packages/envoy:__subpackages__", "//"+old+":listener_lib")
		c.replace(t, old+"/BUILD.bazel", "go_library(\n", "# keep\ngo_library(\n")
		c.replace(t, old+"/BUILD.bazel", `of = "listener_test",`, `of = "stream_test",`)
		references := strings.NewReplacer(
			`"//`+old+`:listener_test"`, `"//`+old+`:stream_test"`,
			`"//`+old+`:listener"`, `"//`+old+`:stream"`,
			`"//`+old+`"`, `"//`+old+`:stream"`,
		)
		for _, file := range strings.Fields(testrepo.Git(t, c.dir, "ls-files", "--", ":(glob)**/BUILD.bazel", ":(glob)**/*.bzl")) {
			before := testrepo.Read(t, c.dir, file)
			if after := references.Replace(before); after != before {
				testrepo.Write(t, c.dir, map[string]string{file: after})
			}
		}
		testrepo.Commit(t, c.dir, nil, nil, "a rule-level-kept library that keeps its old name")
		c.commitMap(t, kept, nil, "kept library with the old name")
		out := patchCLI(t, c.dir, c.bin, 1, "apply", "-C", c.dir, kept.ID)
		for _, want := range []string{"REFUSED [bad-move-map]: \"" + moved + "\"", "go_library listener_lib", "go_library stream_lib"} {
			if !strings.Contains(out, want) {
				t.Errorf("the refusal does not name %q:\n%s", want, out)
			}
		}
	})
	for _, bad := range []struct {
		name, label, renamed, carried string
	}{
		{"library rename left out", "//" + moved + ":listener_lib", "", "go_library listener_lib"},
		{"wrong binary name", "//" + moved + ":listener", "streamer", "go_binary streamer"},
		{"test rename left out", "//" + moved + ":listener_test", "", "go_test listener_test"},
		{"wrong test name", "//" + moved + ":listener_test", "streamer_test", "go_test streamer_test"},
	} {
		t.Run(bad.name, func(t *testing.T) {
			t.Cleanup(func() {
				testrepo.Git(t, c.dir, "reset", "-q", "--hard", base)
			})
			m.BazelRenames = map[string]string{}
			for label, renamed := range renames {
				if label != bad.label {
					m.BazelRenames[label] = renamed
				} else if bad.renamed != "" {
					m.BazelRenames[label] = bad.renamed
				}
			}
			c.commitMap(t, m, nil, bad.name)
			out := patchCLI(t, c.dir, c.bin, 1, "apply", "-C", c.dir, m.ID)
			for _, want := range []string{"REFUSED [bad-move-map]: \"" + moved + "\"", bad.carried, "go_binary stream", "go_library stream_lib", "go_test stream_test"} {
				if !strings.Contains(out, want) {
					t.Errorf("%s: the refusal does not name %q:\n%s", bad.name, want, out)
				}
			}
		})
	}
	t.Run("renamed attributes and references", func(t *testing.T) {
		m.BazelRenames = renames
		c.move(t, m)
		build := testrepo.Read(t, c.dir, moved+"/BUILD.bazel")
		if got := lines(c.print(t, "//"+moved+":all", "kind name"), "go_"); !slices.Equal(got, []string{"go_library stream_lib", "go_binary stream", "go_test stream_test", "go_test_part listener_group1_test"}) {
			t.Errorf("the moved rules are %q", got)
		}
		for _, want := range []string{`of = "stream_test",`, `timeout = "eternal",  # keep`, `visibility = ["//packages/envoy/scripts:__pkg__"],  # keep`, `],  # keep`, `embed = [":stream_lib"],`} {
			if !strings.Contains(build, want) {
				t.Errorf("%s/BUILD.bazel holds no %q:\n%s", moved, want, build)
			}
		}
		if got := testrepo.Read(t, c.dir, "packages/envoy/scripts/BUILD.bazel"); !strings.Contains(got, `"//`+moved+`:stream_test"`) {
			t.Errorf("packages/envoy/scripts/BUILD.bazel does not name the renamed test")
		}
		if got := testrepo.Read(t, c.dir, "packages/envoy/BUILD.bazel"); !strings.Contains(got, `deps = ["//`+moved+`"],`) {
			t.Errorf("packages/envoy/BUILD.bazel does not name the renamed binary by its package")
		}
		switch code, stdout, stderr := nativeRun(c.dir, "git", "grep", "-n", "-E", `//packages/envoy/cmd/listener\b|cmd/stream:listener(_lib|_test)?["']`, "--", ":(glob)**/BUILD.bazel", ":(glob)**/*.bzl"); code {
		case 1: // git grep matched no line
		case 0:
			t.Errorf("a Bazel file still names an old target:\n%s", stdout)
		default:
			t.Errorf("git grep for an old target: exit %d\n%s", code, stderr)
		}
		c.requireGazelleClean(t)
	})
}

// The declaration extraction of live frames into the new package packages/envoy/dispatchwire/live,
// with aliases and without: Gazelle writes the destination's BUILD.bazel with the new source, and
// the dependency of each package that now imports it, and leaves every existing visibility and
// name, a visibility no Gazelle run writes among them; the whole tree is as Gazelle writes it.
func TestBazelFormatExtract(t *testing.T) {
	c := newNative(t)
	const api, routes, live = "packages/envoy/internal/dispatch/api", "packages/envoy/internal/dispatch/routes", "packages/envoy/dispatchwire/live"
	// A wider visibility than Gazelle gives api's path: one a person set, which a reset would lose.
	c.replace(t, api+"/BUILD.bazel", `    visibility = ["//packages/envoy:__subpackages__"],`, "    visibility = [\n        \"//packages/daemon:__subpackages__\",\n        \"//packages/envoy:__subpackages__\",\n    ],")
	testrepo.Write(t, c.dir, map[string]string{live + "/doc.go": "// Package live holds the live protocol frames.\npackage live\n"})
	if code, stdout, stderr := c.bazel("run", "//:gazelle", "--", live); code != 0 {
		t.Fatalf("prepare the destination with native Gazelle: exit %d\n%s\n%s", code, stdout, tail(stderr))
	}
	base := testrepo.Commit(t, c.dir, nil, nil, "a prepared destination and a visibility set by hand")
	existing := map[string]string{}
	for _, pkg := range []string{api, routes, live} {
		existing[pkg] = c.print(t, "//"+pkg+":all", "kind name visibility")
	}
	for _, aliases := range []bool{true, false} {
		name := "aliases"
		if !aliases {
			name = "no aliases"
		}
		t.Run(name, func(t *testing.T) {
			testrepo.Git(t, c.dir, "checkout", "-q", "-B", strings.ReplaceAll(name, " ", "-"), base)
			c.move(t, manifest.Manifest{ID: "20261207223504-dispatch-live-frames", Kind: manifest.GoDeclExtract,
				Sources: []string{api}, Destinations: []string{live + "/frames.go"},
				SourcePackage: "github.com/sjawhar/envoy/internal/dispatch/api", DestPackage: "github.com/sjawhar/envoy/dispatchwire/live",
				Types: []string{"DeliveryLiveWindow", "DeliveryLiveView", "DeliveryLiveRevs", "DeliveryLiveRevChanges", "LiveView", "LiveSubscribe",
					"DeliveryLiveResume", "EventsLiveResume", "LiveUnsubscribe", "DeliveryLiveSnapshot", "DeliveryLiveItemChanges", "DeliveryLiveDelta",
					"LiveEventsStart", "LiveEventFrame", "LiveEnded", "LiveError", "LiveHeartbeat"},
				Aliases: aliases, Writes: []string{"packages/envoy"}, BazelFormat: true})
			if got := c.print(t, "//"+live+":live", "kind srcs"); got != "go_library [doc.go frames.go]" {
				t.Errorf("the destination's library is %q", got)
			}
			importers := map[string]string{api + ":api": "the source with its aliases"}
			if !aliases {
				importers = map[string]string{api + ":api": "the source", routes + ":routes_test": "a rewritten importer"}
			}
			for target, what := range importers {
				if got := c.print(t, "//"+target, "deps"); !strings.Contains(got, "//"+live) {
					t.Errorf("%s, %s, does not depend on the destination: %s", target, what, got)
				}
			}
			for pkg, before := range existing {
				if got := c.print(t, "//"+pkg+":all", "kind name visibility"); got != before {
					t.Errorf("%s's names or visibilities changed:\n%s\nwere\n%s", pkg, got, before)
				}
			}
			c.requireGazelleClean(t)
		})
	}
}

// A root-module map composes module_merge, configuration patches and bazel_format.
// Its map test regenerates the head from its merge base, with configuration in place
// before Gazelle runs. A branch whose MODULE.bazel edit overlaps that patch carries to exit 2:
// the conflict staged, every other edit kept, and the formatting reported pending, not a failure
// of Bazel on the conflicted MODULE.bazel after module_merge removed go.work. Once the conflict is
// resolved and the README's formatting finished, the native checks pass.
func TestRegistryComposedMap(t *testing.T) {
	c := newNative(t)
	ctx := context.Background()
	testrepo.Git(t, c.dir, "checkout", "-q", "-b", "move")
	m := c.rootModule(t, true)
	r := repoOf(t, c.dir)
	loaded, err := manifest.Read(ctx, r, "move", m.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := check.CheckRegenerates(ctx, r, "move", "main", loaded); err != nil {
		t.Fatalf("the map test: %v", err)
	}

	const conflicting, far = `go_deps.from_file(go_work = "//:go.work")`, "# pg_query_go's root package holds libpg_query's generated parse-tree types, which"
	testrepo.Git(t, c.dir, "checkout", "-q", "-b", "branch", "main")
	c.replace(t, "MODULE.bazel", conflicting, conflicting+"  # the branch's note")
	c.replace(t, "MODULE.bazel", far, far+" (the branch's edit)")
	testrepo.Commit(t, c.dir, map[string]string{"branch-note.txt": "the branch's own file\n"}, nil, "branch work")
	testrepo.Git(t, c.dir, "branch", "-q", "-f", "main", "move")
	out := patchCLI(t, c.dir, c.bin, 2, "-C", c.dir, "main")
	for _, want := range []string{"legion-carry: CONFLICT:", `"MODULE.bazel"`, "legion-carry: FORMATTING PENDING: map " + m.ID, `"Formatting left pending by a patch conflict"`} {
		if !strings.Contains(out, want) {
			t.Fatalf("the carry's report holds no %q:\n%s", want, out)
		}
	}
	stages := testrepo.Git(t, c.dir, "ls-files", "-u", "--", "MODULE.bazel")
	for _, number := range []string{"1", "2", "3"} {
		if !strings.Contains(stages, " "+number+"\tMODULE.bazel") {
			t.Fatalf("MODULE.bazel has no stage %s:\n%s", number, stages)
		}
	}
	conflict := regexp.MustCompile(`(?s)<<<<<<< [^\n]*\n(.*?)(?:\|\|\|\|\|\|\| [^\n]*\n.*?)?=======\n(.*?)>>>>>>> [^\n]*\n`)
	module := testrepo.Read(t, c.dir, "MODULE.bazel")
	block := conflict.FindStringSubmatch(module)
	if block == nil || !strings.Contains(block[1], `go_deps.from_file(go_mod = "//:go.mod")`) || !strings.Contains(block[2], conflicting+"  # the branch's note") {
		t.Fatalf("MODULE.bazel holds no conflict of the patch's line against the branch's:\n%s", module)
	}
	for file, want := range map[string]string{"MODULE.bazel": far + " (the branch's edit)", "branch-note.txt": "the branch's own file", "go.mod": "module github.com/cybermonklabs/legion"} {
		if !strings.Contains(testrepo.Read(t, c.dir, file), want) {
			t.Errorf("%s lost %q", file, want)
		}
	}
	if _, err := os.Stat(filepath.Join(c.dir, "go.work")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("go.work is still in the work tree: %v", err)
	}

	// The README's recovery: resolve and stage the conflict, finish the formatting, run the
	// native checks, commit.
	resolved := conflict.ReplaceAllString(module, "$1")
	resolved = strings.Replace(resolved, `go_deps.from_file(go_mod = "//:go.mod")`, `go_deps.from_file(go_mod = "//:go.mod")  # the branch's note`, 1)
	testrepo.Write(t, c.dir, map[string]string{"MODULE.bazel": resolved})
	testrepo.Git(t, c.dir, "add", "MODULE.bazel")
	if code, stdout, stderr := c.bazel("run", "//:gazelle"); code != 0 {
		t.Fatalf("bazel run //:gazelle: exit %d\n%s\n%s", code, stdout, tail(stderr))
	}
	if changed := testrepo.Git(t, c.dir, "diff", "--name-only", "HEAD", "--", ":(glob)**/BUILD.bazel", ":(glob)**/*.bzl"); changed != "" {
		c.tool(t, "buildifier", strings.Fields(changed)...)
	}
	c.requireGazelleClean(t)
	for _, args := range [][]string{{"query", "deps(//...)"}, {"build", "//:go_work", "//packages/envoy/internal/clock/..."}} {
		if code, stdout, stderr := c.bazel(args...); code != 0 {
			t.Fatalf("bazel %q: exit %d\n%s\n%s", args, code, stdout, tail(stderr))
		}
	}
	testrepo.Git(t, c.dir, "add", "-A")
	testrepo.Git(t, c.dir, "commit", "-q", "--no-edit")
}
