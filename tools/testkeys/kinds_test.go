package main

import (
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// checkoutRoot is this repository, whose rule files the test gets as data.
var checkoutRoot = filepath.Join("..", "..")

// Each rule of this repository in kinds is the one that a person read. Where this fails, read which files
// the rule takes by itself, correct its takes, and move the digest.
func TestEveryKindIsTheOneThatWasRead(t *testing.T) {
	for _, name := range slices.Sorted(maps.Keys(kinds)) {
		files, why := kinds[name].inputs(checkoutRoot, name)
		if why != "" {
			t.Error(why)
		}
		for _, f := range files {
			if _, err := os.Stat(filepath.Join(checkoutRoot, filepath.FromSlash(f))); err != nil {
				t.Errorf("the kind %s takes %s: %v", name, f, err)
			}
		}
	}
	made := regexp.MustCompile(`(?m)^(\w+) = rule\(`)
	found := 0
	for _, dir := range []string{"clickhouse", "go", "tools"} {
		names, err := filepath.Glob(filepath.Join(checkoutRoot, "bazel", dir, "*.bzl"))
		if err != nil {
			t.Fatal(err)
		}
		for _, file := range names {
			raw, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			for _, m := range made.FindAllStringSubmatch(string(raw), -1) {
				if k, known := kinds[m[1]]; known {
					found++
					if !slices.ContainsFunc(k.defined, func(d definition) bool { return d.name == m[1] }) {
						t.Errorf("%s defines %s, which kinds takes for a rule of a module", file, m[1])
					}
				}
			}
		}
	}
	if found != 8 {
		t.Errorf("the rule files define %d of the kinds, want 8, so this test compares too little", found)
	}
}

// The runner of two kinds, which their definitions name, is built from its own package alone. Every key holds
// that package, with all of bazel/go. A dependency elsewhere would be in no key: add it to takes.
func TestTheRunnerOfTheKindsIsBuiltFromItsPackageAlone(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join(checkoutRoot, "bazel", "go", "internal", "actionrunner", "BUILD.bazel"))
	if err != nil {
		t.Fatal(err)
	}
	if part := builtElsewhere(string(raw)); part != "" {
		t.Errorf("the runner's BUILD.bazel holds %s, so another package can be a part of it", part)
	}
	const library = `srcs = ["main.go"],`
	for more, want := range map[string]string{
		`deps = ["//x:y"],`: "deps", `data = [":z"],`: "data", `embed = ["//x:y"],`: `"//x:y"`, `embed = ["@x//:y"],`: `"@x//:y"`, `**COMMON,`: "COMMON",
	} {
		if got := builtElsewhere(strings.Replace(string(raw), library, library+"\n    "+more, 1)); got != want {
			t.Errorf("of the runner's BUILD.bazel with %s, %q can bring in another package, want %q", more, got, want)
		}
	}
}

// builtElsewhere gives the first part of a BUILD file that can bring in something of another package: an
// argument or a name that the runner's file does not use, or a label of another package that is no load and
// no visibility.
func builtElsewhere(text string) string {
	known := []string{"go_library", "go_binary", "name", "srcs", "importpath", "embed"}
	parts := starlarkOf(text)
	for i := 0; i < len(parts); i++ {
		switch part := parts[i]; {
		case part == "load" || part == "visibility":
			for i < len(parts) && parts[i] != ")" && parts[i] != "]" {
				i++
			}
		case strings.HasPrefix(part, `"//`), strings.HasPrefix(part, `"@`):
			return part
		case regexp.MustCompile(`^\w+$`).MatchString(part) && !slices.Contains(known, part):
			return part
		}
	}
	return ""
}

// placeRules copies the files that rules of these kinds take by themselves into a checkout.
func placeRules(t *testing.T, dir string, names []string) {
	t.Helper()
	for _, name := range names {
		files, why := kinds[name].inputs(checkoutRoot, name)
		if why != "" {
			t.Fatal(why)
		}
		for _, f := range files {
			raw, err := os.ReadFile(filepath.Join(checkoutRoot, filepath.FromSlash(f)))
			if err != nil {
				t.Fatal(err)
			}
			put(t, dir, f, string(raw))
		}
	}
}

// withRule is a test that gets a file that a rule of this kind makes, in a checkout with the real rule files.
func withRule(t *testing.T, name string) (c *captured, dir string) {
	t.Helper()
	c, dir = capture(t, clockTest), t.TempDir()
	placeRules(t, dir, slices.Collect(maps.Keys(kinds)))
	put(t, dir, "go.work", "go 1.27\n")
	if name != "" {
		c.add("//bazel/casecap:check", "//x:made", name)
		c.gives("made", "//x:made")
	}
	c.place(dir)
	return c, dir
}

// An edit to a file that a rule takes by itself changes every key of a test that gets what the rule makes,
// and no key of another test. So does an edit to the file that defines the rule.
func TestAFileThatARuleTakesByItselfIsInItsKeysAlone(t *testing.T) {
	const pinned, proxy = "bazel/tools/go-module-pinned.sh", "bazel/go/module_proxy.bzl"
	takers := map[string][]string{
		pinned:                         {"go_coverage_test_binary", "go_module_proxy"},
		"go.work":                      {"go_coverage_test_binary"},
		"bazel/deb/tar.lock.json":      {"extract_go_module_proxy"},
		"bazel/deb/repositories.bzl":   {"extract_go_module_proxy"},
		"bazel/clickhouse/state.bzl":   {"_clickhouse_state"},
		proxy:                          {"extract_go_module_proxy", "go_module_proxy"},
		"bazel/go/inner_archive.bzl":   {"go_srcs"},
		"bazel/go/srcs.bzl":            {"go_srcs"},
		"bazel/go/sdk_command.bzl":     {"go_sdk_command"},
		"bazel/go/module_command.bzl":  {"go_module_command"},
		"bazel/go/coverage_binary.bzl": {"go_coverage_test_binary"},
	}
	for _, name := range append(slices.Sorted(maps.Keys(kinds)), "") {
		c, dir := withRule(t, name)
		before, why := c.held(dir)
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
			after, why := c.held(dir)
			if moved, want := !slices.Equal(after, before), slices.Contains(by, name); why != "" || moved != want {
				t.Errorf("an edit to %s changes the keys of a test that gets what a %q makes: %t, want %t (%s)", file, name, moved, want, why)
			}
			put(t, dir, file, string(raw))
		}
	}
}

// A rule whose definition is not the one that was read leaves no key: it can take another file. Nor does one
// that takes a part of itself from another place, where an edit would leave the definition as it is.
func TestARuleThatIsNotTheOneThatWasReadLeavesNoKey(t *testing.T) {
	const tar = `"_tar": attr.label(default = "@tar//:tar", executable = True, cfg = "exec"),`
	const srcs, proxy, archive, state = "bazel/go/srcs.bzl", "bazel/go/module_proxy.bzl", "bazel/go/inner_archive.bzl", "bazel/clickhouse/state.bzl"
	const loadsAspect, begins = `load(":inner_archive.bzl", "go_archive", "inner_archive")`, "def _clickhouse_state_impl("
	outside := func(name string) string {
		return "takes a part of itself from " + name + ", which is given outside that statement"
	}
	for name, c := range map[string]struct{ kind, file, old, with, want string }{
		"another tar":                          {"extract_go_module_proxy", proxy, `"@tar//:tar"`, `"@tar//:other"`, "is not the one that was read"},
		"one more tool":                        {"extract_go_module_proxy", proxy, tar, tar + "\n        " + `"_more": attr.label(default = "//x:y"),`, "is not the one that was read"},
		"its attributes from a name":           {"extract_go_module_proxy", proxy, tar, tar + "\n        **_COMMON", outside("_COMMON")},
		"one attribute from a name":            {"extract_go_module_proxy", proxy, tar, `"_tar": _TAR,`, outside("_TAR")},
		"a default from a name":                {"extract_go_module_proxy", proxy, `default = "@tar//:tar"`, `default = TAR`, outside("TAR")},
		"attributes that a call makes":         {"extract_go_module_proxy", proxy, tar, tar + "\n        " + `"x": tool("//x:y"),`, outside("tool")},
		"an aspect with another default":       {"go_srcs", archive, `    implementation = _inner_archive_impl,`, `    implementation = _inner_archive_impl,` + "\n" + `    attrs = {"_x": attr.label(default = "//x:y")},`, "the definition of inner_archive in " + archive + " is not the one that was read"},
		"an aspect that nobody read":           {"go_srcs", srcs, `aspects = [inner_archive],`, `aspects = [inner_archive, other],`, outside("other")},
		"a subrule that nobody read":           {"go_srcs", srcs, `    implementation = _go_srcs_impl,`, `    implementation = _go_srcs_impl,` + "\n    subrules = [_compile],", outside("_compile")},
		"a definition that goes on":            {"_clickhouse_state", "bazel/clickhouse/state.bzl", "\ndef clickhouse_state(", "\n_clickhouse_state = wrap(_clickhouse_state)\n\ndef clickhouse_state(", "is given 2 times, and not once"},
		"a definition that is another's":       {"_clickhouse_state", "bazel/clickhouse/state.bzl", "_clickhouse_state = rule(", "_clickhouse_state = make(", "is no call of rule, aspect or subrule"},
		"no definition":                        {"_clickhouse_state", "bazel/clickhouse/state.bzl", "_clickhouse_state = rule(", "_another = rule(", "is given 0 times, and not once"},
		"a load by the repository's own name":  {"_clickhouse_state", "bazel/clickhouse/state.bzl", "def _clickhouse_state_impl(", "load(\"@@//x:y.bzl\", \"z\")\n\ndef _clickhouse_state_impl(", "a file that its definition loads cannot be read"},
		"a load of a file that is not there":   {"_clickhouse_state", "bazel/clickhouse/state.bzl", "def _clickhouse_state_impl(", "load(\"//x:y.bzl\", \"z\")\n\ndef _clickhouse_state_impl(", "a file that its definition loads cannot be read"},
		"an aspect that another file gives":    {"go_srcs", srcs, loadsAspect, `load(":inner_archive.bzl", "go_archive")` + "\n" + `load(":module_command.bzl", "inner_archive")`, outside("inner_archive")},
		"an aspect under another's name":       {"go_srcs", srcs, loadsAspect, `load(":inner_archive.bzl", "go_archive", inner_archive = "go_archive")`, outside("inner_archive")},
		"an aspect that no load gives":         {"go_srcs", srcs, loadsAspect, `load(":inner_archive.bzl", "go_archive")`, outside("inner_archive")},
		"an aspect that the file gives itself": {"go_srcs", srcs, loadsAspect, `load(":inner_archive.bzl", "go_archive")` + "\n\ninner_archive = aspect(implementation = print)", outside("inner_archive")},
		"a load of Bazel's attr":               {"_clickhouse_state", state, begins, `load("//bazel/go:srcs.bzl", "attr")` + "\n\n" + begins, outside("attr")},
		"a load of Bazel's rule by an alias":   {"_clickhouse_state", state, begins, `load("//bazel/go:srcs.bzl", rule = "go_srcs")` + "\n\n" + begins, outside("rule")},
		"another attr in the file":             {"_clickhouse_state", state, begins, "x, attr = 1, struct()\n\n" + begins, outside("attr")},
		"another rule in the file":             {"_clickhouse_state", state, begins, "def rule(**kwargs):\n    pass\n\n" + begins, outside("rule")},
		"a load by this module's name":         {"_clickhouse_state", state, begins, `load("@legion//x:y.bzl", "z")` + "\n\n" + begins, "a file that its definition loads cannot be read"},
		"a load in single quotes":              {"_clickhouse_state", state, begins, `load('//x:y.bzl', 'z')` + "\n\n" + begins, "a file that its definition loads cannot be read"},
		"a load with a comment before it":      {"_clickhouse_state", state, begins, "load(\n    # the \"shared\" part\n    \"//x:y.bzl\",\n    \"z\",\n)\n\n" + begins, "a file that its definition loads cannot be read"},
		"such a load in single quotes":         {"_clickhouse_state", state, begins, "load(  # the 'shared' part\n    '//x:y.bzl',\n    'z',\n)\n\n" + begins, "a file that its definition loads cannot be read"},
		"a load by a file that the rule takes": {"extract_go_module_proxy", "bazel/deb/repositories.bzl", "def _host_runtime(", "load(\"//x:y.bzl\", \"z\")\n\ndef _host_runtime(", "a file that its definition loads cannot be read"},
		"an edit to what implements the rule":  {"extract_go_module_proxy", proxy, `mnemonic = "ExtractGoModuleProxy"`, `mnemonic = "Another"`, ""},
	} {
		captured, dir := withRule(t, c.kind)
		at := filepath.Join(dir, filepath.FromSlash(c.file))
		raw, err := os.ReadFile(at)
		if err != nil || strings.Count(string(raw), c.old) != 1 {
			t.Fatalf("%s: %s holds the text %d times (%v)", name, c.file, strings.Count(string(raw), c.old), err)
		}
		put(t, dir, c.file, strings.Replace(string(raw), c.old, c.with, 1))
		if _, why := captured.held(dir); c.want == "" && why != "" || c.want != "" && (!strings.Contains(why, c.want) || !strings.Contains(why, "of the kind "+c.kind)) {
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

// A subrule that a definition names is read with it, and an edit to the subrule then leaves no key too.
func TestTheSubruleOfAReadRuleIsReadWithIt(t *testing.T) {
	const rule = "made = rule(\n    implementation = _impl,\n    subrules = [_compile],\n)"
	const part = "_compile = subrule(implementation = _compile_impl, attrs = {\"_t\": attr.label(default = \"//x:y\")})"
	root := t.TempDir()
	k := kind{defined: []definition{{"x/a.bzl", "made", shortDigest(rule)}, {"x/a.bzl", "_compile", shortDigest(part)}}}
	put(t, root, "x/a.bzl", part+"\n\n"+rule+"\n")
	if files, why := k.inputs(root, "made"); why != "" || !slices.Equal(files, []string{"x/a.bzl"}) {
		t.Errorf("the kind takes %q (%s), want its file alone", files, why)
	}
	put(t, root, "x/a.bzl", strings.Replace(part, "//x:y", "//x:z", 1)+"\n\n"+rule+"\n")
	if _, why := k.inputs(root, "made"); !strings.Contains(why, "the definition of _compile in x/a.bzl is not the one that was read") {
		t.Errorf("another subrule leaves no key because %q", why)
	}
}

// The text of a definition ends at its own bracket, whatever its strings and comments hold.
func TestTheStatementOfADefinition(t *testing.T) {
	const whole = "a = rule(\n    doc = \"\"\"one )\n)\n\"\"\",  # ) and (\n    attrs = {\"b\": attr.string(doc = 'it\\'s )', default = r\"\\d)\")},\n)"
	if got, why := statementOf("x = 1\n\n"+whole+"\n\nb = rule()\n", "a"); got != whole || why != "" {
		t.Errorf("the statement is %q (%s), want %q", got, why, whole)
	}
	if why := (kind{}).outside("x.bzl", whole, whole); why != "" {
		t.Errorf("the statement %s", why)
	}
	for text, want := range map[string]string{
		"a = rule(\n":                      "has no end",
		"a = rule() | other\n":             `goes on after its closing bracket with "| other"`,
		"a = rule()\nif x:\n    a = b()\n": "is given 2 times, and not once",
	} {
		if _, why := statementOf(text, "a"); why != want {
			t.Errorf("%q is refused because %q, want %q", text, why, want)
		}
	}
}
