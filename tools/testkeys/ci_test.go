package main

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/testkeys/internal/golist"
	"github.com/sjawhar/legion/tools/testkeys/internal/keys"
	"github.com/sjawhar/legion/tools/testkeys/internal/store"
)

const target = "//pkg/sub:sub_test"

func junit(cases map[string]string) string {
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="UTF-8"?>` + "\n<testsuites><testsuite name=\"pkg/sub\">")
	for _, name := range slices.Sorted(func(yield func(string) bool) {
		for name := range cases {
			if !yield(name) {
				return
			}
		}
	}) {
		switch cases[name] {
		case "failed":
			b.WriteString(`<testcase name="` + name + `"><failure message="Failed"></failure></testcase>`)
		case "skipped":
			b.WriteString(`<testcase name="` + name + `"><skipped message="Skipped"></skipped></testcase>`)
		default:
			b.WriteString(`<testcase name="` + name + `"></testcase>`)
		}
	}
	b.WriteString("</testsuite></testsuites>\n")
	return b.String()
}

type shard struct {
	number int
	cached bool
	cases  map[string]string
}

func writeRun(t *testing.T, shards ...shard) (string, string) {
	t.Helper()
	dir := t.TempDir()
	var events []string
	for _, s := range shards {
		result := map[string]any{"status": "PASSED"}
		if s.cached {
			result["executionInfo"] = map[string]any{"cachedRemotely": true}
		}
		top, status := "test-reports", "PASSED"
		for _, r := range s.cases {
			if r == "failed" {
				top, status = "failed-tests", "FAILED"
			}
		}
		result["status"] = status
		label, name := target, "sub_test"
		if s.number != 1 {
			label, name = target+"_shard_"+strconv.Itoa(s.number), "sub_test_shard_"+strconv.Itoa(s.number)
		}
		ev, _ := json.Marshal(map[string]any{
			"id":         map[string]any{"testResult": map[string]any{"label": label, "run": 1, "shard": 1, "attempt": 1}},
			"testResult": result,
		})
		events = append(events, string(ev))
		path := filepath.Join(dir, top, "pkg", "sub", name, "test.xml")
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(junit(s.cases)), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	other, _ := json.Marshal(map[string]any{"id": map[string]any{"testResult": map[string]any{"label": "//other:other_test", "shard": 1}}, "testResult": map[string]any{"status": "PASSED"}})
	events = append(events, string(other))
	events = append(events, commandEvents(nil, nil)...)
	bep := filepath.Join(dir, "bep.json")
	if err := os.WriteFile(bep, []byte(strings.Join(events, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return bep, dir
}

func commandEvents(options, flags []string) []string {
	parsed, _ := json.Marshal(map[string]any{"id": map[string]any{"optionsParsed": map[string]any{}}, "optionsParsed": map[string]any{"cmdLine": options}})
	var list []map[string]string
	for _, f := range flags {
		list = append(list, map[string]string{"combinedForm": f})
	}
	line, _ := json.Marshal(map[string]any{"structuredCommandLine": map[string]any{"commandLineLabel": "canonical",
		"sections": []map[string]any{{"sectionLabel": "command options", "optionList": map[string]any{"option": list}}}}})
	return []string{string(parsed), string(line)}
}

func readRun(t *testing.T, r *report, bep, dir string) {
	t.Helper()
	run, err := readBEP(bep, target)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.outcomes(run.attempts, dir, target); err != nil {
		t.Fatal(err)
	}
}

func shadow(t *testing.T, st store.Store, tests []keys.TestKey, shards ...shard) *report {
	t.Helper()
	bep, dir := writeRun(t, shards...)
	r := &report{target: target, keys: &keys.Result{Tests: tests}}
	readRun(t, r, bep, dir)
	r.compare(context.Background(), st, target, "abc123")
	return r
}

func TestOnlyAFreshPassBecomesAStoredPass(t *testing.T) {
	st := store.NewMemory()
	tests := []keys.TestKey{
		{Name: "TestRan", Key: "k1"},
		{Name: "TestCached", Key: "k2"},
		{Name: "TestAlsoRan", Key: "k3"},
		{Name: "TestFails", Key: "k4"},
		{Name: "TestOpaque", Unknown: "github.com/x.F: go:linkname"},
		{Name: "TestBesideAFailure", Key: "k5"},
		{Name: "TestSkips", Key: "k6"},
	}
	first := shadow(t, st, tests,
		shard{number: 1, cases: map[string]string{"TestRan": "passed", "TestRan/sub": "passed", "TestAlsoRan": "passed", "TestOpaque": "passed", "TestSkips": "skipped"}},
		shard{number: 2, cached: true, cases: map[string]string{"TestCached": "passed"}},
		shard{number: 3, cases: map[string]string{"TestBesideAFailure": "passed", "TestFails": "failed"}})
	if first.written != 2 || len(first.covered) != 0 {
		t.Fatalf("a first run wrote %d passes and found %v covered, want TestRan and TestAlsoRan written and none covered", first.written, first.covered)
	}
	if first.shards != 3 || first.cached != 1 {
		t.Fatalf("the run counted %d shard attempts, %d cached, want 3 and 1", first.shards, first.cached)
	}
	for _, test := range tests {
		_, ok, _ := st.Get(context.Background(), passKey(target, test.Name, test.Key))
		if want := test.Name == "TestRan" || test.Name == "TestAlsoRan"; ok != want {
			t.Fatalf("a pass of %s stored: %t, want %t", test.Name, ok, want)
		}
	}
	text := first.markdown()
	for _, want := range []string{"| Ran in this job | 5 |", "| Skipped in this job | 1 |", "| Results Bazel copied from its cache, not runs | 1 |", "| Tests with no key (not reusable) | 1 |", "go:linkname"} {
		if !strings.Contains(text, want) {
			t.Fatalf("the report lacks %q:\n%s", want, text)
		}
	}

	tests[0].Key = "k1-changed"
	second := shadow(t, st, tests,
		shard{number: 1, cases: map[string]string{"TestRan": "passed", "TestAlsoRan": "failed", "TestOpaque": "passed", "TestFails": "failed"}},
		shard{number: 2, cases: map[string]string{"TestCached": "passed"}})
	if want := []string{"TestAlsoRan"}; !slices.Equal(second.covered, want) {
		t.Fatalf("the second run found %v covered, want %v: TestRan's key changed and TestCached's first result was copied", second.covered, want)
	}
	if want := []string{"TestAlsoRan"}; !slices.Equal(second.wrong, want) {
		t.Fatalf("the failing tests a stored pass covers are %v, want %v", second.wrong, want)
	}
	raw, ok, err := st.Get(context.Background(), passKey(target, "TestCached", "k2"))
	if err != nil || !ok {
		t.Fatalf("the fresh pass of TestCached in the second run was not stored: %v", err)
	}
	var rec passRecord
	if err := json.Unmarshal(raw, &rec); err != nil || rec.State != "candidate" || rec.Commit != "abc123" || rec.Shard != 2 || rec.Inputs != nil {
		t.Fatalf("the stored pass is %+v (%v), want a candidate of commit abc123 from shard 2 with no recorded inputs", rec, err)
	}
}

func TestAShardThatLeftNoReportIsNamedInTheTable(t *testing.T) {
	bep, dir := writeRun(t, shard{number: 1, cases: map[string]string{"TestRan": "passed"}}, shard{number: 2, cases: map[string]string{"TestLost": "passed"}})
	if err := os.RemoveAll(filepath.Join(dir, "test-reports", "pkg", "sub", "sub_test_shard_2")); err != nil {
		t.Fatal(err)
	}
	r := &report{target: target, keys: &keys.Result{Tests: []keys.TestKey{{Name: "TestRan", Key: "a"}, {Name: "TestLost", Key: "b"}}}}
	readRun(t, r, bep, dir)
	if text := r.markdown(); r.noReport != 1 || !strings.Contains(text, "1 of them left no test report") {
		t.Fatalf("%d of 2 attempts count as without a report, want 1, and the table says:\n%s", r.noReport, text)
	}
}

func TestTheReportNamesTheTargetsPackage(t *testing.T) {
	for label, want := range map[string]string{
		"//packages/envoy/internal/cistore:cistore_test": "./packages/envoy/internal/cistore",
		"//a:b": "./a",
	} {
		got, err := labelPackage(label)
		if err != nil || got != want {
			t.Fatalf("labelPackage(%q) = %q, %v; want %q", label, got, err, want)
		}
	}
	for label, want := range map[string]int{"//a:b_test": 1, "//a:b_test_shard_3": 3, "//a:b_test_shard_x": 0, "//a:b_test_other": 0} {
		if n, ok := shardOf(label, "//a:b_test"); n != want && !(want == 0 && !ok) {
			t.Fatalf("shardOf(%q) = %d, %v; want %d", label, n, ok, want)
		}
	}
	for _, label := range []string{"packages/x:y", "//x", "//:y", "//../x:y"} {
		if _, err := labelPackage(label); err == nil {
			t.Fatalf("labelPackage(%q) accepted a label that names no package", label)
		}
	}
}

type attrs map[string]any

func aRule(name, class string, set attrs) fixtureRule {
	var list []map[string]any
	for _, attr := range slices.Sorted(maps.Keys(set)) {
		a := map[string]any{"name": attr, "explicitlySpecified": true}
		switch v := set[attr].(type) {
		case nil:
			a["type"] = "STRING"
		case string:
			a["type"], a["stringValue"] = "STRING", v
		case []string:
			a["type"], a["nodep"] = "STRING_LIST", false
			if len(v) > 0 {
				a["stringListValue"] = v
			}
		case map[string]string:
			a["type"] = "STRING_DICT"
			var dict []map[string]string
			for _, k := range slices.Sorted(maps.Keys(v)) {
				dict = append(dict, map[string]string{"key": k, "value": v[k]})
			}
			a["stringDictValue"] = dict
		}
		list = append(list, a)
	}
	return fixtureRule{label: name, class: class, set: set, list: list, config: 1}
}

// fixtureRule is one rule of a configured graph that a test writes by hand.
type fixtureRule struct {
	label, class string
	set          attrs
	list         []map[string]any
	config       int
}

// in is the rule in another configuration.
func (r fixtureRule) in(config int) fixtureRule {
	r.config = config
	return r
}

// cqueryOf is the output of cquery over the public target of sub_test_inner and those rules. Each
// rule takes a label in its own configuration where the graph holds it there, and in the first one
// that does otherwise.
func cqueryOf(rules ...fixtureRule) string {
	rules = append([]fixtureRule{aRule(target, "sh_test", attrs{"data": []string{target + "_inner"}})}, rules...)
	configs := map[string][]int{}
	for _, r := range rules {
		configs[r.label] = append(configs[r.label], r.config)
	}
	var results []map[string]any
	for _, r := range rules {
		var inputs []map[string]any
		for _, name := range slices.Sorted(maps.Keys(r.set)) {
			labels, _ := r.set[name].([]string)
			for _, label := range labels {
				if held := configs[label]; slices.Contains(held, r.config) {
					inputs = append(inputs, map[string]any{"label": label, "configurationId": r.config})
				} else if len(held) > 0 {
					inputs = append(inputs, map[string]any{"label": label, "configurationId": held[0]})
				}
			}
		}
		results = append(results, map[string]any{"configurationId": r.config, "target": map[string]any{"type": "RULE",
			"rule": map[string]any{"name": r.label, "ruleClass": r.class, "attribute": r.list, "configuredRuleInput": inputs}}})
	}
	b, _ := json.Marshal(map[string]any{"results": results})
	return string(b)
}

func viewOfRules(t *testing.T, rules ...fixtureRule) *bazelView {
	t.Helper()
	file := filepath.Join(t.TempDir(), "cquery.json")
	if err := os.WriteFile(file, []byte(cqueryOf(rules...)), 0o644); err != nil {
		t.Fatal(err)
	}
	view, err := readBazelCquery(file, target)
	if err != nil {
		t.Fatal(err)
	}
	return view
}

func TestAPackageThatBazelBuildsInAWayTheKeysDoNotShowIsNotReusable(t *testing.T) {
	const third = "@@gazelle++go_deps+com_example_third//"
	const sub, dep = "example.com/sub", "example.com/dep"
	library := attrs{"srcs": []string{"//pkg/sub:sub.go"}, "importpath": sub, "deps": []string{"//dep:dep", third + ":third"}, "generator_name": "sub"}
	test := attrs{"srcs": []string{"//pkg/sub:sub_test.go"}, "embed": []string{"//pkg/sub:sub"}, "data": []string{"//x:y"}, "race": "auto", "gc_goopts": []string{}}
	depends := attrs{"srcs": []string{"//dep:dep.go", "//dep:dep_windows.go"}, "importpath": dep}
	bin := func() *golist.Binary {
		own := &golist.Package{ID: sub + " [" + sub + ".test]", Path: sub, Dir: "/r/pkg/sub", Own: true, GoFiles: []string{"/r/pkg/sub/sub.go", "/r/pkg/sub/sub_test.go"}}
		return &golist.Binary{Tests: []*golist.Package{own}, Packages: []*golist.Package{
			{ID: dep, Path: dep, Dir: "/r/dep", Own: true, GoFiles: []string{"/r/dep/dep.go"}, Ignored: []string{"dep_windows.go"}},
			{ID: "example.com/third", Path: "example.com/third", GoFiles: []string{"/m/third/a.go"}},
			own,
			{ID: "fmt", Path: "fmt", Std: true, GoFiles: []string{"/g/fmt/print.go"}},
		}}
	}
	for _, c := range []struct {
		name           string
		rule           attrs
		attr           string
		value          any
		marked, reason string
	}{
		{"as the go command lists it", nil, "", nil, "", ""},
		{"a compiler option of a dependency", depends, "gc_goopts", []string{"-N", "-l"}, dep, `//dep:dep with gc_goopts = "-N -l"`},
		{"build tags of a dependency's own", depends, "gotags", []string{"special"}, dep, `//dep:dep with gotags = "special"`},
		{"an embedded file that a rule generates", library, "embedsrcs", []string{"//pkg/sub:assets/gen.js"}, sub, "Bazel embeds pkg/sub/assets/gen.js"},
		{"a compiler option of the library the test embeds", library, "gc_goopts", []string{"-N"}, sub, `//pkg/sub:sub with gc_goopts = "-N"`},
		{"the race detector", test, "race", "on", "", ""},
		{"no race detector, whatever the command says", test, "race", "off", "", ""},
		{"a race mode the query does not show", test, "race", nil, sub, `//pkg/sub:sub_test_inner with race = ""`},
		{"a race mode no Go rule has today", test, "race", "sometimes", sub, `//pkg/sub:sub_test_inner with race = "sometimes"`},
		{"the race detector on a library", library, "race", "on", sub, `//pkg/sub:sub with race = "on"`},
		{"another architecture", test, "goarch", "arm64", sub, `with goarch = "arm64"`},
		{"another directory to run in", test, "rundir", "/tmp", sub, `with rundir = "/tmp"`},
		{"a value that the query does not show", test, "pure", nil, sub, `with pure = ""`},
		{"a dictionary no Go rule has today", library, "new_dictionary", map[string]string{"a": "b"}, sub, "with new_dictionary"},
		{"an attribute no Go rule has today", library, "new_attribute", "x", sub, `with new_attribute = "x"`},
		{"a value from the workspace status", test, "x_defs", map[string]string{sub + ".Commit": "{STABLE_COMMIT}"}, sub, "stamps " + sub + ".Commit"},
		{"the order of its files", depends, "srcs", []string{"//dep:dep_windows.go", "//dep:dep.go"}, dep, "in another order"},
		{"a generated source", depends, "srcs", []string{"//dep:dep.go", "//dep:gen_go"}, dep, "Bazel compiles dep/gen_go"},
		{"a source of the same name from another package", depends, "srcs", []string{"//other:dep.go"}, dep, "Bazel does not compile dep/dep.go"},
	} {
		rules := map[string]attrs{}
		for name, rule := range map[string]attrs{"library": library, "test": test, "depends": depends} {
			rules[name] = maps.Clone(rule)
			if c.rule != nil && fmt.Sprint(rule) == fmt.Sprint(c.rule) {
				rules[name][c.attr] = c.value
			}
		}
		view := viewOfRules(t,
			aRule("//pkg/sub:sub", "go_library", rules["library"]),
			aRule("//pkg/sub:sub_test_inner", "go_test_binary", rules["test"]),
			aRule("//dep:dep", "go_library", rules["depends"]),
			aRule(third+":third", "go_library", attrs{"srcs": []string{third + ":a.go"}, "importpath": "example.com/third", "copts": []string{"-O2"}}))
		b := bin()
		view.mark(b, view.mismatches("/r", b))
		for _, p := range b.Packages {
			if want := p.Path == c.marked; (p.Unknown != "") != want || want && !strings.Contains(p.Unknown, c.reason) {
				t.Errorf("%s: %s is marked %q, want marked: %t with %q", c.name, p.Path, p.Unknown, want, c.reason)
			}
		}
	}
}

func TestWhatBazelSetsForTheTestAndTheOptionsOfTheCommandJoinTheSettings(t *testing.T) {
	view := viewOfRules(t,
		aRule("//pkg/sub:sub", "go_library", attrs{"importpath": "example.com/sub", "deps": []string{"//dep:dep"}}),
		aRule("//dep:dep", "go_library", attrs{"importpath": "example.com/dep", "x_defs": map[string]string{"example.com/dep.V": "2"}}),
		aRule("//pkg/sub:sub_test_inner", "go_test_binary", attrs{"embed": []string{"//pkg/sub:sub"}, "x_defs": map[string]string{"example.com/sub.V": "1"},
			"args": []string{"-test.v", "-test.short"}, "env": map[string]string{"MODE": "ci"}}))
	if want := []string{"argument 0 -test.v", "argument 1 -test.short", "test env MODE=ci", "x_def example.com/dep.V=2", "x_def example.com/sub.V=1"}; !slices.Equal(view.settings, want) {
		t.Errorf("the settings from the rules are %v, want %v", view.settings, want)
	}
	command := func(options, flags []string) *bazelRun {
		t.Helper()
		bep := filepath.Join(t.TempDir(), "bep.json")
		if err := os.WriteFile(bep, []byte(strings.Join(commandEvents(options, flags), "\n")+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		run, err := readBEP(bep, target)
		if err != nil {
			t.Fatal(err)
		}
		return run
	}
	harmless := []string{"--repo_env=LEGION_BASE_SHA=abc", "--symlink_prefix=/", "--nosandbox_default_allow_network", "--run_under=//bazel/sh:test_path_ci",
		"--config=ci", "--jobs=64", "--build_metadata=COMMIT_SHA=abc", "--build_event_json_file=/tmp/bep.json", "--remote_download_minimal",
		"--test_timeout=60,300,900,4200"}
	want := []string{"bazel option 0 --nosandbox_default_allow_network", "bazel option 1 --run_under=//bazel/sh:test_path_ci", "bazel option 2 --test_timeout=60,300,900,4200"}
	itest := []string{"--@@rules_itest+//:allow_configuring_tmpdir=True"}
	if got := command(harmless, itest); !slices.Equal(got.options, want) || got.unknown != "" {
		t.Errorf("the command's options are %v, refused because %q, want %v and no refusal", got.options, got.unknown, want)
	}
	for _, o := range []string{"--config=race", "--jobs=1", "--build_event_publish_all_actions", "--noremote_upload_local_results"} {
		if got := command(append(slices.Clone(harmless), o), itest); !slices.Equal(got.options, want) || got.unknown != "" {
			t.Errorf("%s changed the settings to %v, refused because %q: Bazel lists what a configuration expands to", o, got.options, got.unknown)
		}
	}
	if got := command(append(slices.Clone(harmless), "--test_env=MODE=x"), itest); len(got.options) != len(want)+1 || got.unknown != "" {
		t.Errorf("another test environment gave the options %v, refused because %q, want it in the settings", got.options, got.unknown)
	}
	for _, o := range []string{"--platforms=@rules_go//go/toolchain:linux_arm64", "--compilation_mode=dbg", "--define=x=y", "--features=race", "--an_option_of_a_later_bazel"} {
		if got := command(append(slices.Clone(harmless), o), itest); !strings.Contains(got.unknown, o) {
			t.Errorf("%s is refused because %q, want it refused", o, got.unknown)
		}
	}
	for _, flag := range []string{"--@@rules_go+//go/config:tags=[memory]", "--@@rules_go+//go/config:race=true", "--//bazel:flag=1"} {
		if got := command(append(slices.Clone(harmless), "--config=memory"), append(slices.Clone(itest), flag)); !strings.Contains(got.unknown, flag) {
			t.Errorf("%s is refused because %q, want it refused", flag, got.unknown)
		}
	}
	cut := filepath.Join(t.TempDir(), "bep.json")
	if err := os.WriteFile(cut, []byte(commandEvents(harmless, itest)[0]+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if run, err := readBEP(cut, target); err != nil || run.unknown == "" {
		t.Errorf("a build event file without the canonical command line is not refused (%v)", err)
	}
}

func TestEveryFileThatDecidesHowBazelBuildsGoTestsJoinsTheSettings(t *testing.T) {
	files := map[string]string{
		"MODULE.bazel":                 "include(\"//bazel:more.MODULE.bazel\")\n",
		"MODULE.bazel.lock":            "{}\n",
		".bazelrc":                     "test --test_env=PATH\n",
		".bazelversion":                "8.9.0\n",
		"bazel/more.MODULE.bazel":      "\n",
		"bazel/go/defs.bzl":            "load(\n    \"//bazel/tools:checks.bzl\",\n    \"check\",\n)\nload(\":srcs.bzl\", \"srcs\")\nload(\"//lint:lint.bzl\", \"lint\")\n",
		"bazel/go/srcs.bzl":            "\n",
		"bazel/go/wrapper.sh":          "exec \"$@\"\n",
		"bazel/sh/test-path.sh":        "exec \"$@\"\n",
		"bazel/patches/runner.patch":   "a\n",
		"patches/a-module.patch":       "a\n",
		"bazel/tools/checks.bzl":       "load(\"//bazel/deep:deep.bzl\", \"deep\")\n",
		"bazel/deep/deep.bzl":          "\n",
		"bazel/unrelated.bzl":          "\n",
		"lint/lint.bzl":                "\n",
		"packages/app/BUILD.bazel":     "\n",
		"packages/app/fixtures/x.json": "{}\n",
	}
	dir := t.TempDir()
	write := func(name, body string) {
		path := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for name, body := range files {
		write(name, body)
	}
	before, err := buildInputs(dir)
	if err != nil {
		t.Fatal(err)
	}
	unread := map[string]bool{"bazel/unrelated.bzl": true, "lint/lint.bzl": true, "packages/app/BUILD.bazel": true, "packages/app/fixtures/x.json": true}
	for name, body := range files {
		write(name, body+"# edited\n")
		after, err := buildInputs(dir)
		if err != nil {
			t.Fatal(err)
		}
		if changed := !slices.Equal(before, after); changed == unread[name] {
			t.Errorf("an edit to %s changed the settings: %t", name, changed)
		}
		write(name, body)
	}
}

func TestTheTableCountsSubtestsApartAndSharedStateOverTopLevelTests(t *testing.T) {
	res := &keys.Result{
		Tests: []keys.TestKey{{Name: "TestA", Key: "a"}, {Name: "TestA/sub", Key: "as"}, {Name: "TestA/sub/deeper", Key: "ad"},
			{Name: "TestB", Key: "b"}, {Name: "TestC", Key: "c"}, {Name: "TestC/gone", Key: "cg"}},
		Groups: []keys.Group{{Tests: []string{"TestA", "TestB"}, Vars: []keys.Join{{ID: "p.state", Tests: 2}}}},
	}
	bep, dir := writeRun(t,
		shard{number: 1, cases: map[string]string{"TestA": "passed", "TestA/sub": "passed", "TestA/sub/deeper": "skipped", "TestC": "passed"}},
		shard{number: 2, cached: true, cases: map[string]string{"TestB": "passed"}})
	st := store.NewMemory()
	r := &report{target: target, keys: res}
	readRun(t, r, bep, dir)
	r.compare(context.Background(), st, target, "abc123")
	if r.written != 3 {
		t.Fatalf("wrote %d passes, want TestA, TestA/sub and TestC: a subtest gets a pass of its own and a group holds back none", r.written)
	}
	if _, ok, err := st.Get(context.Background(), passKey(target, "TestA/sub", "as")); !ok || err != nil {
		t.Fatalf("the subtest TestA/sub got no candidate pass of its own: %v", err)
	}
	text := r.markdown()
	for _, want := range []string{"| Tests and subtests | 6 |", "| Of those, subtests | 3 |", "| Ran in this job | 3 |", "| Skipped in this job | 1 |",
		"| Results Bazel copied from its cache, not runs | 1 |", "| Not run in this job | 1 |",
		"| Groups of top-level tests that share a written variable (report only) | 1 |", "| Top-level tests in those groups | 2 |",
		"| Largest group | 2 |", "p.state: 2 tests reach it"} {
		if !strings.Contains(text, want) {
			t.Fatalf("the report lacks %q:\n%s", want, text)
		}
	}
}

func TestOnlyACutLastLineOfTheBuildEventFileIsSkipped(t *testing.T) {
	bep, _ := writeRun(t, shard{number: 1, cases: map[string]string{"TestRan": "passed"}})
	raw, err := os.ReadFile(bep)
	if err != nil {
		t.Fatal(err)
	}
	cut := filepath.Join(t.TempDir(), "cut.json")
	if err := os.WriteFile(cut, append(raw, []byte(`{"id":{"testRes`)...), 0o644); err != nil {
		t.Fatal(err)
	}
	if run, err := readBEP(cut, target); err != nil || len(run.attempts) != 1 {
		t.Fatalf("a cut last line gave %v, want the one attempt before it", err)
	}
	broken := filepath.Join(t.TempDir(), "broken.json")
	if err := os.WriteFile(broken, append([]byte("not json\n"), raw...), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := readBEP(broken, target); err == nil {
		t.Fatal("a line that is not JSON before the last was read without an error")
	}
}

func TestKeysWithoutThePlatformAreLocalAndNeverCompared(t *testing.T) {
	t.Setenv("LEGION_PLATFORM", "")
	if platform() != localPlatform {
		t.Fatalf("with no LEGION_PLATFORM the platform is %q, want %q", platform(), localPlatform)
	}
	st := store.NewMemory()
	tests := []keys.TestKey{{Name: "TestRan", Key: "k1"}}
	bep, dir := writeRun(t, shard{number: 1, cases: map[string]string{"TestRan": "passed"}})
	r := &report{target: target, keys: &keys.Result{Tests: tests}, local: true}
	readRun(t, r, bep, dir)
	r.compare(context.Background(), st, target, "abc123")
	if _, ok, _ := st.Get(context.Background(), passKey(target, "TestRan", "k1")); ok || r.written != 0 {
		t.Fatal("a job with local keys stored a pass")
	}
	if text := r.markdown(); !strings.Contains(text, "local, as the job has no LEGION_PLATFORM") {
		t.Fatalf("the report does not say its keys are local:\n%s", text)
	}
	t.Setenv("LEGION_PLATFORM", "digest")
	if platform() != "digest" {
		t.Fatalf("the platform is %q, want the LEGION_PLATFORM digest", platform())
	}
}

// TestCiKeysAsBazelBuildsAndRefusesAFlagItDoesNotKnow runs the command: its go list builds with
// cgo as rules_go does, whatever CGO_ENABLED the job has, and a Starlark flag leaves no key.
func TestCiKeysAsBazelBuildsAndRefusesAFlagItDoesNotKnow(t *testing.T) {
	dir := t.TempDir()
	write := func(name, body string) {
		path := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("go.mod", "module example.com/ci\n\ngo 1.27\n")
	write("pkg/sub/cgo.go", "//go:build cgo\n\npackage sub\n\nfunc Read() int { return 1 }\n")
	write("pkg/sub/embed.go", "package sub\n\nimport _ \"embed\"\n\n//go:embed data.txt\nvar data string\n")
	write("pkg/sub/data.txt", "one\n")
	write("pkg/sub/pure.go", "//go:build !cgo\n\npackage sub\n\nfunc Read() int { return 1 }\n")
	write("pkg/sub/sub_test.go", "package sub\n\nimport \"testing\"\n\nfunc TestRead(t *testing.T) { _ = Read() }\n")
	cache := t.TempDir()
	for name, value := range map[string]string{
		"CGO_ENABLED": "0", "GOWORK": "off", "GOFLAGS": "", "GOPROXY": "off", "GOTOOLCHAIN": "local", "GOENV": "off",
		"GOCACHE": filepath.Join(cache, "build"), "GOPATH": filepath.Join(cache, "path"), "GOMODCACHE": filepath.Join(cache, "mod"),
		"LEGION_PLATFORM": "test", "BUILD_WORKSPACE_DIRECTORY": dir,
	} {
		t.Setenv(name, value)
	}
	write("cquery.json", cqueryOf(
		aRule("//pkg/sub:sub", "go_library", attrs{"srcs": []string{"//pkg/sub:cgo.go", "//pkg/sub:embed.go", "//pkg/sub:pure.go"}, "embedsrcs": []string{"//pkg/sub:data.txt"}, "importpath": "example.com/ci/pkg/sub"}),
		aRule("//pkg/sub:sub_test_inner", "go_test_binary", attrs{"srcs": []string{"//pkg/sub:sub_test.go"}, "embed": []string{"//pkg/sub:sub"}}),
	))
	bep, reports := writeRun(t, shard{number: 1, cases: map[string]string{"TestRead": "passed"}})
	store := t.TempDir()
	ci := func() string {
		t.Helper()
		var out, errs strings.Builder
		if err := run(context.Background(), []string{"ci", "-target", target, "-bep", bep, "-reports", reports, "-bazel-cquery",
			filepath.Join(dir, "cquery.json"), "-store", store, "-commit", "abc", "-summary", ""}, &out, &errs); err != nil {
			t.Fatalf("%v\n%s", err, out.String())
		}
		return out.String()
	}
	expect := func(when, report string, rows ...string) {
		t.Helper()
		for _, row := range rows {
			if !strings.Contains(report, row) {
				t.Fatalf("%s, the report lacks %q:\n%s", when, row, report)
			}
		}
	}
	expect("on a first run", ci(), "| Tests with no key (not reusable) | 0 |", "| Candidate passes written | 1 |")
	write("pkg/sub/pure.go", "//go:build !cgo\n\npackage sub\n\nfunc Read() int { return 2 }\n")
	expect("after an edit to the file Bazel leaves out", ci(), "| An unchanged key would have covered | 1 |")
	write("pkg/sub/cgo.go", "//go:build cgo\n\npackage sub\n\nfunc Read() int { return 2 }\n")
	expect("after an edit to the file Bazel compiles", ci(), "| An unchanged key would have covered | 0 |")
	raw, err := os.ReadFile(bep)
	if err != nil {
		t.Fatal(err)
	}
	flagged := commandEvents([]string{"--config=memory"}, []string{"--@@rules_go+//go/config:tags=[memory]"})[1]
	if err := os.WriteFile(bep, append(raw, flagged+"\n"...), 0o644); err != nil {
		t.Fatal(err)
	}
	expect("with a Starlark flag", ci(), "| **No test has a key, so none could be reused:** the bazel command holds --@@rules_go+//go/config:tags=[memory]", "| 1 |")
}

func TestCiGivesNoKeyForTheCCodeOfAModuleThatItsAuditDoesNotList(t *testing.T) {
	dir, proxy, cache := t.TempDir(), t.TempDir(), t.TempDir()
	write := func(root, name string, body []byte) {
		path := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, body, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	const mod = "module example.com/third\n\ngo 1.27\n"
	var archive bytes.Buffer
	z := zip.NewWriter(&archive)
	for name, body := range map[string]string{
		"go.mod": mod, "third.go": "package third\n\nimport \"C\"\n\nfunc N() int { return 1 }\n",
		"third.c": "#ifdef __AVX2__\n#include \"/nowhere/targetbranch.h\"\n#endif\n",
	} {
		w, err := z.Create("example.com/third@v1.0.0/" + name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(w, body); err != nil {
			t.Fatal(err)
		}
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	const at = "example.com/third/@v/v1.0.0"
	write(proxy, at+".info", []byte(`{"Version":"v1.0.0"}`))
	write(proxy, at+".mod", []byte(mod))
	write(proxy, at+".zip", archive.Bytes())
	write(dir, "go.mod", []byte("module example.com/ci\n\ngo 1.27\n\nrequire example.com/third v1.0.0\n"))
	write(dir, "pkg/sub/sub.go", []byte("package sub\n\nimport \"example.com/third\"\n\nfunc Read() int { return third.N() }\n"))
	write(dir, "pkg/sub/sub_test.go", []byte("package sub\n\nimport \"testing\"\n\nfunc TestRead(t *testing.T) { _ = Read() }\n"))
	write(dir, "cquery.json", []byte(cqueryOf(
		aRule("//pkg/sub:sub", "go_library", attrs{"srcs": []string{"//pkg/sub:sub.go"}, "deps": []string{"@@example_third//:third"}, "importpath": "example.com/ci/pkg/sub"}),
		aRule("//pkg/sub:sub_test_inner", "go_test_binary", attrs{"srcs": []string{"//pkg/sub:sub_test.go"}, "embed": []string{"//pkg/sub:sub"}}),
		aRule("@@example_third//:third", "go_library", attrs{"srcs": []string{"@@example_third//:third.go", "@@example_third//:third.c"}, "importpath": "example.com/third"}),
	)))
	for name, value := range map[string]string{
		"GOWORK": "off", "GOFLAGS": "-mod=mod -modcacherw", "GOPROXY": "file://" + filepath.ToSlash(proxy), "GOSUMDB": "off",
		"GOTOOLCHAIN": "local", "GOENV": "off", "GOCACHE": filepath.Join(cache, "build"), "GOPATH": filepath.Join(cache, "path"),
		"GOMODCACHE": filepath.Join(cache, "mod"), "LEGION_PLATFORM": "test", "BUILD_WORKSPACE_DIRECTORY": dir,
	} {
		t.Setenv(name, value)
	}
	bep, reports := writeRun(t, shard{number: 1, cases: map[string]string{"TestRead": "passed"}})
	var out, errs strings.Builder
	if err := run(context.Background(), []string{"ci", "-target", target, "-bep", bep, "-reports", reports, "-bazel-cquery",
		filepath.Join(dir, "cquery.json"), "-store", t.TempDir(), "-commit", "abc", "-summary", ""}, &out, &errs); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	for _, want := range []string{"| **No test has a key, so none could be reused:** ", "is not a version testkeys has audited"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("the report lacks %q:\n%s", want, out.String())
		}
	}
}

// TestCiKeysTheRaceBuildOfATargetApartFromItsPlainBuild runs the command over a package whose files
// the race build tag divides: TestMode reaches them, and TestAlone reaches nothing that differs.
func TestCiKeysTheRaceBuildOfATargetApartFromItsPlainBuild(t *testing.T) {
	dir, cache := t.TempDir(), t.TempDir()
	write := func(name, body string) string {
		t.Helper()
		path := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		return path
	}
	for name, value := range map[string]string{
		"CGO_ENABLED": "0", "GOWORK": "off", "GOFLAGS": "", "GOPROXY": "off", "GOTOOLCHAIN": "local", "GOENV": "off",
		"GOCACHE": filepath.Join(cache, "build"), "GOPATH": filepath.Join(cache, "path"), "GOMODCACHE": filepath.Join(cache, "mod"),
		"LEGION_PLATFORM": "test",
	} {
		t.Setenv(name, value)
	}
	write("go.mod", "module example.com/ci\n\ngo 1.27\n")
	write("pkg/sub/plain.go", "//go:build !race\n\npackage sub\n\nfunc Detector() int { return 0 }\n")
	write("pkg/sub/racing.go", "//go:build race\n\npackage sub\n\nfunc Detector() int { return 1 }\n")
	write("pkg/sub/sub_test.go", "package sub\n\nimport \"testing\"\n\nfunc TestAlone(t *testing.T) {}\n\nfunc TestMode(t *testing.T) { _ = Detector() }\n")
	bep, reports := writeRun(t, shard{number: 1, cases: map[string]string{"TestAlone": "passed", "TestMode": "passed"}})
	raw, err := os.ReadFile(bep)
	if err != nil {
		t.Fatal(err)
	}
	const flag = "--@@rules_go+//go/config:race=true"
	flagged := write("flagged.json", string(raw)+commandEvents(nil, []string{flag})[1]+"\n")
	keysOf := func(set attrs, bep string) map[string]keys.TestKey {
		t.Helper()
		test := attrs{"srcs": []string{"//pkg/sub:sub_test.go"}, "embed": []string{"//pkg/sub:sub"}}
		maps.Copy(test, set)
		query := write("cquery.json", cqueryOf(
			aRule("//pkg/sub:sub", "go_library", attrs{"srcs": []string{"//pkg/sub:plain.go", "//pkg/sub:racing.go"}, "importpath": "example.com/ci/pkg/sub"}),
			aRule("//pkg/sub:sub_test_inner", "go_test_binary", test),
		))
		r := &report{target: target}
		if err := r.run(context.Background(), &common{}, store.NewMemory(), dir, query, bep, reports, "abc"); err != nil {
			t.Fatalf("%v: %v", set, err)
		}
		out := map[string]keys.TestKey{}
		for _, k := range r.keys.Tests {
			out[k.Name] = k
		}
		return out
	}
	on, off, auto := attrs{"race": "on"}, attrs{"race": "off"}, attrs{"race": "auto"}
	plain, race := keysOf(nil, bep), keysOf(on, bep)
	for _, name := range []string{"TestAlone", "TestMode"} {
		if p, r := plain[name], race[name]; p.Key == "" || r.Key == "" || p.Key == r.Key {
			t.Errorf("%s has the plain key %q (%s) and the race key %q (%s), want two that differ", name, p.Key, p.Unknown, r.Key, r.Unknown)
		}
	}
	for _, set := range []attrs{off, auto} {
		if got := keysOf(set, bep); !maps.Equal(got, plain) {
			t.Errorf("%v gives the keys %v, want those of the plain build, %v", set, got, plain)
		}
	}
	for name, k := range keysOf(auto, flagged) {
		if k.Key != "" || !strings.Contains(k.Unknown, flag) {
			t.Errorf("%v under %s gives %s the key %q, refused because %q, want no key and the flag named", auto, flag, name, k.Key, k.Unknown)
		}
	}
	write("pkg/sub/plain.go", "//go:build !race\n\npackage sub\n\nfunc Detector() int { return 2 }\n")
	if got := keysOf(on, bep); !maps.Equal(got, race) {
		t.Errorf("an edit to the file the race build leaves out gives the race keys %v, want %v", got, race)
	}
	if got := keysOf(off, bep)["TestMode"]; got.Key == "" || got.Key == plain["TestMode"].Key {
		t.Errorf("an edit to the file the plain build compiles gives TestMode the plain key %q (%s), want another than before", got.Key, got.Unknown)
	}
	write("pkg/sub/racing.go", "//go:build race\n\npackage sub\n\nfunc Detector() int { return 3 }\n")
	if got := keysOf(on, bep)["TestMode"]; got.Key == "" || got.Key == race["TestMode"].Key {
		t.Errorf("an edit to the file the race build compiles gives TestMode the race key %q (%s), want another than before", got.Key, got.Unknown)
	}
}
