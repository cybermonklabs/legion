package main

import (
	"slices"
	"testing"
)

// The analysis of a test ends at a program that it starts, so any edit to what that program is built from
// moves every key of the test: a source of the program, of a library or of another program in it, the
// script that a shell program calls, and the version of a module. It is one walk, wherever the rules of the
// test name the program. An edit to a program that they do not name moves nothing.
func TestAnEditToAProgramThatTheTestRunsMovesItsKeys(t *testing.T) {
	const main, other = "tools/quality/cmd/quality/main.go", "tools/quality/cmd/other/main.go"
	const binary, group, alias = qualityTest + "_inner", "//tools/quality:programs", "//tools/quality:alias"
	// only leaves one name of the program, in the data of this rule: its own, or that of a group or an alias.
	only := func(by, label string) func(c *captured) {
		return func(c *captured) {
			c.set(qualityTest, "env", map[string]string{"GO_TEST_RUN_FROM_BAZEL": "1"})
			for _, rule := range []string{qualityTest, binary} {
				c.set(rule, "data", slices.DeleteFunc(c.labels(rule, "data"), func(l string) bool { return l == quality }))
				c.cut(rule, quality)
			}
			c.add(quality, group, "filegroup")
			c.take(group, "srcs", quality)
			c.add(quality, alias, "alias")
			c.take(alias, "actual", quality)
			c.take(by, "data", append(c.labels(by, "data"), label)...)
		}
	}
	// second adds one more program, and names it in this attribute of this rule, if any.
	second := func(by, attribute string) func(c *captured) {
		return func(c *captured) {
			const label = "//tools/quality/cmd/other:other"
			c.add(quality, label, "go_binary")
			c.take(label, "srcs", "//tools/quality/cmd/other:main.go")
			if by != "" {
				c.take(by, attribute, append(c.labels(by, attribute), label)...)
			}
		}
	}
	asCaptured := func(*captured) {}
	for name, c := range map[string]struct {
		target, file string
		edit         func(c *captured)
		moves        bool
	}{
		"a source of a program that the environment names":       {qualityTest, main, asCaptured, true},
		"a source of a library in it":                            {qualityTest, "tools/quality/internal/report/report.go", asCaptured, true},
		"the versions of the modules in it":                      {qualityTest, "tools/go.mod", asCaptured, true},
		"the checksums of the modules in it":                     {qualityTest, "tools/go.sum", asCaptured, true},
		"a source of a program that only the test's data names":  {qualityTest, main, only(qualityTest, quality), true},
		"a source of one that only its binary's data names":      {qualityTest, main, only(binary, quality), true},
		"a source of one in a group that only its data names":    {qualityTest, main, only(qualityTest, group), true},
		"a source of one that only its data names, by an alias":  {qualityTest, main, only(qualityTest, alias), true},
		"a source of a program that only a group names":          {qualityTest, main, only(group, "//tools/quality:x.txt"), false},
		"a source of a program that a program carries":           {qualityTest, other, second(quality, "data"), true},
		"a source of a program that a program embeds":            {qualityTest, other, second(quality, "embedsrcs"), true},
		"the script that a shell check calls":                    {jwsTest, "packages/envoy/scripts/database-skips.sh", asCaptured, true},
		"a source of a program that no rule of the test names":   {qualityTest, other, second("", ""), false},
		"the versions of the modules, with none in what it runs": {clockTest, "tools/go.mod", asCaptured, false},
	} {
		t.Run(name, func(t *testing.T) {
			captured, dir := capture(t, c.target), t.TempDir()
			c.edit(captured)
			captured.place(dir)
			put(t, dir, "go.work", "go 1.27\n\nuse ./tools\n")
			for _, file := range []string{"tools/go.mod", "tools/go.sum", main, other} {
				put(t, dir, file, "one\n")
			}
			view := captured.view()
			if why := view.builds[ownPackage]; why != "" {
				t.Fatalf("the test has no key: %s", why)
			}
			before, err := view.contents(dir)
			if err != nil {
				t.Fatal(err)
			}
			put(t, dir, c.file, "two\n")
			after, err := view.contents(dir)
			if err != nil || slices.Equal(after, before) == c.moves {
				t.Errorf("an edit to %s changes what every key holds: %t, want %t (%v)", c.file, !slices.Equal(after, before), c.moves, err)
			}
		})
	}
}

// Where the output does not show all that a program is built from, no test that runs it has a key, and the
// reason names the rule. testkeys assumes nothing of a kind of rule that it does not know.
func TestAProgramThatTheOutputDoesNotWhollyShowLeavesNoKey(t *testing.T) {
	const made = "//tools/quality/cmd/quality:made"
	const unknown = "the test runs what " + made + " makes, a genrule, and testkeys does not know which files that kind of rule reads"
	generated := func(c *captured, by, attribute string) {
		c.add(quality, made, "genrule")
		c.take(by, attribute, append(c.labels(by, attribute), made)...)
	}
	for name, c := range map[string]struct {
		edit func(c *captured)
		want string
	}{
		"a rule of a kind that can hide a file, in the program": {func(c *captured) { generated(c, quality, "embedsrcs") }, unknown},
		"such a rule among the data of the test":                {func(c *captured) { generated(c, qualityTest, "data") }, unknown},
		"a file that a rule makes, in the program": {func(c *captured) { c.edge(qualityLib, made, c.result(qualityLib)["configurationId"]) },
			"the test runs what " + qualityLib + " is a part of, which takes " + made + ", and cquery does not say which rule makes that"},
		"a file that a rule makes, named by the test": {func(c *captured) {
			c.edge(qualityTest, made, c.result(qualityLib)["configurationId"])
			c.set(qualityTest, "env", map[string]string{"MADE": "$(rlocationpath :made)"})
		}, qualityTest + " names " + made + ", which a rule makes and cquery does not say which"},
		"a file that a rule makes, among the data of the test": {func(c *captured) {
			c.edge(qualityTest, made, c.result(qualityLib)["configurationId"])
			c.set(qualityTest, "data", []string{made})
		}, qualityTest + " takes " + made + ", which is no file of the source tree and no rule that cquery shows"},
		"a value of the workspace status in the program": {func(c *captured) { c.set(quality, "x_defs", map[string]string{"main.commit": "{STABLE_COMMIT}"}) },
			"Bazel stamps main.commit into " + quality + " from the workspace status, which testkeys does not read"},
		"an attribute whose value testkeys does not read": {func(c *captured) {
			c.set(quality, "new_attribute", "x")
			for _, a := range list(in(c.result(quality), "target", "rule")["attribute"]) {
				if a["name"] == "new_attribute" {
					a["type"] = "STRING_LIST_DICT"
				}
			}
		}, "the test runs what " + quality + " makes, and testkeys does not read its new_attribute, a STRING_LIST_DICT"},
	} {
		captured := capture(t, qualityTest)
		c.edit(captured)
		if got := captured.view().builds[ownPackage]; got != c.want {
			t.Errorf("%s leaves no key because %q, want %q", name, got, c.want)
		}
	}
}
