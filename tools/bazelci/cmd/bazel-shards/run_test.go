package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func TestRunRefusesWrongHeadRunAndAttempt(t *testing.T) {
	p := &shardPlan{Head: testHead, Event: "merge_group", RunID: "42", Attempt: "1"}
	if err := p.checkIdentity(testHead, "42", "1"); err != nil {
		t.Fatal(err)
	}
	for _, identity := range [][3]string{{testBase, "42", "1"}, {testHead, "41", "1"}, {testHead, "42", "2"}, {testHead, "", ""}} {
		if err := p.checkIdentity(identity[0], identity[1], identity[2]); err == nil {
			t.Fatalf("wrong plan identity passed: %v", identity)
		}
	}
}

func TestRunLocalTakesALocalPlanAndNoDiskCache(t *testing.T) {
	p := &shardPlan{Head: testHead, Comparison: &comparison{Kind: "none"}, RegistryMode: "head"}
	env := commandEnvironment(p)
	if !slices.Contains(env, "CI_COMPARISON_KIND=none") {
		t.Fatal("local no-base fact is missing")
	}
	for _, value := range env {
		if strings.HasPrefix(value, "CI_BASE_SHA=") {
			t.Fatal("local plan inherited a base")
		}
	}
	args := groupCommand(group{Command: "build", Flags: []string{"--config=race"}}, "/workspace", "/plan/labels.txt", "/evidence")
	for _, arg := range args {
		if strings.Contains(arg, "--cache=") || strings.Contains(arg, "bundle") || strings.Contains(arg, "uploader") {
			t.Fatalf("legacy cache payload in native command: %s", arg)
		}
	}
	if !reflect.DeepEqual(args[:3], []string{"build", "--config=ci", "--config=race"}) {
		t.Fatalf("native command changed: %v", args)
	}
}

func nativeReaderFixture(t *testing.T, outcome string, complete bool) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "native-reader")
	report, _ := json.Marshal(map[string]any{"outcome": outcome, "complete": complete})
	if err := os.WriteFile(path, []byte("#!/bin/sh\nprintf '%s\\n' '"+string(report)+"'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestRunSelectedWithoutTerminalResultIsIncomplete(t *testing.T) {
	dir := t.TempDir()
	reader := nativeReaderFixture(t, "INCOMPLETE", false)
	code, err := nativeResult(reader, group{Command: "test", Labels: []string{"//p:test"}}, filepath.Join(dir, "absent-bep.json"), filepath.Join(dir, "labels.txt"), dir)
	if err != nil {
		t.Fatal(err)
	}
	if code != statusIncomplete {
		t.Fatalf("missing selected terminal result gave %d", code)
	}
}

func TestRunRanksAFailureAboveAnIncompleteTargetAboveAPass(t *testing.T) {
	dir := t.TempDir()
	reader := nativeReaderFixture(t, "FAIL", false)
	code, err := nativeResult(reader, group{Command: "test"}, filepath.Join(dir, "truncated.json"), filepath.Join(dir, "labels.txt"), dir)
	if err != nil {
		t.Fatal(err)
	}
	if code != 1 {
		t.Fatalf("confirmed native failure was hidden by missing evidence: %d", code)
	}
}

func TestRunLocalReadsIncompleteMarkers(t *testing.T) {
	dir := t.TempDir()
	reader := nativeReaderFixture(t, "PASS", true)
	path := filepath.Join(dir, "bep.json")
	event := map[string]any{"id": map[string]any{"testResult": map[string]any{"label": "//p:test", "configuration": map[string]any{"id": "native"}, "run": 1, "shard": 1, "attempt": 1}},
		"testResult": map[string]any{"status": "PASSED", "testActionOutput": []any{map[string]any{"name": annotationsOutput, "contents": []byte("INCOMPLETE: no declared base\n")}}}}
	raw, err := json.Marshal(event)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append(raw, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
	code, err := nativeResult(reader, group{Command: "test"}, path, filepath.Join(dir, "labels.txt"), dir)
	if err != nil {
		t.Fatal(err)
	}
	if code != statusIncomplete {
		t.Fatalf("incomplete annotation passed: %d", code)
	}
}

func TestSharePreservesOriginalContiguousLegs(t *testing.T) {
	labels := []string{"a", "b", "c", "d", "e"}
	want := [][]string{{"a", "b"}, {"c", "d"}, {"e"}}
	for leg := 1; leg <= 3; leg++ {
		if !reflect.DeepEqual(share(labels, 3, leg), want[leg-1]) {
			t.Fatalf("leg %d lost its source share", leg)
		}
	}
	if len(share(labels[:1], 3, 2)) != 0 {
		t.Fatal("unused literal leg acquired another leg's work")
	}
}
