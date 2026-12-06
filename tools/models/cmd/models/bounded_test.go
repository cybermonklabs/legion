package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/tools/models/internal/manifest"
)

// boundedDir is the fixture the bounded checks run, beside the runner's tests.
var boundedDir = filepath.Join("..", "..", "internal", "runner", "testdata", "bounded")

// boundedProperties are the fixture's checks, each with its own Quint call where it has one.
func boundedProperties() []any {
	apalache := func(name, kind, init, step string, steps int) map[string]any {
		call := map[string]any{"backend": "apalache", "steps": steps}
		if init != "" {
			call["init"] = init
		}
		if step != "" {
			call["step"] = step
		}
		return map[string]any{"name": name, "kind": kind, "stage": "exhaustive", "timeout": "300s", "quint": call}
	}
	tlc := func(name, kind string, call map[string]any) map[string]any {
		return map[string]any{"name": name, "kind": kind, "stage": "exhaustive", "quint": call}
	}
	temporal := func(p map[string]any) map[string]any {
		p["temporal"] = true
		return p
	}
	checked := apalache("noThreeChecked", "violate", "checksInit", "checksStep", 1)
	checked["quint"].(map[string]any)["main"] = "bounded_checks.qnt"
	checked["quint"].(map[string]any)["module"] = "bounded_checks"
	return []any{
		map[string]any{"name": "noThree", "kind": "hold"},
		tlc("noThreeStaying", "hold", map[string]any{"init": "inductiveInit", "step": "stay"}),
		map[string]any{"name": "neverThree", "kind": "hold", "temporal": true},
		temporal(tlc("neverThreeStaying", "hold", map[string]any{"init": "inductiveInit", "step": "stay"})),
		tlc("noThreeFromAnyStart", "violate", map[string]any{"init": "inductiveInit"}),
		tlc("oneReachedFromAnyStart", "witness", map[string]any{"init": "inductiveInit"}),
		apalache("noThreeInOneStep", "violate", "inductiveInit", "", 1),
		apalache("noThreeAtStart", "hold", "inductiveInit", "", 0),
		apalache("noThreeWhenStaying", "hold", "inductiveInit", "stay", 1),
		apalache("noThreeFromZero", "hold", "inductiveInit", "fromZero", 1),
		apalache("noThreeCounting", "hold", "", "", 3),
		apalache("someStart", "violate", "inductiveInit", "", 0),
		apalache("someEmptyStart", "violate", "emptyInit", "", 0),
		apalache("noThreeFromNothing", "hold", "emptyInit", "", 1),
		checked,
	}
}

func boundedFaults() []any {
	fault := func(name, patch, violates string) map[string]any {
		return map[string]any{"name": name, "patch": "tests/models/bounded/faults/" + patch + ".patch", "violates": violates}
	}
	late := fault("three-step-late", "three-step", "noThreeCounting")
	late["timeout"] = "1ms"
	return []any{
		fault("three-step", "three-step", "noThreeCounting"),
		fault("malformed", "malformed", "noThreeCounting"),
		late,
		fault("stay-moves", "stay-moves", "noThreeStaying"),
		fault("disabled-part", "three-step", "noThreeFromZero"),
	}
}

// boundedExhaustive is the exhaustive stage of every bounded fixture depth. Each run of this small
// counter ends in seconds; bounds of 300s keep each deep row, which counts every run of the row at
// its bound, inside one build Job.
var boundedExhaustive = map[string]any{"workers": 1, "heap": "1G", "timeout": "300s"}

// boundedRoot writes a repository that holds the bounded fixture as its one model, with these
// properties and faults, and the files the command reads to install and name the pinned tools.
func boundedRoot(t *testing.T, properties, faults []any) string {
	return boundedRootAt(t, properties, faults, map[string]any{
		"ci": map[string]any{"limit": "5m", "exhaustive": boundedExhaustive}, "deep": map[string]any{"exhaustive": boundedExhaustive}})
}

// boundedRootAt is boundedRoot with depths of its own.
func boundedRootAt(t *testing.T, properties, faults []any, depths map[string]any) string {
	t.Helper()
	repo, err := manifest.Root(".")
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	copyFile := func(from, to string) {
		t.Helper()
		data, err := os.ReadFile(from)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(to, data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"tools/go.mod", ".github/ci-tools.yaml", ".github/scripts/ci-tools.sh", ".github/actions/install-model-tools/install.sh"} {
		copyFile(filepath.Join(repo, name), filepath.Join(root, name))
	}
	for _, name := range []string{"README.md", "bounded.qnt", "bounded_checks.qnt", "faults_ci.qnt", "grid.qnt", "faults/three-step.patch", "faults/malformed.patch", "faults/stay-moves.patch"} {
		copyFile(filepath.Join(boundedDir, name), filepath.Join(root, "tests/models/bounded", name))
	}
	model := map[string]any{
		"id": "bounded", "kind": "quint", "protocol": "A counter that the bounded checks run.", "owner": "INFRA-6540",
		"dir": "tests/models/bounded", "code": []any{}, "quint": map[string]any{"main": "bounded.qnt", "module": "bounded", "tests": []any{}},
		"properties": properties, "faults": faults, "inputs": []any{}, "depths": depths,
	}
	data, err := json.Marshal(map[string]any{"schema": 1, "models": []any{model}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, manifest.Path), data, 0o644); err != nil {
		t.Fatal(err)
	}
	return root
}

// boundedRow is one printed result row of the bounded model: its status, check and detail.
var boundedRow = regexp.MustCompile(`(?m)^(PASS|FAIL|NORESULT|NOTRUN|DEFERRED) bounded (?:(\S+) )?(?:fault (\S+) )?(\S+): (.*) \[backend=([^;]*); bounds=([^;]*);`)

type boundedResult struct{ status, property, fault, stage, detail, backend, bounds string }

func boundedRun(t *testing.T, root string, args ...string) (int, []boundedResult, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := execute(root, append([]string{"run", "bounded", "--depth", "ci"}, args...), &stdout, &stderr)
	var rows []boundedResult
	for _, m := range boundedRow.FindAllStringSubmatch(stdout.String(), -1) {
		rows = append(rows, boundedResult{m[1], m[2], m[3], m[4], m[5], m[6], m[7]})
	}
	t.Logf("exit %d\nstdout:\n%s\nstderr:\n%s", code, stdout.String(), stderr.String())
	return code, rows, stderr.String()
}

func boundedRequire(t *testing.T) {
	t.Helper()
	if os.Getenv("MODELS_JAVA") != "1" {
		t.Skip("needs MODELS_JAVA=1 and the pinned tools in MODELS_TOOLS_DIR, as in a build Job")
	}
}

// Every manifest the Java-gated bounded tests write validates, budget included, so a build Job
// never finds the fixture refused before its checks run. It needs no Java.
func TestBoundedFixtureManifestsValidate(t *testing.T) {
	named := boundedNamed()
	observing := []any{named["noThreeCounting"], named["noThree"], named["noThreeStaying"], named["neverThree"]}
	for name, spec := range map[string]boundedSpec{
		"every check":           {properties: boundedProperties(), faults: boundedFaults()},
		"init translations":     {properties: []any{named["neverThree"], named["noThreeFromAnyStart"]}},
		"step translations":     {properties: []any{named["neverThreeStaying"], named["noThreeFromAnyStart"]}},
		"Apalache then TLC":     {properties: []any{named["noThreeInOneStep"], named["noThreeFromAnyStart"]}},
		"interrupted Apalache":  {properties: []any{named["noThreeCounting"]}},
		"an unlisted violation": {properties: observing, faults: []any{boundedFault("three-step", "three-step", "noThreeCounting", boundedCheck("noThree", "exhaustive", ""))}},
		"listed violations": {properties: observing, faults: []any{boundedFault("three-step", "three-step", "noThreeCounting",
			boundedCheck("noThree", "exhaustive", "a step of 3 reaches 3 from init"), boundedCheck("noThreeStaying", "exhaustive", "staying could move"),
			boundedCheck("neverThree", "exhaustive", ""))}},
		"observation controls":  observationControls(),
		"fault module witness":  faultModuleObservation(),
		"simulated primary hit": simulatedHitObservation(),
		"continued grid":        continuedGrid(),
	} {
		t.Run(name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			if code := execute(spec.root(t), []string{"validate"}, &stdout, &stderr); code != 0 {
				t.Fatalf("validate exit %d: %s%s", code, stdout.String(), stderr.String())
			}
		})
	}
}

// Each property's own initializer, step and backend reach the check: the ordinary start of the
// counter never reaches 3, while one step from inductiveInit does, and only Apalache's bound of
// one step finds it. Zero steps stay zero, another step operator stays clean, a start with no state
// fails its control, and a fault is caught only by a counterexample to its property: a source that
// does not parse, a bound that ends before the check and a step that is not enabled decide none.
func TestBoundedChecksThroughTheCommand(t *testing.T) {
	boundedRequire(t)
	root := boundedRoot(t, boundedProperties(), boundedFaults())
	for _, jobs := range []string{"1", "3"} {
		t.Run("jobs "+jobs, func(t *testing.T) {
			code, rows, _ := boundedRun(t, root, "--jobs", jobs)
			if code != 1 {
				t.Errorf("exit %d, want 1 for the failing start control and the faults that decide nothing", code)
			}
			want := []struct{ status, property, fault, stage, detail string }{
				{"PASS", "", "", "typecheck", "Quint checked types and effects"},
				{"PASS", "", "", "typecheck", "Quint checked types and effects"},
				{"PASS", "noThree", "", "exhaustive", "no violation of noThree found"},
				{"PASS", "noThreeStaying", "", "exhaustive", "no violation of noThreeStaying found"},
				{"PASS", "neverThree", "", "exhaustive", "no violation of neverThree found"},
				{"PASS", "neverThreeStaying", "", "exhaustive", "no violation of neverThreeStaying found"},
				{"PASS", "noThreeFromAnyStart", "", "exhaustive", "noThreeFromAnyStart was violated"},
				{"PASS", "oneReachedFromAnyStart", "", "exhaustive", "observed oneReachedFromAnyStart"},
				{"PASS", "noThreeInOneStep", "", "exhaustive", "noThreeInOneStep was violated"},
				{"PASS", "noThreeAtStart", "", "exhaustive", "no violation of noThreeAtStart found"},
				{"PASS", "noThreeWhenStaying", "", "exhaustive", "no violation of noThreeWhenStaying found"},
				{"PASS", "noThreeFromZero", "", "exhaustive", "no violation of noThreeFromZero found"},
				{"PASS", "noThreeCounting", "", "exhaustive", "no violation of noThreeCounting found"},
				{"PASS", "someStart", "", "exhaustive", "someStart was violated"},
				{"FAIL", "someEmptyStart", "", "exhaustive", "no violation of someEmptyStart found"},
				{"PASS", "noThreeFromNothing", "", "exhaustive", "no violation of noThreeFromNothing found"},
				{"PASS", "noThreeChecked", "", "exhaustive", "noThreeChecked was violated"},
				{"PASS", "noThreeCounting", "three-step", "exhaustive", "caught: noThreeCounting was violated"},
				{"NORESULT", "noThreeCounting", "malformed", "exhaustive", ""},
				{"NORESULT", "noThreeCounting", "three-step-late", "exhaustive", ""},
				{"PASS", "noThreeStaying", "stay-moves", "exhaustive", "caught: noThreeStaying was violated"},
				{"FAIL", "noThreeFromZero", "disabled-part", "exhaustive", "fault escaped: no violation of noThreeFromZero found"},
			}
			if len(rows) != len(want) {
				t.Fatalf("%d rows, want %d: %+v", len(rows), len(want), rows)
			}
			for i, w := range want {
				r := rows[i]
				if r.status != w.status || r.property != w.property || r.fault != w.fault || r.stage != w.stage || !strings.HasPrefix(r.detail, w.detail) {
					t.Errorf("row %d = %+v, want %+v", i, r, w)
				}
			}
			for _, r := range rows {
				if r.fault == "malformed" && !strings.Contains(r.detail, "verif") {
					t.Errorf("malformed fault: %q does not say that quint did not verify", r.detail)
				}
				if r.fault == "three-step-late" && !strings.Contains(r.detail, "1ms") && !strings.Contains(r.detail, "0.001s") {
					t.Errorf("late fault: %q does not name its bound", r.detail)
				}
			}
			apalache := slices.IndexFunc(rows, func(r boundedResult) bool { return r.property == "noThreeInOneStep" })
			if apalache < 0 || !strings.HasPrefix(rows[apalache].backend, "Apalache ") ||
				!strings.Contains(rows[apalache].bounds, "steps=1 ") || !strings.Contains(rows[apalache].bounds, " init=inductiveInit step=step") {
				t.Errorf("the Apalache row does not give its backend, bound and selectors: %+v", rows[max(apalache, 0)])
			}
		})
	}
}

// A translation is the entry's with its initializer and step: whichever check transpiles the
// entry first, the other does not reuse it. The default start holds neverThree, inductiveInit
// breaks it in one step; from inductiveInit, staying holds neverThreeStaying, and step breaks it.
func TestBoundedTranslationsKeepTheirSelectorsInEitherOrder(t *testing.T) {
	boundedRequire(t)
	named := map[string]any{}
	for _, p := range boundedProperties() {
		named[p.(map[string]any)["name"].(string)] = p
	}
	never, staying, start := named["neverThree"], named["neverThreeStaying"], named["noThreeFromAnyStart"]
	for name, order := range map[string][]any{
		"default init first": {never, start}, "inductiveInit first": {start, never},
		"staying step first": {staying, start}, "breaking step first": {start, staying},
	} {
		t.Run(name, func(t *testing.T) {
			root := boundedRoot(t, order, []any{})
			code, rows, _ := boundedRun(t, root, "--jobs", "1", "--stage", "exhaustive")
			if code != 0 || len(rows) != 2 {
				t.Fatalf("exit %d with %d rows, want 0 with 2: %+v", code, len(rows), rows)
			}
			for _, r := range rows {
				if r.status != "PASS" {
					t.Errorf("%+v, want PASS", r)
				}
			}
		})
	}
}

// A fault's additional observations through the real command: the step of 3 breaks noThreeCounting,
// its primary detection, and also noThree and neverThree, but not noThreeStaying, which stays from
// inductiveInit. An observation of noThree fails the run unless it lists the reason, a permitted
// noThreeStaying stays clean and says so with its own selectors, and with noThree listed, neverThree,
// still unlisted, fails the run. The primary is caught each time.
func TestBoundedFaultObservationsThroughTheCommand(t *testing.T) {
	boundedRequire(t)
	named := map[string]any{}
	for _, p := range boundedProperties() {
		named[p.(map[string]any)["name"].(string)] = p
	}
	props := []any{named["noThreeCounting"], named["noThree"], named["noThreeStaying"], named["neverThree"]}
	observe := func(property, reason string) map[string]any {
		c := map[string]any{"property": property, "stage": "exhaustive"}
		if reason != "" {
			c["co_violation"] = reason
		}
		return c
	}
	for _, tc := range []struct {
		name   string
		checks []any
		code   int
		want   map[string]string // Observed property to the start of its row: status and detail.
	}{
		{"an unlisted second violation", []any{observe("noThree", "")}, 1,
			map[string]string{"noThree": "FAIL unlisted violation: noThree was violated"}},
		{"the second violation listed", []any{observe("noThree", "a step of 3 reaches 3 from init"), observe("noThreeStaying", "staying could move")}, 0,
			map[string]string{"noThree": "PASS co-violation observed: a step of 3 reaches 3 from init: noThree was violated",
				"noThreeStaying": "PASS co-violation not observed: no violation of noThreeStaying found"}},
		{"another violation unlisted", []any{observe("noThree", "a step of 3 reaches 3 from init"), observe("neverThree", "")}, 1,
			map[string]string{"noThree": "PASS co-violation observed:", "neverThree": "FAIL unlisted violation: neverThree was violated"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fault := map[string]any{"name": "three-step", "patch": "tests/models/bounded/faults/three-step.patch", "violates": "noThreeCounting", "checks": tc.checks}
			root := boundedRoot(t, props, []any{fault})
			code, rows, _ := boundedRun(t, root, "--jobs", "1", "--stage", "exhaustive")
			if code != tc.code {
				t.Errorf("exit %d, want %d", code, tc.code)
			}
			observed := map[string]boundedResult{}
			primary := false
			for _, r := range rows {
				switch {
				case r.fault == "three-step" && r.property == "noThreeCounting":
					primary = r.status == "PASS" && strings.HasPrefix(r.detail, "caught: noThreeCounting was violated")
				case r.fault == "three-step":
					observed[r.property] = r
				}
			}
			if !primary || len(observed) != len(tc.checks) {
				t.Fatalf("primary caught %t, %d observation rows; want the primary caught and one row for each of %d observations: %+v", primary, len(observed), len(tc.checks), rows)
			}
			for property, want := range tc.want {
				if r := observed[property]; !strings.HasPrefix(r.status+" "+r.detail, want) {
					t.Errorf("%s: %s %s, want %q", property, r.status, r.detail, want)
				}
			}
			if r, ok := observed["noThreeStaying"]; ok && !strings.Contains(r.bounds, " init=inductiveInit step=stay") {
				t.Errorf("noThreeStaying's observation lost its selectors: %s", r.bounds)
			}
		})
	}
}

// boundedSpec is a manifest of the bounded fixture that a Java-gated test runs: its properties,
// faults and depths.
type boundedSpec struct {
	properties, faults []any
	depths             map[string]any
}

func (b boundedSpec) root(t *testing.T) string {
	t.Helper()
	if b.faults == nil {
		b.faults = []any{} // As the tests that plant no fault write it.
	}
	if b.depths == nil {
		return boundedRoot(t, b.properties, b.faults)
	}
	return boundedRootAt(t, b.properties, b.faults, b.depths)
}

func boundedNamed() map[string]any {
	named := map[string]any{}
	for _, p := range boundedProperties() {
		named[p.(map[string]any)["name"].(string)] = p
	}
	named["noOne"] = map[string]any{"name": "noOne", "kind": "hold", "stage": "exhaustive", "quint": map[string]any{"init": "inductiveInit"}}
	named["noThreeSampled"] = map[string]any{"name": "noThreeSampled", "kind": "hold"}
	return named
}

func boundedFault(name, patch, violates string, checks ...any) map[string]any {
	return map[string]any{"name": name, "patch": "tests/models/bounded/faults/" + patch + ".patch", "violates": violates, "checks": checks}
}

func boundedCheck(property, stage, reason string) map[string]any {
	c := map[string]any{"property": property, "stage": stage}
	if reason != "" {
		c["co_violation"] = reason
	}
	return c
}

// observationControls are faults of noThreeCounting whose observations decide nothing or show a
// disabled step is no counterexample: one in a source that does not parse, one with no time to
// run, one of noOne, whose unpatched check does not pass, and a permitted noThreeFromZero, whose
// step from inductiveInit is disabled outside 0.
func observationControls() boundedSpec {
	named := boundedNamed()
	late := boundedFault("three-step-late", "three-step", "noThreeCounting", boundedCheck("noThree", "exhaustive", ""))
	late["timeout"] = "1ms"
	return boundedSpec{
		properties: []any{named["noThreeCounting"], named["noThree"], named["noOne"], named["noThreeFromZero"]},
		faults: []any{
			boundedFault("malformed", "malformed", "noThreeCounting", boundedCheck("noThree", "exhaustive", "")),
			late,
			boundedFault("broken-baseline", "three-step", "noThreeCounting", boundedCheck("noOne", "exhaustive", "")),
			boundedFault("disabled-part", "three-step", "noThreeCounting", boundedCheck("noThreeFromZero", "exhaustive", "the patch might reach fromZero's start")),
		},
	}
}

// faultModuleObservation is a ci depth whose fault module decides three-step's primary detection,
// and an observation of noThreeSampled, which the step of 3 breaks, sampled in the patched tree.
func faultModuleObservation() boundedSpec {
	named := boundedNamed()
	return boundedSpec{
		properties: []any{named["noThree"], named["noThreeSampled"]},
		faults:     []any{boundedFault("three-step", "three-step", "noThree", boundedCheck("noThreeSampled", "simulate", ""))},
		depths: map[string]any{
			"ci": map[string]any{"limit": "5m", "simulate": map[string]any{"seed": "0x51a7", "samples": 100, "steps": 4},
				"faults": map[string]any{"main": "faults_ci.qnt", "module": "faults_ci"}},
			"deep": map[string]any{"simulate": map[string]any{"samples": 100, "steps": 4}, "exhaustive": boundedExhaustive},
		},
	}
}

// simulatedHitObservation is three-step judged by the simulator alone, with an exhaustive
// observation of neverThree, which the step of 3 breaks.
func simulatedHitObservation() boundedSpec {
	named := boundedNamed()
	fault := boundedFault("three-step", "three-step", "noThree", boundedCheck("neverThree", "exhaustive", ""))
	fault["stage"] = "simulate"
	simulate := map[string]any{"samples": 100, "steps": 4}
	return boundedSpec{
		properties: []any{named["noThree"], named["neverThree"]},
		faults:     []any{fault},
		depths: map[string]any{
			"ci":   map[string]any{"limit": "5m", "simulate": map[string]any{"seed": "0x51a7", "samples": 100, "steps": 4}, "exhaustive": boundedExhaustive},
			"deep": map[string]any{"simulate": simulate, "exhaustive": boundedExhaustive},
		},
	}
}

// observedRows are the rows of each fault's observations, by fault and observed property.
func observedRows(rows []boundedResult, primaries ...string) map[string]boundedResult {
	got := map[string]boundedResult{}
	for _, r := range rows {
		if r.fault != "" && !slices.Contains(primaries, r.property) {
			got[r.fault+" "+r.property] = r
		}
	}
	return got
}

// Observations through the real command that decide nothing never pass: a source that does not
// parse, a bound with no time to run and a property whose unpatched check fails each give no
// result; and a step disabled outside its start is no counterexample, so the permitted
// noThreeFromZero stays clean and says so.
func TestBoundedObservationsThatDecideNothingDoNotPass(t *testing.T) {
	boundedRequire(t)
	code, rows, _ := boundedRun(t, observationControls().root(t), "--jobs", "1", "--stage", "exhaustive")
	if code != 1 {
		t.Errorf("exit %d, want 1", code)
	}
	got := observedRows(rows, "noThreeCounting")
	want := map[string]string{
		"malformed noThree":             "NORESULT ",
		"three-step-late noThree":       "NORESULT timed out after 0.001s",
		"broken-baseline noOne":         "NORESULT unpatched noOne did not pass in exhaustive",
		"disabled-part noThreeFromZero": "PASS co-violation not observed: no violation of noThreeFromZero found",
	}
	if len(got) != len(want) {
		t.Fatalf("%d observation rows, want %d: %+v", len(got), len(want), rows)
	}
	for key, w := range want {
		if r := got[key]; !strings.HasPrefix(r.status+" "+r.detail, w) {
			t.Errorf("%s: %s %s, want %q", key, r.status, r.detail, w)
		}
	}
}

// Neither a fault module's witness nor the simulator's early hit decides a fault's observation: the
// observation still runs in the patched tree, and its unlisted violation fails the run.
func TestBoundedPrimaryHitsDoNotBypassAnObservation(t *testing.T) {
	boundedRequire(t)
	for name, tc := range map[string]struct {
		spec              boundedSpec
		primary, observed string
	}{
		"fault module witness": {faultModuleObservation(), "PASS caught: observed caught_three_step", "three-step noThreeSampled"},
		"simulated hit":        {simulatedHitObservation(), "PASS caught: noThree was violated", "three-step neverThree"},
	} {
		t.Run(name, func(t *testing.T) {
			code, rows, _ := boundedRun(t, tc.spec.root(t), "--jobs", "1")
			if code != 1 {
				t.Errorf("exit %d, want 1", code)
			}
			primary := slices.IndexFunc(rows, func(r boundedResult) bool { return r.fault == "three-step" && r.property == "noThree" })
			if primary < 0 || !strings.HasPrefix(rows[primary].status+" "+rows[primary].detail, tc.primary) {
				t.Fatalf("no primary row %q: %+v", tc.primary, rows)
			}
			got := observedRows(rows, "noThree")
			if r, ok := got[tc.observed]; len(got) != 1 || !ok || !strings.HasPrefix(r.status+" "+r.detail, "FAIL unlisted violation: ") {
				t.Fatalf("observation rows %+v, want %s to fail as an unlisted violation", got, tc.observed)
			}
		})
	}
}

// serverLog reads the run's standard error for each Apalache server that a bounded check starts,
// and reports its pid as the server accepts connections.
type serverLog struct {
	mu      sync.Mutex
	text    strings.Builder
	started chan int
}

var checkServer = regexp.MustCompile(`the Apalache server on localhost:[0-9]+ \(pid ([0-9]+)\) for \S+ accepts connections`)

func (l *serverLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	before := len(checkServer.FindAllString(l.text.String(), -1))
	l.text.Write(p)
	for _, m := range checkServer.FindAllStringSubmatch(l.text.String(), -1)[before:] {
		pid, _ := strconv.Atoi(m[1])
		select {
		case l.started <- pid:
		default:
		}
	}
	return len(p), nil
}

func (l *serverLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.text.String()
}

// processes watches /proc while a run lasts and records when each process was first and last
// seen, with its command line.
type processes struct {
	mu    sync.Mutex
	seen  map[int]*seenProcess
	stop  chan struct{}
	done  chan struct{}
	scans int
}

type seenProcess struct {
	cmdline     string
	first, last int
}

func watchProcesses(t *testing.T) *processes {
	t.Helper()
	p := &processes{seen: map[int]*seenProcess{}, stop: make(chan struct{}), done: make(chan struct{})}
	go func() {
		defer close(p.done)
		for {
			p.scan()
			select {
			case <-p.stop:
				return
			case <-time.After(5 * time.Millisecond):
			}
		}
	}()
	t.Cleanup(p.end)
	return p
}

func (p *processes) scan() {
	entries, _ := os.ReadDir("/proc")
	p.mu.Lock()
	defer p.mu.Unlock()
	p.scans++
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		s, ok := p.seen[pid]
		if ok {
			s.last = p.scans
			if strings.Contains(s.cmdline, "java") {
				continue
			}
		}
		// A launcher script execs its JVM in the same process, so its command line changes once.
		cmdline, err := os.ReadFile(filepath.Join("/proc", e.Name(), "cmdline"))
		if err != nil || len(cmdline) == 0 {
			continue
		}
		if !ok {
			s = &seenProcess{first: p.scans, last: p.scans}
			p.seen[pid] = s
		}
		s.cmdline = strings.ReplaceAll(string(cmdline), "\x00", " ")
	}
}

func (p *processes) end() {
	select {
	case <-p.stop:
	default:
		close(p.stop)
	}
	<-p.done
}

// tlcStarts are the scans at which each TLC JVM was first seen.
func (p *processes) tlcStarts() []int {
	p.mu.Lock()
	defer p.mu.Unlock()
	var firsts []int
	for _, s := range p.seen {
		if strings.Contains(s.cmdline, "tlc2.TLC") {
			firsts = append(firsts, s.first)
		}
	}
	return firsts
}

func (p *processes) process(pid int) (seenProcess, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	s, ok := p.seen[pid]
	if !ok {
		return seenProcess{}, false
	}
	return *s, true
}

func alive(pid int) bool {
	_, err := os.Stat(filepath.Join("/proc", strconv.Itoa(pid)))
	return err == nil
}

// At --jobs 1 an Apalache check and then a TLC check run one after the other: the check's own
// server, at the stage's heap, has exited before the TLC JVM starts, after a counterexample; and
// an interrupt during the check leaves no server behind. A server the watcher never saw is no
// evidence of either: the run is UNKNOWN, a failure.
func TestBoundedApalacheServerIsGoneBeforeTheTLCJVMStarts(t *testing.T) {
	boundedRequire(t)
	named := map[string]any{}
	for _, p := range boundedProperties() {
		named[p.(map[string]any)["name"].(string)] = p
	}
	t.Run("counterexample then TLC", func(t *testing.T) {
		root := boundedRoot(t, []any{named["noThreeInOneStep"], named["noThreeFromAnyStart"]}, []any{})
		log := &serverLog{started: make(chan int, 1)}
		watch := watchProcesses(t)
		var stdout bytes.Buffer
		code := execute(root, []string{"run", "bounded", "--depth", "ci", "--jobs", "1", "--stage", "exhaustive"}, &stdout, log)
		watch.end()
		t.Logf("exit %d\nstdout:\n%s\nstderr:\n%s", code, stdout.String(), log.String())
		if code != 0 {
			t.Fatalf("exit %d, want 0: the bounded counterexample and the TLC violation both expected", code)
		}
		var pid int
		select {
		case pid = <-log.started:
		default:
			t.Fatal("UNKNOWN: standard error names no server of a bounded check")
		}
		server, seen := watch.process(pid)
		starts := watch.tlcStarts()
		if !seen || len(starts) == 0 {
			t.Fatalf("UNKNOWN: the watcher saw the check's server %t and %d TLC JVMs", seen, len(starts))
		}
		if !strings.Contains(server.cmdline, "-Xmx1G") {
			t.Errorf("the check's server ran %q, want the stage's 1G heap", server.cmdline)
		}
		for _, first := range starts {
			if first <= server.last {
				t.Errorf("a TLC JVM was first seen at scan %d, while the check's server (pid %d) was still seen at scan %d", first, pid, server.last)
			}
		}
		if alive(pid) {
			t.Errorf("the check's server (pid %d) outlived the run", pid)
		}
	})
	t.Run("interrupted", func(t *testing.T) {
		root := boundedRoot(t, []any{named["noThreeCounting"]}, []any{})
		log := &serverLog{started: make(chan int, 1)}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		pids := make(chan int, 1)
		go func() {
			select {
			case pid := <-log.started:
				pids <- pid
				cancel()
			case <-ctx.Done():
			}
		}()
		var stdout bytes.Buffer
		code := executeContext(ctx, root, []string{"run", "bounded", "--depth", "ci", "--jobs", "1", "--stage", "exhaustive"}, &stdout, log)
		t.Logf("exit %d\nstdout:\n%s\nstderr:\n%s", code, stdout.String(), log.String())
		var pid int
		select {
		case pid = <-pids:
		default:
			t.Fatal("UNKNOWN: the run ended before the check's server accepted a connection")
		}
		if code != 1 || !strings.Contains(stdout.String(), "interrupted") {
			t.Errorf("exit %d, want the interrupted run's 1", code)
		}
		if alive(pid) {
			t.Errorf("the check's server (pid %d) outlived the interrupt", pid)
		}
		if want := fmt.Sprintf("(pid %d) for noThreeCounting stopped", pid); !strings.Contains(log.String(), want) {
			t.Errorf("standard error does not say %q", want)
		}
	})
}

// continuedGrid is the grid of two counters as the one deep row holds:grid.qnt:grid, at a bound
// that its two runs share.
func continuedGrid() boundedSpec {
	return boundedSpec{
		properties: []any{map[string]any{"name": "inGrid", "kind": "hold", "stage": "exhaustive", "depths": []any{"deep"},
			"quint": map[string]any{"main": "grid.qnt", "module": "grid"}}},
		depths: map[string]any{"ci": map[string]any{"limit": "5m", "exhaustive": boundedExhaustive},
			"deep": map[string]any{"exhaustive": map[string]any{"workers": 1, "heap": "2G", "timeout": "3600s"}}},
	}
}

var tlcStatesBound = regexp.MustCompile(`(?:^|; )states=([0-9]+);`)

// statesOf is the distinct states a TLC row reports.
func statesOf(t *testing.T, r boundedResult, line string) uint64 {
	t.Helper()
	m := tlcStatesBound.FindStringSubmatch(line)
	if m == nil {
		t.Fatalf("no states= in the row of %s: %s", r.property, line)
	}
	n, err := strconv.ParseUint(m[1], 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// The pinned TLC's recovered run in model-mw-gojava-44n92.log (2026-12-06, lines 1531-1559)
// reported 25,010,002 states for this 25,010,001-state grid. Accept that measured excess of one,
// not arbitrary overcounts, and still reject missing grid states or regression from a checkpoint.
func continuedGridCovered(states, checkpointed uint64) bool {
	const grid = 5001 * 5001
	return states >= grid && states <= grid+1 && states >= checkpointed
}

func TestContinuedGridCoverageCount(t *testing.T) {
	const grid = 5001 * 5001
	for _, tt := range []struct {
		states, checkpointed uint64
		want                 bool
	}{
		{grid, 2640387, true},
		{grid + 1, 2640387, true},
		{grid - 1, 2640387, false},
		{grid, grid + 1, false},
		{grid + 2, 2640387, false},
	} {
		if got := continuedGridCovered(tt.states, tt.checkpointed); got != tt.want {
			t.Errorf("states=%d checkpoint=%d: covered=%t, want %t", tt.states, tt.checkpointed, got, tt.want)
		}
	}
}

// A row's TLC run continues from its checkpoint across Jobs through the real command and TLC: the
// first run checkpoints a minute in, copies the checkpoint to --checkpoint-dir, and stops at its
// Job's own time with no result, naming the continuation; a second run with the same directory
// recovers the checkpoint (-recover) and reaches the verdict a whole run reaches, with no fewer
// distinct states than the first run had at its checkpoint. The grid takes minutes of TLC, so the
// test does too.
func TestBoundedTLCRunContinuesFromItsCheckpointInASecondRun(t *testing.T) {
	boundedRequire(t)
	root, store := continuedGrid().root(t), t.TempDir()
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	sha := strings.Repeat("e", 40)
	stubGit(t, "if [ \"$*\" = 'rev-parse HEAD' ]; then echo "+sha+"; else exec \""+git+"\" \"$@\"; fi\n")
	const row = "holds:grid.qnt:grid"
	run := func(more ...string) (int, boundedResult, string, string) {
		t.Helper()
		var stdout, stderr bytes.Buffer
		args := append([]string{"run", "bounded", "--depth", "deep", "--row", row, "--checkpoint-dir", store, "--checkpoint-minutes", "1"}, more...)
		code := execute(root, args, &stdout, &stderr)
		t.Logf("exit %d\nstdout:\n%s\nstderr:\n%s", code, stdout.String(), stderr.String())
		rows := boundedRow.FindAllStringSubmatch(stdout.String(), -1)
		lines := regexp.MustCompile(`(?m)^(?:PASS|FAIL|NORESULT|NOTRUN) bounded inGrid exhaustive: .*$`).FindAllString(stdout.String(), -1)
		if len(rows) != 1 || len(lines) != 1 {
			t.Fatalf("rows %q", rows)
		}
		m := rows[0]
		return code, boundedResult{m[1], m[2], m[3], m[4], m[5], m[6], m[7]}, lines[0], stderr.String()
	}
	// The run's own time is its deadline less a minute: TLC starts in seconds, checkpoints a minute
	// in, and is stopped some 40 seconds after.
	code, first, line, _ := run("--deadline", strconv.FormatInt(time.Now().Add(160*time.Second).Unix(), 10))
	if code != 1 || first.status != "NORESULT" || !strings.HasPrefix(first.detail, "reached the build Job's own time; row "+row+" continues in its next Job") {
		t.Fatalf("first run: exit %d, %+v; the grid must outlast the first run's own time", code, first)
	}
	stopped := statesOf(t, first, line)
	records, _ := filepath.Glob(filepath.Join(store, "checks", "*", "checkpoint.json"))
	if len(records) != 1 {
		t.Fatalf("checkpoint records %q: TLC completed no checkpoint before the run's own time", records)
	}
	data, err := os.ReadFile(records[0])
	if err != nil {
		t.Fatal(err)
	}
	var record struct {
		Run    string
		States *uint64
	}
	if err := json.Unmarshal(data, &record); err != nil || record.Run == "" || record.States != nil && *record.States > stopped {
		t.Fatalf("checkpoint record %s (%v), with the run stopped at %d states", data, err, stopped)
	}
	// Prefer TLC's Progress count immediately after the checkpoint completed; if it printed none,
	// the record keeps its earlier conservative count, or the stopped run's count bounds it here.
	checkpointed := stopped
	if record.States != nil {
		checkpointed = *record.States
	}
	code, second, line, stderr := run()
	if code != 0 || second.status != "PASS" || second.detail != "no violation of inGrid found" || !strings.Contains(stderr, "recovers its checkpoint of") ||
		!strings.Contains(stderr, "TLC: Recovery completed.") {
		t.Fatalf("second run: exit %d, %+v", code, second)
	}
	if states := statesOf(t, second, line); !continuedGridCovered(states, checkpointed) {
		t.Fatalf("the recovered run found %d distinct states, want every state of the grid and no fewer than the checkpoint's %d", states, checkpointed)
	}
}
