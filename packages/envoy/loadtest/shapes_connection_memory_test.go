package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The run with the split gives 200 MiB for a shared session and 60 for one of the other pools. The other
// run's 110 shared and 50 other sessions would then hold 25,000 MiB, of which it freed 20,000.
func TestShapesReportPostsTheSessionsMemoryAndMovesNoVerdict(t *testing.T) {
	hour := func(shared, leases int, drop, each float64) map[string]any {
		return map[string]any{"group": "shared", "at": "2026-12-01T17:00:05Z", "sessions": shared + leases,
			"pools": map[string]int{"shared": shared, "dispatch-leases": leases}, "drop_mib": drop, "mib": each,
			"file_cache": map[string]any{"at": "2026-12-01T16:59:30Z", "gib": 41.5, "share": 0.2}}
	}
	split := map[string]any{"group": "shared", "shared_ended": 100, "shared_fresh": 8, "other_sessions": 40, "sessions": 140,
		"shared_mib": 200.0, "shared_mib_at_most": 204.8, "other_mib": 60.0, "mib": 160.0}
	runs := func(files bool) []testRun {
		a, b, c := shared("a", 3000, passingLines()), shared("b", 4000, passingLines()), shared("c", 5000, passingLines())
		d, e := shared("d", 6000, passingLines()), shared("e", 7000, passingLines())
		if files {
			a.files = map[string]any{"connection-memory.json": map[string]any{"huge_pages": map[string]any{"status": "off"}, "hour": hour(100, 40, 22400, 160), "split": split}}
			b.files = map[string]any{"connection-memory.json": map[string]any{"huge_pages": map[string]any{"status": "on"}, "hour": hour(110, 50, 20000, 125)}}
			c.files = map[string]any{"connection-memory.json": map[string]any{"huge_pages": map[string]any{"error": "no such setting"}, "hour": map[string]any{"group": "unnamed", "at": "2026-12-01T17:00:05Z", "sessions": 9,
				"pools": map[string]int{"unnamed": 9}, "why": "no sample lies 5 s inside stopped", "file_cache_why": "no sample in the window's last 2 minutes"}}}
			d.files = map[string]any{"connection-memory-states.json": map[string]any{"huge_pages": map[string]any{"status": "on"}, "states": []any{}}}
		}
		return []testRun{a, b, c, d, e}
	}
	verdicts := func(sum shapesSummary) string {
		for i := range sum.Shapes {
			for k := range sum.Shapes[i].Runs {
				sum.Shapes[i].Runs[k].Dir = ""
			}
		}
		b, err := json.Marshal(struct{ Named, Shapes, Cases, Stopped any }{sum.Named, sum.Shapes, sum.Cases, sum.CampaignStopped})
		if err != nil {
			t.Fatal(err)
		}
		var v map[string]any
		if err := json.Unmarshal(b, &v); err != nil {
			t.Fatal(err)
		}
		for _, s := range v["Shapes"].([]any) {
			for _, r := range s.(map[string]any)["runs"].([]any) {
				delete(r.(map[string]any), "connection_memory")
			}
		}
		if b, err = json.Marshal(v); err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	root := t.TempDir()
	with, withErr := runShapesReportIn(t, root, nil, runs(true)...)
	without, withoutErr := runShapesReportOn(t, runs(false)...)
	if got, want := verdicts(with), verdicts(without); got != want || (withErr == nil) != (withoutErr == nil) {
		t.Errorf("the sessions' memory changed the report's verdicts:\n%s\nwant\n%s", got, want)
	}
	md, err := os.ReadFile(filepath.Join(root, "out", shapesReportMarkdownFile))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"| 140 | dispatch-leases 40, shared 100 | 160 | off | 41.5 (0.20) | 22400 of 22400 (1.00) | - |",
		"| 160 | dispatch-leases 50, shared 110 | 125 | on | 41.5 (0.20) | 25000 of 20000 (1.25) | - |",
		"| 9 | unnamed 9 | - | - | - | - | no sample lies 5 s inside stopped; no sample in the window's last 2 minutes; huge_pages_status unread: no such setting |",
		"| - | - | - | on | - | - | the run holds no connection-memory.json |",
		"| - | - | - | - | - | - | the run holds no connection-memory.json; huge_pages_status unread: the run recorded none |",
		"| shared 100 | 200 | 205 | 8 | 40 | 60 | 160 | - |",
	} {
		if !strings.Contains(string(md), want) {
			t.Errorf("%s posts no row %q:\n%s", shapesReportMarkdownFile, want, md)
		}
	}
	b, err := os.ReadFile(filepath.Join(root, "out", shapesReportFile))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"connection_memory"`) || !strings.Contains(string(b), `"split_of_drop": 1.25`) {
		t.Errorf("%s carries no session memory with what the split gives of the drop", shapesReportFile)
	}
}

func TestShapesReportGoesOnPastAnUnreadableSessionMemory(t *testing.T) {
	r := shared("a", 3000, passingLines())
	r.files = map[string]any{"connection-memory.json": "not an object"}
	root := t.TempDir()
	sum, _ := runShapesReportIn(t, root, nil, r)
	if run := shapeNamed(t, sum, "a").Runs[0]; !run.Passes || !run.Counted {
		t.Errorf("a run whose connection-memory.json does not read passes %t and counts %t, want both", run.Passes, run.Counted)
	}
	md, err := os.ReadFile(filepath.Join(root, "out", shapesReportMarkdownFile))
	if err != nil || !strings.Contains(string(md), "is not a connection-memory output") {
		t.Errorf("%s does not say why the run's session memory is missing (%v):\n%s", shapesReportMarkdownFile, err, md)
	}
}
