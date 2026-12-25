package main

import (
	"archive/zip"
	"context"
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/testkeys/internal/golist"
	"github.com/sjawhar/legion/tools/testkeys/internal/keys"
	"github.com/sjawhar/legion/tools/testkeys/internal/record"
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
	number  int
	cached  bool
	cases   map[string]string
	records map[string]*record.Inputs
	plain   bool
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
		switch {
		case s.records != nil && s.plain:
			path := filepath.Join(dir, "testlogs", name, "test.outputs", filepath.FromSlash(record.RecordsPath))
			if err := (&record.Records{Format: record.Format, Mode: "normal", Tests: s.records}).Write(path); err != nil {
				t.Fatal(err)
			}
			result["testActionOutput"] = []map[string]any{{"name": "test.outputs/" + record.RecordsPath, "uri": "file://" + path}}
		case s.records != nil:
			result["testActionOutput"] = []map[string]any{{"name": "test.outputs__outputs.zip", "uri": "file://" + writeOutputs(t, dir, name, s.records)}}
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
	bep := filepath.Join(dir, "bep.json")
	if err := os.WriteFile(bep, []byte(strings.Join(events, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return bep, dir
}

func writeOutputs(t *testing.T, dir, name string, tests map[string]*record.Inputs) string {
	t.Helper()
	path := filepath.Join(dir, "testlogs", name, "outputs.zip")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)
	w, err := zw.Create(record.RecordsPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.NewEncoder(w).Encode(&record.Records{Format: record.Format, Mode: "normal", Tests: tests}); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	return path
}

func shadow(t *testing.T, st store.Store, root string, tests []keys.TestKey, shards ...shard) *report {
	t.Helper()
	bep, dir := writeRun(t, shards...)
	r := &report{target: target, keys: &keys.Result{Tests: tests}}
	if err := r.outcomes(context.Background(), bep, dir, target, nil); err != nil {
		t.Fatal(err)
	}
	r.compare(context.Background(), st, root, target, "abc123")
	return r
}

func used(t *testing.T, root string) *record.Inputs {
	t.Helper()
	state, _ := record.Tree{Root: root}.State(record.File{Path: "data.txt", State: "file:"})
	return &record.Inputs{Format: record.Format, Complete: true, Files: []record.File{{Path: "data.txt", State: state}},
		Env: []record.Env{{Name: "HOME", Hash: "h"}}}
}

func TestOnlyAFreshPassBecomesAStoredPass(t *testing.T) {
	st := store.NewMemory()
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "data.txt"), []byte("v1"), 0o644); err != nil {
		t.Fatal(err)
	}
	tests := []keys.TestKey{
		{Name: "TestRan", Key: "k1"},
		{Name: "TestCached", Key: "k2"},
		{Name: "TestRan/sub", Key: "k3"},
		{Name: "TestFails", Key: "k4"},
		{Name: "TestOpaque", Unknown: "github.com/x.F: go:linkname"},
		{Name: "TestBesideAFailure", Key: "k5"},
	}
	recorded := map[string]*record.Inputs{"TestRan": used(t, root), "TestRan/sub": used(t, root)}
	first := shadow(t, st, root, tests,
		shard{number: 1, records: recorded, cases: map[string]string{"TestRan": "passed", "TestRan/sub": "passed", "TestOpaque": "passed"}},
		shard{number: 2, cached: true, cases: map[string]string{"TestCached": "passed"}},
		shard{number: 3, cases: map[string]string{"TestBesideAFailure": "passed", "TestFails": "failed"}})
	if first.written != 2 || len(first.covered) != 0 {
		t.Fatalf("a first run wrote %d passes and found %v covered, want TestRan and TestRan/sub written and none covered", first.written, first.covered)
	}
	if first.shards != 3 || first.cached != 1 || first.recorded != 1 {
		t.Fatalf("the run counted %d shard attempts, %d cached, %d recorded, want 3, 1 and 1", first.shards, first.cached, first.recorded)
	}
	for _, test := range tests {
		_, ok, _ := st.Get(context.Background(), passKey(target, test.Name, test.Key))
		if want := test.Name == "TestRan" || test.Name == "TestRan/sub"; ok != want {
			t.Fatalf("a pass of %s stored: %t, want %t", test.Name, ok, want)
		}
	}
	text := first.markdown()
	for _, want := range []string{"| Ran in this job | 5 |", "| Of those, with a complete record of what they used | 2 |", "| Results Bazel copied from its cache, not runs | 1 |", "| Tests with no key (not reusable) | 1 |", "go:linkname"} {
		if !strings.Contains(text, want) {
			t.Fatalf("the report lacks %q:\n%s", want, text)
		}
	}

	tests[0].Key = "k1-changed"
	second := shadow(t, st, root, tests,
		shard{number: 1, records: recorded, cases: map[string]string{"TestRan": "passed", "TestRan/sub": "failed", "TestOpaque": "passed", "TestFails": "failed"}},
		shard{number: 2, cases: map[string]string{"TestCached": "passed"}})
	if want := []string{"TestRan/sub"}; !slices.Equal(second.covered, want) {
		t.Fatalf("the second run found %v covered, want %v: TestRan's key changed and TestCached's first result was copied", second.covered, want)
	}
	if want := []string{"TestRan/sub"}; !slices.Equal(second.wrong, want) {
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

	if err := os.WriteFile(filepath.Join(root, "data.txt"), []byte("v2"), 0o644); err != nil {
		t.Fatal(err)
	}
	third := shadow(t, st, root, tests,
		shard{number: 1, cases: map[string]string{"TestRan/sub": "passed"}},
		shard{number: 2, cases: map[string]string{"TestCached": "passed"}})
	if len(third.covered) != 0 {
		t.Fatalf("the third run found %v covered, want none: data.txt, which TestRan/sub read, changed, and TestCached's pass holds no record", third.covered)
	}
	for reason, want := range map[string][]string{"what it used changed: file data.txt": {"TestRan/sub"}, "its stored pass holds no record of what it used": {"TestCached"}} {
		if !slices.Equal(third.refused[reason], want) {
			t.Fatalf("the reasons a stored pass did not cover are %v, want %v for %q (TestRan's second pass came from a shard attempt that failed, so none is stored under its new key)", third.refused, want, reason)
		}
	}
	raw, ok, err = st.Get(context.Background(), passKey(target, "TestRan/sub", "k3"))
	var kept passRecord
	if err != nil || !ok || json.Unmarshal(raw, &kept) != nil || kept.Inputs == nil || !kept.Inputs.Complete {
		t.Fatalf("the third run, which recorded nothing, left TestRan/sub's pass as %+v (%v), want the pass with its complete record", kept, err)
	}
}

func TestTheReportNamesTheVariableThatKeptAPassFromCovering(t *testing.T) {
	st := store.NewMemory()
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "data.txt"), []byte("v1"), 0o644); err != nil {
		t.Fatal(err)
	}
	tests := []keys.TestKey{{Name: "TestA", Key: "k"}, {Name: "TestB", Key: "k2"}}
	run := func(home string) *report {
		a, b := used(t, root), used(t, root)
		a.Env = []record.Env{{Name: "HOME", Hash: home}, {Name: "LANG", Hash: "c"}}
		b.Env = a.Env
		return shadow(t, st, root, tests, shard{number: 1, plain: true, records: map[string]*record.Inputs{"TestA": a, "TestB": b},
			cases: map[string]string{"TestA": "passed", "TestB": "passed"}})
	}
	run("h1")
	if same := run("h1"); !slices.Equal(same.covered, []string{"TestA", "TestB"}) || same.written != 0 {
		t.Fatalf("an unchanged run covered %v and wrote %d passes, want both covered and none written", same.covered, same.written)
	}
	moved := run("h2")
	if len(moved.covered) != 0 || !slices.Equal(moved.envLoss["HOME"], []string{"TestA", "TestB"}) || len(moved.envLoss) != 1 {
		t.Fatalf("a changed HOME covered %v and named %v, want none covered and HOME for both tests", moved.covered, moved.envLoss)
	}
	if text := moved.markdown(); !strings.Contains(text, "- 2: HOME (for example TestA)") {
		t.Fatalf("the report does not name HOME:\n%s", text)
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

func TestAPackageWhoseGoFilesDifferFromBazelsIsNotReusable(t *testing.T) {
	rule := func(name, class, importpath string, srcs, embed []string, extra ...map[string]any) string {
		attrs := []map[string]any{
			{"name": "srcs", "stringListValue": srcs},
			{"name": "importpath", "stringValue": importpath},
			{"name": "embed", "stringListValue": embed},
		}
		for _, e := range extra {
			attrs = append(attrs, e)
		}
		b, _ := json.Marshal(map[string]any{"type": "RULE", "rule": map[string]any{"name": name, "ruleClass": class, "attribute": attrs}})
		return string(b)
	}
	lines := []string{
		rule("//pkg/sub:sub", "go_library", "example.com/sub", []string{"//pkg/sub:sub.go"}, nil),
		rule("//pkg/sub:sub_test_inner", "go_test_binary", "", []string{"//pkg/sub:sub_test.go"}, []string{"//pkg/sub:sub"},
			map[string]any{"name": "x_defs", "stringDictValue": []map[string]string{{"key": "example.com/sub.Version", "value": "1"}}}),
		rule("//dep:dep", "go_library", "example.com/dep", []string{"//dep:dep.go", "//dep:gen_go"}, nil),
		rule("//same:same", "go_library", "example.com/same", []string{"//same:same.go", "//same:same_windows.go", "//same:same_amd64.s", "//same:same_arm64.s"}, nil,
			map[string]any{"name": "cgo", "booleanValue": true, "explicitlySpecified": true}),
		rule("//opt:opt", "go_library", "example.com/opt", []string{"//opt:opt.go"}, nil,
			map[string]any{"name": "gc_goopts", "stringListValue": []string{"-N", "-l"}, "explicitlySpecified": true}),
		rule("@@gazelle++go_deps+com_example_third//:third", "go_library", "example.com/third", []string{"@@gazelle++go_deps+com_example_third//:a.go"}, nil),
	}
	file := filepath.Join(t.TempDir(), "query.json")
	if err := os.WriteFile(file, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	view, err := readBazelQuery(file, target)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(view.xdefs, []string{"x_def example.com/sub.Version=1"}) {
		t.Fatalf("the target's link-time values are %v", view.xdefs)
	}
	bin := &golist.Binary{Packages: []*golist.Package{
		{ID: "example.com/dep", Path: "example.com/dep", GoFiles: []string{"/r/dep/dep.go"}},
		{ID: "example.com/same", Path: "example.com/same", GoFiles: []string{"/r/same/same.go"}, Others: []string{"/r/same/same_amd64.s"}, Ignored: []string{"same_windows.go", "same_arm64.s"}},
		{ID: "example.com/third", Path: "example.com/third", GoFiles: []string{"/m/third/a.go", "/m/third/b.go"}},
		{ID: "example.com/opt", Path: "example.com/opt", GoFiles: []string{"/r/opt/opt.go"}},
		{ID: "example.com/sub [example.com/sub.test]", Path: "example.com/sub", GoFiles: []string{"/r/pkg/sub/sub.go", "/r/pkg/sub/sub_test.go"}},
		{ID: "example.com/fmt", Path: "fmt", Std: true, GoFiles: []string{"/g/fmt/print.go"}},
	}}
	differ := view.mismatches(bin)
	want := map[string]string{
		"example.com/dep":   "Bazel compiles gen_go into example.com/dep, which the go command does not list",
		"example.com/third": "Bazel does not compile b.go of example.com/third",
		"example.com/opt":   `Bazel builds //opt:opt with gc_goopts = "-N -l", which testkeys does not model`,
	}
	if !maps.Equal(differ, want) {
		t.Fatalf("differences %v, want %v: cgo = True is the go command's cgo listing, which golist compares with the pure one", differ, want)
	}
	view.mark(bin, differ)
	for _, p := range bin.Packages {
		if marked := p.Unknown != ""; marked != (want[p.Path] != "") {
			t.Fatalf("%s is marked %q", p.ID, p.Unknown)
		}
	}
}

func TestTheReportCountsTestsThatShareAWrittenVariable(t *testing.T) {
	res := &keys.Result{
		Tests:  []keys.TestKey{{Name: "TestA", Key: "a"}, {Name: "TestB", Key: "b"}, {Name: "TestC", Key: "c"}},
		Groups: []keys.Group{{Tests: []string{"TestA", "TestB"}, Vars: []keys.Join{{ID: "p.state", Tests: 2}}}},
	}
	bep, dir := writeRun(t, shard{number: 1, cases: map[string]string{"TestA": "passed", "TestC": "passed"}},
		shard{number: 2, cached: true, cases: map[string]string{"TestB": "passed"}})
	r := &report{target: target, keys: res}
	if err := r.outcomes(context.Background(), bep, dir, target, nil); err != nil {
		t.Fatal(err)
	}
	r.compare(context.Background(), store.NewMemory(), t.TempDir(), target, "abc123")
	if r.written != 2 {
		t.Fatalf("wrote %d passes, want TestA and TestC: a group is a report and holds back no pass", r.written)
	}
	text := r.markdown()
	for _, want := range []string{"| Groups of top-level tests that share a written variable (report only) | 1 |", "| Top-level tests in those groups | 2 |", "| Largest group | 2 |", "p.state: 2 tests reach it"} {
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
	if attempts, err := readBEP(cut, target); err != nil || len(attempts) != 1 {
		t.Fatalf("a cut last line gave %d attempts and %v, want the one attempt before it", len(attempts), err)
	}
	broken := filepath.Join(t.TempDir(), "broken.json")
	if err := os.WriteFile(broken, append([]byte("not json\n"), raw...), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := readBEP(broken, target); err == nil {
		t.Fatal("a line that is not JSON before the last was read without an error")
	}
}
