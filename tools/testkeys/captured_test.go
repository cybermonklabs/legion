package main

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/legion/tools/testkeys/internal/golist"
	"github.com/sjawhar/legion/tools/testkeys/internal/keys"
)

// The targets that testdata/bazel/capture.sh captured, which says why it has each.
const (
	clockTest   = "//packages/envoy/clock:clock_test"
	oidcTest    = "//packages/envoy/internal/oidc:oidc_test"
	cistoreTest = "//packages/envoy/internal/cistore:cistore_test"
	steTest     = "//packages/envoy/internal/dispatch/specform/ste:ste_test"
	tokenTest   = "//packages/envoy/internal/ciphertoken:ciphertoken_test"
	coldTest    = "//packages/envoy/internal/dispatch/store/cmd/coldmigration:coldmigration_test"
	qualityTest = "//tools/quality/cmd/quality:quality_test"
	jwsTest     = "//packages/envoy/internal/cipher/jws:jws_test"
	marginTest  = "//packages/envoy/cmd/dispatch:dispatch_full_margin_memory_other_test"
)

// checkerSettings are what every public Go test puts into its keys of the program that checks its cases.
var checkerSettings = []string{
	`built //bazel/casecap:check embed ["//bazel/casecap:check_lib"]`,
	`built //bazel/casecap:check is a go_binary`,
	`built //bazel/casecap:check_lib embedsrcs`,
	`built //bazel/casecap:check_lib importpath "github.com/sjawhar/legion/bazel/casecap"`,
	`built //bazel/casecap:check_lib is a go_library`,
	`built //bazel/casecap:check_lib srcs ["//bazel/casecap:check.go"]`,
	`built //bazel/casecap:check_lib_control_enabled flag_values ["//bazel/control:library=//bazel/casecap:check_lib"]`,
	`built //bazel/casecap:check_lib_control_enabled is a config_setting`,
	`built //bazel/control:library build_setting_default`,
	`built //bazel/control:library is a string_flag`,
}

type node = map[string]any

// captured is what Bazel wrote for a target, as capture.sh cut it. No test writes a graph or an event
// from nothing, since one with a field that Bazel does not write passes here and nowhere else: a test
// that needs another build edits its copy, and each part it adds is a copy of a real one.
type captured struct {
	t              *testing.T
	target         string
	events         []node
	gets           []string
	Results        []node `json:"results"`
	Configurations []node `json:"configurations"`
}

// captures holds each capture as capture.sh wrote it, read once. Each test gets a copy of its own.
var captures sync.Map

func capture(t *testing.T, target string) *captured {
	t.Helper()
	once, _ := captures.LoadOrStore(target, sync.OnceValues(func() (*captured, error) { return readCapture(target) }))
	read, err := once.(func() (*captured, error))()
	if err != nil {
		t.Fatal(err)
	}
	c := &captured{t: t, target: target, gets: slices.Clone(read.gets)}
	for _, to := range []struct{ from, into *[]node }{{&read.Results, &c.Results}, {&read.Configurations, &c.Configurations}, {&read.events, &c.events}} {
		for _, n := range *to.from {
			*to.into = append(*to.into, copied(n).(node))
		}
	}
	return c
}

func readCapture(target string) (*captured, error) {
	_, name, _ := strings.Cut(target, ":")
	c := &captured{target: target}
	raw := map[string]string{}
	for _, kind := range []string{"cquery.json", "bep.json", "runfiles.txt"} {
		b, err := os.ReadFile(filepath.Join("testdata", "bazel", name+"."+kind))
		if err != nil && (kind != "runfiles.txt" || target != marginTest) {
			return nil, err
		}
		raw[kind] = string(b)
	}
	if err := json.Unmarshal([]byte(raw["cquery.json"]), c); err != nil {
		return nil, err
	}
	for line := range strings.Lines(raw["bep.json"]) {
		var event node
		if err := json.Unmarshal([]byte(line), &event); err != nil {
			return nil, err
		}
		c.events = append(c.events, event)
	}
	if target != marginTest {
		c.gets = slices.Collect(strings.Lines(raw["runfiles.txt"]))
	}
	return c, nil
}

// copied is a copy of what JSON gave, which shares nothing with it.
func copied(v any) any {
	switch v := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(v))
		for k, x := range v {
			out[k] = copied(x)
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i, x := range v {
			out[i] = copied(x)
		}
		return out
	case string, float64, bool, nil:
		return v
	}
	panic(fmt.Sprintf("JSON gives no %T", v))
}

// again is a copy of the capture for one more edit, with each of these texts replaced by the next.
func (c *captured) again(replace ...string) *captured {
	c.t.Helper()
	raw, err := json.Marshal([]any{c.Results, c.Configurations, c.events, c.gets})
	if err != nil {
		c.t.Fatal(err)
	}
	out := &captured{t: c.t, target: c.target}
	if err := json.Unmarshal([]byte(strings.NewReplacer(replace...).Replace(string(raw))), &[]any{&out.Results, &out.Configurations, &out.events, &out.gets}); err != nil {
		c.t.Fatal(err)
	}
	return out
}

// moved is the capture with the target's package at //pkg/sub of the module example.com/ci, and its
// library and test named after that, for a test that writes such a package. The library and the test
// take these sources, and no library but the first of them, and the test gets them and no other file of
// its package.
func (c *captured) moved(library, test []string) *captured {
	c.t.Helper()
	pkg, name, _ := strings.Cut(strings.TrimSuffix(c.target, "_test"), ":")
	c.gets = slices.DeleteFunc(slices.Clone(c.gets), func(line string) bool { return strings.HasPrefix(line, "source\tfile\t@@"+pkg+":") })
	out := c.again(pkg+":"+name, "//pkg/sub:sub", ":"+name, ":sub", pkg+":", "//pkg/sub:")
	out.target = "//pkg/sub:sub_test"
	out.set("//pkg/sub:sub", "importpath", "example.com/ci/pkg/sub")
	for label, srcs := range map[string][]string{"//pkg/sub:sub": library, "//pkg/sub:sub_test_inner": test} {
		out.set(label, "deps", []string{})
		out.take(label, "srcs", srcs...)
		for _, src := range srcs {
			out.gives("source", src)
		}
	}
	return out
}

func clone(c *captured, n node) node {
	c.t.Helper()
	raw, err := json.Marshal(n)
	if err != nil {
		c.t.Fatal(err)
	}
	var out node
	if err := json.Unmarshal(raw, &out); err != nil {
		c.t.Fatal(err)
	}
	return out
}

func in(n node, names ...string) node {
	for _, name := range names {
		n, _ = n[name].(node)
	}
	return n
}

func list(v any) []node {
	var out []node
	all, _ := v.([]any)
	for _, one := range all {
		out = append(out, one.(node))
	}
	return out
}

// result is the one rule of that name with its configuration.
func (c *captured) result(label string) node {
	c.t.Helper()
	var found []node
	for _, r := range c.Results {
		if in(r, "target", "rule")["name"] == label {
			found = append(found, r)
		}
	}
	if len(found) != 1 {
		c.t.Fatalf("the capture of %s holds %d rules named %s, want one", c.target, len(found), label)
	}
	return found[0]
}

// set gives a rule's attribute a value: a string, a list, a dictionary, or nil for one that the output
// does not show.
func (c *captured) set(label, name string, value any) {
	c.t.Helper()
	kind, field := "STRING", "stringValue"
	var stored any
	switch v := value.(type) {
	case string:
		stored = v
	case []string:
		kind, field = "STRING_LIST", "stringListValue"
		if len(v) > 0 {
			stored = v
		}
	case map[string]string:
		kind, field = "STRING_DICT", "stringDictValue"
		var pairs []node
		for _, key := range slices.Sorted(maps.Keys(v)) {
			pairs = append(pairs, node{"key": key, "value": v[key]})
		}
		stored = pairs
	}
	rule := in(c.result(label), "target", "rule")
	var attr node
	for _, a := range list(rule["attribute"]) {
		if a["name"] == name {
			attr = a
		}
	}
	for _, r := range c.Results {
		for _, a := range list(in(r, "target", "rule")["attribute"]) {
			if attr == nil && a["type"] == kind && a[field] != nil {
				attr = clone(c, a)
				attr["name"] = name
				rule["attribute"] = append(rule["attribute"].([]any), attr)
			}
		}
	}
	if attr == nil {
		c.t.Fatalf("the capture of %s holds no attribute of the type %s", c.target, kind)
	}
	delete(attr, field)
	if stored != nil {
		attr[field] = stored
	}
}

// edge makes a rule take a label in a configuration, or as a file of the source tree for 0.
func (c *captured) edge(label, input string, config any) {
	c.t.Helper()
	rule := in(c.result(label), "target", "rule")
	for _, r := range c.Results {
		for _, e := range list(in(r, "target", "rule")["configuredRuleInput"]) {
			if (e["configurationId"] == nil) != (config == 0) {
				continue
			}
			e = clone(c, e)
			e["label"] = input
			if config != 0 {
				e["configurationId"] = config
			}
			inputs, _ := rule["configuredRuleInput"].([]any)
			rule["configuredRuleInput"] = append(inputs, e)
			return
		}
	}
	c.t.Fatalf("the capture of %s holds no such edge", c.target)
}

// take makes an attribute name these labels. A rule takes one that the capture holds as it is built
// there, and any other as a file of the source tree, and keeps the edges it has.
func (c *captured) take(label, name string, labels ...string) {
	c.t.Helper()
	if name == "actual" {
		c.set(label, name, labels[0])
	} else {
		c.set(label, name, labels)
	}
	has := map[any]bool{}
	for _, e := range list(in(c.result(label), "target", "rule")["configuredRuleInput"]) {
		has[e["label"]] = true
	}
	for _, l := range labels {
		if has[l] {
			continue
		}
		var config any = 0
		for _, r := range c.Results {
			if in(r, "target", "rule")["name"] == l {
				config = r["configurationId"]
			}
		}
		c.edge(label, l, config)
	}
}

// add puts a rule of another class beside like, in its configuration and with nothing set.
func (c *captured) add(like, label, class string) {
	c.t.Helper()
	r := clone(c, c.result(like))
	rule := in(r, "target", "rule")
	rule["name"], rule["ruleClass"], rule["attribute"], rule["configuredRuleInput"] = label, class, []any{}, []any{}
	c.Results = append(c.Results, r)
}

// cut takes away the edges by which a rule takes a label, and drop a rule.
func (c *captured) cut(label, input string) {
	c.t.Helper()
	rule := in(c.result(label), "target", "rule")
	rule["configuredRuleInput"] = slices.DeleteFunc(rule["configuredRuleInput"].([]any), func(e any) bool { return e.(node)["label"] == input })
}

func (c *captured) drop(label string) {
	c.t.Helper()
	c.result(label)
	c.Results = slices.DeleteFunc(c.Results, func(r node) bool { return in(r, "target", "rule")["name"] == label })
}

// alone takes these attributes away from every rule, for a capture that does not keep the libraries that
// they name.
func (c *captured) alone(names ...string) *captured {
	c.t.Helper()
	for _, r := range c.Results {
		rule := in(r, "target", "rule")
		rule["attribute"] = slices.DeleteFunc(rule["attribute"].([]any), func(a any) bool { return slices.Contains(names, a.(node)["name"].(string)) })
	}
	return c
}

// labels are those that an attribute of a rule names.
func (c *captured) labels(label, name string) []string {
	c.t.Helper()
	var out []string
	for _, a := range list(in(c.result(label), "target", "rule")["attribute"]) {
		if a["name"] == name {
			held, _ := a["stringListValue"].([]any)
			for _, l := range held {
				out = append(out, l.(string))
			}
		}
	}
	return out
}

// option sets a build option in the configuration that a rule stands in.
func (c *captured) option(label, name, value string) {
	c.t.Helper()
	for _, conf := range c.Configurations {
		if conf["id"] != c.result(label)["configurationId"] {
			continue
		}
		for _, fragment := range list(conf["fragmentOptions"]) {
			if fragment["name"] == "user-defined" {
				o := clone(c, list(fragment["options"])[0])
				o["name"], o["value"] = name, value
				fragment["options"] = append(fragment["options"].([]any), o)
				return
			}
		}
	}
	c.t.Fatalf("the capture of %s holds no Starlark option of the configuration of %s", c.target, label)
}

// gives adds a file to what the test gets: the file of a source tree with this label, or one that the rule
// with this label makes.
func (c *captured) gives(kind, label string) {
	c.t.Helper()
	from, file := repositories(nil).origin(label)
	if from == checkout {
		label = "@@" + label
	}
	if kind == "made" {
		file = "bazel-out/k8-fastbuild/bin/" + file
	}
	c.gets = append(c.gets, strings.Join([]string{kind, "file", label, file, ""}, "\t")+"\n")
}

// loses takes away what the test gets with a label that starts so.
func (c *captured) loses(label string) {
	c.t.Helper()
	had := len(c.gets)
	c.gets = slices.DeleteFunc(c.gets, func(line string) bool {
		f := strings.Split(line, "\t")
		return f[0] != "target" && strings.HasPrefix(strings.TrimPrefix(f[2], "@@"), label)
	})
	if len(c.gets) == had {
		c.t.Fatalf("the test of %s gets nothing of %s", c.target, label)
	}
}

// place writes each file that the keys can hold by its content into a directory, which is both the
// checkout and, for the files that Bazel fetches, Bazel's own.
func (c *captured) place(dir string) {
	c.t.Helper()
	view := c.view()
	placeRules(c.t, dir)
	for _, name := range append(view.named, view.gets...) {
		if _, err := os.Stat(filepath.Join(dir, filepath.FromSlash(name))); err != nil {
			put(c.t, dir, name, name)
		}
	}
	for _, e := range c.events {
		if at := in(e, "workspaceInfo"); at != nil {
			at["localExecRoot"] = filepath.Join(dir, "execroot", "_main")
		}
	}
}

func put(t *testing.T, dir, name, body string) {
	t.Helper()
	file := filepath.Join(dir, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

// write writes what Bazel said, less the events, and gives the files. A test that gets nothing has no list.
func (c *captured) write(dir string) bazelOutput {
	c.t.Helper()
	raw, err := json.Marshal(c)
	if err != nil {
		c.t.Fatal(err)
	}
	put(c.t, dir, "cquery.json", string(raw))
	put(c.t, dir, "runfiles.txt", strings.Join(c.gets, ""))
	return bazelOutput{cquery: filepath.Join(dir, "cquery.json"), runfiles: filepath.Join(dir, "runfiles.txt"), repos: filepath.Join("testdata", "bazel", "repos.json")}
}

func (c *captured) read() (*bazelView, error) {
	c.t.Helper()
	run, err := readBEP(c.writeEvents(c.t.TempDir()), c.target)
	if err != nil {
		return nil, err
	}
	from := c.write(c.t.TempDir())
	g, err := readBazelCquery(from.cquery)
	if err != nil {
		return nil, err
	}
	view, err := g.viewOf(c.target, run.config)
	if err != nil || c.gets == nil {
		return view, err
	}
	if g.repos, err = readRepositories(from.repos); err != nil {
		return nil, err
	}
	gets, err := readRunfiles(from.runfiles, c.target)
	if err != nil {
		return nil, err
	}
	g.account(view, gets)
	return view, nil
}

func (c *captured) view() *bazelView {
	c.t.Helper()
	view, err := c.read()
	if err != nil {
		c.t.Fatal(err)
	}
	return view
}

// listed is what the go command lists where it builds each package from the files that this view
// names, in a checkout at /r, and embeds those that Bazel can. A Job showed that it does for the
// captured targets.
func (v *bazelView) listed() *golist.Binary {
	bin := &golist.Binary{}
	for _, key := range slices.Sorted(maps.Keys(v.files)) {
		files := slices.Sorted(maps.Keys(v.files[key]))
		if key != ownPackage && v.files[ownPackage][files[0]] {
			continue // the library that the test embeds is a part of its own package
		}
		p := &golist.Package{ID: key, Path: key}
		if key == ownPackage {
			p.Path = strings.Join(v.embedded, "")
			bin.Tests = append(bin.Tests, p)
		}
		for _, f := range files {
			if p.Own = strings.Contains(f, "/"); p.Own {
				f = path.Join("/r", f)
			}
			p.GoFiles = append(p.GoFiles, f)
		}
		p.Dir = path.Dir(p.GoFiles[0])
		for _, f := range slices.Sorted(maps.Keys(v.embeds[key])) {
			p.Embeds = append(p.Embeds, strings.TrimPrefix(path.Join("/r", f), p.Dir+"/"))
		}
		bin.Packages = append(bin.Packages, p)
	}
	return bin
}

// Bazel's own words on real targets give every package its files and leave nothing open.
func TestTheBuildOfThisRepositorysOwnTargetsIsRead(t *testing.T) {
	env := func(target string) string {
		return ` env ["GO_TEST_RUN_FROM_BAZEL=1" "LEGION_CASE_CAPS=default" "LEGION_CASE_CAP_TARGET=` + target + `" "LEGION_CASE_CAP_CHECK=$(rlocationpath //bazel/casecap:check)"]`
	}
	for _, c := range []struct {
		target             string
		race               bool
		shards, own, third int
		// has is a file of each of these packages, and settings what the rules say of the run, each after the
		// target's label.
		has      map[string]string
		settings []string
	}{
		{target: clockTest, shards: 1, own: 5, has: map[string]string{
			ownPackage:                                   "packages/envoy/clock/clock_test.go",
			"github.com/sjawhar/envoy/clock":             "packages/envoy/clock/deadline.go",
			"github.com/sjawhar/envoy/testwait":          "packages/envoy/testwait/watch.go",
			"github.com/sjawhar/envoy/internal/testwait": "packages/envoy/internal/testwait/arm.go",
		}, settings: []string{` args ["$(rootpath :clock_test_inner)" "-test.paniconexit0"]`, env(clockTest), ` env_inherit`, ` is a sh_test`, ` size "small"`,
			` srcs ["//bazel/go:wrapper.sh"]`, ` tags ["go-case-cap"]`, `_inner args ["-test.paniconexit0"]`, `_inner env`, `_inner tags ["ci-inner"]`}},
		{target: oidcTest, race: true, shards: 3, own: 15, third: 12, has: map[string]string{
			ownPackage:                               "packages/envoy/internal/oidc/verifier.go",
			"github.com/sjawhar/envoy/internal/fold": "packages/envoy/internal/fold/fold.go",
			"github.com/go-jose/go-jose/v4":          "jws.go",
		}, settings: []string{` args ["60" "$(rootpath //bazel/go:wrapper.sh)" "$(rootpath :oidc_test_inner)" "-test.paniconexit0"]`, env(oidcTest), ` env_inherit`,
			` is a sh_test`, ` shard_count 3`, ` size "small"`, ` srcs ["//bazel/sh:deadline.sh"]`, ` tags ["deadline:60" "go-case-cap"]`, ` timeout "short"`,
			`_inner args ["-test.paniconexit0"]`, `_inner env`, `_inner tags ["ci-inner"]`}},
	} {
		t.Run(c.target, func(t *testing.T) {
			captured := capture(t, c.target)
			run := captured.run()
			if run.unknown != "" || len(run.attempts) != c.shards || run.config == "" {
				t.Errorf("the events give %d results in the configuration %q and refuse the command because %q, want %d results and no refusal", len(run.attempts), run.config, run.unknown, c.shards)
			}
			view := captured.view()
			if view.race != c.race {
				t.Errorf("the race detector is read as %t, want %t", view.race, c.race)
			}
			if len(view.builds) != 0 {
				t.Errorf("packages have no key: %v", view.builds)
			}
			own, third := 0, 0
			for _, p := range view.listed().Packages {
				if p.Own {
					own++
				} else {
					third++
				}
			}
			if own != c.own || third != c.third {
				t.Errorf("%d packages of our own and %d others are read, want %d and %d", own, third, c.own, c.third)
			}
			for pkg, file := range c.has {
				if !view.files[pkg][file] {
					t.Errorf("%s is read to be compiled from %v, want %s among them", pkg, slices.Sorted(maps.Keys(view.files[pkg])), file)
				}
			}
			_, name, _ := strings.Cut(c.target, ":")
			dir := strings.TrimSuffix(strings.TrimPrefix(c.target, "//"), ":"+name) + "/" + name
			want := append(slices.Clone(checkerSettings), "made bazel/casecap/check_/check by @@//bazel/casecap:check",
				"made "+dir+" by @@"+c.target, "made "+dir+"_inner_/"+name+"_inner by @@"+c.target+"_inner")
			for _, line := range c.settings {
				want = append(want, "rule "+c.target+line)
			}
			if !slices.Equal(view.settings, want) {
				t.Errorf("the settings are\n%s\nwant\n%s", strings.Join(view.settings, "\n"), strings.Join(want, "\n"))
			}
		})
	}
}

// The four public tests of cistore_test run one binary, whose rule holds no arguments: they stand on
// the public test alone. capture.sh leaves out the libraries it links, so each edge to one is named.
func TestAShardedTestIsReadThroughItsPublicTest(t *testing.T) {
	c := capture(t, cistoreTest)
	run, view := c.run(), c.view()
	var shards []int
	for _, a := range run.attempts {
		shards = append(shards, a.shard)
	}
	slices.Sort(shards)
	if want := []int{1, 2, 3, 4}; !slices.Equal(shards, want) || view.shards != len(want) || run.unknown != "" {
		t.Errorf("the events hold the shards %v of %d, refused because %q, want %v", shards, view.shards, run.unknown, want)
	}
	command := in(c.events[slices.IndexFunc(c.events, func(e node) bool { return e["optionsParsed"] != nil })], "optionsParsed")["cmdLine"]
	if !slices.Contains(command.([]any), any("--nobuild_runfile_links")) {
		t.Errorf("the captured command is %v, and this one is to write runfiles only as a test needs them", command)
	}
	if want := "rule " + cistoreTest + ` args ["--shard" "0" "4" "$(rootpath :cistore_test_inner)" "-test.paniconexit0"]`; !slices.Contains(view.settings, want) {
		t.Errorf("the settings are %q, want %q among them", view.settings, want)
	}
	if want := "//packages/envoy/internal/cistore:cistore_test_inner takes //packages/envoy/checknames:checknames, which is no file of the source tree and no rule that cquery shows"; view.builds[ownPackage] != want {
		t.Errorf("the test's own package has no key because %q, want %q", view.builds[ownPackage], want)
	}
}

// A macro numbers these two targets as if they were shards, and gives each tests of its own. The other
// target's result is no result of this one, and the report says that it left one out.
func TestATargetThatIsOnlyNamedLikeAShardIsLeftOutByName(t *testing.T) {
	_, name, _ := strings.Cut(marginTest, ":")
	for target, want := range map[string]struct {
		results int
		apart   []string
	}{marginTest: {1, []string{name + "_shard_2"}}, cistoreTest: {4, nil}} {
		c := capture(t, target)
		run, all := c.run(), len(c.run().attempts)
		run.keep(c.view().shards)
		if len(run.attempts) != want.results || !slices.Equal(run.apart, want.apart) || all != want.results+len(want.apart) {
			t.Errorf("of the %d results named like %s, %d count and %q do not, want %d and %q", all, target, len(run.attempts), run.apart, want.results, want.apart)
		}
		r := &report{target: target, keys: &keys.Result{}, apart: run.apart}
		if said := strings.Contains(r.markdown(), "Not counted: the results of "+name+"_shard_2."); said != (len(want.apart) > 0) {
			t.Errorf("the report of %s names a target that it left out: %t", target, said)
		}
	}
}

func (c *captured) run() *bazelRun {
	c.t.Helper()
	run, err := readBEP(c.writeEvents(c.t.TempDir()), c.target)
	if err != nil {
		c.t.Fatal(err)
	}
	return run
}

func (c *captured) writeEvents(dir string) string {
	c.t.Helper()
	var lines []string
	for _, e := range c.events {
		raw, err := json.Marshal(e)
		if err != nil {
			c.t.Fatal(err)
		}
		lines = append(lines, string(raw)+"\n")
	}
	file := filepath.Join(dir, "bep.json")
	if err := os.WriteFile(file, []byte(strings.Join(lines, "")), 0o600); err != nil {
		c.t.Fatal(err)
	}
	return file
}
