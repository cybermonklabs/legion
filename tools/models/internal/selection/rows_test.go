package selection

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/sjawhar/legion/tools/models/internal/manifest"
)

const rowsSource = "module lock {\n  var x: int\n  action init = x' = 0\n  action step = x' = x\n  invariant mutex = true\n  invariant guard = true\n  temporal live = always(mutex)\n}\n"

// rowsCatalog is a validated model with a group of two holds and a temporal property, whose fault
// observes one of the holds in simulate.
func rowsCatalog(t *testing.T) (string, []manifest.Model) {
	t.Helper()
	root := t.TempDir()
	write := func(name, data string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(filepath.Join(root, name)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, name), []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("model/README.md", "")
	write("model/lock.qnt", rowsSource)
	write("model/fault.patch", "--- a/model/lock.qnt\n+++ b/model/lock.qnt\n@@ -4,3 +4,3 @@\n   action step = x' = x\n-  invariant mutex = true\n+  invariant mutex = false\n   invariant guard = true\n")
	exhaustive := map[string]any{"workers": 1, "heap": "1G"}
	data, err := json.Marshal(map[string]any{"schema": 1, "models": []any{map[string]any{
		"id": "lock", "kind": "quint", "protocol": "A lock.", "owner": "DEMO-1", "dir": "model", "code": []any{},
		"quint": map[string]any{"main": "lock.qnt", "module": "lock", "tests": []any{}},
		"properties": []any{map[string]any{"name": "mutex", "kind": "hold"}, map[string]any{"name": "guard", "kind": "hold"},
			map[string]any{"name": "live", "kind": "hold", "temporal": true}},
		"faults": []any{map[string]any{"name": "planted", "patch": "model/fault.patch", "violates": "live",
			"checks": []any{map[string]any{"property": "guard", "stage": "simulate"}}}},
		"inputs": []any{},
		"depths": map[string]any{
			"ci":   map[string]any{"limit": "5m", "simulate": map[string]any{"seed": "1", "samples": 1, "steps": 1}, "exhaustive": exhaustive},
			"deep": map[string]any{"simulate": map[string]any{"samples": 1, "steps": 1}, "exhaustive": exhaustive},
		},
	}}})
	if err != nil {
		t.Fatal(err)
	}
	write(manifest.Path, string(data))
	catalog, err := manifest.Load(t.Context(), root)
	if err != nil {
		t.Fatal(err)
	}
	return root, catalog.Models()
}

// --row runs one row: its own checks in exhaustive, each baseline an observation of its faults
// reads in that observation's stage, and its faults in exhaustive, in the row's stages, which a
// --stage narrows.
func TestRunRowSelectsTheRowsChecksInTheirStages(t *testing.T) {
	root, models := rowsCatalog(t)
	for _, tc := range []struct {
		stages, want []string
	}{
		{nil, []string{"simulate", "exhaustive"}},
		{[]string{"exhaustive"}, []string{"exhaustive"}},
	} {
		got, err := Select(t.Context(), root, models, Options{Models: []string{"lock"}, Depth: "deep", Row: "live", Stages: tc.stages, Jobs: 1}, nil, io.Discard)
		if err != nil || len(got) != 1 {
			t.Fatalf("%v: %+v (%v)", tc.stages, got, err)
		}
		var props []string
		for _, p := range got[0].Properties {
			props = append(props, p.Name+":"+p.Stage)
		}
		if !slices.Equal(got[0].Stages, tc.want) || !slices.Equal(props, []string{"guard:simulate", "live:exhaustive"}) ||
			len(got[0].Faults) != 1 || got[0].Faults[0].Name != "planted" || got[0].Faults[0].Stage != "exhaustive" {
			t.Errorf("%v: stages %v properties %v faults %+v", tc.stages, got[0].Stages, props, got[0].Faults)
		}
	}
}

func TestRunRowRefusals(t *testing.T) {
	root, models := rowsCatalog(t)
	for _, tc := range []struct {
		name, want string
		o          Options
	}{
		{"two models", "run: --row needs one model, named by its ID", Options{Models: []string{"lock", "lock"}, Row: "live", Depth: "deep"}},
		{"with a leg", "run: --row and --leg each choose the run's checks; name one", Options{Models: []string{"lock"}, Row: "live", Leg: "quint", Depth: "deep"}},
		{"with a property", "run: --row runs the properties the row names; leave out --property", Options{Models: []string{"lock"}, Row: "live", Properties: []string{"live"}, Depth: "deep"}},
		{"unknown row", "run: lock has no row mutex at deep; its rows there: holds:lock.qnt:lock, live", Options{Models: []string{"lock"}, Row: "mutex", Depth: "deep"}},
		{"no stage left", "run: row live runs in simulate and exhaustive, which --stage leaves out", Options{Models: []string{"lock"}, Row: "live", Stages: []string{"typecheck"}, Depth: "deep"}},
	} {
		tc.o.Jobs = 1
		if _, err := Select(t.Context(), root, models, tc.o, nil, io.Discard); err == nil || err.Error() != tc.want {
			t.Errorf("%s: %v, want %q", tc.name, err, tc.want)
		}
	}
}
