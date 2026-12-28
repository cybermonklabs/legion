package main

import (
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
)

// checkoutRoot is this repository, whose rule files the test gets as data.
var checkoutRoot = filepath.Join("..", "..")

// Each rule of this repository in kinds is the one that a person read. Where this fails, read which files
// the rule takes by itself, correct its takes, and move the digest.
func TestEveryKindIsTheOneThatWasRead(t *testing.T) {
	m, err := readModule(checkoutRoot)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range slices.Sorted(maps.Keys(kinds)) {
		files, why := kinds[name].inputs(checkoutRoot, m, name)
		if why != "" {
			t.Error(why)
		}
		for _, f := range files {
			if _, err := os.Stat(filepath.Join(checkoutRoot, filepath.FromSlash(f))); err != nil {
				t.Errorf("the kind %s takes %s: %v", name, f, err)
			}
		}
	}
}

// ruleNames gives the kinds to which a .bzl file gives a rule. Bazel calls a rule by the first name at the top
// level that it is given to, so name = value does that, whatever the value is, and no function and no load does.
// It is an error if a person has not read the rule, and if the file is in a form that hides which names it gives.
// A rule that can run a test's binary (runners), and one whose attributes testkeys reads as Go code (compiled),
// is known by its name as well.
func ruleNames(file, text string) (names []string, err error) {
	given, err := givenBy(file, text)
	if err != nil {
		return nil, err
	}
	for name, from := range given {
		k, known := kinds[name]
		_, runs := runners[name]
		_, compiles := compiled[name]
		if !known && !runs && !compiles || from.text == "" {
			continue
		}
		if !slices.ContainsFunc(k.defined, func(d definition) bool { return d.name == name && d.file == file }) {
			return nil, fmt.Errorf("%s gives the name %s to what nobody has read, and testkeys knows a rule by its name", file, name)
		}
		names = append(names, name)
	}
	return names, nil
}

// kinds knows a rule by its name alone, so no .bzl file of the repository gives one of the names to another rule.
func TestNoOtherRuleHasTheNameOfAKind(t *testing.T) {
	var files, found, want []string
	err := filepath.WalkDir(checkoutRoot, func(at string, d fs.DirEntry, err error) error {
		if err == nil && d.IsDir() && slices.Contains([]string{".git", "node_modules"}, d.Name()) {
			return filepath.SkipDir
		}
		if err != nil || !strings.HasSuffix(at, ".bzl") {
			return err
		}
		rel, err := filepath.Rel(checkoutRoot, at)
		if err != nil {
			return err
		}
		raw, err := os.ReadFile(at)
		if err != nil {
			return err
		}
		file := filepath.ToSlash(rel)
		names, err := ruleNames(file, string(raw))
		if err != nil {
			t.Error(err)
		}
		files, found = append(files, file), append(found, names...)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for name, k := range kinds {
		if len(k.defined) > 0 {
			want = append(want, name)
		}
	}
	slices.Sort(found)
	slices.Sort(want)
	if !slices.Equal(found, want) {
		t.Errorf("the .bzl files give the names %q to rules, want %q, so this test compares too little", found, want)
	}
	for _, file := range []string{"bazel/tree_files.bzl", "tools/testkeys/runfiles.bzl"} {
		if !slices.Contains(files, file) {
			t.Errorf("%s is not among the %d .bzl files that this test gets", file, len(files))
		}
	}
	const file, makes = "bazel/bun/planted.bzl", "def _make():\n    return rule(implementation = print)\n\n"
	for _, text := range []string{
		"go_library = rule(implementation = print)",
		makes + "go_library = _make()",
		"go_library = rule (implementation = print)",
		"go_library\t= rule(implementation = print)",
		makes + "go_srcs = _make()",
		makes + "go_library, x = _make(), 1",
		makes + "x = 1; go_library = _make()",
		makes + "_mine = _make()\ngo_library = _mine",
		"service_test = rule(implementation = print)",
		makes + "sh_test = _make()",
		makes + "timed_service_test = _make()",
		makes + "go_test = _make()",
		"go_test_binary = rule(implementation = print)",
	} {
		if names, err := ruleNames(file, text+"\n"); err == nil || !strings.Contains(err.Error(), file) {
			t.Errorf("%q gives %q (%v), want it refused", text, names, err)
		}
	}
	if names, err := ruleNames(file, "load(\"@rules_go//go:def.bzl\", \"go_library\")\n\ndef go_binary(**kwargs):\n    go_library(**kwargs)\n"); err != nil || len(names) != 0 {
		t.Errorf("a load and a function give rules the names %q (%v), want none", names, err)
	}
}

// The programs that the kinds run, which their definitions name (programs), are built from their own packages
// alone. Every key holds those, with all of bazel/go. Where this fails, read whether the BUILD.bazel takes a part
// of another package, with a dependency or with what a load gives, add that to takes, and move the digest. Who
// may see a program and how it is tested are not in the digest.
func TestTheProgramsOfTheKindsAreBuiltFromTheirPackagesAlone(t *testing.T) {
	visible := regexp.MustCompile(`visibility = \[[^\[\]]*\],`)
	read := map[string]string{"//bazel/go/internal/actionrunner": "393da069845c4dac", "//bazel/go/internal/seedcache": "112a7de3af9fb5d4"}
	for _, program := range programs {
		want, ok := read[program]
		if !ok {
			t.Errorf("nobody has read how Bazel builds %s", program)
		}
		file := strings.TrimPrefix(program, "//") + "/BUILD.bazel"
		raw, err := os.ReadFile(filepath.Join(checkoutRoot, filepath.FromSlash(file)))
		if err != nil {
			t.Fatal(err)
		}
		statements, err := statementsOf(file, string(raw))
		if err != nil {
			t.Fatal(err)
		}
		made := ""
		for _, s := range statements {
			if s.parts[0] != "go_test" {
				made += visible.ReplaceAllString(s.text, "") + "\n"
			}
		}
		if digest := shortDigest(made); digest != want {
			t.Errorf("%s is not the one that was read: the digest of what makes the program is %s", file, digest)
		}
	}
}

// A seed is a Go build cache that an action reads, made by a kind of rule that is not listed. So a test that
// gets a binary built from one has no key, and the reason names the seed. So has one whose binary runs an
// overlay_tool, a tool, which cquery does not show.
func TestABinaryThatIsBuiltFromASeedLeavesNoKey(t *testing.T) {
	c, dir := withRule(t, "go_coverage_test_binary")
	c.add("//x:made", "//x:seed", "go_module_seed")
	c.take("//x:made", "seed", "//x:seed")
	const want = "the test runs what //x:seed makes, a go_module_seed, and testkeys does not know which files that kind of rule reads"
	if _, why := c.held(dir); why != want {
		t.Errorf("the test has no key because %q, want %q", why, want)
	}
	c, dir = withRule(t, "go_coverage_test_binary")
	c.set("//x:made", "overlay_tool", "//x:tool")
	for _, a := range list(in(c.result("//x:made"), "target", "rule")["attribute"]) {
		if a["name"] == "overlay_tool" {
			a["type"] = "LABEL"
		}
	}
	const tool = "the test runs what //x:made is a part of, whose overlay_tool takes //x:tool, and cquery does not show that"
	if _, why := c.held(dir); why != tool {
		t.Errorf("with an overlay_tool, the test has no key because %q, want %q", why, tool)
	}
}

// A timed_service_test runs its _deadline, which cquery does not show. So a test that it runs has a key only
// while its definition is the one that was read, and the reason names it. So has it only while bazel/sh/BUILD.bazel
// gives deadline.sh to exports_files, since an alias of that name could stand for another program.
func TestATestThatARuleOfOursRunsIsReadWithIt(t *testing.T) {
	const deadline = `default = "//bazel/sh:deadline.sh"`
	c, dir := capture(t, coldTest), t.TempDir()
	c.alone("deps") // the capture leaves out the libraries of other packages
	c.place(dir)
	put(t, dir, "go.work", "go 1.27\n")
	if _, why := c.held(dir); why != "" {
		t.Fatalf("the test has no key as captured: %s", why)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "bazel", "sh", "defs.bzl"))
	if err != nil || strings.Count(string(raw), deadline) != 1 {
		t.Fatalf("bazel/sh/defs.bzl holds %q %d times (%v)", deadline, strings.Count(string(raw), deadline), err)
	}
	put(t, dir, "bazel/sh/defs.bzl", strings.Replace(string(raw), deadline, `default = "//tools:deadline.sh"`, 1))
	const want = "the test runs what a rule of the kind timed_service_test makes, and the definition of timed_service_test in bazel/sh/defs.bzl is not the one that was read"
	if _, why := c.held(dir); !strings.Contains(why, want) {
		t.Errorf("with another _deadline, the test has no key because %q, want %q", why, want)
	}
	put(t, dir, "bazel/sh/defs.bzl", string(raw))
	build, err := os.ReadFile(filepath.Join(dir, "bazel", "sh", "BUILD.bazel"))
	if err != nil || strings.Count(string(build), `"deadline.sh",`) != 1 {
		t.Fatalf("bazel/sh/BUILD.bazel exports deadline.sh %d times (%v)", strings.Count(string(build), `"deadline.sh",`), err)
	}
	aliased := strings.Replace(string(build), `"deadline.sh",`, "", 1) + "\nalias(name = \"deadline.sh\", actual = \"//tools:deadline.sh\")\n"
	put(t, dir, "bazel/sh/BUILD.bazel", aliased)
	const alias = `names "//bazel/sh:deadline.sh". bazel/sh/BUILD.bazel gives deadline.sh to no exports_files by its name`
	if _, why := c.held(dir); !strings.Contains(why, alias) {
		t.Errorf("with an alias for the _deadline, the test has no key because %q, want %q", why, alias)
	}
}

// ruleFiles are the files that the rules of all kinds take by themselves, with what MODULE.bazel says and the
// packages that a relative load needs.
var ruleFiles = sync.OnceValues(func() (map[string]string, error) {
	m, err := readModule(checkoutRoot)
	if err != nil {
		return nil, err
	}
	names := append(slices.Clone(m.files), "bazel/go/BUILD.bazel", "bazel/clickhouse/BUILD.bazel", "bazel/sh/BUILD.bazel", "bazel/tools/BUILD.bazel")
	for _, other := range elsewhere {
		if other.fetcher.file != "" {
			names = append(names, other.fetcher.file)
		}
	}
	for name, k := range kinds {
		files, why := k.inputs(checkoutRoot, m, name)
		if why != "" {
			return nil, errors.New(why)
		}
		names = append(names, files...)
	}
	files := map[string]string{}
	for _, name := range names {
		raw, err := os.ReadFile(filepath.Join(checkoutRoot, filepath.FromSlash(name)))
		if err != nil {
			return nil, err
		}
		files[name] = string(raw)
	}
	return files, nil
})

// placeRules copies the ruleFiles into a checkout.
func placeRules(t *testing.T, dir string) {
	t.Helper()
	files, err := ruleFiles()
	if err != nil {
		t.Fatal(err)
	}
	for name, body := range files {
		put(t, dir, name, body)
	}
}

// withRule is a test that gets a file that a rule of this kind makes, in a checkout with the real rule files.
func withRule(t *testing.T, name string) (c *captured, dir string) {
	t.Helper()
	c, dir = capture(t, clockTest), t.TempDir()
	put(t, dir, "go.work", "go 1.27\n")
	if name != "" {
		c.add("//bazel/casecap:check", "//x:made", name)
		c.gives("made", "//x:made")
	}
	c.place(dir)
	return c, dir
}

// readOnce gives, for each kind of rule, a test that gets what a rule of that kind makes, in a checkout with the
// real rule files, whose capture is read once. read writes a file of that checkout as edit makes it, gives the
// reason why the test then has no key, and puts the file back.
func readOnce(t *testing.T) (read func(kind, file string, edit func(string) string) string) {
	type reader struct {
		dir  string
		held func(string) ([]string, string)
	}
	made := map[string]reader{}
	return func(kind, file string, edit func(string) string) string {
		t.Helper()
		r, ok := made[kind]
		if !ok {
			c, dir := withRule(t, kind)
			r = reader{dir, c.holds()}
			made[kind] = r
		}
		raw, err := os.ReadFile(filepath.Join(r.dir, filepath.FromSlash(file)))
		if err != nil {
			t.Fatal(err)
		}
		put(t, r.dir, file, edit(string(raw)))
		defer put(t, r.dir, file, string(raw))
		_, why := r.held(r.dir)
		return why
	}
}

// An edit to a file that a rule takes by itself changes every key of a test that gets what the rule makes,
// and no key of another test. So does an edit to the file that defines the rule. An edit to the file of a
// repository rule that makes a repository that the rule names leaves no key.
func TestAFileThatARuleTakesByItselfIsInItsKeysAlone(t *testing.T) {
	const pinned, proxy, repositories = "bazel/tools/go-module-pinned.sh", "bazel/go/module_proxy.bzl", "bazel/deb/repositories.bzl"
	takers := map[string][]string{
		pinned:                         {"go_coverage_test_binary", "go_module_proxy"},
		"go.work":                      {"go_coverage_test_binary"},
		"bazel/deb/tar.lock.json":      {"extract_go_module_proxy"},
		repositories:                   {"extract_go_module_proxy"},
		"bazel/clickhouse/state.bzl":   {"_clickhouse_state"},
		proxy:                          {"extract_go_module_proxy", "go_module_proxy", "go_coverage_test_binary"},
		"bazel/go/inner_archive.bzl":   {"go_srcs"},
		"bazel/go/srcs.bzl":            {"go_srcs"},
		"bazel/go/sdk_command.bzl":     {"go_sdk_command"},
		"bazel/go/module_command.bzl":  {"go_module_command"},
		"bazel/go/coverage_binary.bzl": {"go_coverage_test_binary"},
		"bazel/sh/deadline.sh":         {"timed_service_test"},
	}
	wholly := map[string]string{repositories: "extract_go_module_proxy", proxy: "go_coverage_test_binary"}
	for _, name := range append(slices.Sorted(maps.Keys(kinds)), "") {
		c, dir := withRule(t, name)
		held := c.holds()
		before, why := held(dir)
		if why != "" {
			t.Errorf("a test that gets what a %q makes has no key: %s", name, why)
			continue
		}
		for file, by := range takers {
			at := filepath.Join(dir, filepath.FromSlash(file))
			raw, err := os.ReadFile(at)
			if err != nil {
				t.Fatal(err)
			}
			put(t, dir, file, string(raw)+map[bool]string{true: "\n// another\n", false: "\n# another\n"}[file == "go.work"])
			after, why := held(dir)
			if reader, ok := wholly[file]; ok && reader == name {
				if want := "The repository rule that makes it, in " + file + " with all that this loads, is not the one that was read"; !strings.Contains(why, want) {
					t.Errorf("an edit to %s leaves a test that gets what a %q makes no key because %q, want %q", file, name, why, want)
				}
			} else if moved, want := !slices.Equal(after, before), slices.Contains(by, name); why != "" || moved != want {
				t.Errorf("an edit to %s changes the keys of a test that gets what a %q makes: %t, want %t (%s)", file, name, moved, want, why)
			}
			put(t, dir, file, string(raw))
		}
	}
}

// A rule whose definition is not the one that was read leaves no key: it can take another file. Nor does one
// that takes a part of itself from another place, where an edit would leave the definition as it is.
func TestARuleThatIsNotTheOneThatWasReadLeavesNoKey(t *testing.T) {
	const tar = `"_tar_files": attr.label(default = Label("@tar//:files"), cfg = "exec"),`
	const srcs, proxy, archive, state = "bazel/go/srcs.bzl", "bazel/go/module_proxy.bzl", "bazel/go/inner_archive.bzl", "bazel/clickhouse/state.bzl"
	const loadsAspect, begins = `load(":inner_archive.bzl", "go_archive", "inner_archive")`, "def _clickhouse_state_impl("
	read := readOnce(t)
	outside := func(name string) string {
		return "takes a part of itself from " + name + ", which is given outside that statement"
	}
	for name, c := range map[string]struct{ kind, file, old, with, want string }{
		"another tar":                           {"extract_go_module_proxy", proxy, `"@tar//:files"`, `"@tar//:other"`, "is not the one that was read"},
		"one more tool":                         {"extract_go_module_proxy", proxy, tar, tar + "\n        " + `"_more": attr.label(default = "//x:y"),`, "is not the one that was read"},
		"its attributes from a name":            {"extract_go_module_proxy", proxy, tar, tar + "\n        **_COMMON", outside("_COMMON")},
		"one attribute from a name":             {"extract_go_module_proxy", proxy, tar, `"_tar_files": _TAR,`, outside("_TAR")},
		"a default from a name":                 {"extract_go_module_proxy", proxy, `default = Label("@tar//:files")`, `default = TAR`, outside("TAR")},
		"a default in a call of another kind":   {"extract_go_module_proxy", proxy, `attr.label(default = Label("@tar//:files")`, `attr.implementation(TAR`, outside("TAR")},
		"a default that a name chooses":         {"extract_go_module_proxy", proxy, `default = Label("@tar//:files")`, `default = {True: Label("@tar//:files"), False: "//x:y"}[(MODE == "x")]`, outside("MODE")},
		"attributes that a call makes":          {"extract_go_module_proxy", proxy, tar, tar + "\n        " + `"x": tool("//x:y"),`, outside("tool")},
		"a plain attribute from names":          {"extract_go_module_proxy", proxy, tar, tar + "\n        " + `"x": attr.string(default = _X, values = sorted(_MODES.keys())),`, "is not the one that was read"},
		"a label after a plain attribute":       {"extract_go_module_proxy", proxy, tar, `"x": attr.string(values = [(_X), _Y]), "_tar_files": attr.label(default = TAR),`, outside("TAR")},
		"labels in a dictionary from a name":    {"extract_go_module_proxy", proxy, tar, tar + "\n        " + `"x": attr.string_keyed_label_dict(default = _TOOLS),`, outside("_TOOLS")},
		"a plain attribute that is not called":  {"extract_go_module_proxy", proxy, tar, tar + "\n        " + `"x": [attr.string, _TAR][1],`, outside("_TAR")},
		"a function beside attr":                {"extract_go_module_proxy", proxy, tar, tar + "\n        " + `"x": [attr, int(_TAR)][1],`, outside("_TAR")},
		"a plain call of another name":          {"extract_go_module_proxy", proxy, tar, tar + "\n        " + `"x": tool.string(default = "//x:y"),`, outside("tool")},
		"a function of Starlark":                {"extract_go_module_proxy", proxy, `default = Label("@tar//:files")`, `default = sorted([Label("@tar//:files")])[0]`, "is not the one that was read"},
		"a function of Starlark over a name":    {"extract_go_module_proxy", proxy, `default = Label("@tar//:files")`, `default = sorted(_TARS)[0]`, outside("_TARS")},
		"another function of that name":         {"extract_go_module_proxy", proxy, "extract_go_module_proxy = rule(", "def sorted(x):\n    return x\n\nextract_go_module_proxy = rule(\n    toolchains = sorted([]),", outside("sorted")},
		"an aspect with another default":        {"go_srcs", archive, `    implementation = _inner_archive_impl,`, `    implementation = _inner_archive_impl,` + "\n" + `    attrs = {"_x": attr.label(default = "//x:y")},`, "the definition of inner_archive in " + archive + " is not the one that was read"},
		"an aspect that nobody read":            {"go_srcs", srcs, `aspects = [inner_archive],`, `aspects = [inner_archive, other],`, outside("other")},
		"a subrule that nobody read":            {"go_srcs", srcs, `    implementation = _go_srcs_impl,`, `    implementation = _go_srcs_impl,` + "\n    subrules = [_compile],", outside("_compile")},
		"a definition that goes on":             {"go_srcs", archive, "its inner test <name>_inner.\",\n)", "its inner test <name>_inner.\",\n) | other", outside("other")},
		"a definition given twice":              {"_clickhouse_state", state, "\ndef clickhouse_state(", "\n_clickhouse_state = wrap(_clickhouse_state)\n\ndef clickhouse_state(", "it gives _clickhouse_state a second time"},
		"a definition that is another's":        {"_clickhouse_state", state, "_clickhouse_state = rule(", "_clickhouse_state = make(", outside("make")},
		"no definition":                         {"_clickhouse_state", state, "_clickhouse_state = rule(", "_another = rule(", "the definition of _clickhouse_state in " + state + " is in no statement _clickhouse_state = ... of the file"},
		"a definition that is a function":       {"_clickhouse_state", state, "_clickhouse_state = rule(", "def _clickhouse_state():\n    pass\n\n_another = rule(", "is in no statement _clickhouse_state = ... of the file"},
		"a load of a file that is not there":    {"_clickhouse_state", state, begins, `load("//x:y.bzl", "z")` + "\n\n" + begins, "a file that its definition loads cannot be read"},
		"a load of a file beside it":            {"_clickhouse_state", state, begins, `load(":y.bzl", "z")` + "\n\n" + begins, "bazel/clickhouse/y.bzl: no such file"},
		"an aspect that another file gives":     {"go_srcs", srcs, loadsAspect, `load(":inner_archive.bzl", "go_archive")` + "\n" + `load(":module_command.bzl", "inner_archive")`, outside("inner_archive")},
		"an aspect under another's name":        {"go_srcs", srcs, loadsAspect, `load(":inner_archive.bzl", "go_archive", inner_archive = "go_archive")`, outside("inner_archive")},
		"an aspect that no load gives":          {"go_srcs", srcs, loadsAspect, `load(":inner_archive.bzl", "go_archive")`, outside("inner_archive")},
		"an aspect that the file gives itself":  {"go_srcs", srcs, loadsAspect, `load(":inner_archive.bzl", "go_archive")` + "\n\ninner_archive = aspect(implementation = print)", outside("inner_archive")},
		"a load of Bazel's attr":                {"_clickhouse_state", state, begins, `load("//bazel/go:srcs.bzl", "attr")` + "\n\n" + begins, outside("attr")},
		"a load of Bazel's rule by an alias":    {"_clickhouse_state", state, begins, `load("//bazel/go:srcs.bzl", rule = "go_srcs")` + "\n\n" + begins, outside("rule")},
		"a load of the aspect as Bazel's rule":  {"go_srcs", srcs, loadsAspect, `load(":inner_archive.bzl", "go_archive", "inner_archive", rule = "inner_archive")`, outside("rule")},
		"the aspect by its file's full label":   {"go_srcs", srcs, loadsAspect, `load("//bazel/go:inner_archive.bzl", "go_archive", "inner_archive")`, ""},
		"another attr before a tab":             {"_clickhouse_state", state, begins, "attr\t= struct()\n\n" + begins, outside("attr")},
		"another rule after a tab":              {"_clickhouse_state", state, begins, "def\trule(**kwargs):\n    pass\n\n" + begins, outside("rule")},
		"another rule in the file":              {"_clickhouse_state", state, begins, "def rule(**kwargs):\n    pass\n\n" + begins, outside("rule")},
		"another attr after an odd string":      {"_clickhouse_state", state, begins, "x = \"\"\"a \\\"\"\" \"\"\"\nattr = struct()\ny = \"\"\"b \\\"\"\" \"\"\"\n\n" + begins, outside("attr")},
		"a function's own attr":                 {"_clickhouse_state", state, begins, "def f(attr, rule):\n    for None in attr:\n        attr = rule\n\n" + begins, ""},
		"a load with a comment before it":       {"_clickhouse_state", state, begins, "load(\n    # the \"shared\" part\n    \"//x:y.bzl\",\n    \"z\",\n)\n\n" + begins, "a file that its definition loads cannot be read"},
		"a load by a file that the rule takes":  {"extract_go_module_proxy", "bazel/deb/repositories.bzl", "def _host_runtime(", "load(\"//x:y.bzl\", \"z\")\n\ndef _host_runtime(", "The repository rule that makes it, in bazel/deb/repositories.bzl, or a file that this loads, cannot be read"},
		"a file that the repository rule reads": {"extract_go_module_proxy", "bazel/deb/repositories.bzl", "    machine = _ARCH.get(rctx.os.arch)", "    rctx.read(Label(\"//tools:strip.sh\"))\n    machine = _ARCH.get(rctx.os.arch)", "The repository rule that makes it, in bazel/deb/repositories.bzl"},
		"a tool of the repository rule":         {"extract_go_module_proxy", "bazel/deb/repositories.bzl", `"executables": attr.string_dict(mandatory = True),`, `"executables": attr.string_dict(mandatory = True),` + "\n        " + `"_strip": attr.label(default = "//tools:strip.sh"),`, "The repository rule that makes it, in bazel/deb/repositories.bzl"},
		"a file that the modules' rule reads":   {"go_coverage_test_binary", proxy, "def _go_module_proxy_repository_impl(rctx):", "def _go_module_proxy_repository_impl(rctx):\n    rctx.read(Label(\"//x:y\"))", "The repository rule that makes it, in bazel/go/module_proxy.bzl"},
		"other modules for the proxy":           {"go_coverage_test_binary", proxy, "\"@@//bazel/tools:nats-server-modules/v2.10.29/go.mod\",\n        \"@@//bazel/tools:nats-server-modules/v2.10.29/go.sum\",\n    ],\n    \"served\"", "\"@@//bazel/tools:nats-server-modules/v2.10.29/go.mod\",\n        \"@@//bazel/tools:nats-server-modules/v2.10.29/go.sum\",\n        \"@@//tools:next/go.mod\",\n    ],\n    \"served\"", "The repository rule that makes it, in bazel/go/module_proxy.bzl"},
		"another program for the modules":       {"go_module_proxy", proxy, `default = Label("//bazel/go:module-proxy.sh")`, `default = Label("//x:module-proxy.sh")`, "the definition of go_module_proxy in bazel/go/module_proxy.bzl is not the one that was read"},
		"an edit to what implements the rule":   {"extract_go_module_proxy", proxy, `mnemonic = "ExtractGoModuleProxy"`, `mnemonic = "Another"`, ""},
	} {
		why := read(c.kind, c.file, func(raw string) string {
			if strings.Count(raw, c.old) != 1 {
				t.Fatalf("%s: %s holds the text %d times", name, c.file, strings.Count(raw, c.old))
			}
			return strings.Replace(raw, c.old, c.with, 1)
		})
		if c.want == "" && why != "" || c.want != "" && (!strings.Contains(why, c.want) || !strings.Contains(why, "of the kind "+c.kind)) {
			t.Errorf("%s leaves no key because %q, want %q", name, why, c.want)
		}
	}
	captured, dir := withRule(t, "_clickhouse_state")
	if err := os.Remove(filepath.Join(dir, "bazel", "clickhouse", "state.bzl")); err != nil {
		t.Fatal(err)
	}
	if _, why := captured.held(dir); !strings.Contains(why, "the file that defines it cannot be read") {
		t.Errorf("without the file that defines the rule, the test has no key because %q", why)
	}
}

// A repository rule is read with all that its file loads of the checkout, so an edit to a file that it loads is
// an edit to its text too.
func TestARepositoryRuleIsReadWithAllThatItsFileLoads(t *testing.T) {
	root := t.TempDir()
	put(t, root, "x/BUILD.bazel", "\n")
	put(t, root, "x/a.bzl", "load(\":b.bzl\", \"y\")\n\nfetch = repository_rule(implementation = y)\n")
	put(t, root, "x/b.bzl", "def y(rctx):\n    pass\n")
	before, err := whole(root, &module{}, "x/a.bzl")
	if err != nil {
		t.Fatal(err)
	}
	put(t, root, "x/b.bzl", "def y(rctx):\n    rctx.read(Label(\"//x:z\"))\n")
	if after, err := whole(root, &module{}, "x/a.bzl"); err != nil || after == before {
		t.Errorf("an edit to a file that the rule loads leaves its text %q (%v)", after, err)
	}
}

// A subrule that a definition names is read with it, and an edit to the subrule then leaves no key too.
func TestTheSubruleOfAReadRuleIsReadWithIt(t *testing.T) {
	const rule = "made = rule(\n    implementation = _impl,\n    subrules = [_compile],\n)"
	const part = "_compile = subrule(implementation = _compile_impl, attrs = {\"_t\": attr.label(default = \"//x:y\")})"
	root := t.TempDir()
	k := kind{defined: []definition{{"x/a.bzl", "made", shortDigest(rule)}, {"x/a.bzl", "_compile", shortDigest(part)}}}
	put(t, root, "x/a.bzl", part+"\n\n"+rule+"\n")
	put(t, root, "x/BUILD.bazel", "exports_files([\"y\", \"z\"])\n")
	put(t, root, "x/y", "")
	if files, why := k.inputs(root, &module{}, "made"); why != "" || !slices.Equal(files, []string{"x/y", "x/a.bzl"}) {
		t.Errorf("the kind takes %q (%s), want the file that the subrule names and its own", files, why)
	}
	put(t, root, "x/a.bzl", strings.Replace(part, "//x:y", "//x:z", 1)+"\n\n"+rule+"\n")
	if _, why := k.inputs(root, &module{}, "made"); !strings.Contains(why, "the definition of _compile in x/a.bzl is not the one that was read") {
		t.Errorf("another subrule leaves no key because %q", why)
	}
}

// A definition that names another repository is read with what MODULE.bazel says of it, in whichever form of a
// string it names it.
func TestALabelOfAnotherRepositoryIsSeenInEveryFormOfAString(t *testing.T) {
	for label, want := range map[string]string{
		`"//x:y"`:            "",
		`"a doc"`:            "",
		`"@none//:x"`:        `names "@none//:x"`,
		`'@none//:x'`:        `names '@none//:x'`,
		`r"@none//:x"`:       `names r"@none//:x"`,
		`"""@none//:x"""`:    `names """@none//:x"""`,
		`"\100none//:x"`:     `names "\100none//:x"`,
		`Label("@none//:x")`: `names "@none//:x"`,
	} {
		rule := "made = rule(implementation = _impl, attrs = {\"_t\": attr.label(default = " + label + ")})"
		root := t.TempDir()
		put(t, root, "x/a.bzl", rule+"\n")
		put(t, root, "x/BUILD.bazel", "exports_files([\"y\"])\n")
		put(t, root, "x/y", "")
		k := kind{defined: []definition{{"x/a.bzl", "made", shortDigest(rule)}}}
		if _, why := k.inputs(root, &module{}, "made"); want == "" && why != "" || want != "" && !strings.Contains(why, want+". What decides that, nothing in MODULE.bazel") {
			t.Errorf("a definition that names %s leaves no key because %q, want %q", label, why, want)
		}
	}
}

// A file that a definition names is the file at the place of its label only where the BUILD file of its package
// gives it to exports_files by its name: Bazel then lets no other target of the package have that name. In any
// other form the label can stand for another file, and a test that gets what the rule makes has no key.
func TestAFileThatADefinitionNamesIsTheOneThatItsPackageExports(t *testing.T) {
	const exports, gives, none = `exports_files(["w", "y"], visibility = ["//visibility:public"])`, "x/BUILD.bazel gives y to no exports_files by its name", "It names no file of a package"
	const meaning = " of x/BUILD.bazel gives exports_files another meaning"
	const y = "x/y"
	for name, c := range map[string]struct {
		label string
		files map[string]string
		want  string // the file that the keys hold by the label, "" for a program, or a part of the reason for no key
	}{
		"exported":                            {"//x:y", map[string]string{"x/BUILD.bazel": exports, y: ""}, y},
		"exported beside another target":      {"//x:y", map[string]string{"x/BUILD.bazel": "alias(name = \"z\", actual = \":w\")\n" + exports, y: ""}, y},
		"exported beside the definition":      {":y", map[string]string{"x/BUILD.bazel": exports, y: ""}, y},
		"exported by a file BUILD":            {"//x:y", map[string]string{"x/BUILD": exports, y: ""}, y},
		"exported with the package's name":    {"//x/z", map[string]string{"x/z/BUILD.bazel": `exports_files(["z"])`, "x/z/z": ""}, "x/z/z"},
		"a program":                           {"//bazel/go/internal/seedcache", nil, ""},
		"given to an alias":                   {"//x:y", map[string]string{"x/BUILD.bazel": `alias(name = "y", actual = "//z:y")`, y: ""}, gives},
		"another file exported":               {"//x:y", map[string]string{"x/BUILD.bazel": `exports_files(["w"])`, y: ""}, gives},
		"in a list that is added to":          {"//x:y", map[string]string{"x/BUILD.bazel": `exports_files(["y"] + W)`, y: ""}, gives},
		"in a list that a condition chooses":  {"//x:y", map[string]string{"x/BUILD.bazel": `exports_files(["y"] if X else [])`, y: ""}, gives},
		"in a list with a name":               {"//x:y", map[string]string{"x/BUILD.bazel": `exports_files(["y", W])`, y: ""}, gives},
		"in a list in another form":           {"//x:y", map[string]string{"x/BUILD.bazel": `exports_files(['y'])`, y: ""}, gives},
		"in a tuple":                          {"//x:y", map[string]string{"x/BUILD.bazel": `exports_files(("y",))`, y: ""}, gives},
		"from a glob":                         {"//x:y", map[string]string{"x/BUILD.bazel": `exports_files(glob(["*"]))`, y: ""}, gives},
		"in a comment":                        {"//x:y", map[string]string{"x/BUILD.bazel": `# exports_files(["y"])`, y: ""}, gives},
		"in another call":                     {"//x:y", map[string]string{"x/BUILD.bazel": `filegroup(["y"])`, y: ""}, gives},
		"given to the name exports_files":     {"//x:y", map[string]string{"x/BUILD.bazel": `exports_files = ["y"]`, y: ""}, "line 1" + meaning},
		"after a load of exports_files":       {"//x:y", map[string]string{"x/BUILD.bazel": "load(\"//z:e.bzl\", \"exports_files\")\n" + exports, y: ""}, "line 1" + meaning},
		"after a load by another name":        {"//x:y", map[string]string{"x/BUILD.bazel": "load(\"//z:e.bzl\", exports_files = \"e\")\n" + exports, y: ""}, "line 1" + meaning},
		"after exports_files is given":        {"//x:y", map[string]string{"x/BUILD.bazel": "exports_files = alias\n" + exports, y: ""}, "line 1" + meaning},
		"beside its name in another target":   {"//x:y", map[string]string{"x/BUILD.bazel": exports + "\nw = [exports_files]", y: ""}, "line 2" + meaning},
		"in a call that goes on":              {"//x:y", map[string]string{"x/BUILD.bazel": `exports_files(["y"]) if X else alias(name = "y", actual = "//z:y")`, y: ""}, "line 1" + meaning},
		"after a prelude":                     {"//x:y", map[string]string{"x/BUILD.bazel": exports, y: "", "tools/build_rules/prelude_bazel": `load("//z:e.bzl", "exports_files")`}, "Bazel puts tools/build_rules/prelude_bazel before every BUILD file"},
		"by a BUILD that Bazel does not read": {"//x:y", map[string]string{"x/BUILD.bazel": "\n", "x/BUILD": exports, y: ""}, gives},
		"made by a rule":                      {"//x:y", map[string]string{"x/BUILD.bazel": `genrule(name = "g", outs = ["y"], cmd = "")`}, none},
		"of a directory BUILD":                {"//x:y", map[string]string{"x/BUILD/z": exports, y: ""}, none},
		"of a directory":                      {"//x:y", map[string]string{"x/BUILD.bazel": exports, "x/y/z": ""}, none},
		"of a rule":                           {"//x", map[string]string{"x/BUILD.bazel": exports}, none},
	} {
		rule := "made = rule(implementation = _impl, attrs = {\"_t\": attr.label(default = \"" + c.label + "\")})"
		root := t.TempDir()
		put(t, root, "x/a.bzl", rule+"\n")
		for file, body := range c.files {
			put(t, root, file, body+"\n")
		}
		k := kind{defined: []definition{{"x/a.bzl", "made", shortDigest(rule)}}}
		files, why := k.inputs(root, &module{}, "made")
		held := slices.DeleteFunc(slices.Clone(files), func(f string) bool { return f == "x/a.bzl" })
		var want []string
		if c.want != "" {
			want = []string{c.want}
		}
		if strings.Contains(c.want, " ") && !strings.Contains(why, c.want) || !strings.Contains(c.want, " ") && (why != "" || !slices.Equal(held, want)) {
			t.Errorf("a definition that names %s %s takes %q and leaves no key because %q, want %q", c.label, name, files, why, c.want)
		}
	}
}

// No kind takes a .bzl file today, but one that a rule takes is read with all that it loads, as the file that
// defines the rule is.
func TestABzlFileThatARuleTakesIsReadWithWhatItLoads(t *testing.T) {
	root := t.TempDir()
	put(t, root, "x/BUILD.bazel", "\n")
	put(t, root, "x/taken.bzl", "load(\"//x:loaded.bzl\", \"y\")\n")
	put(t, root, "x/loaded.bzl", "y = 1\n")
	files, why := kind{takes: []string{"x/taken.bzl"}}.inputs(root, &module{}, "made")
	if why != "" || !slices.Contains(files, "x/taken.bzl") || !slices.Contains(files, "x/loaded.bzl") {
		t.Errorf("a rule that takes x/taken.bzl takes %q and leaves no key because %q, want that file and x/loaded.bzl", files, why)
	}
}

// A file in a form that testkeys does not read leaves no key, since the form can load a file or give a name
// another meaning. The reason says which line it is and which forms it can take.
func TestAFormThatIsNotReadLeavesNoKey(t *testing.T) {
	const state, begins, taken = "bazel/clickhouse/state.bzl", "def _clickhouse_state_impl(", "bazel/deb/repositories.bzl"
	type form struct {
		text string
		line int // of the text
	}
	loads := map[string]form{
		"a load by the repository's own name":   {`load("@@//x:y.bzl", "z")`, 1},
		"a load by the main repository's name":  {`load("@//x:y.bzl", "z")`, 1},
		"a load by this module's name":          {`load("@legion//x:y.bzl", "z")`, 1},
		"a load in single quotes":               {`load('//x:y.bzl', 'z')`, 1},
		"such a load with a comment":            {"load(  # the 'shared' part\n    '//x:y.bzl',\n    'z',\n)", 1},
		"a load with a space":                   {`load ("//x:y.bzl", "z")`, 1},
		"a load of a raw string":                {`load(r"//x:y.bzl", "z")`, 1},
		"a load in three quotes":                {`load("""//x:y.bzl""", "z")`, 1},
		"a load over a line's end":              {"load(\\\n\"//x:y.bzl\", \"z\")", 1},
		"a load with an escape":                 {`load("//x\072y.bzl", "z")`, 1},
		"a load after another statement":        {`x = 1; load("//x:y.bzl", "z")`, 1},
		"a load of a name in single quotes":     {`load("//bazel/go:srcs.bzl", 'attr')`, 1},
		"a load of a name as a raw string":      {`load("//bazel/go:srcs.bzl", r"attr")`, 1},
		"a load of a name with an escape":       {`load("//bazel/go:srcs.bzl", "\141ttr")`, 1},
		"a load with an alias in another shape": {`load("//bazel/go:srcs.bzl", attr="go_srcs")`, 1},
		"a load that gives a name twice":        {`load("//bazel/go:srcs.bzl", "attr", attr = "go_srcs")`, 1},
		"a load under a condition":              {"if True:\n    load(\"//x:y.bzl\", \"z\")", 2},
		"a load in a function":                  {"def f():\n    load(\"//x:y.bzl\", \"z\")", 2},
	}
	statements := map[string]form{
		"another attr in a tuple":             {"x, attr = 1, struct()", 1},
		"another attr in round brackets":      {"(x, attr) = (1, struct())", 1},
		"another attr in square brackets":     {"[x, attr] = [1, struct()]", 1},
		"another attr in inner brackets":      {"x, (y, [attr]) = 1, (2, [struct()])", 1},
		"another attr over several lines":     {"(\n    x,\n    attr,\n) = (1, struct())", 1},
		"another attr in brackets of its own": {"(attr  # the one of Bazel\n) = struct()", 1},
		"another attr beside a string":        {"d = {}\nd[\"k\"], attr = 1, struct()", 2},
		"another attr after another":          {"x = 1; attr = struct()", 1},
		"another attr over a line's end":      {"attr \\\n    = struct()", 1},
		"another rule over a line's end":      {"def \\\n    rule(**kwargs):\n    pass", 1},
		"a function in another shape":         {"def f[T](x):\n    pass", 1},
		"a call alone":                        {"print(attr)", 1},
		"a comparison alone":                  {"x == 1", 1},
		"a word alone":                        {"pass", 1},
		"a string that goes on":               {`"a".format(attr)`, 1},
	}
	read := readOnce(t)
	check := func(name, kind, file, before string, c form) {
		var head string
		why := read(kind, file, func(raw string) string {
			var tail string
			var found bool
			if head, tail, found = strings.Cut(raw, before); !found {
				t.Fatalf("%s does not hold %q", file, before)
			}
			return head + c.text + "\n\n" + before + tail
		})
		want := fmt.Sprintf(`testkeys cannot read line %d of %s: write each statement at the top level of the file in one of four forms, load("//x:y.bzl", "name", other = "name"), def name(...), name = value or a string, from the start of a line`, strings.Count(head, "\n")+c.line, file)
		if !strings.Contains(why, want) || !strings.Contains(why, "of the kind "+kind) {
			t.Errorf("%s leaves no key because %q, want %q", name, why, want)
		}
	}
	for name, c := range loads {
		check(name, "_clickhouse_state", state, begins, c)
		check(name+", in a file that the rule takes", "extract_go_module_proxy", taken, "def _host_runtime(", c)
	}
	for name, c := range statements {
		check(name, "_clickhouse_state", state, begins, c)
	}
}

// Each statement of a file ends where Starlark ends it, whatever its strings, brackets and comments hold.
func TestTheStatementsOfAFile(t *testing.T) {
	const whole = "a = rule(\n    doc = \"\"\"one )\n)\n\"\"\",  # ) and (\n    attrs = {\"b\": attr.label(doc = 'it\\'s )', default = r\"\\d)\"), \"c\": attr.label(doc = \"a \\\")\", default = r'\\d)'), \"d\": attr.label(doc = '''it's )''', default = None)},\n)"
	want := []string{
		"\"\"\"A def and an = in a string.\n\ndef no(x):\nx = 1\n\"\"\"",
		"load(  # the \"shared\" part )\n    \"//x:y.bzl\",\n    \"z\",  # and (\n    y = \"w\",\n)",
		"b = 1",
		"c = 2",
		whole,
		"d = [\n] + [\n]",
		"e = {\n\"k\": \"# no comment\",\n} | {\n}",
		"def f(x):\n    '''\ny = 2\n'''\n\n    return (\nx\n)",
		"def g(): return \"\"",
		"h = \"one \\\ni = 3\"",
		"j = '''\\'''\nk = 4\n'''",
		"l = rule() | other",
		"m = ''",
	}
	for _, between := range []string{"\n", "\n\n# n = 5 (\n\n", "  # n = 5 \"\n", "\r\n"} {
		line := 1
		statements, err := statementsOf("x/a.bzl", strings.Join(want, between)+between)
		if err != nil || len(statements) != len(want) {
			t.Fatalf("with %q between them, the file has %d statements (%v), want %d", between, len(statements), err, len(want))
		}
		for i, s := range statements {
			if s.text != want[i] || s.line != line {
				t.Errorf("with %q between them, statement %d is %q in line %d, want %q in line %d", between, i, s.text, s.line, want[i], line)
			}
			line += strings.Count(want[i]+between, "\n")
		}
	}
	given, err := givenBy("x/a.bzl", strings.Join(want, "\n"))
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(slices.Sorted(maps.Keys(given)), " "); got != "a b c d e f g h j l m y z" {
		t.Errorf("the file gives %s", got)
	}
	if from := given["y"]; from != (givenName{file: "x/y.bzl", name: "w"}) {
		t.Errorf("y comes from %v", from)
	}
	if why := (kind{}).outside(given, given["a"].text); why != "" {
		t.Errorf("the statement %s", why)
	}
	const plainOnly = "o = rule(attrs = {\"b\": attr.string(values = sorted(_X))})"
	if why := (kind{}).outside(given, plainOnly); why != "" {
		t.Errorf("a rule with a plain attribute alone %s", why)
	}
	given["attr"] = givenName{file: "x/y.bzl", name: "attr"}
	if why := (kind{}).outside(given, plainOnly); !strings.HasPrefix(why, "takes a part of itself from attr,") {
		t.Errorf("a rule with a plain attribute of another attr is refused because %q", why)
	}
	for text, line := range map[string]int{
		"  a = 1\n":                             1,
		"a = 1\n    b = 2\n":                    2,
		"a = 1\n\fb = 2\n":                      2,
		"def a():\n    b = 1\n\fc = 2":          3,
		"b = 1\na = rule(\n\nc = 2":             2,
		"a = 1)\nb = (2\n":                      1,
		"a = 'b\n":                              1,
		"a = \"b\nc = \"d\n":                    1,
		"a = 1\n\nb = \"\"\"c\nd = 1":           3,
		"a = 1\nload(\"//x:y.bzl\", \"z\") + 1": 2,
	} {
		if _, err := statementsOf("x/a.bzl", text); err == nil || !strings.HasPrefix(err.Error(), fmt.Sprintf("testkeys cannot read line %d of x/a.bzl: ", line)) {
			t.Errorf("%q is refused because %v, want line %d named", text, err, line)
		}
	}
}
