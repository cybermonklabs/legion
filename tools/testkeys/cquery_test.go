package main

import (
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/testkeys/internal/golist"
)

// Rules of the capture of oidc_test: its binary, the library that embeds, one that library links, and
// one of another module.
const (
	oidcInner  = oidcTest + "_inner"
	oidc       = "//packages/envoy/internal/oidc:oidc"
	redactDir  = "//packages/envoy/internal/redact"
	redact     = redactDir + ":redact"
	redactPath = "github.com/sjawhar/envoy/internal/redact"
	jose       = "@com_github_go_jose_go_jose_v4//:go-jose"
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

		"a compiler option of a dependency":                {func(c *captured) { c.set(redact, "gc_goopts", []string{"-N", "-l"}) }, redactPath, redact + ` with gc_goopts = "-N -l"`},
		"a compiler option of another module's library":    {func(c *captured) { c.set(jose, "gc_goopts", []string{"-N"}) }, "", ""},
		"a compiler option of the library the test embeds": {func(c *captured) { c.set(oidc, "gc_goopts", []string{"-N"}) }, ownPackage, oidc + ` with gc_goopts = "-N"`},
		"an empty list of compiler options":                {func(c *captured) { c.set(redact, "gc_goopts", []string{}) }, "", ""},
		"build tags of a dependency's own":                 {func(c *captured) { c.set(redact, "gotags", []string{"special"}) }, redactPath, redact + ` with gotags = "special"`},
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

// What the public test says of the run is in the settings, whether or not the binary's own rule holds
// it: a part of another test shares that test's rule and passes arguments of its own.
func TestWhatBazelSetsForTheTestJoinsTheSettings(t *testing.T) {
	const inner = clockTest + "_inner"
	plain := capture(t, clockTest).view().settings
	for want, edit := range map[string]func(c *captured){
		"x_def clock.V=2": func(c *captured) { c.set("//packages/envoy/clock:clock", "x_defs", map[string]string{"clock.V": "2"}) },
		"x_def test.V=1":  func(c *captured) { c.set(inner, "x_defs", map[string]string{"test.V": "1"}) },
		"argument 1 -test.run=^TestA$": func(c *captured) {
			c.set(clockTest, "args", []string{"$(rootpath :clock_test_inner)", "-test.paniconexit0", "-test.run=^TestA$"})
		},
		"runner argument 0 900": func(c *captured) {
			c.set(clockTest, "args", []string{"900", "$(rootpath :clock_test_inner)", "-test.paniconexit0"})
		},
		"test env MODE=ci": func(c *captured) { c.set(inner, "env", map[string]string{"MODE": "ci"}) },
		"test env PART=a": func(c *captured) {
			c.set(clockTest, "env", map[string]string{"PART": "a", "GO_TEST_RUN_FROM_BAZEL": "1", "LEGION_CASE_CAPS": "default"})
		},
		"test env LEGION_CASE_CAPS=x": func(c *captured) { c.set(clockTest, "env", map[string]string{"LEGION_CASE_CAPS": "x"}) },
		"public test env_inherit X":   func(c *captured) { c.set(clockTest, "env_inherit", []string{"X"}) },
		"public test size medium":     func(c *captured) { c.set(clockTest, "size", "medium") },
		"public test tags external":   func(c *captured) { c.set(clockTest, "tags", []string{"external", "go-case-cap"}) },
		"public test new_attribute x": func(c *captured) { c.set(clockTest, "new_attribute", "x") },
	} {
		c := capture(t, clockTest)
		edit(c)
		got := c.view().settings
		if added := slices.DeleteFunc(slices.Clone(got), func(s string) bool { return slices.Contains(plain, s) }); !slices.Equal(added, []string{want}) || len(got) != len(plain)+1 {
			t.Errorf("the settings gain %q, want %q alone", added, want)
		}
	}
	// A timed service test names the target that holds its env.
	c := capture(t, clockTest)
	c.add("//bazel/casecap:check", "//packages/envoy/clock:clock_test_service", "service_test_binary")
	c.edge(clockTest, "//packages/envoy/clock:clock_test_service", c.result("//bazel/casecap:check")["configurationId"])
	c.set(clockTest, "args", []string{"$(rootpath :clock_test_service)", "$(rootpath :clock_test_inner)", "-test.paniconexit0"})
	c.set("//packages/envoy/clock:clock_test_service", "env", map[string]string{"SERVER": "x"})
	c.set("//packages/envoy/clock:clock_test_service", "services", []string{"//bazel/postgres:server"})
	if got := c.view().settings; !slices.Contains(got, "test env SERVER=x") || !slices.Contains(got, "public test services //bazel/postgres:server") {
		t.Errorf("the settings are %q, want the environment and the services of the target it names in them", got)
	}
}

func TestTheContentOfATestsOwnCaseCapsJoinsTheSettings(t *testing.T) {
	const caps = "bazel/casecap/fragments/packages/envoy/clock/clock_test.tsv"
	c := capture(t, clockTest)
	c.set(clockTest, "env", map[string]string{"LEGION_CASE_CAPS": "$(rlocationpath //bazel/casecap/fragments:packages/envoy/clock/clock_test.tsv)"})
	view, root := c.view(), t.TempDir()
	if _, err := view.caps(root); err == nil {
		t.Error("caps that are not in the checkout are read without an error")
	}
	read := func(body string) []string {
		t.Helper()
		file := filepath.Join(root, filepath.FromSlash(caps))
		if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		lines, err := view.caps(root)
		if err != nil {
			t.Fatal(err)
		}
		return lines
	}
	if five, one := read("TestA\t5\n"), read("TestA\t1\n"); len(five) != 1 || !strings.HasPrefix(five[0], "case caps "+caps+" ") || slices.Equal(five, one) {
		t.Errorf("caps of 5 and of 1 give the settings %q and %q, want one line each that differ", five, one)
	}
	if lines, err := capture(t, clockTest).view().caps(root); err != nil || len(lines) != 0 {
		t.Errorf("a test with the default caps gains %q (%v)", lines, err)
	}
}

func TestATargetThatTheOutputDoesNotTellApartIsRefusedByName(t *testing.T) {
	other := "//packages/envoy/internal/oidc:other_inner"
	for name, c := range map[string]struct {
		edit func(c *captured)
		want string
	}{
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
			c.edit(captured)
			if _, err := captured.read(); err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("the output is read with the error %v, want one that holds %q", err, c.want)
			}
		})
	}
}
