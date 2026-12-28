package main

import (
	"fmt"
	"strings"
	"testing"
)

// someModule is a MODULE.bazel with one of each statement that testkeys knows, for a test that adds one more.
const someModule = `module(name = "legion")

bazel_dep(name = "rules_go", version = "0.65.0")
bazel_dep(name = "gazelle", version = "0.54.0")
bazel_dep(name = "zig", version = "1.0")
single_version_override(
    module_name = "rules_go",
    patch_strip = 1,
    patches = [
        "//patches:a.patch",
        "//bazel/patches:b.patch",
    ],
    version = "0.65.0",
)
zig = use_extension("@zig//:ext.bzl", "toolchains")
use_repo(zig, "zig_sdk", other_sdk = "zig_other")
register_toolchains("@zig_sdk//:linux", "@other_sdk//:linux")
include("//bazel:more.MODULE.bazel")
go_sdk = use_extension("@rules_go//go:extensions.bzl", "go_sdk")
go_sdk.from_file(go_work = "//:go.work")
go_sdk.nogo(includes = ["//tools:__subpackages__"], nogo = "//bazel/go:nogo")
use_repo(go_sdk, "go_host")
go_deps = use_extension("@gazelle//:extensions.bzl", "go_deps")
go_deps.from_file(go_work = "//:go.work")
go_deps.gazelle_override(directives = ["gazelle:proto disable"], path = "x.org/y")
go_deps.module_override(patch_strip = 1, patches = ["//patches:a.patch"], path = "x.org/y")
use_repo(go_deps, "org_x_y")
pins = use_repo_rule("//tools:pins.bzl", "pins")
pins(name = "pinned", file = "//tools:pins.json")
ours = use_extension("//tools:ours.bzl", "ours")
ours.make(name = "ours", file = "//tools:pins.json")
use_repo(ours, "ours")
`

// checkoutOf writes the files of a checkout with this MODULE.bazel and this file for the macros of Go tests.
func checkoutOf(t *testing.T, module, defs string, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	put(t, dir, "MODULE.bazel", module)
	put(t, dir, "bazel/more.MODULE.bazel", "http_archive = use_repo_rule(\"@bazel_tools//tools/build_defs/repo:http.bzl\", \"http_archive\")\n\nhttp_archive(name = \"a\", build_file_content = 'exports_files([\"a\"])')\n")
	put(t, dir, "bazel/go/BUILD.bazel", "\n")
	put(t, dir, "bazel/go/defs.bzl", defs)
	for name, body := range files {
		put(t, dir, name, body)
	}
	return dir
}

// A version in MODULE.bazel stands for the files of a module or of the Go toolchain only while no statement puts a
// file of the checkout into one. Each of these can, or is one that nobody has read.
func TestAStatementThatCanBringInAFileLeavesNoKey(t *testing.T) {
	line := strings.Count(someModule, "\n") + 1
	if _, err := buildInputs(checkoutOf(t, someModule, "\n", nil)); err != nil {
		t.Fatalf("with no other statement: %v", err)
	}
	const unread = "it is not one call of the form name(...), name.tag(...) or name = use_extension(...)"
	for text, want := range map[string]string{
		`include("//tools:more.MODULE.bazel")`:                                                 "it includes a file outside bazel/",
		`include("//:more.MODULE.bazel")`:                                                      "it includes a file outside bazel/",
		`single_version_override(module_name = "zig", patches = ["//tools:x.patch"])`:          `patches of single_version_override names "//tools:x.patch", and no key holds that`,
		`single_version_override(module_name = "zig", patches = ["//patches/more:x.patch"])`:   `patches of single_version_override names "//patches/more:x.patch", and no key holds that`,
		`single_version_override(module_name = "zig", patches = ["x.patch"])`:                  `patches of single_version_override names "x.patch", and no key holds that`,
		`single_version_override(module_name = "zig", patches = ['//tools:x.patch'])`:          `patches of single_version_override names '//tools:x.patch', and no key holds that`,
		`single_version_override(module_name = "zig", patches = ["//patches:x" + "/../../y"])`: `patches of single_version_override names "/../../y", and no key holds that`,
		`single_version_override(module_name = "zig", registry = "file:///x")`:                 `testkeys does not know the argument "registry" of single_version_override`,
		`single_version_override("zig")`:                                                       `testkeys does not know the argument "" of single_version_override`,
		`archive_override(module_name = "zig", patches = ["//tools:x.patch"])`:                 "testkeys does not know archive_override",
		`local_path_override(module_name = "zig", path = "tools/zig")`:                         "testkeys does not know local_path_override",
		`bazel_dep(name = "more", version = "1", repo_name = "pinned")`:                        `testkeys does not know the argument "repo_name" of bazel_dep`,
		`go_deps.module_override(patches = ["//tools:x.patch"], path = "x.org/y")`:             `patches of go_deps.module_override names "//tools:x.patch", and no key holds that`,
		`go_deps.from_file(go_work = "//tools:go.work")`:                                       `go_work of go_deps.from_file names "//tools:go.work", and no key holds that`,
		`go_sdk.from_file(go_work = "//tools:go.work")`:                                        `go_work of go_sdk.from_file names "//tools:go.work", and no key holds that`,
		`go_sdk.nogo(nogo = "//tools:nogo")`:                                                   `nogo of go_sdk.nogo names "//tools:nogo", and no key holds that`,
		`go_sdk.download(patches = ["//tools:x.patch"], version = "1.27.3")`:                   "testkeys does not know go_sdk.download",
		`go_sdk.host()`:                             "testkeys does not know go_sdk.host",
		`zig.toolchains(file = "//tools:x")`:        "testkeys does not know toolchains.toolchains",
		`register_toolchains("//tools:all")`:        `it registers "//tools:all", and no version in MODULE.bazel fixes that`,
		`register_toolchains("@pinned//:all")`:      `it registers "@pinned//:all", and no version in MODULE.bazel fixes that`,
		`register_toolchains("@ours//:all")`:        `it registers "@ours//:all", and no version in MODULE.bazel fixes that`,
		`register_toolchains("@zig_other//:all")`:   `it registers "@zig_other//:all", and no version in MODULE.bazel fixes that`,
		`register_toolchains("zig_sdk//:linux")`:    `it registers "zig_sdk//:linux", and no version in MODULE.bazel fixes that`,
		`register_execution_platforms("//tools:x")`: "testkeys does not know register_execution_platforms",
		`use_repo(go_sdk, **{"a": "pinned"})`:       "testkeys does not know use_repo",
		`mine = use_repo_rule("@bazel_tools//tools/build_defs/repo:local.bzl", "local_repository")`: "testkeys does not know what @bazel_tools//tools/build_defs/repo:local.bzl brings in",
		`mine = use_repo_rule("@pinned//:x.bzl", "x")`:                                              "testkeys does not know what @pinned//:x.bzl brings in",
		`mine = use_extension("@pinned//:x.bzl", "x")`:                                              "testkeys does not know what @pinned//:x.bzl brings in",
		`mine = use_extension("@//tools:x.bzl", "x")`:                                               "testkeys does not know what @//tools:x.bzl brings in",
		`mine = use_extension("@rules_go//go:extensions.bzl", "go_" + "sdk")`:                       "testkeys does not know mine=use_extension",
		`PATCHES = ["//tools:x.patch"]`:                                                             unread,
		`use_extension("@rules_go//go:extensions.bzl", "go_sdk").download(version = "1.27.3")`:      unread,
		`[go_sdk.download(version = v) for v in ["1.27.3"]]`:                                        unread,
		`go_sdk.from_file(go_work = "//:go.work") or 1`:                                             unread,
		`("@zig_sdk//:linux")`:                                                                      unread,
	} {
		want = fmt.Sprintf("testkeys cannot follow line %d of MODULE.bazel: %s", line, want)
		if _, err := buildInputs(checkoutOf(t, someModule+text+"\n", "\n", nil)); err == nil || err.Error() != want {
			t.Errorf("%s is refused because %v, want %q", text, err, want)
		}
	}
	if _, err := buildInputs(checkoutOf(t, someModule+`include("//bazel:gone.MODULE.bazel")`+"\n", "\n", nil)); err == nil {
		t.Error("an include of a file that is not there is read as nothing")
	}
	c, dir := withRule(t, "")
	put(t, dir, "MODULE.bazel", "local_path_override(module_name = \"rules_go\", path = \"tools/rules_go\")\n")
	if _, why := c.held(dir); why != "testkeys cannot follow line 1 of MODULE.bazel: testkeys does not know local_path_override" {
		t.Errorf("a test has no key because %q", why)
	}
}

// Every key holds the files that the macros of Go tests load. A load that testkeys would look for in another place
// than Bazel does leaves no key, and so does one of a repository that no version fixes.
func TestALoadOfAFileThatNoKeyHoldsLeavesNoKey(t *testing.T) {
	const relative = "its label is relative, and the directory has no BUILD.bazel"
	unfixed := func(label string) string { return "it loads " + label + ", and no version in MODULE.bazel fixes that" }
	for name, c := range map[string]struct {
		load  string
		files map[string]string
		want  string
	}{
		"of a module":                         {`load("@rules_go//go:def.bzl", "x")`, nil, ""},
		"of what Bazel holds itself":          {`load("@bazel_tools//x:y.bzl", "x")`, nil, ""},
		"of what a module's extension makes":  {`load("@go_host//:defs.bzl", "x")`, nil, ""},
		"of the same by another name":         {`load("@other_sdk//:defs.bzl", "x")`, nil, ""},
		"of a file beside it":                 {`load(":a.bzl", "x")`, map[string]string{"bazel/go/a.bzl": "x = 1\n"}, ""},
		"in a package with a file BUILD":      {`load("//bazel/old:a.bzl", "x")`, map[string]string{"bazel/old/BUILD": "\n", "bazel/old/a.bzl": "load(\":b.bzl\", \"x\")\n", "bazel/old/b.bzl": "x = 1\n"}, ""},
		"of what a rule of ours makes":        {`load("@pinned//:defs.bzl", "x")`, nil, "line 1 of bazel/go/defs.bzl: " + unfixed("@pinned//:defs.bzl")},
		"of what an extension of ours makes":  {`load("@ours//:defs.bzl", "x")`, nil, "line 1 of bazel/go/defs.bzl: " + unfixed("@ours//:defs.bzl")},
		"of what nothing makes":               {`load("@none//:defs.bzl", "x")`, nil, "line 1 of bazel/go/defs.bzl: " + unfixed("@none//:defs.bzl")},
		"of a Go module":                      {`load("@org_x_y//:defs.bzl", "x")`, nil, "line 1 of bazel/go/defs.bzl: " + unfixed("@org_x_y//:defs.bzl")},
		"beside a directory BUILD":            {`load("//bazel/old:a.bzl", "x")`, map[string]string{"bazel/old/BUILD/x": "\n", "bazel/old/a.bzl": "load(\":b.bzl\", \"x\")\n", "bazel/old/b.bzl": "x = 1\n"}, "line 1 of bazel/old/a.bzl: " + relative},
		"beside a file that is in no package": {`load("//bazel/go:sub/a.bzl", "x")`, map[string]string{"bazel/go/sub/a.bzl": "y = 1\nload(\":b.bzl\", \"x\")\n", "bazel/go/b.bzl": "x = 1\n"}, "line 2 of bazel/go/sub/a.bzl: " + relative},
		"the same with a file of that name":   {`load("//bazel/go:sub/a.bzl", "x")`, map[string]string{"bazel/go/sub/a.bzl": "y = 1\nload(\":b.bzl\", \"x\")\n", "bazel/go/sub/b.bzl": "x = 0\n", "bazel/go/b.bzl": "x = 1\n"}, "line 2 of bazel/go/sub/a.bzl: " + relative},
	} {
		_, err := buildInputs(checkoutOf(t, someModule, c.load+"\n", c.files))
		if said := fmt.Sprint(err); c.want == "" && err != nil || c.want != "" && said != "testkeys cannot follow "+c.want {
			t.Errorf("a load %s is refused because %v, want %q", name, err, c.want)
		}
	}
}

// The definition of a rule names @tar and the Go toolchain, and MODULE.bazel says what each is. So a test that gets
// what the rule makes has a key only while those statements are the ones that were read. An edit to another
// statement leaves it one, since MODULE.bazel itself is in every key.
func TestWhatADefinitionNamesElsewhereIsReadWithIt(t *testing.T) {
	const lock, rule = "//bazel/deb:tar.lock.json", `deb_package = use_repo_rule("//bazel/deb:repositories.bzl", "deb_package")`
	const proxy, sdk, zig = "@@//bazel/tools:nats-server-modules/v2.10.29/go.mod", `go_sdk = use_extension("@rules_go//go:extensions.bzl", "go_sdk")`, `    "@zig_sdk//toolchain:linux_arm64_gnu.2.28",`
	const line = ". What decides that, MODULE.bazel:"
	tar, modules, toolchain := `"@tar//:files"`, `"@go_module_proxy//:proxy"`, `"@rules_go//go:toolchain"`
	read := readOnce(t)
	for name, c := range map[string]struct{ kind, old, with, want string }{
		"@tar from another lock":            {"extract_go_module_proxy", lock, "//bazel/deb:next.lock.json", tar + line},
		"@tar by another rule":              {"extract_go_module_proxy", rule, strings.Replace(rule, "repositories.bzl", "next.bzl", 1), tar + line},
		"@go_module_proxy of other modules": {"go_coverage_test_binary", proxy, "@@//tools:next/go.mod", modules + line},
		"no @go_module_proxy":               {"go_coverage_test_binary", `name = "go_module_proxy",`, `name = "next",`, modules + ". What decides that, nothing in MODULE.bazel, "},
		"another tag of the Go SDK":         {"go_sdk_command", sdk, sdk + "\ngo_sdk.from_file(go_work = \"//:go.work\")", toolchain + line},
		"the Go SDK by a second name":       {"go_sdk_tool", sdk, sdk + "\nmore = use_extension(\"@rules_go//go:extensions.bzl\", \"go_sdk\")", toolchain + line},
		"another toolchain":                 {"go_module_command", zig, zig + "\n    \"@zig_sdk//toolchain:linux_arm64_musl\",", toolchain + line},
		"another toolchain for a coverage":  {"go_coverage_test_binary", zig, "", toolchain + line},
		"another toolchain for a proxy":     {"go_module_proxy", zig, "", toolchain + line},
		"a toolchain that it does not name": {"extract_go_module_proxy", zig, "", ""},
		"another version of a module":       {"extract_go_module_proxy", `name = "rules_shell", version = "`, `name = "rules_shell", version = "9`, ""},
	} {
		why := read(c.kind, "MODULE.bazel", func(text string) string {
			if strings.Count(text, c.old) != 1 {
				t.Fatalf("%s: MODULE.bazel holds %q %d times", name, c.old, strings.Count(text, c.old))
			}
			return strings.Replace(text, c.old, c.with, 1)
		})
		if c.want == "" && why != "" || c.want != "" && (!strings.Contains(why, " names "+c.want) || !strings.Contains(why, "of the kind "+c.kind)) {
			t.Errorf("with %s, a test has no key because %q, want %q", name, why, c.want)
		}
	}
	m, err := readModule(checkoutOf(t, "bazel_dep(name = \"x\", version = \"1\")\none = use_extension(\"@x//:e.bzl\", \"oci\")\n\none.pull(\n    name = \"a\",\n)\nuse_repo(one, \"made\")\ntwo = use_repo_rule(\"//:r.bzl\", \"r\")\ntwo(name = \"made_too\")\ntwo(name = \"another\")\n", "\n", nil))
	if err != nil {
		t.Fatal(err)
	}
	for word, want := range map[string]string{`"made"`: "2 4 7", `"made_too"`: "8 9", `"oci"`: "2 4", `"none"`: ""} {
		text, places := m.deciding([]string{word})
		if got := strings.ReplaceAll(strings.Join(places, " "), "MODULE.bazel:", ""); got != want || strings.Count(text, "one.pull(\n    name = \"a\",\n)\n") != strings.Count(want, "4") {
			t.Errorf("%s is decided by the lines %q, want %q: %s", word, got, want, text)
		}
	}
}
