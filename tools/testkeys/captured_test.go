package main

import (
	"encoding/json"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/testkeys/internal/golist"
)

// The targets that testdata/bazel/capture.sh captured, which says why it has each.
const (
	clockTest   = "//packages/envoy/clock:clock_test"
	oidcTest    = "//packages/envoy/internal/oidc:oidc_test"
	cistoreTest = "//packages/envoy/internal/cistore:cistore_test"
)

type node = map[string]any

// captured is what Bazel wrote for a target, as capture.sh cut it. No test writes a graph or an event
// from nothing, since one with a field that Bazel does not write passes here and nowhere else: a test
// that needs another build edits its copy, and each part it adds is a copy of a real one.
type captured struct {
	t              *testing.T
	target         string
	events         []node
	Results        []node `json:"results"`
	Configurations []node `json:"configurations"`
}

func capture(t *testing.T, target string) *captured {
	t.Helper()
	_, name, _ := strings.Cut(target, ":")
	c := &captured{t: t, target: target}
	read := func(kind string) []byte {
		raw, err := os.ReadFile(filepath.Join("testdata", "bazel", name+"."+kind+".json"))
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	if err := json.Unmarshal(read("cquery"), c); err != nil {
		t.Fatal(err)
	}
	for line := range strings.Lines(string(read("bep"))) {
		var event node
		if err := json.Unmarshal([]byte(line), &event); err != nil {
			t.Fatal(err)
		}
		c.events = append(c.events, event)
	}
	return c
}

// moved is the capture with the target's package at //pkg/sub, and its library and test named after
// that, for a test that writes such a package. The library and the test take these sources, and no
// library but the first of them.
func (c *captured) moved(library, test []string) *captured {
	c.t.Helper()
	pkg, name, _ := strings.Cut(strings.TrimSuffix(c.target, "_test"), ":")
	raw, err := json.Marshal([]any{c.Results, c.Configurations, c.events})
	if err != nil {
		c.t.Fatal(err)
	}
	text := strings.NewReplacer(pkg+":"+name, "//pkg/sub:sub", ":"+name, ":sub", pkg+":", "//pkg/sub:").Replace(string(raw))
	out := &captured{t: c.t, target: "//pkg/sub:sub_test"}
	if err := json.Unmarshal([]byte(text), &[]any{&out.Results, &out.Configurations, &out.events}); err != nil {
		c.t.Fatal(err)
	}
	for label, srcs := range map[string][]string{"//pkg/sub:sub": library, "//pkg/sub:sub_test_inner": test} {
		out.set(label, "deps", []string{})
		out.take(label, "srcs", srcs...)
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

// labels are those that an attribute of a rule names.
func (c *captured) labels(label, name string) []string {
	c.t.Helper()
	var out []string
	for _, a := range list(in(c.result(label), "target", "rule")["attribute"]) {
		if a["name"] == name {
			for _, l := range a["stringListValue"].([]any) {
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

func (c *captured) write(dir string) string {
	c.t.Helper()
	raw, err := json.Marshal(c)
	if err != nil {
		c.t.Fatal(err)
	}
	file := filepath.Join(dir, "cquery.json")
	if err := os.WriteFile(file, raw, 0o600); err != nil {
		c.t.Fatal(err)
	}
	return file
}

func (c *captured) read() (*bazelView, error) {
	c.t.Helper()
	run, err := readBEP(c.writeEvents(c.t.TempDir()), c.target)
	if err != nil {
		return nil, err
	}
	g, err := readBazelCquery(c.write(c.t.TempDir()))
	if err != nil {
		return nil, err
	}
	return g.viewOf(c.target, run.config)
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
// names, in a checkout at /r. A Job showed that it does for the captured targets.
func (v *bazelView) listed() *golist.Binary {
	bin := &golist.Binary{}
	for _, key := range slices.Sorted(maps.Keys(v.files)) {
		files := slices.Sorted(maps.Keys(v.files[key]))
		if key != ownPackage && v.files[ownPackage][files[0]] {
			continue // the library that the test embeds is a part of its own package
		}
		p := &golist.Package{ID: key, Path: key}
		if key == ownPackage {
			p.Path = "the/package/under/test"
			bin.Tests = append(bin.Tests, p)
		}
		for _, f := range files {
			if p.Own = strings.Contains(f, "/"); p.Own {
				f = path.Join("/r", f)
			}
			p.GoFiles = append(p.GoFiles, f)
		}
		p.Dir = path.Dir(p.GoFiles[0])
		bin.Packages = append(bin.Packages, p)
	}
	return bin
}

// Bazel's own words on real targets give every package its files and leave nothing open.
func TestTheBuildOfThisRepositorysOwnTargetsIsRead(t *testing.T) {
	for _, c := range []struct {
		target             string
		race               bool
		shards, own, third int
		// has is a file of each of these packages, and settings what the rules say of the run.
		has      map[string]string
		settings []string
	}{
		{target: clockTest, shards: 1, own: 5, has: map[string]string{
			ownPackage:                                   "packages/envoy/clock/clock_test.go",
			"github.com/sjawhar/envoy/clock":             "packages/envoy/clock/deadline.go",
			"github.com/sjawhar/envoy/testwait":          "packages/envoy/testwait/watch.go",
			"github.com/sjawhar/envoy/internal/testwait": "packages/envoy/internal/testwait/arm.go",
		}, settings: []string{"argument 0 -test.paniconexit0"}},
		{target: oidcTest, race: true, shards: 3, own: 15, third: 12, has: map[string]string{
			ownPackage:                               "packages/envoy/internal/oidc/verifier.go",
			"github.com/sjawhar/envoy/internal/fold": "packages/envoy/internal/fold/fold.go",
			"github.com/go-jose/go-jose/v4":          "jws.go",
		}, settings: []string{"argument 0 -test.paniconexit0", "public test shard_count 3", "public test srcs //bazel/sh:deadline.sh",
			"public test tags deadline:60", "public test timeout short", "runner argument 0 60", "runner argument 1 $(rootpath //bazel/go:wrapper.sh)"}},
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
			if !slices.Equal(view.settings, c.settings) {
				t.Errorf("the settings are %q, want %q", view.settings, c.settings)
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
	if want := []string{"argument 0 -test.paniconexit0", "runner argument 0 --shard", "runner argument 1 0", "runner argument 2 4"}; !slices.Equal(view.settings, want) {
		t.Errorf("the settings are %q, want %q", view.settings, want)
	}
	if want := "//packages/envoy/internal/cistore:cistore_test_inner takes //packages/envoy/checknames:checknames, which is no file of the source tree and no rule that cquery shows"; view.builds[ownPackage] != want {
		t.Errorf("the test's own package has no key because %q, want %q", view.builds[ownPackage], want)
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
