package main

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"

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

// writeRun writes the events of a run of target with these shards, and the reports CI's step copies.
func writeRun(t *testing.T, shards ...shard) (string, string) {
	t.Helper()
	return capture(t, cistoreTest).moved(nil, nil).ran(shards...)
}

// ran is writeRun for a run of the capture's own command and configuration.
func (c *captured) ran(shards ...shard) (string, string) {
	c.t.Helper()
	dir := c.t.TempDir()
	var events []node
	var result node
	for _, e := range c.events {
		if e["testResult"] == nil {
			events = append(events, e)
		} else {
			result = e
		}
	}
	add := func(label, status string, cached bool) {
		e := clone(c, result)
		in(e, "id", "testResult")["label"] = label
		in(e, "testResult")["status"] = status
		delete(in(e, "testResult"), "cachedLocally") // the captured run may have found its result in the cache
		if cached {
			in(e, "testResult", "executionInfo")["cachedRemotely"] = true
		}
		events = append(events, e)
	}
	for _, s := range shards {
		top, status := "test-reports", "PASSED"
		for _, r := range s.cases {
			if r == "failed" {
				top, status = "failed-tests", "FAILED"
			}
		}
		label, name := target, "sub_test"
		if s.number != 1 {
			label, name = target+"_shard_"+strconv.Itoa(s.number), "sub_test_shard_"+strconv.Itoa(s.number)
		}
		add(label, status, s.cached)
		path := filepath.Join(dir, top, "pkg", "sub", name, "test.xml")
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			c.t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(junit(s.cases)), 0o644); err != nil {
			c.t.Fatal(err)
		}
	}
	add("//other:other_test", "PASSED", false)
	return (&captured{t: c.t, events: events}).writeEvents(dir), dir
}

// commandEvents are the events of a bazel test command with these options and Starlark flags.
func commandEvents(t *testing.T, options, flags []string) []string {
	t.Helper()
	c := capture(t, clockTest)
	var out []string
	for _, e := range c.events {
		if parsed := in(e, "optionsParsed"); parsed != nil {
			parsed["cmdLine"] = options
		} else if line := in(e, "structuredCommandLine"); line != nil {
			held := in(list(line["sections"])[0], "optionList")
			var set []node
			for _, f := range flags {
				o := clone(c, list(held["option"])[0])
				o["combinedForm"] = f
				set = append(set, o)
			}
			held["option"] = set
		} else {
			continue
		}
		raw, err := json.Marshal(e)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, string(raw))
	}
	return out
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
	for _, want := range []string{"| Ran in this job | 5 |", "| Skipped in this job | 1 |", "| Results Bazel copied from its cache, not runs | 1 |",
		"| No stored pass with this key | 6 |", "| No key: the tool cannot tell what the test uses | 1 |", "go:linkname"} {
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

func TestTheOptionsOfTheCommandJoinTheSettingsOrRefuse(t *testing.T) {
	command := func(options, flags []string) *bazelRun {
		t.Helper()
		bep := filepath.Join(t.TempDir(), "bep.json")
		if err := os.WriteFile(bep, []byte(strings.Join(commandEvents(t, options, flags), "\n")+"\n"), 0o644); err != nil {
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
	for _, o := range []string{"--config=race", "--jobs=1", "--build_event_publish_all_actions", "--noremote_upload_local_results",
		"--nobuild_runfile_links", "--build_runfile_links", "--build_runfile_links=false"} {
		if got := command(append(slices.Clone(harmless), o), itest); !slices.Equal(got.options, want) || got.unknown != "" {
			t.Errorf("%s changed the settings to %v, refused because %q, want neither", o, got.options, got.unknown)
		}
	}
	if got := command(append(slices.Clone(harmless), "--test_env=MODE=x"), itest); len(got.options) != len(want)+1 || got.unknown != "" {
		t.Errorf("another test environment gave the options %v, refused because %q, want it in the settings", got.options, got.unknown)
	}
	for _, o := range []string{"--platforms=@rules_go//go/toolchain:linux_arm64", "--compilation_mode=dbg", "--define=x=y", "--features=race",
		"--run_under=//packages/other:program", "--run_under=//bazel/sh:test_path_ci --flag", "--run_under=strace", "--run_under=//bazel/shell:x",
		"--nobuild_runfile_manifests", "--an_option_of_a_later_bazel"} {
		if got := command(append(slices.Clone(harmless), o), itest); !strings.Contains(got.unknown, o) {
			t.Errorf("%s is refused because %q, want it refused", o, got.unknown)
		}
	}
	const link = "--@@rules_go+//go/config:gc_linkopts=[-extldflags, -nostdlib++]"
	if got := command(harmless, append(slices.Clone(itest), link)); got.unknown != "" || !slices.Equal(got.options, append(slices.Clone(want), "bazel flag "+link)) {
		t.Errorf("%s gives the settings %v, refused because %q, want it in them", link, got.options, got.unknown)
	}
	for _, flag := range []string{"--@@rules_go+//go/config:tags=[memory]", "--@@rules_go+//go/config:race=true", "--//bazel:flag=1", "--//bazel/go:record=true",
		"--@@rules_go+//go/config:gc_linkopts_of_another_kind=x", "--@@rules_go+//go/config:gc_goopts=[-N]"} {
		if got := command(append(slices.Clone(harmless), "--config=memory"), append(slices.Clone(itest), link, flag)); !strings.Contains(got.unknown, flag) {
			t.Errorf("%s is refused because %q, want it refused", flag, got.unknown)
		}
	}
	cut := filepath.Join(t.TempDir(), "bep.json")
	if err := os.WriteFile(cut, []byte(commandEvents(t, harmless, itest)[0]+"\n"), 0o644); err != nil {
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
		"bazel/casecap/BUILD.bazel":    "\n",
		"bazel/casecap/check.go":       "package main\n",
		"bazel/casecap/check_test.go":  "package main\n",
		"bazel/casecap/graph.py":       "\n",
		"bazel/casecap/limits.go":      "package main\n",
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
	unread := map[string]bool{"bazel/unrelated.bzl": true, "lint/lint.bzl": true, "packages/app/BUILD.bazel": true, "packages/app/fixtures/x.json": true,
		"bazel/casecap/check_test.go": true, "bazel/casecap/graph.py": true}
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

// Bazel builds the checker of each test's cases from the files that every key holds, as it writes them.
func TestTheFilesOfTheCaseCheckerJoinTheSettings(t *testing.T) {
	c, dir := capture(t, clockTest), t.TempDir()
	for queue := []string{"//bazel/casecap:check"}; len(queue) > 0; queue = queue[1:] {
		pkg, _, _ := strings.Cut(strings.TrimPrefix(queue[0], "//"), ":")
		files := []string{pkg + "/BUILD.bazel"}
		queue = slices.Concat(queue, c.labels(queue[0], "embed"), c.labels(queue[0], "deps"))
		for _, label := range append(c.labels(queue[0], "srcs"), c.labels(queue[0], "embedsrcs")...) {
			files = append(files, strings.Replace(strings.TrimPrefix(label, "//"), ":", "/", 1))
		}
		for _, name := range files {
			file := filepath.Join(dir, filepath.FromSlash(name))
			if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(file, []byte(name), 0o600); err != nil {
				t.Fatal(err)
			}
			if inputs, err := buildInputs(dir); err != nil || !slices.ContainsFunc(inputs, func(s string) bool { return strings.HasPrefix(s, "input "+name+" ") }) {
				t.Errorf("Bazel builds the case checker from %s, and the settings are %q (%v)", name, inputs, err)
			}
		}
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
	for _, want := range []string{"| Tests and subtests of this target | 6 |", "| Of the tests, subtests | 3 |", "| Ran in this job | 3 |", "| Skipped in this job | 1 |",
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
	if text := r.markdown(); !strings.Contains(text, "**Nothing was compared:** this job does not use the shared cache") || strings.Contains(text, "| No stored pass with this key |") {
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
	write("pkg/sub/spare.go", "//go:build cgo\n\npackage sub\n\nfunc Spare() {}\n")
	write("pkg/sub/sub_test.go", "package sub\n\nimport \"testing\"\n\nfunc TestRead(t *testing.T) { _ = Read() }\n")
	cache := t.TempDir()
	for name, value := range map[string]string{
		"CGO_ENABLED": "0", "GOWORK": "off", "GOFLAGS": "", "GOPROXY": "off", "GOTOOLCHAIN": "local", "GOENV": "off",
		"GOCACHE": filepath.Join(cache, "build"), "GOPATH": filepath.Join(cache, "path"), "GOMODCACHE": filepath.Join(cache, "mod"),
		"LEGION_PLATFORM": "test", "BUILD_WORKSPACE_DIRECTORY": dir,
	} {
		t.Setenv(name, value)
	}
	c := capture(t, cistoreTest).moved([]string{"//pkg/sub:cgo.go", "//pkg/sub:embed.go", "//pkg/sub:pure.go", "//pkg/sub:spare.go"}, []string{"//pkg/sub:sub_test.go"})
	write("pkg/sub/more.txt", "one\n")
	c.take("//pkg/sub:sub", "embedsrcs", "//pkg/sub:data.txt", "//pkg/sub:more.txt")
	from := c.write(dir)
	c.place(dir)
	// The public test's arguments say that four share the tests out, so a fifth is a target of its own.
	bep, reports := c.ran(shard{number: 1, cases: map[string]string{"TestRead": "passed"}}, shard{number: 5, cases: map[string]string{"TestRead": "failed"}})
	store := t.TempDir()
	ci := func() string {
		t.Helper()
		var out, errs strings.Builder
		if err := run(context.Background(), []string{"ci", "-target", target, "-bep", bep, "-reports", reports, "-bazel-cquery", from.cquery,
			"-bazel-runfiles", from.runfiles, "-bazel-repos", from.repos, "-store", store, "-commit", "abc", "-summary", ""}, &out, &errs); err != nil {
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
	expect("on a first run", ci(), "| No key: the tool cannot tell what the test uses | 0 |", "| Candidate passes written | 1 |", "Bazel ran 1 shard attempts of the target",
		"Not counted: the results of sub_test_shard_5.")
	from.bep = bep
	keysAgree(t, dir, from)
	// pure.go is in the library's sources, and a constraint leaves it out of the binary, so no declaration of
	// it is in a key. The test gets the file, so its content is.
	write("pkg/sub/pure.go", "//go:build !cgo\n\npackage sub\n\nfunc Read() int { return 2 }\n")
	expect("after an edit to the file Bazel leaves out", ci(), "would not have had to run again | 0 |")
	expect("with no edit", ci(), "would not have had to run again | 1 |")
	write("pkg/sub/nobody.go", "//go:build !cgo\n\npackage sub\n\nfunc Write() {}\n")
	expect("after a new file that the test does not get", ci(), "would not have had to run again | 1 |")
	if err := os.Remove(filepath.Join(dir, "bazel", "go", "wrapper.sh")); err != nil {
		t.Fatal(err)
	}
	expect("without a file that the test gets", ci(), "**No test has a key, so nothing could be compared:** the test gets bazel/go/wrapper.sh, which cannot be read")
	write("bazel/go/wrapper.sh", "bazel/go/wrapper.sh")
	write("pkg/sub/cgo.go", "//go:build cgo\n\npackage sub\n\nfunc Read() int { return 2 }\n")
	expect("after an edit to the file Bazel compiles", ci(), "would not have had to run again | 0 |")
	expect("with no edit", ci(), "would not have had to run again | 1 |")
	write("pkg/sub/more.txt", "two\n")
	expect("after an edit to a file that Bazel can embed and the go command does not list", ci(), "| No key: the tool cannot tell what the test uses | 0 |", "would not have had to run again | 0 |")
	// The test uses Read alone, so another function of the same file is in no key, until the test reads the file.
	const source = "//go:build cgo\n\npackage sub\n\nfunc Read() int { return 2 }\n"
	write("pkg/sub/cgo.go", source+"\nfunc Unused() {}\n")
	expect("after a new function that the test does not use", ci(), "would not have had to run again | 1 |")
	// It uses nothing of spare.go, so no declaration there is in its key, and the file's build constraint is.
	write("pkg/sub/spare.go", "//go:build cgo || other\n\npackage sub\n\nfunc Spare() {}\n")
	expect("after an edit to a build constraint that still holds", ci(), "would not have had to run again | 0 |")
	expect("with no edit", ci(), "would not have had to run again | 1 |")
	write("pkg/sub/sub_test.go", "package sub\n\nimport (\n\t\"os\"\n\t\"testing\"\n)\n\nfunc TestRead(t *testing.T) { _, _ = os.ReadFile(\"cgo.go\"); _ = Read() }\n")
	expect("after an edit to the test", ci(), "would not have had to run again | 0 |")
	expect("with no edit", ci(), "would not have had to run again | 1 |")
	write("pkg/sub/cgo.go", source)
	expect("after an edit to the text of a compiled file that the test reads", ci(), "would not have had to run again | 0 |")
	raw, err := os.ReadFile(bep)
	if err != nil {
		t.Fatal(err)
	}
	flagged := commandEvents(t, []string{"--config=memory"}, []string{"--@@rules_go+//go/config:tags=[memory]"})[1]
	if err := os.WriteFile(bep, append(raw, flagged+"\n"...), 0o644); err != nil {
		t.Fatal(err)
	}
	expect("with a Starlark flag", ci(), "**No test has a key, so nothing could be compared:** the bazel command holds --@@rules_go+//go/config:tags=[memory]")
	c.set("//pkg/sub:sub", "embedsrcs", []string{"//pkg/sub:more.txt"})
	from = c.write(dir)
	expect("where Bazel does not embed what the source names", ci(), "Bazel does not embed pkg/sub/data.txt into the test's own package")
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
	c := capture(t, cistoreTest).moved([]string{"//pkg/sub:sub.go"}, []string{"//pkg/sub:sub_test.go"})
	c.add("//pkg/sub:sub", "@example_third//:third", "go_library")
	c.take("@example_third//:third", "srcs", "@example_third//:third.go", "@example_third//:third.c")
	c.set("@example_third//:third", "importpath", "example.com/third")
	c.take("//pkg/sub:sub", "deps", "@example_third//:third")
	for name, value := range map[string]string{
		"GOWORK": "off", "GOFLAGS": "-mod=mod -modcacherw", "GOPROXY": "file://" + filepath.ToSlash(proxy), "GOSUMDB": "off",
		"GOTOOLCHAIN": "local", "GOENV": "off", "GOCACHE": filepath.Join(cache, "build"), "GOPATH": filepath.Join(cache, "path"),
		"GOMODCACHE": filepath.Join(cache, "mod"), "LEGION_PLATFORM": "test", "BUILD_WORKSPACE_DIRECTORY": dir,
	} {
		t.Setenv(name, value)
	}
	c.place(dir)
	bep, reports := c.ran(shard{number: 1, cases: map[string]string{"TestRead": "passed"}})
	var out, errs strings.Builder
	from := c.write(dir)
	if err := run(context.Background(), []string{"ci", "-target", target, "-bep", bep, "-reports", reports, "-bazel-cquery", from.cquery,
		"-bazel-runfiles", from.runfiles, "-bazel-repos", from.repos, "-store", t.TempDir(), "-commit", "abc", "-summary", ""}, &out, &errs); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	for _, want := range []string{"**No test has a key, so nothing could be compared:** ", "is not a version testkeys has audited"} {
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
	capture(t, cistoreTest).place(dir)
	capture(t, oidcTest).place(dir)
	const flag = "--@@rules_go+//go/config:race=true"
	// keysOf runs the command over a capture whose test's rule has this race mode, and over the one that
	// was built with the race detector for "on".
	keysOf := func(mode string, flags ...string) map[string]keys.TestKey {
		t.Helper()
		from := cistoreTest
		if mode == "on" {
			from = oidcTest
		}
		c := capture(t, from).moved([]string{"//pkg/sub:plain.go", "//pkg/sub:racing.go"}, []string{"//pkg/sub:sub_test.go"})
		c.set("//pkg/sub:sub_test_inner", "race", mode)
		c.loses("//pkg/sub:plain.go") // what the test does not get is in its keys by the declarations alone
		c.loses("//pkg/sub:racing.go")
		bep, reports := c.ran(shard{number: 1, cases: map[string]string{"TestAlone": "passed", "TestMode": "passed"}})
		if len(flags) > 0 {
			raw, err := os.ReadFile(bep)
			if err != nil {
				t.Fatal(err)
			}
			bep = write("flagged.json", string(raw)+commandEvents(t, nil, flags)[1]+"\n")
		}
		r := &report{target: target}
		said := c.write(dir)
		said.bep = bep
		if err := r.run(context.Background(), &common{}, store.NewMemory(), dir, said, reports, "abc"); err != nil {
			t.Fatalf("race = %q: %v", mode, err)
		}
		out := map[string]keys.TestKey{}
		for _, k := range r.keys.Tests {
			out[k.Name] = k
		}
		return out
	}
	plain, race := keysOf("auto"), keysOf("on")
	for _, name := range []string{"TestAlone", "TestMode"} {
		if p, r := plain[name], race[name]; p.Key == "" || r.Key == "" || p.Key == r.Key {
			t.Errorf("%s has the plain key %q (%s) and the race key %q (%s), want two that differ", name, p.Key, p.Unknown, r.Key, r.Unknown)
		}
	}
	if got := keysOf("off"); !maps.Equal(got, plain) {
		t.Errorf("race = off gives the keys %v, want those of the plain build, %v", got, plain)
	}
	for name, k := range keysOf("auto", flag) {
		if k.Key != "" || !strings.Contains(k.Unknown, flag) {
			t.Errorf("race = auto under %s gives %s the key %q, refused because %q, want no key and the flag named", flag, name, k.Key, k.Unknown)
		}
	}
	write("pkg/sub/plain.go", "//go:build !race\n\npackage sub\n\nfunc Detector() int { return 2 }\n")
	if got := keysOf("on"); !maps.Equal(got, race) {
		t.Errorf("an edit to the file the race build leaves out gives the race keys %v, want %v", got, race)
	}
	if got := keysOf("off")["TestMode"]; got.Key == "" || got.Key == plain["TestMode"].Key {
		t.Errorf("an edit to the file the plain build compiles gives TestMode the plain key %q (%s), want another than before", got.Key, got.Unknown)
	}
	write("pkg/sub/racing.go", "//go:build race\n\npackage sub\n\nfunc Detector() int { return 3 }\n")
	if got := keysOf("on")["TestMode"]; got.Key == "" || got.Key == race["TestMode"].Key {
		t.Errorf("an edit to the file the race build compiles gives TestMode the race key %q (%s), want another than before", got.Key, got.Unknown)
	}
}

// keysAgree holds ci to the keys command, which reads a package without Bazel: given what ci took from
// Bazel as its settings, it gives each test the key that ci does, but for the line that names the
// builder.
func keysAgree(t *testing.T, dir string, from bazelOutput) {
	t.Helper()
	ctx := context.Background()
	b, err := (&common{}).builtBy(ctx, store.NewMemory(), dir, target, from)
	if err != nil {
		t.Fatal(err)
	}
	b.engine.NeedGraph = true
	ci, err := runIn(ctx, b.engine, dir, b.bin)
	if err != nil {
		t.Fatal(err)
	}
	given := common{settings: b.engine.Settings}
	keysFor := func(builder string) *keys.Result {
		e, err := given.engine(store.NewMemory())
		if err != nil {
			t.Fatal(err)
		}
		e.NeedGraph, e.BazelRoot = true, builder
		opt := given.options()
		opt.Env = []string{"CGO_ENABLED=1"}
		res, err := compute(ctx, e, dir, "./pkg/sub", opt)
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	if same := keysFor(dir); len(ci.Tests) == 0 || !slices.Equal(same.Tests, ci.Tests) {
		t.Errorf("ci gives the keys %v, and keys for the same builder %v", ci.Tests, same.Tests)
	}
	plain := keysFor("")
	for _, k := range ci.Tests {
		if got, want := keys.Diff(plain.Graph.Parts(k.Name), ci.Graph.Parts(k.Name)), []keys.Change{{Kind: "setting", What: "+ builder bazel"}}; k.Key == "" || !slices.Equal(got, want) {
			t.Errorf("%s has the key %q (%s) in ci, which differs from that of keys by %v, want %v", k.Name, k.Key, k.Unknown, got, want)
		}
	}
}

// What a reader meets after the two sentences that say what the report is: the counts, or in their
// place why there are none. Numbers that were not compared are never shown as if they had been.
func TestTheReportStartsWithItsCountsOrWithWhyThereAreNone(t *testing.T) {
	first := func(r *report) string {
		t.Helper()
		r.target = target
		text := r.markdown()
		for _, want := range []string{"**Nothing was skipped:**", "A job that uses the shared cache stores the passes of the tests it runs, a pull request's job too, " +
			"so no stored pass may stand in for a run yet. A job without it, such as one of a fork or of Dependabot, stores none. "} {
			if !strings.Contains(text, want) {
				t.Errorf("the report does not say %q:\n%s", want, text)
			}
		}
		_, after, _ := strings.Cut(text, "cannot fail the job.\n\n")
		line, _, _ := strings.Cut(after, "\n")
		return line
	}
	none := []keys.TestKey{{Name: "TestA", Unknown: "a"}, {Name: "TestB", Unknown: "a"}, {Name: "TestC", Unknown: "c"}}
	some := append(slices.Clone(none), keys.TestKey{Name: "TestD", Key: "d"})
	for name, c := range map[string]struct {
		r    *report
		want string
	}{
		"one test has a key":            {&report{keys: &keys.Result{Tests: some}}, "| Tests and subtests of this target | 4 |"},
		"no test has a key":             {&report{keys: &keys.Result{Tests: none}}, "**No test has a key, so nothing could be compared:** a (and 1 more reason, below)"},
		"the binary holds no test":      {&report{keys: &keys.Result{}}, "**No test has a key, so nothing could be compared:** the binary holds no test"},
		"the keys are the job's own":    {&report{keys: &keys.Result{Tests: some}, local: true}, "**Nothing was compared:** this job does not use the shared cache, which holds the passes of earlier runs (it has no LEGION_PLATFORM)."},
		"the build could not be read":   {&report{err: os.ErrNotExist}, "**There is no table for this run:** file does not exist"},
		"the results could not be read": {&report{keys: &keys.Result{Tests: some}, err: os.ErrInvalid}, "**There is no table for this run:** invalid argument"},
	} {
		if got := first(c.r); got != c.want {
			t.Errorf("%s: the report starts with\n%s\nand not\n%s", name, got, c.want)
		}
	}
}

func TestAStoreThatAnswersNothingGivesNoCounts(t *testing.T) {
	tests, out := manyTests(60)
	f := &storeFake{overlap: waitingFor(storeWorkers), records: map[string][]byte{}, failGet: func(string) bool { return true }, failPut: func(string) bool { return true }}
	text := compareOver(tests, out, f, "abc123").markdown()
	if !strings.Contains(text, "**Nothing was compared:** the store of earlier runs did not answer: ") || strings.Contains(text, "| No stored pass with this key |") {
		t.Errorf("no lookup was answered and the report reads as if the keys had been compared:\n%s", text)
	}
}

func TestTheReportNamesEachTestByWhatTheStoreHeld(t *testing.T) {
	tests, out := manyTests(60)
	st := store.NewMemory()
	compareOver(tests[:3], out, st, "earlier")
	text := compareOver(tests, out, st, "later").markdown()
	for _, want := range []string{"would not have had to run again | 3 |", "| No stored pass with this key | 57 |"} {
		if !strings.Contains(text, want) {
			t.Errorf("the report lacks %q:\n%s", want, text)
		}
	}
	_, fresh, _ := strings.Cut(text, "<summary>The 57 tests with no stored pass for their key</summary>")
	fresh, covered, _ := strings.Cut(fresh, "<summary>The 3 tests that a stored pass would have covered</summary>")
	covered, _, _ = strings.Cut(covered, "</details>")
	for i, test := range tests {
		name := "- `" + test.Name + "`\n"
		if inFresh, inCovered := strings.Contains(fresh, name), strings.Contains(covered, name); inFresh != (i >= 3) || inCovered != (i < 3) {
			t.Errorf("%s is listed with the tests that have no stored pass: %t, with those covered: %t; its pass was stored: %t", test.Name, inFresh, inCovered, i < 3)
		}
	}
}

func TestALongListStopsWhereASummaryWouldBeDropped(t *testing.T) {
	names := make([]string, 2001)
	for i := range names {
		names[i] = fmt.Sprintf("TestNumber%04d", i)
	}
	var b strings.Builder
	listed(&b, names)
	if text := b.String(); !strings.HasSuffix(text, "- `TestNumber1999`\n- and 1 more\n") {
		t.Errorf("a list of 2,001 names ends with %q", text[max(len(text)-60, 0):])
	}
}

// heldStore holds every call until the test lets them all go.
type heldStore struct {
	held    atomic.Int64
	release chan struct{}
}

func (h *heldStore) wait() {
	h.held.Add(1)
	<-h.release
}

func (h *heldStore) Get(context.Context, string) ([]byte, bool, error) {
	h.wait()
	return nil, false, nil
}

func (h *heldStore) Put(context.Context, string, []byte) error {
	h.wait()
	return nil
}

func TestTheStoreNeverHasMoreCallsAtOnceThanItsWorkers(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		tests, out := manyTests(60)
		st := &heldStore{release: make(chan struct{})}
		go compareOver(tests, out, st, "abc123")
		synctest.Wait()
		if got := st.held.Load(); got != 12 {
			t.Errorf("with no call answered the store holds %d calls, want 12", got)
		}
		close(st.release)
	})
}

// overlap counts the calls a fake store has in flight and holds each of them on a channel until
// want of them have arrived. A test of the workers therefore cannot pass by chance: where the
// calls come one at a time, the first waits for a call that never comes and the test ends at its
// deadline, naming the goroutine that waits, instead of passing.
type overlap struct {
	mu       sync.Mutex
	gate     chan struct{}
	inFlight int
	most     int
	want     int
}

func waitingFor(want int) overlap { return overlap{gate: make(chan struct{}), want: want} }

func (o *overlap) enter() {
	o.mu.Lock()
	o.inFlight++
	o.most = max(o.most, o.inFlight)
	if o.inFlight >= o.want {
		select {
		case <-o.gate:
		default:
			close(o.gate)
		}
	}
	gate := o.gate
	o.mu.Unlock()
	<-gate
}

func (o *overlap) leave() {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.inFlight--
}

func (o *overlap) peak() int {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.most
}

// storeFake answers compare's calls with the answer the test chose for each key.
type storeFake struct {
	overlap
	mu      sync.Mutex
	records map[string][]byte
	failGet func(key string) bool
	failPut func(key string) bool
}

func (f *storeFake) Get(_ context.Context, key string) ([]byte, bool, error) {
	f.enter()
	defer f.leave()
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failGet != nil && f.failGet(key) {
		return nil, false, errors.New("the store could not be read")
	}
	v, ok := f.records[key]
	return v, ok, nil
}

func (f *storeFake) Put(_ context.Context, key string, value []byte) error {
	f.enter()
	defer f.leave()
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failPut != nil && f.failPut(key) {
		return errors.New("the store could not be written")
	}
	f.records[key] = bytes.Clone(value)
	return nil
}

// manyTests gives n keyed tests that all ran whole and passed in the first shard.
func manyTests(n int) ([]keys.TestKey, map[string]outcome) {
	var tests []keys.TestKey
	out := map[string]outcome{}
	for i := range n {
		name := fmt.Sprintf("TestNumber%03d", i)
		tests = append(tests, keys.TestKey{Name: name, Key: fmt.Sprintf("key-%03d", i)})
		out[name] = outcome{result: "passed", fresh: true, whole: true, shard: 1, attempt: 1}
	}
	return tests, out
}

func compareOver(tests []keys.TestKey, out map[string]outcome, st store.Store, commit string) *report {
	r := &report{target: target, keys: &keys.Result{Tests: tests, Binary: "binary"}, outcome: out}
	r.compare(context.Background(), st, target, commit)
	return r
}

func storedPass(t *testing.T, st store.Store, k keys.TestKey) passRecord {
	t.Helper()
	b, ok, err := st.Get(context.Background(), passKey(target, k.Name, k.Key))
	if err != nil || !ok {
		t.Fatalf("the store holds no pass of %s: %v", k.Name, err)
	}
	var rec passRecord
	if err := json.Unmarshal(b, &rec); err != nil {
		t.Fatal(err)
	}
	return rec
}

// A record that is not this test's pass covers nothing and is written over, however many workers
// read the store at once.
func TestADamagedStoredPassIsNeverTakenUnderManyWorkers(t *testing.T) {
	tests, out := manyTests(200)
	f := &storeFake{overlap: waitingFor(storeWorkers), records: map[string][]byte{}}
	t.Setenv("GITHUB_EVENT_NAME", "pull_request")
	t.Setenv("GITHUB_REF", "refs/pull/1/merge")
	for i, k := range tests {
		// Each record names a run of this run's kind, so that only its damage can refuse it.
		rec := passRecord{Format: passFormat, State: "candidate", Target: target, Test: k.Name, Key: k.Key,
			Event: "pull_request", Ref: "refs/pull/1/merge"}
		switch i % 4 {
		case 1:
			rec.Test = "TestSomeoneElse"
		case 2:
			rec.Key = "another key"
		case 3:
			rec.Format = passFormat + 1
		}
		damaged, _ := json.Marshal(rec)
		if i%4 == 0 {
			damaged = damaged[:len(damaged)-1]
		}
		f.records[passKey(target, k.Name, k.Key)] = damaged
	}
	r := compareOver(tests, out, f, "abc123")
	if len(r.covered) != 0 || len(r.wrong) != 0 {
		t.Fatalf("damaged records covered %d tests and marked %d wrong, want none taken", len(r.covered), len(r.wrong))
	}
	if r.written != len(tests) || r.kept != 0 {
		t.Fatalf("the run wrote %d passes and kept %d, want all %d written over the damaged records", r.written, r.kept, len(tests))
	}
	if f.peak() < 2 {
		t.Fatalf("the store had %d calls in flight at once, want the workers of compare to overlap", f.peak())
	}
	if got := storedPass(t, f, tests[0]); got.Test != tests[0].Name || got.Key != tests[0].Key || got.Commit != "abc123" {
		t.Fatalf("the store now holds %+v for %s, want this run's own pass", got, tests[0].Name)
	}
}

// Every store call that failed is counted, whichever worker made it.
func TestEveryStoreCallThatFailedIsCountedUnderManyWorkers(t *testing.T) {
	tests, out := manyTests(60)
	unread, unwritten := map[string]bool{}, map[string]bool{}
	for i, k := range tests[:17] {
		if i < 10 {
			unread[passKey(target, k.Name, k.Key)] = true
		} else {
			unwritten[passKey(target, k.Name, k.Key)] = true
		}
	}
	f := &storeFake{overlap: waitingFor(storeWorkers), records: map[string][]byte{},
		failGet: func(key string) bool { return unread[key] },
		failPut: func(key string) bool { return unwritten[key] }}
	r := compareOver(tests, out, f, "abc123")
	if r.failures != 17 {
		t.Fatalf("the run counted %d failed store calls, want 10 reads and 7 writes", r.failures)
	}
	if r.written != len(tests)-7 {
		t.Fatalf("the run wrote %d passes, want %d: a write that failed is no pass", r.written, len(tests)-7)
	}
	text := r.markdown()
	for _, want := range []string{"did not answer for 10 of these tests, so they were not compared:**", "| No stored pass with this key | 50 |", "| Store calls that failed | 17 |"} {
		if !strings.Contains(text, want) {
			t.Errorf("the report lacks %q:\n%s", want, text)
		}
	}
	if f.peak() < 2 {
		t.Fatalf("the store had %d calls in flight at once, want the workers of compare to overlap", f.peak())
	}
}

// A pass the store already holds is written again unless the run that wrote it is of this run's
// own kind: the same event, on the same kind of ref. The two table rows together count every
// pass the run would have written before.
func TestAPassIsWrittenAgainOnlyByAnotherKindOfRun(t *testing.T) {
	tests, out := manyTests(1)
	st := store.NewMemory()
	unknown, _ := json.Marshal(passRecord{Format: passFormat, State: "candidate", Target: target,
		Test: tests[0].Name, Key: tests[0].Key, Commit: "older"})
	if err := st.Put(context.Background(), passKey(target, tests[0].Name, tests[0].Key), unknown); err != nil {
		t.Fatal(err)
	}
	ran := func(event, ref, commit string) *report {
		t.Helper()
		t.Setenv("GITHUB_EVENT_NAME", event)
		t.Setenv("GITHUB_REF", ref)
		return compareOver(tests, out, st, commit)
	}
	if r := ran("", "", "no-runner"); r.written != 1 || r.kept != 0 {
		t.Fatalf("a run that names no event wrote %d passes and kept %d over a record that names none, want it written over: unknown is no kind", r.written, r.kept)
	}
	if r := ran("pull_request", "refs/pull/14500/merge", "commit-pr"); r.written != 1 || r.kept != 0 {
		t.Fatalf("a pull request's job wrote %d passes and kept %d over a record that names no run, want it written over", r.written, r.kept)
	}
	if got := storedPass(t, st, tests[0]); got.Event != "pull_request" || got.Ref != "refs/pull/14500/merge" || got.Commit != "commit-pr" {
		t.Fatalf("the stored pass is %+v, want the pull request's own run on it", got)
	}
	if r := ran("pull_request", "refs/pull/14501/merge", "another-pr"); r.written != 0 || r.kept != 1 {
		t.Fatalf("another pull request's job wrote %d passes and kept %d, want the record of a run of its own kind left as it is", r.written, r.kept)
	}
	if got := storedPass(t, st, tests[0]); got.Commit != "commit-pr" {
		t.Fatalf("the stored pass is %+v, want the first pull request's, untouched", got)
	}
	staging := "refs/heads/automation/merge-bot/staging/7"
	if r := ran("push", staging, "commit-staging"); r.written != 1 || r.kept != 0 {
		t.Fatalf("a merge bot's staging push wrote %d passes and kept %d over a pull request's record, want it written over", r.written, r.kept)
	}
	if got := storedPass(t, st, tests[0]); got.Event != "push" || got.Ref != staging || got.Commit != "commit-staging" {
		t.Fatalf("the stored pass is %+v, want the staging push's own", got)
	}
	if r := ran("push", "refs/heads/automation/merge-bot/staging/8", "another-group"); r.written != 0 || r.kept != 1 {
		t.Fatalf("the next staging push wrote %d passes and kept %d, want the record of a run of its own kind left as it is", r.written, r.kept)
	}
	if r := ran("push", "refs/heads/main", "commit-main"); r.written != 1 || r.kept != 0 {
		t.Fatalf("a push to main wrote %d passes and kept %d over a staging push's record, want it written over: the event is one, the refs are not", r.written, r.kept)
	}
	if r := ran("workflow_dispatch", "refs/heads/main", "by-hand"); r.written != 1 || r.kept != 0 {
		t.Fatalf("a run started by hand on main wrote %d passes and kept %d over a push's record of the same ref, want it written over: the events differ", r.written, r.kept)
	}
	// A record that names half a run is unknown even to a run that names the same half.
	for _, half := range []struct{ event, ref string }{{"push", ""}, {"", "refs/heads/main"}} {
		for _, commit := range []string{"half-named", "half-named-again"} {
			if r := ran(half.event, half.ref, commit); r.written != 1 || r.kept != 0 {
				t.Fatalf("the run %s of event %q on ref %q wrote %d passes and kept %d, want it written: half a run is no kind", commit, half.event, half.ref, r.written, r.kept)
			}
		}
	}
	last := ran("pull_request", "refs/pull/14502/merge", "commit-pr-again")
	if last.written != 1 || last.kept != 0 {
		t.Fatalf("a pull request's job wrote %d passes and kept %d over a push's record, want it written over: the kinds differ", last.written, last.kept)
	}
	kept := ran("pull_request", "refs/pull/14503/merge", "and-again")
	text := kept.markdown()
	for _, want := range []string{"| Candidate passes written | 0 |", "| Already stored, not written again | 1 |", "| Same key as a stored pass: would not have had to run again | 1 |", "| No stored pass with this key | 0 |"} {
		if !strings.Contains(text, want) {
			t.Fatalf("the table lacks %q:\n%s", want, text)
		}
	}
}

// The store key binds the target, so a record that names another one is under a key it does not
// belong to: a read that went wrong, not this test's pass. It covers nothing, and this run writes
// its own pass over it. Without the check of the record's own target it counted as covered, and
// since a pass of a run of this kind is no longer written again it stayed there for good.
func TestAStoredPassOfAnotherTargetCoversNothingAndIsWrittenOver(t *testing.T) {
	t.Setenv("GITHUB_EVENT_NAME", "pull_request")
	t.Setenv("GITHUB_REF", "refs/pull/1/merge")
	tests, out := manyTests(1)
	st := store.NewMemory()
	other, _ := json.Marshal(passRecord{Format: passFormat, State: "candidate", Target: "//other:other_test",
		Test: tests[0].Name, Key: tests[0].Key, Commit: "older", Event: "pull_request", Ref: "refs/pull/1/merge"})
	if err := st.Put(context.Background(), passKey(target, tests[0].Name, tests[0].Key), other); err != nil {
		t.Fatal(err)
	}
	r := compareOver(tests, out, st, "commit-pr")
	if len(r.covered) != 0 || r.written != 1 || r.kept != 0 {
		t.Fatalf("a record of //other:other_test counted %d tests covered, wrote %d passes and kept %d, want none covered, one written and none kept", len(r.covered), r.written, r.kept)
	}
	if got := storedPass(t, st, tests[0]); got.Target != target || got.Commit != "commit-pr" {
		t.Fatalf("the stored pass is %+v, want this target's own, at commit-pr", got)
	}
}

// candidate is the only state this writes, so a record that names no state is no pass of this
// program: a record from before the field, or a read that went wrong. As with another target, it
// covers nothing and is written over, rather than kept for good.
func TestAStoredRecordThatNamesNoStateCoversNothingAndIsWrittenOver(t *testing.T) {
	t.Setenv("GITHUB_EVENT_NAME", "pull_request")
	t.Setenv("GITHUB_REF", "refs/pull/1/merge")
	tests, out := manyTests(1)
	st := store.NewMemory()
	stateless, _ := json.Marshal(passRecord{Format: passFormat, Target: target,
		Test: tests[0].Name, Key: tests[0].Key, Commit: "older", Event: "pull_request", Ref: "refs/pull/1/merge"})
	if err := st.Put(context.Background(), passKey(target, tests[0].Name, tests[0].Key), stateless); err != nil {
		t.Fatal(err)
	}
	r := compareOver(tests, out, st, "commit-pr")
	if len(r.covered) != 0 || r.written != 1 || r.kept != 0 {
		t.Fatalf("a record that names no state counted %d tests covered, wrote %d passes and kept %d, want none covered, one written and none kept", len(r.covered), r.written, r.kept)
	}
	if got := storedPass(t, st, tests[0]); got.State != "candidate" || got.Commit != "commit-pr" {
		t.Fatalf("the stored pass is %+v, want this run's candidate, at commit-pr", got)
	}
}

// remoteCache is an HTTP cache as bazel-remote serves one. A PUT whose body is cut short stores
// nothing. With corrupt set, each record comes back naming another commit, so that only the check of
// its hash can refuse it.
type remoteCache struct {
	overlap
	mu      sync.Mutex
	entries map[string][]byte
	corrupt bool
	onPut   func(path string)
}

func (c *remoteCache) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	c.enter()
	defer c.leave()
	body, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if r.Method == http.MethodPut {
		c.entries[r.URL.Path] = body
		if c.onPut != nil {
			c.onPut(r.URL.Path)
		}
		return
	}
	body, ok := c.entries[r.URL.Path]
	if !ok {
		http.NotFound(w, r)
		return
	}
	if c.corrupt {
		body = bytes.Replace(body, []byte(`"first"`), []byte(`"other"`), 1)
	}
	_, _ = w.Write(body)
}

func TestARecordThatFailsItsHashIsCountedAndNeverTakenUnderManyWorkers(t *testing.T) {
	t.Setenv("GITHUB_EVENT_NAME", "pull_request")
	t.Setenv("GITHUB_REF", "refs/pull/1/merge")
	tests, out := manyTests(60)
	cache := &remoteCache{overlap: waitingFor(storeWorkers), entries: map[string][]byte{}}
	server := httptest.NewServer(cache)
	defer server.Close()
	st := store.NewRemote(server.URL)
	if r := compareOver(tests, out, st, "first"); r.written != 60 || r.failures != 0 {
		t.Fatalf("the first run wrote %d passes with %d failed calls, want 60 and none", r.written, r.failures)
	}
	if r := compareOver(tests, out, st, "second"); r.kept != 60 || len(r.covered) != 60 {
		t.Fatalf("over whole records the run kept %d passes and found %d covered, want 60 of each", r.kept, len(r.covered))
	}
	if cache.peak() < 2 {
		t.Fatalf("the cache had %d requests in flight at once, want the workers of compare to overlap", cache.peak())
	}
	cache.mu.Lock()
	cache.corrupt = true
	cache.mu.Unlock()
	if r := compareOver(tests, out, st, "third"); len(r.covered) != 0 || r.kept != 0 || r.failures != 60 || r.written != 60 {
		t.Fatalf("over corrupt records the run found %d covered, kept %d, counted %d failed calls and wrote %d, want 0, 0, 60 and 60",
			len(r.covered), r.kept, r.failures, r.written)
	}
}

// A run cancelled while its workers write leaves each pass whole or absent.
func TestACancelledRunLeavesNoHalfWrittenPass(t *testing.T) {
	tests, out := manyTests(200)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	entries := 0
	cache := &remoteCache{overlap: waitingFor(storeWorkers), entries: map[string][]byte{}, onPut: func(string) {
		if entries++; entries == 20 {
			cancel()
		}
	}}
	server := httptest.NewServer(cache)
	defer server.Close()
	st := store.NewRemote(server.URL)
	r := &report{target: target, keys: &keys.Result{Tests: tests}, outcome: out}
	r.compare(ctx, st, target, "abc123")
	server.CloseClientConnections()
	if r.failures == 0 || r.written >= len(tests) || cache.peak() < 2 {
		t.Fatalf("the cancelled run wrote %d passes with %d failed calls and %d requests at once, want it cut short with its workers overlapping", r.written, r.failures, cache.peak())
	}
	stored := 0
	for _, k := range tests {
		key := passKey(target, k.Name, k.Key)
		cache.mu.Lock()
		_, named := cache.entries["/ac/"+key]
		cache.mu.Unlock()
		if !named {
			continue
		}
		stored++
		if _, ok, err := st.Get(context.Background(), key); !ok || err != nil {
			t.Errorf("the stored pass of %s cannot be read: %t, %v", k.Name, ok, err)
		}
	}
	if stored < 20 {
		t.Fatalf("the store holds %d entries, want the 20 written before the run was cancelled", stored)
	}
}

// A pass names the tree of the commit the job tested, which git gives and testkeys does not read
// into: a staging group's commit is squashed again when it lands, and only the tree can be equal.
func TestAPassNamesTheTreeOfTheCommitTheJobTested(t *testing.T) {
	t.Setenv("GITHUB_EVENT_NAME", "push")
	t.Setenv("GITHUB_REF", "refs/heads/automation/merge-bot/staging/3")
	dir := t.TempDir()
	git := func(args ...string) string { return gitIn(t, dir, args...) }
	git("init", "-q", "-b", "main")
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("one\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git("add", "a.txt")
	git("commit", "-qm", "one")
	tree, err := treeOf(context.Background(), dir)
	if want := git("rev-parse", "HEAD^{tree}"); err != nil || tree != want {
		t.Fatalf("the tree is %q (%v), want %q", tree, err, want)
	}
	tests, out := manyTests(1)
	st := store.NewMemory()
	r := &report{target: target, tree: tree, keys: &keys.Result{Tests: tests}, outcome: out}
	r.compare(context.Background(), st, target, "abc123")
	if got := storedPass(t, st, tests[0]); got.Tree != tree {
		t.Fatalf("the stored pass names the tree %q, want %q", got.Tree, tree)
	}
	git("commit", "-qm", "two", "--allow-empty")
	if again, err := treeOf(context.Background(), dir); err != nil || again != tree {
		t.Fatalf("a commit that changes no file has the tree %q (%v), want the same %q", again, err, tree)
	}
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("two\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git("commit", "-qam", "three")
	if edited, err := treeOf(context.Background(), dir); err != nil || edited == tree {
		t.Fatalf("an edited file left the tree at %q (%v)", edited, err)
	}
	empty := t.TempDir()
	t.Setenv("GIT_CEILING_DIRECTORIES", filepath.Dir(empty))
	if none, err := treeOf(context.Background(), empty); err == nil || none != "" {
		t.Fatalf("a directory that is no repository has the tree %q and the error %v, want none and a failure", none, err)
	}
	if none, err := treeOf(context.Background(), filepath.Join(dir, "no-such-directory")); err == nil || none != "" {
		t.Fatalf("a directory that is not there has the tree %q and the error %v, want none and a failure", none, err)
	}
}

// The tree is of the checkout the job tested and of no other repository: a directory inside a
// checkout has none, and a repository that the environment names is not asked.
func TestTheTreeIsOfTheCheckoutItself(t *testing.T) {
	dir := t.TempDir()
	gitIn(t, dir, "init", "-q", "-b", "main")
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("one\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitIn(t, dir, "add", "a.txt")
	gitIn(t, dir, "commit", "-qm", "one")
	tree := gitIn(t, dir, "rev-parse", "HEAD^{tree}")

	sub := filepath.Join(dir, "sub")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	if got, err := treeOf(context.Background(), sub); err == nil || got != "" {
		t.Fatalf("a directory inside the checkout gave the tree %q and the error %v, want none and a failure", got, err)
	}

	other := t.TempDir()
	gitIn(t, other, "init", "-q", "-b", "main")
	if err := os.WriteFile(filepath.Join(other, "b.txt"), []byte("two\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitIn(t, other, "add", "b.txt")
	gitIn(t, other, "commit", "-qm", "two")
	otherTree := gitIn(t, other, "rev-parse", "HEAD^{tree}")
	if otherTree == tree {
		t.Fatal("the two checkouts have one tree, so this test could not tell them apart")
	}
	t.Setenv("GIT_DIR", filepath.Join(other, ".git"))
	t.Setenv("GIT_WORK_TREE", other)
	if got, err := treeOf(context.Background(), dir); err != nil || got != tree {
		t.Fatalf("with GIT_DIR of another repository the tree is %q (%v), want this checkout's %q", got, err, tree)
	}
}

// The tree reaches the record through report.run, which reads it from the checkout it keyed. A
// checkout whose tree cannot be read, here for want of a commit, says so in the table: its passes
// are stored with no tree, and the failed read is no store call.
func TestCiStoresTheTreeOfTheCheckoutItTested(t *testing.T) {
	dir, cache := t.TempDir(), t.TempDir()
	for name, value := range map[string]string{
		"CGO_ENABLED": "0", "GOWORK": "off", "GOFLAGS": "", "GOPROXY": "off", "GOTOOLCHAIN": "local", "GOENV": "off",
		"GOCACHE": filepath.Join(cache, "build"), "GOPATH": filepath.Join(cache, "path"), "GOMODCACHE": filepath.Join(cache, "mod"),
		"LEGION_PLATFORM": "test", "GITHUB_EVENT_NAME": "push", "GITHUB_REF": "refs/heads/automation/merge-bot/staging/3",
	} {
		t.Setenv(name, value)
	}
	for name, body := range map[string]string{
		"go.mod":              "module example.com/ci\n\ngo 1.27\n",
		"pkg/sub/sub.go":      "package sub\n\nfunc Read() int { return 1 }\n",
		"pkg/sub/sub_test.go": "package sub\n\nimport \"testing\"\n\nfunc TestRead(t *testing.T) { _ = Read() }\n",
	} {
		path := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	capture(t, cistoreTest).place(dir)
	c := capture(t, cistoreTest).moved([]string{"//pkg/sub:sub.go"}, []string{"//pkg/sub:sub_test.go"})
	bep, reports := c.ran(shard{number: 1, cases: map[string]string{"TestRead": "passed"}})
	said := c.write(dir)
	said.bep = bep
	gitIn(t, dir, "init", "-q", "-b", "main")
	gitIn(t, dir, "add", "-A")
	run := func() (*report, store.Store) {
		t.Helper()
		st := store.NewMemory()
		r := &report{target: target}
		if err := r.run(context.Background(), &common{}, st, dir, said, reports, "abc"); err != nil {
			t.Fatal(err)
		}
		return r, st
	}
	r, st := run()
	if r.tree != "" || r.treeErr == nil || r.written != 1 {
		t.Fatalf("with no commit the run read the tree %q (%v) and wrote %d passes, want no tree, an error and 1", r.tree, r.treeErr, r.written)
	}
	if got := storedPass(t, st, r.keys.Tests[0]); got.Tree != "" {
		t.Fatalf("with no commit the stored pass names the tree %q, want none", got.Tree)
	}
	text := r.markdown()
	for _, want := range []string{"| Tree of the checkout the job tested | unknown: git rev-parse HEAD^{tree}: ", "| Store calls that failed | 0 |"} {
		if !strings.Contains(text, want) {
			t.Fatalf("with no commit the table lacks %q:\n%s", want, text)
		}
	}
	gitIn(t, dir, "commit", "-qm", "the checkout the job tested")
	tree := gitIn(t, dir, "rev-parse", "HEAD^{tree}")
	r, st = run()
	if r.tree != tree || r.treeErr != nil || r.written != 1 {
		t.Fatalf("the run read the tree %q (%v) and wrote %d passes, want %q and 1", r.tree, r.treeErr, r.written, tree)
	}
	if text, want := r.markdown(), "| Tree of the checkout the job tested | "+tree+" |"; !strings.Contains(text, want) {
		t.Fatalf("the table lacks %q:\n%s", want, text)
	}
	for _, k := range r.keys.Tests {
		if got := storedPass(t, st, k); got.Tree != tree || got.Event != "push" {
			t.Fatalf("the stored pass of %s is %+v, want the tree %q and the run that wrote it", k.Name, got, tree)
		}
	}
}

// gitIn runs git in dir, a repository of its own even where the temporary directory lies inside
// another checkout, and reads no configuration of the person or the machine running the test: a
// global commit.gpgsign, core.hooksPath or init.templateDir would otherwise fail these commits.
func gitIn(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@example.com"}, args...)...)
	cmd.Env = append(os.Environ(),
		"GIT_CEILING_DIRECTORIES="+filepath.Dir(dir),
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_GLOBAL="+os.DevNull,
		"HOME="+t.TempDir(),
	)
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("git %v: %v", args, err)
	}
	return strings.TrimSpace(string(out))
}
