package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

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
		ev, _ := json.Marshal(map[string]any{
			"id":         map[string]any{"testResult": map[string]any{"label": target, "run": 1, "shard": s.number, "attempt": 1}},
			"testResult": result,
		})
		events = append(events, string(ev))
		suffix := ""
		if s.number != 1 {
			suffix = "run-1-shard-" + string(rune('0'+s.number)) + "-attempt-1"
		}
		path := filepath.Join(dir, top, "pkg", "sub", "sub_test", suffix, "test.xml")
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

func shadow(t *testing.T, st store.Store, tests []keys.TestKey, shards ...shard) *report {
	t.Helper()
	bep, dir := writeRun(t, shards...)
	r := &report{target: target, keys: &keys.Result{Tests: tests}}
	if err := r.outcomes(bep, dir, target); err != nil {
		t.Fatal(err)
	}
	r.compare(context.Background(), st, target, "abc123")
	return r
}

func TestOnlyAFreshPassBecomesAStoredPass(t *testing.T) {
	st := store.NewMemory()
	tests := []keys.TestKey{
		{Name: "TestRan", Key: "k1"},
		{Name: "TestCached", Key: "k2"},
		{Name: "TestRan/sub", Key: "k3"},
		{Name: "TestFails", Key: "k4"},
		{Name: "TestOpaque", Unknown: "github.com/x.F: go:linkname"},
	}
	first := shadow(t, st, tests,
		shard{number: 1, cases: map[string]string{"TestRan": "passed", "TestRan/sub": "passed", "TestOpaque": "passed", "TestFails": "failed"}},
		shard{number: 2, cached: true, cases: map[string]string{"TestCached": "passed"}})
	if first.written != 2 || len(first.covered) != 0 {
		t.Fatalf("a first run wrote %d passes and found %v covered, want TestRan and TestRan/sub written and none covered", first.written, first.covered)
	}
	if first.shards != 2 || first.cached != 1 {
		t.Fatalf("the run counted %d shard attempts, %d cached, want 2 and 1", first.shards, first.cached)
	}
	for _, name := range []string{"TestCached", "TestFails", "TestOpaque"} {
		if _, ok, _ := st.Get(context.Background(), passKey(target, name, "k2")); ok {
			t.Fatalf("a pass of %s was stored", name)
		}
	}
	text := first.markdown()
	for _, want := range []string{"| Ran in this job | 4 |", "| Results Bazel copied from its cache, not runs | 1 |", "| Not reusable | 1 |", "go:linkname"} {
		if !strings.Contains(text, want) {
			t.Fatalf("the report lacks %q:\n%s", want, text)
		}
	}

	tests[0].Key = "k1-changed"
	second := shadow(t, st, tests,
		shard{number: 1, cases: map[string]string{"TestRan": "passed", "TestRan/sub": "failed", "TestOpaque": "passed", "TestFails": "failed"}},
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
	for _, label := range []string{"packages/x:y", "//x", "//:y", "//../x:y"} {
		if _, err := labelPackage(label); err == nil {
			t.Fatalf("labelPackage(%q) accepted a label that names no package", label)
		}
	}
}
