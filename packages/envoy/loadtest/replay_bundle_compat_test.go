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

// oldShapeBundle is a bundle replay-fetch wrote at 4a5720f4 with its raw cache (testdata/bundle-4a5720f4/README.md).
const oldShapeBundle = "testdata/bundle-4a5720f4"

// A bundle replay-fetch wrote at 4a5720f4 still reads, and this build reconstructs the same bundle
// from its raw cache: the same counts, window, roster and texts; a state that holds every value the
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
	// This build reads a cached version only as <n>.document.json, since a <n>.json may hold a
	// stored file's bytes (docText); every version the fixture caches is a document's, so the copy
	// names each as this build would have.
	cached, err := filepath.Glob(filepath.Join(out, bundleRawDir, "versions", "*", "*.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range cached {
		if err := os.Rename(path, strings.TrimSuffix(path, ".json")+".document.json"); err != nil {
			t.Fatal(err)
		}
	}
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

	// The old shape decodes into the server's types with what the replay reads of it: the plan
	// either bundle gives is the same plan.
	o := rpOptions()
	o.to = old.Meta.Until.Sub(old.Meta.At) + time.Minute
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

func rpOptions() replayOptions {
	mix, _ := parseReadMix(defaultReplayReadMix)
	return replayOptions{rate: 1, reads: 0, mix: mix, uploads: 0, from: 0, to: 39 * time.Minute, roster: 5, rngSeed: 1}
}

// bundleFileNames is every key of the maps, each once.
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

// carries names, by path, each value of want that got does not hold: every key of an object of
// want with its value (null standing for absent), every element of an array in order. got may hold
// more. Two values a bundle of 4a5720f4 kept under its own names are read where the server's ask
// keeps them (replayAsk.UnmarshalJSON): block_artifact_id as block_artifact.id, and a
// resolution's by as its actor.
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
