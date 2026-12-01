package prepush

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/sjawhar/legion/tools/quality/internal/run"
)

// censusKey names a step of a tree recorded before the markers in the overlay census: its file,
// its job and the hash of what it runs (its uses:, else its script).
func censusKey(s *run.Step) string {
	what := s.Run
	if s.Uses != "" {
		what = "uses:" + s.Uses
	}
	sum := sha256.Sum256([]byte(what))
	return s.File + "|" + s.Job + "|" + hex.EncodeToString(sum[:8])
}

// TestOverlayCensusDump lists, for each tree under QUALITY_PARITY_CENSUS_TREES (each a directory
// holding a recorded tree's .github), every step no marked step matches, of the pull request's
// workflows and of the pull_request_target ones, once each by its census key, into
// QUALITY_PARITY_CENSUS_OUT as JSON lines: the rows the overlay census classifies.
func TestOverlayCensusDump(t *testing.T) {
	trees, out := os.Getenv("QUALITY_PARITY_CENSUS_TREES"), os.Getenv("QUALITY_PARITY_CENSUS_OUT")
	if trees == "" || out == "" {
		t.Skip("set QUALITY_PARITY_CENSUS_TREES and QUALITY_PARITY_CENSUS_OUT")
	}
	marked, err := Load(context.Background(), repoRoot(t))
	if err != nil {
		t.Fatal(err)
	}
	markedTarget, err := LoadTarget(context.Background(), repoRoot(t))
	if err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(trees)
	if err != nil {
		t.Fatal(err)
	}
	type row struct {
		Key, File, Job, Name, Uses, Run string
		With                            map[string]string
		Trees                           []string
	}
	rows := map[string]*row{}
	for _, e := range entries {
		for _, o := range []struct {
			marked run.CIPlan
			loader func(run.CIPlan, *[]string) func(context.Context, string) (run.CIPlan, error)
		}{{marked, overlayLoader}, {markedTarget, overlayTargetLoader}} {
			var unclassified []string
			plan, err := o.loader(o.marked, &unclassified)(context.Background(), filepath.Join(trees, e.Name()))
			if err != nil {
				t.Errorf("%s: %v", e.Name(), err)
				continue
			}
			for _, s := range plan.Steps {
				if !slices.Contains(unclassified, s.Identity) {
					continue
				}
				k := censusKey(s)
				if rows[k] == nil {
					rows[k] = &row{Key: k, File: s.File, Job: s.Job, Name: s.Name, Uses: s.Uses, Run: s.Run, With: s.With}
				}
				rows[k].Trees = append(rows[k].Trees, e.Name())
			}
		}
	}
	f, err := os.Create(out)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	for _, k := range slices.Sorted(func(yield func(string) bool) {
		for k := range rows {
			if !yield(k) {
				return
			}
		}
	}) {
		line, _ := json.Marshal(rows[k])
		f.Write(append(line, '\n'))
	}
	t.Logf("%d distinct unmatched steps over %d trees", len(rows), len(entries))
	// The marked steps, each with its class and line, which a census row rests on.
	if path := os.Getenv("QUALITY_PARITY_CENSUS_MARKED"); path != "" {
		g, err := os.Create(path)
		if err != nil {
			t.Fatal(err)
		}
		defer g.Close()
		for _, s := range marked.Steps {
			line, _ := json.Marshal(map[string]any{"File": s.File, "Line": s.Line, "Job": s.Job, "Name": s.Name, "Uses": s.Uses, "Run": s.Run, "Class": string(s.Marker.Class), "Reason": s.Marker.Reason})
			g.Write(append(line, '\n'))
		}
	}
}
