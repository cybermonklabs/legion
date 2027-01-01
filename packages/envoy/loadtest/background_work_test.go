package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestTheReportGivesEachLoopsWorkBesideProductionsHour(t *testing.T) {
	t.Parallel()
	taken := func(n int64) *int64 { return &n }
	defs := []backgroundLoopDef{
		{name: "busy loop", tables: []string{"queue", "results"}},
		{name: "idle loop", tables: []string{"marks"}},
		{name: "new loop", tables: []string{"unknown_in_production"}},
		{name: "bus loop"},
		{name: "silent loop"},
	}
	at := time.Date(2026, 12, 29, 0, 0, 0, 0, time.UTC)
	production := &productionTables{From: at, To: at.Add(2 * time.Hour), Tables: map[string]pgTableWrites{
		"queue": {Inserted: 100, Deleted: 100}, "marks": {Updated: 400},
	}}
	bg := reportBackground{
		Start: &backgroundFile{Loops: []backgroundLoop{{Loop: "bus loop", Taken: taken(40)}, {Loop: "silent loop"}}},
		End:   &backgroundFile{Loops: []backgroundLoop{{Loop: "bus loop", Taken: taken(1040)}, {Loop: "silent loop"}}},
	}
	window := &pgWritesWindow{Tables: map[string]pgTableWrites{
		"queue": {Inserted: 300, Deleted: 250}, "results": {Updated: 50}, "marks": {Updated: 900}, "unknown_in_production": {Inserted: 7},
	}}
	bg.Work = backgroundWorkOf(defs, bg, window, 1800, production)
	var b strings.Builder
	renderBackgroundWorkMarkdown(&b, bg.Work)
	for _, want := range []string{
		"| busy loop | 300 | 50 | 250 | 1200 | 100 | 12.0 |",
		"| idle loop | 0 | 900 | 0 | 1800 | 200 | 9.0 |",
		"| new loop | 7 | 0 | 0 | 14 | 0 | — |",
		"Production's rows are those of 2026-12-29T00:00:00Z to 2026-12-29T02:00:00Z.",
		"Less than 10 times production's work: idle loop.",
		"took from the bus, from the count at the window's start to the one at its end: bus loop 1000.",
		"Neither rows nor messages measure: silent loop.",
	} {
		if !strings.Contains(b.String(), want) {
			t.Errorf("the section does not hold %q:\n%s", want, b.String())
		}
	}

	b.Reset()
	renderBackgroundWorkMarkdown(&b, backgroundWorkOf(defs, bg, window, 1800, nil))
	if got := b.String(); !strings.Contains(got, "no -production-tables") || strings.Contains(got, "Less than") {
		t.Errorf("a run without production's rows judges its loops:\n%s", got)
	}
	b.Reset()
	renderBackgroundWorkMarkdown(&b, backgroundWorkOf(defs, bg, &pgWritesWindow{}, 1800, production))
	if got := b.String(); !strings.Contains(got, "Not measured") {
		t.Errorf("a window without rows by table gives:\n%s", got)
	}
}

func TestProductionsTablesAreRefusedWhereTheyCannotBeAnHour(t *testing.T) {
	t.Parallel()
	for body, why := range map[string]string{
		`{"from":"2026-12-29T00:00:00Z","to":"2026-12-29T00:00:00Z","tables":{"events":{"inserted":1}}}`:            "no time after its start",
		`{"from":"2026-12-29T00:00:00Z","to":"2026-12-29T01:00:00Z","tables":{}}`:                                   "no table",
		`{"from":"2026-12-29T00:00:00Z","to":"2026-12-29T01:00:00Z","tables":{"events":{"deleted":-1}}}`:            "below 0",
		`{"from":"2026-12-29T00:00:00Z","to":"2026-12-29T01:00:00Z","tables":{"events":{"rows":1}}}`:                "is no reading",
		`{"from":"2026-12-29T00:00:00Z","to":"2026-12-29T01:00:00Z","tables":{"events":{"inserted":1}}} {"from":1}`: "more than one",
	} {
		file := filepath.Join(t.TempDir(), "tables.json")
		if err := os.WriteFile(file, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := readProductionTables(file); err == nil || !strings.Contains(err.Error(), why) {
			t.Errorf("%s gives %v, want a refusal that says %q", body, err, why)
		}
	}
	if p, err := readProductionTables(""); p != nil || err != nil {
		t.Errorf("no file gives %v, %v", p, err)
	}
}
