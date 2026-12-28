package main

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// held gives what every key holds of the files that the test gets, from a checkout and a Bazel directory
// that are both dir, or the reason why no test has a key.
func (c *captured) held(dir string) (lines []string, why string) {
	c.t.Helper()
	view := c.view()
	differ := view.mismatches("/r", view.listed())
	lines, unread := view.contents(dir, dir)
	for _, reason := range []string{differ[ownPackage], unread} {
		if reason != "" {
			return nil, reason
		}
	}
	return append(lines, view.settings...), ""
}

// The list that Bazel gives is all that a test gets, and every file on it has a place: the go command
// compiles it into the binary, so that its declarations are in the keys, or an edit to it changes every
// key, or a version that is in every key stands for it, or its rule is in every key with what it is built from.
func TestEveryFileThatATestGetsHasAPlace(t *testing.T) {
	for _, target := range []string{clockTest, oidcTest, steTest, qualityTest, jwsTest, tokenTest, coldTest} {
		c, dir := capture(t, target), t.TempDir()
		if target == tokenTest || target == coldTest {
			c.alone("deps") // the capture leaves out the libraries of other packages
		}
		c.place(dir)
		put(t, dir, "go.work", "go 1.27\n\nuse ./tools\n")
		put(t, dir, "tools/go.mod", "module x\n")
		before, why := c.held(dir)
		if why != "" {
			t.Fatalf("%s has no key as Bazel wrote it: %s", target, why)
		}
		view := c.view()
		compiled, places := map[string]bool{}, map[string]int{}
		for _, p := range view.listed().Packages {
			for _, f := range p.GoFiles {
				compiled[strings.TrimPrefix(f, "/r/")] = true
			}
		}
		for _, line := range c.gets[1:] {
			f := strings.Split(line, "\t")
			if f[0] == "option" {
				continue
			}
			from, _ := repositories(nil).origin(f[2])
			label := strings.TrimPrefix(f[2], "@@")
			switch {
			case from == bazelPin:
				places["a version"]++
			case f[0] == "made":
				places["a rule"]++
				if label != view.run.test.label() && !slices.ContainsFunc(before, func(s string) bool {
					return s == "built "+label+" is a "+strings.TrimPrefix(s, "built "+label+" is a ") || strings.HasPrefix(s, "rule "+label+" ")
				}) {
					t.Errorf("%s gets %s, and no key says what %s is", target, f[3], label)
				}
			case compiled[f[3]]:
				places["declarations"]++
			default:
				places["content"]++
				put(t, dir, f[3], "another\n")
				if after, why := c.held(dir); why != "" || slices.Equal(after, before) {
					t.Errorf("%s gets %s, and an edit to it changes no key (%s)", target, f[3], why)
				}
				put(t, dir, f[3], f[3])
			}
		}
		if places["content"] == 0 || places["declarations"] == 0 || places["a rule"] < 3 {
			t.Errorf("the files of %s are in the places %v, so this test compares nothing", target, places)
		}
	}
}

// An edit to a file that the test gets, or that Bazel builds one from, changes every key, and an edit to
// another file changes none. The first were found one by one: a program that the test starts, a script in its
// data, a tool whose version a file outside the keys pins, and a server.
func TestAnEditChangesEveryKeyOnlyWhereTheTestGetsTheFile(t *testing.T) {
	const main, other = "tools/quality/cmd/quality/main.go", "tools/quality/cmd/other/main.go"
	const quint = "external/+_repo_rules3+quint_linux_amd64/quint"
	// second is one more program, which a rule takes in this attribute, if any.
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
		"a source of a program that the test starts":                 {qualityTest, main, asCaptured, true},
		"a source of a library in it":                                {qualityTest, "tools/quality/internal/report/report.go", asCaptured, true},
		"the versions of the modules in it":                          {qualityTest, "tools/go.mod", asCaptured, true},
		"the checksums of the modules in it":                         {qualityTest, "tools/go.sum", asCaptured, true},
		"a source of a program that it carries":                      {qualityTest, other, second(quality, "data"), true},
		"a source of a program that it embeds":                       {qualityTest, other, second(quality, "embedsrcs"), true},
		"a script that a shell check calls":                          {jwsTest, "packages/envoy/scripts/database-skips.sh", asCaptured, true},
		"a script in the data":                                       {steTest, "packages/envoy/internal/dispatch/specform/ste/testdata/run_corpus.py", asCaptured, true},
		"a file in the data that is no script":                       {steTest, "packages/envoy/internal/dispatch/specform/ste/testdata/corpus.jsonl", asCaptured, true},
		"a tool that Bazel fetches":                                  {tokenTest, quint, asCaptured, true},
		"the script that starts a server":                            {coldTest, "bazel/postgres/pg_server.sh", asCaptured, true},
		"a Go file for another system, that the test gets":           {clockTest, "packages/envoy/clock/clock_windows.go", func(c *captured) { c.gives("source", "//packages/envoy/clock:clock_windows.go") }, true},
		"such a file that the test does not get":                     {clockTest, "packages/envoy/clock/clock_windows.go", asCaptured, false},
		"a Go file in the binary, which its declarations stand for":  {clockTest, "packages/envoy/clock/clock.go", asCaptured, false},
		"a source of a program that the test does not get":           {qualityTest, other, second("", ""), false},
		"the versions of the modules, with none in what it gets":     {clockTest, "tools/go.mod", asCaptured, false},
		"the versions of the modules, with the Go toolchain in it":   {clockTest, "tools/go.mod", func(c *captured) { c.gives("source", "@@rules_go++go_sdk+main//:bin/go") }, true},
		"the versions of the modules, with a Bazel module's program": {clockTest, "tools/go.mod", func(c *captured) { c.gives("made", "@@rules_itest+//cmd/svcinit:svcinit") }, true},
		"the versions of the modules, with a Bazel module's library in a program": {clockTest, "tools/go.mod", func(c *captured) {
			const helper = "//tools/testkeys/testdata:helper"
			c.add(clockTest, helper, "go_binary")
			c.gives("made", helper)
			c.add(helper, "@rules_go//go/runfiles:runfiles", "go_library")
			c.take(helper, "deps", "@rules_go//go/runfiles:runfiles")
		}, true},
		"a tool that Bazel fetches for another test": {steTest, quint, asCaptured, false},
	} {
		t.Run(name, func(t *testing.T) {
			captured, dir := capture(t, c.target), t.TempDir()
			if c.target == tokenTest || c.target == coldTest {
				captured.alone("deps")
			}
			c.edit(captured)
			captured.place(dir)
			put(t, dir, "go.work", "go 1.27\n\nuse ./tools\n")
			for _, file := range []string{"tools/go.mod", "tools/go.sum", c.file} {
				put(t, dir, file, "one\n")
			}
			before, why := captured.held(dir)
			if why != "" {
				t.Fatalf("the test has no key: %s", why)
			}
			put(t, dir, c.file, "two\n")
			if after, why := captured.held(dir); why != "" || slices.Equal(after, before) == c.moves {
				t.Errorf("an edit to %s changes what every key holds: %t, want %t (%s)", c.file, !slices.Equal(after, before), c.moves, why)
			}
		})
	}
}

// A file that has none of the three places leaves no test with a key, and the reason names it. testkeys
// assumes nothing of a kind of rule, or of a line, that it does not know.
func TestAFileWithNoPlaceLeavesNoKey(t *testing.T) {
	const made = "//tools/quality/cmd/quality:made"
	const unknown = "the test runs what " + made + " makes, a genrule, and testkeys does not know which files that kind of rule reads"
	// typed gives the program's new_attribute another type, and a value of labels with values.
	typed := func(c *captured, kind string, value []any) {
		for _, a := range list(in(c.result(quality), "target", "rule")["attribute"]) {
			if a["name"] == "new_attribute" {
				a["type"], a["labelKeyedStringDictValue"] = kind, value
			}
		}
	}
	for name, c := range map[string]struct {
		edit func(c *captured)
		want string
	}{
		"a file of a rule of an unknown kind": {func(c *captured) {
			c.add(quality, made, "genrule")
			c.gives("made", made)
		}, unknown},
		"a file of a rule that cquery does not show": {func(c *captured) { c.gives("made", made) },
			"the test gets tools/quality/cmd/quality/made, which @@" + made + " makes, and cquery does not show that rule"},
		"a file of a fetched repository's rule that cquery does not show": {func(c *captured) { c.gives("made", "@@+_repo_rules8+go_module_proxy//:proxy") },
			"the test gets external/+_repo_rules8+go_module_proxy/proxy, which @@+_repo_rules8+go_module_proxy//:proxy makes, and cquery does not show that rule"},
		"a directory of the source tree": {func(c *captured) {
			c.gets = append(c.gets, "source\tdirectory\t@@//tools/quality:testdata\ttools/quality/testdata\t\n")
		}, "the test gets the directory tools/quality/testdata, and testkeys does not know what it holds"},
		"a file at another path than its label": {func(c *captured) {
			c.gets = append(c.gets, "source\tfile\t@@//tools/quality:a.txt\ttools/quality/b.txt\t\n")
		}, "the test gets @@//tools/quality:a.txt as the file tools/quality/b.txt, and testkeys does not know where that is"},
		"a rule of an unknown kind in a program": {func(c *captured) {
			c.add(quality, made, "genrule")
			c.take(quality, "embedsrcs", made)
		}, unknown},
		"a file that a rule makes, in a program": {func(c *captured) { c.edge(qualityLib, made, c.result(qualityLib)["configurationId"]) },
			"the test runs what " + qualityLib + " is a part of, which takes " + made + ", and cquery does not say which rule makes that"},
		"a file of a repository that Bazel does not name, in a program": {func(c *captured) { c.edge(quality, "@nobody//:x", 0) },
			"the test runs what " + quality + " is a part of, which takes @nobody//:x, and Bazel does not say where that repository is"},
		"a tool that cquery leaves out, in a program": {func(c *captured) {
			c.set(quality, "new_attribute", "//tools/quality:tool")
			typed(c, "LABEL", nil)
		}, "the test runs what " + quality + " is a part of, whose new_attribute takes //tools/quality:tool, and cquery does not show that"},
		"such a tool as the key of a value": {func(c *captured) {
			c.set(quality, "new_attribute", "")
			typed(c, "LABEL_KEYED_STRING_DICT", []any{node{"key": "//tools/quality:tool", "value": "x"}})
		}, "the test runs what " + quality + " is a part of, whose new_attribute takes //tools/quality:tool, and cquery does not show that"},
		"a value of the workspace status in a program": {func(c *captured) { c.set(quality, "x_defs", map[string]string{"main.commit": "{STABLE_COMMIT}"}) },
			"Bazel stamps main.commit into " + quality + " from the workspace status, which testkeys does not read"},
		"an attribute whose value testkeys does not read, in a program": {func(c *captured) {
			c.set(quality, "new_attribute", "x")
			typed(c, "STRING_LIST_DICT", nil)
		}, "the test runs what " + quality + " makes, and testkeys does not read its new_attribute, a STRING_LIST_DICT"},
	} {
		captured, dir := capture(t, qualityTest), t.TempDir()
		captured.place(dir)
		put(t, dir, "go.work", "go 1.27\n")
		if _, why := captured.held(dir); why != "" {
			t.Fatalf("the test has no key as captured: %s", why)
		}
		c.edit(captured)
		if _, why := captured.held(dir); why != c.want {
			t.Errorf("%s leaves no key because %q, want %q", name, why, c.want)
		}
	}

	for name, line := range map[string]string{
		"a line of another kind":            "empty\ttools/__init__.py\n",
		"a file that is neither of the two": "guessed\tfile\t@@//x:x\tx/x\t\n",
	} {
		c := capture(t, qualityTest)
		c.gets = append(c.gets, line)
		if _, err := c.read(); err == nil || !strings.Contains(err.Error(), "testkeys does not know what the line") {
			t.Errorf("%s is read with the error %v, want one that names it", name, err)
		}
	}
	c := capture(t, qualityTest)
	c.gets[0] = strings.Replace(c.gets[0], qualityTest, clockTest, 1)
	if _, err := c.read(); err == nil || !strings.Contains(err.Error(), "does not list the files of "+qualityTest) {
		t.Errorf("the list of another target is read with the error %v", err)
	}

	// A list can hold several targets, and a link stands in the keys by its own path.
	alone, both := capture(t, qualityTest), capture(t, qualityTest)
	both.gets = slices.Concat(capture(t, clockTest).gets, both.gets, capture(t, steTest).gets)
	if one, two := alone.view(), both.view(); !slices.Equal(one.settings, two.settings) || !slices.Equal(one.gets, two.gets) {
		t.Errorf("beside the lists of other targets, the test gets %d files and has %d settings, want %d and %d", len(two.gets), len(two.settings), len(one.gets), len(one.settings))
	}
	alone.gets = append(alone.gets, "source\tfile\t@@//tools/quality:a.txt\ttools/quality/a.txt\tbin/a\n")
	if settings := alone.view().settings; !slices.Contains(settings, "link bin/a to tools/quality/a.txt") {
		t.Errorf("the settings %q do not hold the link", settings)
	}
}

// The list is of the test that ran only if Bazel made it with the options of that run, which are those of the
// graph: another option can give the test other files.
func TestAListMadeWithOtherOptionsLeavesNoKey(t *testing.T) {
	const link, tmp = "@@rules_go+//go/config:gc_linkopts", "@@rules_itest+//:allow_configuring_tmpdir"
	option := func(name string) func(line string) bool {
		return func(line string) bool { return strings.HasPrefix(line, "option\t"+name+"\t") }
	}
	for name, c := range map[string]struct {
		edit func(gets []string) []string
		want string
	}{
		"another value": {func(gets []string) []string {
			gets[slices.IndexFunc(gets, option(tmp))] = "option\t" + tmp + "\tfalse\n"
			return gets
		}, "--" + tmp + "=false"},
		"a flag more": {func(gets []string) []string { return append(gets, "option\t@@rules_go+//go/config:race\ttrue\n") }, "--@@rules_go+//go/config:race=true"},
		"a flag less": {func(gets []string) []string { return slices.DeleteFunc(gets, option(link)) }, "no --" + link},
		"a --define":  {func(gets []string) []string { return slices.DeleteFunc(gets, option("define")) }, "a --define"},
		"no option to compare": {func(gets []string) []string {
			return slices.DeleteFunc(gets, func(line string) bool { return strings.HasPrefix(line, "option\t") && !option("define")(line) })
		}, "no --" + link},
	} {
		captured := capture(t, clockTest)
		if why := captured.view().builds[ownPackage]; why != "" {
			t.Fatalf("the test has no key as captured: %s", why)
		}
		captured.gets = c.edit(captured.gets)
		want := "the list of what the test gets was made with " + c.want + ", and the test ran without: run that cquery with the options of the bazel test command"
		if why := captured.view().builds[ownPackage]; why != want {
			t.Errorf("a list with %s leaves no key because %q, want %q", name, why, want)
		}
	}
	g := &graph{options: map[int]map[string]string{0: {"compilation_mode": "fastbuild"}}}
	if option := g.otherwise(&configuredRule{}, map[string]string{"define": "[]", "strip": "never"}); option != "no option that both show" {
		t.Errorf("a list that shares no option with the graph is refused because of %q", option)
	}
}

// A file that the keys hold by its content and that cannot be read leaves no key, whether the checkout lacks
// it, Bazel did not fetch it, or the build events do not say where Bazel fetches to.
func TestAFileThatCannotBeReadLeavesNoKey(t *testing.T) {
	c, dir := capture(t, tokenTest).alone("deps"), t.TempDir()
	c.place(dir)
	bare := t.TempDir()
	for _, root := range []string{dir, bare} {
		put(t, root, "go.work", "go 1.27\n")
	}
	view := c.view()
	view.mismatches("/r", view.listed())
	for name, c := range map[string]struct{ checkout, bazel, file, why string }{
		"no checkout":               {bare, dir, ".bazelversion", ", which cannot be read: "},
		"no fetched files":          {dir, bare, "external/", ", which cannot be read: "},
		"no word of where they are": {dir, "", "external/", ", and the build events do not say where Bazel fetched it"},
	} {
		if lines, why := view.contents(c.checkout, c.bazel); lines != nil || !strings.HasPrefix(why, "the test gets "+c.file) || !strings.Contains(why, c.why) {
			t.Errorf("with %s, the keys hold %d files and are refused because %q", name, len(lines), why)
		}
	}
	if lines, why := view.contents(dir, dir); len(lines) == 0 || why != "" {
		t.Errorf("with every file there, the keys hold %d files and are refused because %q", len(lines), why)
	}
	if run := c.run(); run.bazel != filepath.Clean(dir) {
		t.Errorf("the build events say that Bazel fetches below %q, want %q", run.bazel, dir)
	}
}

// The walk starts at the rule that makes a file, also where that rule is of a repository that Bazel fetches,
// whose name in the list is another than in the graph. Of a rule that takes files by itself, which cquery
// leaves out, those files are in every key too.
func TestAMadeFileIsInEveryKeyByItsRule(t *testing.T) {
	for inGraph, inList := range map[string]string{
		"//tools/quality:proxy":    "//tools/quality:proxy",
		"@go_module_proxy//:proxy": "@@+_repo_rules8+go_module_proxy//:proxy",
	} {
		c := capture(t, qualityTest)
		c.add(quality, inGraph, "go_module_proxy")
		c.gives("made", inList)
		view := c.view()
		if why := view.builds[ownPackage]; why != "" || !slices.Contains(view.settings, "built "+inGraph+" is a go_module_proxy") {
			t.Errorf("no key says what %s is: %s", inGraph, why)
		}
		if !slices.Contains(view.named, "bazel/tools/go-module-pinned.sh") {
			t.Errorf("with %s, the keys hold the files %q", inGraph, view.named)
		}
	}
}

// The origin of a repository says whether a version that is in every key stands for its files.
func TestTheOriginOfARepository(t *testing.T) {
	repos := repositories{"jq": "+_repo_rules3+jq", "rules_go": "rules_go+", "platforms": "platforms", "uuid": "gazelle++go_deps+com_github_google_uuid", "sdk": "rules_go++go_sdk+main"}
	for label, want := range map[string]struct {
		from origin
		file string
	}{
		"//a/b:c/d.txt":           {checkout, "a/b/c/d.txt"},
		"@@//:x":                  {checkout, "x"},
		"@jq//bin:jq":             {fetched, "external/+_repo_rules3+jq/bin/jq"},
		"@@+_repo_rules3+jq//:jq": {fetched, "external/+_repo_rules3+jq/jq"},
		"@rules_go//go:x":         {bazelPin, ""},
		"@@platforms//os:linux":   {bazelPin, ""},
		"@@bazel_tools//:x":       {bazelPin, ""},
		"@uuid//:uuid.go":         {goPin, ""},
		"@sdk//:package_list":     {goPin, ""},
		"@nobody//:x":             {nowhere, ""},
	} {
		if from, file := repos.origin(label); from != want.from || file != want.file {
			t.Errorf("%s is of the origin %d at %q, want %d at %q", label, from, file, want.from, want.file)
		}
	}
}
