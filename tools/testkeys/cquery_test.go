package main

import (
	"path"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/testkeys/internal/golist"
)

// Rules of the capture of oidc_test: its binary, the library that embeds, one that library links, and
// one of another module. The library that ste_test embeds. And the program that quality_test starts.
const (
	oidcInner  = oidcTest + "_inner"
	oidc       = "//packages/envoy/internal/oidc:oidc"
	redactDir  = "//packages/envoy/internal/redact"
	redact     = redactDir + ":redact"
	redactPath = "github.com/sjawhar/envoy/internal/redact"
	jose       = "@com_github_go_jose_go_jose_v4//:go-jose"
	ste        = "//packages/envoy/internal/dispatch/specform/ste:ste"
	quality    = "//tools/quality/cmd/quality:quality"
	qualityLib = quality + "_lib"
)

func TestAPackageThatBazelBuildsInAWayTheKeysDoNotShowIsNotReusable(t *testing.T) {
	const failure, url, group, made = redactDir + ":failure.go", redactDir + ":url.go", redactDir + ":group", redactDir + ":made"
	// grouped puts these labels in a group, and the group in place of the library's own sources.
	grouped := func(c *captured, srcs ...string) {
		c.add("//packages/envoy/internal/oidc:test_files", group, "filegroup")
		c.take(group, "srcs", srcs...)
		c.take(redact, "srcs", group)
	}
	for name, c := range map[string]struct {
		edit           func(c *captured)
		marked, reason string
	}{
		"nothing": {func(*captured) {}, "", ""},

		"a compiler option of a dependency":                {func(c *captured) { c.set(redact, "gc_goopts", []string{"-N", "-l"}) }, redactPath, redact + ` with gc_goopts = ["-N" "-l"]`},
		"a compiler option of another module's library":    {func(c *captured) { c.set(jose, "gc_goopts", []string{"-N"}) }, "", ""},
		"a compiler option of the library the test embeds": {func(c *captured) { c.set(oidc, "gc_goopts", []string{"-N"}) }, ownPackage, oidc + ` with gc_goopts = ["-N"]`},
		"an empty list of compiler options":                {func(c *captured) { c.set(redact, "gc_goopts", []string{}) }, "", ""},
		"build tags of a dependency's own":                 {func(c *captured) { c.set(redact, "gotags", []string{"special"}) }, redactPath, redact + ` with gotags = ["special"]`},
		"the race detector on a library":                   {func(c *captured) { c.set(redact, "race", "on") }, redactPath, redact + ` with race = "on"`},
		"another architecture":                             {func(c *captured) { c.set(oidcInner, "goarch", "arm64") }, ownPackage, `with goarch = "arm64"`},
		"another directory to run in":                      {func(c *captured) { c.set(oidcInner, "rundir", "/tmp") }, ownPackage, `with rundir = "/tmp"`},
		"a value that the output does not show":            {func(c *captured) { c.set(oidcInner, "pure", nil) }, ownPackage, `with pure = ""`},
		"a dictionary no Go rule has today":                {func(c *captured) { c.set(redact, "new_dictionary", map[string]string{"a": "b"}) }, redactPath, "with new_dictionary"},
		"an attribute no Go rule has today":                {func(c *captured) { c.set(redact, "new_attribute", "x") }, redactPath, `with new_attribute = "x"`},
		"a value from the workspace status":                {func(c *captured) { c.set(oidcInner, "x_defs", map[string]string{"x.Commit": "{STABLE_COMMIT}"}) }, ownPackage, "stamps x.Commit"},
		"another order of its files":                       {func(c *captured) { c.take(redact, "srcs", url, failure) }, redactPath, "in another order"},
		"a source of the same name from another package":   {func(c *captured) { c.take(redact, "srcs", "//other:failure.go", url) }, redactPath, "Bazel does not compile packages/envoy/internal/redact/failure.go"},
		"a source more than the go command lists":          {func(c *captured) { c.take(redact, "srcs", failure, redactDir+":more.go", url) }, redactPath, "Bazel compiles packages/envoy/internal/redact/more.go"},
		"an embedded file that is not in the checkout":     {func(c *captured) { c.take(redact, "embedsrcs", redactDir+":gen.js") }, redactPath, "Bazel embeds packages/envoy/internal/redact/gen.js"},

		"a group of its files": {func(c *captured) { grouped(c, failure, url) }, "", ""},
		"a group of a group": {func(c *captured) {
			grouped(c, failure, url)
			c.add(group, redactDir+":outer", "filegroup")
			c.take(redactDir+":outer", "srcs", group)
			c.take(redact, "srcs", redactDir+":outer")
		}, "", ""},
		"a file by another name": {func(c *captured) {
			c.add(redact, redactDir+":alias", "alias")
			c.take(redactDir+":alias", "actual", failure)
			c.take(redact, "srcs", redactDir+":alias", url)
		}, "", ""},
		"a group that lacks one of its files": {func(c *captured) { grouped(c, url) }, redactPath, "Bazel does not compile packages/envoy/internal/redact/failure.go"},
		"a group that holds nothing, beside its files": {func(c *captured) {
			grouped(c)
			c.take(redact, "srcs", failure, url, group)
		}, redactPath, redact + " takes the files of " + group + ", which holds none"},
		"a group that takes another rule's output group": {func(c *captured) {
			grouped(c, failure, url)
			c.set(group, "output_group", "patched")
		}, redactPath, redact + " takes the files of " + group + ", a filegroup, and cquery does not show which it makes"},
		"a group with a source that a rule makes": {func(c *captured) {
			c.add(redact, made, "genrule")
			grouped(c, failure, url, made)
		}, redactPath, group + " takes the files of " + made + ", a genrule, and cquery does not show which it makes"},
		"an embedded file that a rule makes": {func(c *captured) {
			c.add(redact, made, "genrule")
			c.take(redact, "embedsrcs", made)
		}, redactPath, redact + " takes the files of " + made + ", a genrule"},
		"a group that the output does not hold": {func(c *captured) {
			grouped(c, failure, url)
			c.drop(group)
		}, redactPath, redact + " takes " + group + ", which is no file of the source tree and no rule that cquery shows"},
		// The checkout has a file of this name as well, and Bazel compiles the one a rule makes.
		"a made file that has the name of a file": {func(c *captured) {
			c.cut(redact, failure)
			c.edge(redact, failure, c.result(redact)["configurationId"])
		}, redactPath, redact + " takes " + failure + ", which is no file of the source tree and no rule that cquery shows"},
		"a file that no edge leads to": {func(c *captured) { c.cut(redact, failure) }, redactPath, "cquery shows " + redact + " take " + failure + " in 0 configurations"},
		"a file that the test's rule names and no edge leads to": {func(c *captured) {
			c.set(oidcTest, "env", map[string]string{"RUNNER": "$(rlocationpath //bazel/go:other.sh)"})
		}, ownPackage, oidcTest + " names //bazel/go:other.sh, which cquery does not show it take"},

		"a library by another name": {func(c *captured) {
			c.add(redact, redactDir+":alias", "alias")
			c.take(redactDir+":alias", "actual", redact)
			c.take(oidc, "deps", append(c.labels(oidc, "deps"), redactDir+":alias")...)
		}, "", ""},
		"a dependency that is no go_library": {func(c *captured) {
			c.add(redact, made, "go_proto_library")
			c.take(oidc, "deps", append(c.labels(oidc, "deps"), made)...)
		}, ownPackage, oidc + " links " + made + ", which is no go_library"},
		"sources embedded from a rule that is no go_library": {func(c *captured) {
			c.add(redact, made, "go_source")
			c.take(oidcInner, "embed", oidc, made)
		}, ownPackage, oidcInner + " links " + made + ", which is no go_library"},
		"a library taken in two configurations": {func(c *captured) { c.edge(oidc, "//packages/envoy/clock:clock", c.result(oidcTest)["configurationId"]) }, ownPackage,
			"cquery shows " + oidc + " take //packages/envoy/clock:clock in 2 configurations, so nothing says which one is built"},
	} {
		t.Run(name, func(t *testing.T) {
			captured := capture(t, oidcTest)
			bin := captured.view().listed()
			bin.Packages = append(bin.Packages, &golist.Package{ID: "fmt", Path: "fmt", Std: true, GoFiles: []string{"/g/fmt/print.go"}})
			c.edit(captured)
			view := captured.view()
			view.mark(bin, view.mismatches("/r", bin))
			for _, p := range bin.Packages {
				if want := p.ID == c.marked; (p.Unknown != "") != want || want && !strings.Contains(p.Unknown, c.reason) {
					t.Errorf("%s is marked %q, want marked: %t with %q", p.ID, p.Unknown, want, c.reason)
				}
			}
		})
	}
}

// The go command lists a file that the build leaves out, and with the package under test for a test
// file too. Every test of clock_test is in the external test package.
func TestAFileThatTheGoCommandLeavesOutOfTheBuildIsNoMismatch(t *testing.T) {
	for _, ignored := range [][]string{{"ticker.go", "ticker_test.go"}, {"ticker.go"}, {"ticker_test.go"}} {
		view := capture(t, clockTest).view()
		bin := view.listed()
		for _, p := range bin.Packages {
			p.GoFiles = slices.DeleteFunc(p.GoFiles, func(f string) bool { return strings.HasPrefix(path.Base(f), "ticker") })
			if p.ID == "github.com/sjawhar/envoy/clock" {
				p.Ignored = ignored
			}
		}
		differ := view.mismatches("/r", bin)
		for pkg, file := range map[string]string{"github.com/sjawhar/envoy/clock": "ticker.go", ownPackage: "ticker_test.go"} {
			if want := !slices.Contains(ignored, file); strings.Contains(differ[pkg], "Bazel compiles packages/envoy/clock/"+file) != want || !want && differ[pkg] != "" {
				t.Errorf("where the go command leaves out %v, %s differs by %q", ignored, pkg, differ[pkg])
			}
		}
	}
}

// A graph holds a library once for each configuration it is built in. The one that counts is the one
// that the test links, wherever the other stands in the output.
func TestTheLibraryInTheConfigurationThatTheTestLinksIsRead(t *testing.T) {
	for _, first := range []bool{false, true} {
		c := capture(t, oidcTest)
		want := c.view()
		other := clone(c, c.result(redact))
		c.take(redact, "srcs", redactDir+":failure.go", redactDir+":url.go")
		other["configurationId"] = c.result(oidcTest)["configurationId"]
		in(other, "target", "rule")["ruleClass"] = "go_proto_library"
		if first {
			c.Results = append([]node{other}, c.Results...)
		} else {
			c.Results = append(c.Results, other)
		}
		if got := c.view(); len(got.builds) != 0 || len(got.files) != len(want.files) || !got.files[redactPath]["packages/envoy/internal/redact/url.go"] {
			t.Errorf("with the other build of the library first: %t, packages have no key: %v", first, got.builds)
		}
	}
}

// The test runs in the configuration of the command, and its binary is built in that one with what the
// race and gotags attributes of the rule set. Anything else that a transition sets is named, since no
// event of the command shows it.
func TestAConfigurationThatTheRuleDoesNotExplainLeavesNoKey(t *testing.T) {
	const race, tags, control = "@@rules_go+//go/config:race", "@@rules_go+//go/config:tags", "@@//bazel/control:library"
	for name, c := range map[string]struct {
		target string
		edit   func(c *captured)
		reason string
	}{
		"race on, built with the race detector": {oidcTest, func(*captured) {}, ""},
		"race on, built without it": {clockTest, func(c *captured) { c.set(clockTest+"_inner", "race", "on") },
			`Bazel builds ` + clockTest + `_inner with ` + race + ` = "", and the command and the test's rule give "true"`},
		"race off, built with it":              {oidcTest, func(c *captured) { c.set(oidcInner, "race", "off") }, race + ` = "true", and the command and the test's rule give ""`},
		"no race mode, built with it":          {oidcTest, func(c *captured) { c.set(oidcInner, "race", "auto") }, race + ` = "true", and the command and the test's rule give ""`},
		"a race mode the output does not show": {clockTest, func(c *captured) { c.set(clockTest+"_inner", "race", nil) }, clockTest + `_inner with race = ""`},
		"a race mode no Go rule has today":     {clockTest, func(c *captured) { c.set(clockTest+"_inner", "race", "sometimes") }, clockTest + `_inner with race = "sometimes"`},
		"build tags that the rule sets": {oidcTest, func(c *captured) {
			c.set(oidcInner, "gotags", []string{"memory"})
			c.option(oidcInner, tags, `["memory"]`)
			c.option(oidc, tags, `["memory"]`)
		}, ""},
		"build tags that the libraries do not have": {oidcTest, func(c *captured) {
			c.set(oidcInner, "gotags", []string{"memory"})
			c.option(oidcInner, tags, `["memory"]`)
		}, oidc + ` with ` + tags + ` = "", and the command and the test's rule give "[\"memory\"]"`},
		"a source that a control replaces": {oidcTest, func(c *captured) { c.option(oidc, control, oidc) }, oidc + ` with ` + control + ` = "` + oidc + `"`},
		// A transition on the public test's own rule, which the command does not show either.
		"a race detector that the public test has as well": {clockTest, func(c *captured) {
			c.option(clockTest, race, "true")
			c.option("//packages/envoy/clock:clock", race, "true")
		}, `Bazel builds ` + clockTest + `_inner with ` + race + ` = "true", and testkeys does not know what it makes Bazel compile`},
		"options that the output does not hold": {oidcTest, func(c *captured) { c.Configurations = nil }, "Bazel builds " + oidcInner + " with options that cquery does not show"},
	} {
		t.Run(name, func(t *testing.T) {
			captured := capture(t, c.target)
			c.edit(captured)
			reason := captured.view().builds[ownPackage]
			if c.reason == "" && reason != "" || !strings.Contains(reason, c.reason) {
				t.Fatalf("the test's own package has no key because %q, want a reason that holds %q", reason, c.reason)
			}
		})
	}
}

// One rule holds for each attribute of each rule from the public test down to its binary and to the
// library that the test embeds: its value is in every key, or no test has a key and it is named, or it is
// on the list of those that change nothing. The rules are those that Bazel wrote for a test with a server
// and tools, for one with a server under a deadline, for one with a deadline and Bazel's own shards, and
// for one with nothing but its binary.
func TestEveryAttributeFromThePublicTestToItsBinaryIsKeyedOrNamedOrListed(t *testing.T) {
	another := func(a node) {
		for _, field := range []string{"stringListValue", "stringDictValue"} {
			if old, _ := a[field].([]any); len(old) > 0 {
				a[field] = append(slices.Clone(old), map[string]any{"stringListValue": "x", "stringDictValue": node{"key": "X", "value": "x"}}[field])
				return
			}
		}
		switch value := a["stringValue"].(type) {
		case string:
			a["stringValue"] = value + "x"
		default:
			if number, ok := a["intValue"].(float64); ok {
				a["intValue"] = number + 1
			} else if a["type"] == "STRING_DICT" {
				a["stringDictValue"] = []any{node{"key": "X", "value": "x"}}
			} else {
				a["stringListValue"] = []any{"x"}
			}
		}
	}
	for target, between := range map[string][]string{
		tokenTest: {tokenTest, tokenTest + "_run", tokenTest + "_inner"},
		coldTest:  {coldTest, coldTest + "_service", coldTest + "_run", coldTest + "_inner"},
		oidcTest:  {oidcTest, oidcInner, oidc},
		steTest:   {steTest, steTest + "_inner", ste},
	} {
		whole := capture(t, target)
		if target == tokenTest || target == coldTest {
			whole.alone("deps")
		}
		before := whole.view()
		bin := before.listed()
		if differ := before.mismatches("/r", bin); len(differ) != 0 {
			t.Fatalf("%s has no key as Bazel wrote it: %v", target, differ)
		}
		// moved is whether an edit of a rule's attributes changes what every key holds, or leaves no key.
		moved := func(label string, edit func(attributes []any) []any) bool {
			c := whole.again()
			rule := in(c.result(label), "target", "rule")
			rule["attribute"] = edit(rule["attribute"].([]any))
			after, err := c.read()
			return err != nil || !slices.Equal(after.settings, before.settings) || len(after.mismatches("/r", bin)) != 0
		}
		for _, label := range between {
			for _, a := range list(in(whole.result(label), "target", "rule")["attribute"]) {
				name := a["name"].(string)
				if a["explicitlySpecified"] != true {
					continue
				}
				at := func(attributes []any) int {
					return slices.IndexFunc(attributes, func(a any) bool { return a.(node)["name"] == name })
				}
				if name == "data" {
					// Each label that data names has an edge. One more file of the source tree is in no key.
					c := whole.again()
					c.take(label, name, append(c.labels(label, name), "//x:x.txt")...)
					if after := c.view(); !slices.Equal(after.settings, before.settings) || len(after.mismatches("/r", bin)) != 0 {
						t.Errorf("one more file in the data of %s moves the keys", label)
					}
				} else if moved(label, func(as []any) []any { another(as[at(as)].(node)); return as }) == (inert[name] != "") {
					t.Errorf("%s = %v of %s is on the list of what changes nothing: %t, and another value moves the keys: %[4]t too", name, a, label, inert[name] != "")
				}
				// The go command embeds nothing either where a rule has no embedsrcs or an empty one.
				if name == "embedsrcs" && a["stringListValue"] == nil {
					continue
				}
				if moved(label, func(as []any) []any { i := at(as); return slices.Delete(as, i, i+1) }) == (inert[name] != "") {
					t.Errorf("%s = %v of %s is on the list of what changes nothing: %t, and the rule without it moves the keys: %[4]t too", name, a, label, inert[name] != "")
				}
			}
			for want, value := range map[string]any{`"x"`: "x", `""`: []string{}} {
				c := whole.again()
				c.set(label, "new_attribute", value)
				if got, want := c.view().builds[ownPackage], "Bazel builds "+label+" with new_attribute = "+want+", which testkeys does not model"; got != want {
					t.Errorf("an attribute that testkeys does not know leaves no key because %q, want %q", got, want)
				}
			}
		}
	}
}

// An edit to what a rule says of the run moves the line of that attribute of that rule, and no other. A
// part of another test shares that test's binary, so what only the part's own rules say has to be there.
func TestWhatTheRulesOfTheRunSayJoinsTheSettings(t *testing.T) {
	const run, service, control = tokenTest + "_run", coldTest + "_service", "//bazel/casecap:check_lib_control_enabled"
	env := func(c *captured, label string, edit func(env map[string]string)) {
		pairs := map[string]string{}
		for _, a := range list(in(c.result(label), "target", "rule")["attribute"]) {
			for _, pair := range list(a["stringDictValue"]) {
				pairs[pair["key"].(string)], _ = pair["value"].(string)
			}
		}
		edit(pairs)
		c.set(label, "env", pairs)
	}
	for name, c := range map[string]struct {
		target, line string
		edit         func(c *captured)
	}{
		"a variable of a tool":                         {tokenTest, run + " env", func(c *captured) { env(c, run, func(e map[string]string) { e["LEGION_SOURCE_TREE"] = "git" }) }},
		"a tool less":                                  {tokenTest, run + " env", func(c *captured) { env(c, run, func(e map[string]string) { delete(e, "LEGION_TOOL_PATH") }) }},
		"a memory cap":                                 {tokenTest, run + " env", func(c *captured) { env(c, run, func(e map[string]string) { e["RACE_MEM_LIMIT_KB"] = "1" }) }},
		"another server":                               {coldTest, service + " services", func(c *captured) { c.set(service, "services", []string{"//bazel/postgres:server_bun"}) }},
		"a variable of the service":                    {coldTest, service + " env", func(c *captured) { env(c, service, func(e map[string]string) { e["MODE"] = "ci" }) }},
		"a variable to inherit":                        {coldTest, service + " env_inherit", func(c *captured) { c.set(service, "env_inherit", []string{"X"}) }},
		"the default size, given":                      {steTest, steTest + " size", func(c *captured) { c.set(steTest, "size", "medium") }},
		"small where no size was":                      {steTest, steTest + " size", func(c *captured) { c.set(steTest, "size", "small") }},
		"another tag":                                  {steTest, steTest + " tags", func(c *captured) { c.set(steTest, "tags", []string{"external", "go-case-cap"}) }},
		"another deadline":                             {oidcTest, oidcTest + " args", func(c *captured) { c.set(oidcTest, "args", append([]string{"90"}, c.labels(oidcTest, "args")[1:]...)) }},
		"other tests of the binary":                    {oidcTest, oidcTest + " args", func(c *captured) { c.set(oidcTest, "args", append(c.labels(oidcTest, "args"), "-test.run=^TestA$")) }},
		"a value that the linker sets":                 {oidcTest, redact + " x_defs", func(c *captured) { c.set(redact, "x_defs", map[string]string{"redact.V": "2"}) }},
		"such a value of a program that the test runs": {qualityTest, quality + " x_defs", func(c *captured) { c.set(quality, "x_defs", map[string]string{"main.V": "2"}) }},
		"the import path of a library in that program": {qualityTest, qualityLib + " importpath", func(c *captured) { c.set(qualityLib, "importpath", "example.com/other") }},
		"a value with a label for its key, of the program that checks the cases": {clockTest, control + " flag_values", func(c *captured) {
			for _, a := range list(in(c.result(control), "target", "rule")["attribute"]) {
				for _, pair := range list(a["labelKeyedStringDictValue"]) {
					pair["value"] = "//other"
				}
			}
		}},
	} {
		captured := capture(t, c.target)
		before := captured.view().settings
		c.edit(captured)
		after := captured.view().settings
		change := append(slices.DeleteFunc(slices.Clone(before), func(s string) bool { return slices.Contains(after, s) }),
			slices.DeleteFunc(slices.Clone(after), func(s string) bool { return slices.Contains(before, s) })...)
		if len(change) == 0 || slices.ContainsFunc(change, func(s string) bool {
			_, said, _ := strings.Cut(s, " ")
			return said != c.line && !strings.HasPrefix(said, c.line+" ")
		}) {
			t.Errorf("%s changes the settings %q, want those of %s alone", name, change, c.line)
		}
	}
}

// The rules of a test name files that decide how it runs or is judged and that no analysis reads: its
// own case caps, the scripts that run its binary, set up its tools and check its output, and the source of
// the program that judges its cases.
func TestTheContentOfAFileThatTheRulesOfTheRunNameJoinsTheSettings(t *testing.T) {
	const check, caps = "bazel/casecap/check.go", "bazel/casecap/fragments/packages/envoy/internal/dispatch/"
	for target, want := range map[string][]string{
		steTest:   {check, caps + "specform/ste/ste_test.tsv", "bazel/go/wrapper.sh"},
		tokenTest: {check, "bazel/go/service-test-run.sh", "bazel/go/wrapper.sh", "bazel/tools/with-tools.sh"},
		oidcTest:  {check, "bazel/go/wrapper.sh", "bazel/sh/deadline.sh"},
		coldTest:  {check, caps + "store/cmd/coldmigration/coldmigration_test.tsv", "bazel/go/service-test-run.sh", "bazel/go/wrapper.sh"},
		jwsTest:   {check, "bazel/go/wrapper.sh", "packages/envoy/scripts/database-skips-check.sh", "packages/envoy/scripts/database-skips.sh"},
	} {
		view, root := capture(t, target).view(), t.TempDir()
		if got := slices.Compact(slices.Sorted(slices.Values(view.named))); !slices.Equal(got, want) {
			t.Errorf("the rules of %s name the files %q, want %q", target, got, want)
		}
		if _, err := view.contents(root); err == nil {
			t.Error("files that are not in the checkout are read without an error")
		}
		for _, name := range want {
			put(t, root, name, "TestA\t5\n")
		}
		five, err := view.contents(root)
		if err != nil || len(five) != len(want) {
			t.Fatalf("the files give the settings %q (%v), want one for each of %q", five, err, want)
		}
		for i, name := range want {
			put(t, root, name, "TestA\t1\n")
			one, err := view.contents(root)
			if err != nil || one[i] == five[i] || !strings.HasPrefix(one[i], "file "+name+" ") {
				t.Errorf("an edit to %s gives the setting %q (%v), want another than %q", name, one[i], err, five[i])
			}
		}
	}
}

func TestATargetThatTheOutputDoesNotTellApartIsRefusedByName(t *testing.T) {
	other := "//packages/envoy/internal/oidc:other_inner"
	const service, run = coldTest + "_service", coldTest + "_run"
	for name, c := range map[string]struct {
		edit func(c *captured)
		want string
	}{
		"a service that no edge has": {func(c *captured) { c.set(coldTest, "service", service+"_2") },
			"the attribute service = \"" + service + "_2\" of " + coldTest + " leads to no rule that runs the test: cquery shows"},
		"a service that the output does not hold": {func(c *captured) { c.drop(service) },
			"the attribute service = \"" + service + "\" of " + coldTest + " leads to no rule that runs the test: "},
		"a service rule that runs a file": {func(c *captured) {
			c.cut(service, run)
			c.edge(service, run, 0)
		}, "the attribute test = \"" + run + "\" of " + service + " leads to no rule that runs the test: it is a file"},
		"a service rule that runs no test":      {func(c *captured) { c.set(service, "test", "") }, "the attribute test = \"\" of " + service + " leads to no rule that runs the test: "},
		"a rule that no macro puts there today": {func(c *captured) { in(c.result(run), "target", "rule")["ruleClass"] = "py_binary" }, run + " is a py_binary, and testkeys does not know how that runs a Go test binary"},
		"runs in two configurations": {func(c *captured) {
			r := clone(c, c.events[len(c.events)-1])
			in(r, "id", "testResult", "configuration")["id"] = "b4e45519"
			c.events = append(c.events, r)
		}, `"b4e45519", so nothing says which one the keys are of`},
		"a run in another configuration": {func(c *captured) {
			for _, e := range c.events {
				if id := in(e, "id", "testResult", "configuration"); id != nil {
					id["id"] = "b4e45519"
				}
			}
		}, "and the test ran in b4e45519: run cquery with the options of the bazel test command"},
		"no run and two configurations": {func(c *captured) {
			c.events = nil
			r := clone(c, c.result(oidcTest))
			r["configurationId"] = c.result(oidc)["configurationId"]
			c.Results = append(c.Results, r)
		}, "and the test ran in none"},
		"a graph without the target":           {func(c *captured) { c.drop(oidcTest) }, "does not hold " + oidcTest},
		"output without --transitions=lite":    {func(c *captured) { delete(in(c.result(oidcTest), "target", "rule"), "configuredRuleInput") }, "run cquery with --transitions=lite"},
		"arguments that name no Go test":       {func(c *captured) { c.set(oidcTest, "args", []string{"60", "$(rootpath //bazel/go:wrapper.sh)"}) }, "the arguments of " + oidcTest + " name no Go test binary"},
		"arguments that name what no edge has": {func(c *captured) { c.set(oidcTest, "args", []string{"$(rootpath :other_inner)"}) }, "cquery shows " + oidcTest + " take " + other + " in 0 configurations"},
		"arguments that name two Go tests": {func(c *captured) {
			c.add(oidcInner, other, "go_test_binary")
			c.edge(oidcTest, other, c.result(other)["configurationId"])
			c.set(oidcTest, "args", []string{"$(rootpath :oidc_test_inner)", "$(rootpath " + other + ")"})
		}, "name more than one Go test binary, " + oidcInner + " and " + other},
	} {
		t.Run(name, func(t *testing.T) {
			captured := capture(t, oidcTest)
			if strings.Contains(c.want, coldTest) {
				captured = capture(t, coldTest)
			}
			c.edit(captured)
			if _, err := captured.read(); err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("the output is read with the error %v, want one that holds %q", err, c.want)
			}
		})
	}
}
