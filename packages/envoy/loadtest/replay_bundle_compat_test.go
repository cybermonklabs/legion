package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

const oldShapeBundle = "testdata/bundle-4a5720f4"

// A bundle replay-fetch wrote at 4a5720f4 still reads, and this build reconstructs the same bundle
// from its raw cache, its rows put in the lists of /api/v2: the same counts, window, roster and texts; a state that holds every value the
// old one holds (the server's types carry more of each answer); and the same replay plan from
// either.
func TestABundleOfTheOldShapeStillDecodes(t *testing.T) {
	t.Parallel()
	old, err := readBundle(oldShapeBundle)
	if err != nil {
		t.Fatalf("the bundle of 4a5720f4 does not read: %v", err)
	}
	if len(old.State.Issues) != 5 || len(old.Window) != 10 {
		t.Fatalf("the fixture holds %d issues and %d window events, want 5 and 10", len(old.State.Issues), len(old.Window))
	}

	out := t.TempDir()
	if err := os.CopyFS(filepath.Join(out, bundleRawDir), os.DirFS(filepath.Join(oldShapeBundle, bundleRawDir))); err != nil {
		t.Fatal(err)
	}
	cached, err := filepath.Glob(filepath.Join(out, bundleRawDir, "versions", "*", "*.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range cached {
		if err := os.Rename(path, strings.TrimSuffix(path, ".json")+".document.json"); err != nil {
			t.Fatal(err)
		}
	}
	listRawAnswersAsV2(t, filepath.Join(out, bundleRawDir))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("the reconstruction asked for %s, which the fixture's cache holds", r.URL.Path)
		http.Error(w, "no", http.StatusNotFound)
	}))
	t.Cleanup(srv.Close)
	f := &replayFetcher{api: newAPI(srv.URL, "token", 1), raw: filepath.Join(out, bundleRawDir), conc: 1, lg: newLogger("replay-fetch", io.Discard)}
	if _, err := f.run(context.Background(), old.Meta.Project, old.Meta.At, old.Meta.Until, out, nil); err != nil {
		t.Fatalf("reconstruct: %v", err)
	}
	nu, err := readBundle(out)
	if err != nil {
		t.Fatalf("the reconstruction does not read: %v", err)
	}

	if !reflect.DeepEqual(nu.Meta.Counts, old.Meta.Counts) {
		got, _ := json.Marshal(nu.Meta.Counts)
		want, _ := json.Marshal(old.Meta.Counts)
		t.Errorf("counts\n%s\nwant 4a5720f4's\n%s", got, want)
	}
	if !reflect.DeepEqual(nu.Meta.CreatedSpecs, old.Meta.CreatedSpecs) {
		t.Errorf("created specs %v, want 4a5720f4's %v", nu.Meta.CreatedSpecs, old.Meta.CreatedSpecs)
	}
	for _, name := range slices.Sorted(bundleFileNames(old.Meta.Files, nu.Meta.Files)) {
		if name == bundleStateFile {
			continue
		}
		if nu.Meta.Files[name] != old.Meta.Files[name] {
			t.Errorf("%s differs from 4a5720f4's", name)
		}
	}

	oldState, err := os.ReadFile(filepath.Join(oldShapeBundle, bundleStateFile))
	if err != nil {
		t.Fatal(err)
	}
	newState, err := os.ReadFile(filepath.Join(out, bundleStateFile))
	if err != nil {
		t.Fatal(err)
	}
	var want, got any
	if err := json.Unmarshal(oldState, &want); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(newState, &got); err != nil {
		t.Fatal(err)
	}
	for _, miss := range carries("state", want, got) {
		t.Error(miss)
	}

	mix, err := parseReadMix(defaultReplayReadMix)
	if err != nil {
		t.Fatal(err)
	}
	o := replayOptions{rate: 1, mix: mix, to: old.Meta.Until.Sub(old.Meta.At) + time.Minute, roster: 5, rngSeed: 1}
	fromOld, err := planReplay(old, o)
	if err != nil {
		t.Fatalf("plan the bundle of 4a5720f4: %v", err)
	}
	fromNew, err := planReplay(nu, o)
	if err != nil {
		t.Fatalf("plan the reconstruction: %v", err)
	}
	oldPlan, _ := json.Marshal(fromOld)
	newPlan, _ := json.Marshal(fromNew)
	if !bytes.Equal(oldPlan, newPlan) {
		t.Errorf("the plan of the reconstruction differs from the plan of 4a5720f4's bundle:\n%s\nwant\n%s", newPlan, oldPlan)
	}
	if len(fromOld.Actions) == 0 {
		t.Error("the plan holds no action, so the comparison compared nothing")
	}
}

func listRawAnswersAsV2(t *testing.T, raw string) {
	t.Helper()
	files := func(pattern string) []string {
		t.Helper()
		paths, err := filepath.Glob(filepath.Join(raw, pattern))
		if err != nil || len(paths) == 0 {
			t.Fatalf("the fixture's cache holds no %s (%v)", pattern, err)
		}
		return paths
	}
	read := func(path string, v any) []byte {
		t.Helper()
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(b, v); err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		return b
	}
	write := func(path, format string, args ...any) {
		t.Helper()
		if err := os.WriteFile(path, fmt.Appendf(nil, format, args...), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	const list = `{"items":%s,"total":%d}`
	latest := map[string]int{}
	for _, path := range files("artifacts/*.json") {
		var documents []struct {
			ID       string          `json:"id"`
			Versions json.RawMessage `json:"versions"`
		}
		read(path, &documents)
		for _, d := range documents {
			var versions []servedVersion
			if err := json.Unmarshal(d.Versions, &versions); err != nil {
				t.Fatal(err)
			}
			dir := filepath.Join(raw, "versions", d.ID)
			if err := os.MkdirAll(dir, 0o750); err != nil {
				t.Fatal(err)
			}
			write(filepath.Join(dir, "list.json"), list, d.Versions, len(versions))
			for _, v := range versions {
				latest[d.ID] = max(latest[d.ID], v.Number)
			}
		}
	}
	for _, path := range slices.Concat(files("issues.json"), files("artifacts/*.json"), files("events/*/*.json")) {
		var rows []json.RawMessage
		answer := read(path, &rows)
		write(path, list, answer, len(rows))
	}
	for _, path := range files("blocks/*.json") {
		var blocks []json.RawMessage
		answer := read(path, &blocks)
		write(path, `{"kind":"doc","latest_version":%d,"blocks":%s}`, latest[strings.TrimSuffix(filepath.Base(path), ".json")], answer)
	}
}

func bundleFileNames(maps ...map[string]string) func(func(string) bool) {
	return func(yield func(string) bool) {
		seen := map[string]bool{}
		for _, m := range maps {
			for k := range m {
				if !seen[k] && !yield(k) {
					return
				}
				seen[k] = true
			}
		}
	}
}

func carries(path string, want, got any) []string {
	switch w := want.(type) {
	case map[string]any:
		g, ok := got.(map[string]any)
		if !ok {
			return []string{fmt.Sprintf("%s: %v, want an object", path, got)}
		}
		var misses []string
		for k, v := range w {
			value, at := g[k], path+"."+k
			switch {
			case k == "block_artifact_id":
				if block, ok := g["block_artifact"].(map[string]any); ok {
					value = block["id"]
				}
				at = path + ".block_artifact.id"
			case k == "by" && strings.HasSuffix(path, ".resolution"):
				value, at = g["actor"], path+".actor"
			}
			if v == nil && value == nil {
				continue
			}
			misses = append(misses, carries(at, v, value)...)
		}
		slices.Sort(misses)
		return misses
	case []any:
		g, ok := got.([]any)
		if !ok || len(g) != len(w) {
			return []string{fmt.Sprintf("%s: %d elements, want %d", path, len(g), len(w))}
		}
		var misses []string
		for i := range w {
			misses = append(misses, carries(fmt.Sprintf("%s[%d]", path, i), w[i], g[i])...)
		}
		return misses
	default:
		if !reflect.DeepEqual(want, got) {
			return []string{fmt.Sprintf("%s: %v, want %v", path, got, want)}
		}
		return nil
	}
}
