package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestShapesReportPostsEachRunsTablesBeforeTheLoadAndMovesNoVerdict(t *testing.T) {
	filled, partly, older, empty := shared("a", 3000, passingLines()), shared("b", 4000, passingLines()), shared("c", 5000, passingLines()), shared("d", 6000, passingLines())
	filled.files = map[string]any{"start-tables.json": map[string]any{"at": "2027-01-06T12:30:00Z",
		"worker_start":             map[string]any{"table": true, "most": 500, "first_rows": 812, "rows": 0, "reached_at": "2027-01-06T12:01:12Z", "since_worker_start_s": 72},
		"search_items_unwritten":   map[string]any{"table": true, "most": 500, "first_rows": 31, "rows": 31, "reached_at": "2027-01-06T12:30:00Z"},
		"document_scope_questions": map[string]any{"table": true, "documents": 900, "with_row": 900},
		"search_read":              map[string]any{"expected": true, "left_out": "long texts: 16384 of 24576 bytes, no room in memory"}}}
	filled.env = map[string]string{tableSearchPagesWarmEnv: "69793218560"}
	partly.files = map[string]any{"start-tables.json": map[string]any{"at": "2027-01-06T12:30:00Z",
		"search_read":              map[string]any{"expected": true, "left_out": "index by words: 8192 of 16384 bytes, no room in memory"},
		"search_items_unwritten":   map[string]any{"table": true, "not_waited": "the base's build clears no such table", "rows": 640},
		"document_scope_questions": map[string]any{"table": true, "documents": 900, "with_row": 899}}}
	older.files = map[string]any{"start-tables.json": map[string]any{"at": "2027-01-06T12:30:00Z",
		"search_items_unwritten": map[string]any{"table": false}, "document_scope_questions": map[string]any{"table": false}}}
	empty.files = map[string]any{"start-tables.json": map[string]any{}}
	root := t.TempDir()
	sum, _ := runShapesReportIn(t, root, nil, filled, partly, older, empty, shared("e", 7000, passingLines()))
	md, err := os.ReadFile(filepath.Join(root, "out", shapesReportMarkdownFile))
	if err != nil {
		t.Fatal(err)
	}
	for name, wants := range map[string][]string{
		"a": {"72 s after the search worker's start", "812 at the first read", "held 31 rows", "each of the 900 documents"},
		"b": {"held 640 rows", "the base's build clears no such table", "899 of 900 documents"},
		"c": {"has no search_items_unwritten", "has no document_scope_questions"},
		"d": {"holds no reading"},
		"e": {"shipped no start-tables.json"},
	} {
		run := shapeNamed(t, sum, name).Runs[0]
		if !run.Passes || !run.Counted {
			t.Errorf("the tables of run %s moved its verdict: it passes %t and counts %t", name, run.Passes, run.Counted)
		}
		var rows []string
		for line := range strings.SplitSeq(string(md), "\n") {
			if strings.HasPrefix(line, "| "+name+" | "+run.Dir+" | ") {
				rows = append(rows, line)
			}
		}
		const slower = "The table or its index by words was not whole in memory"
		said := map[string]string{"a": run.Instance.Tier + ", at most 69793218560 bytes, left out long texts: 16384 of 24576 bytes, no room in memory",
			"b": run.Instance.Tier + " left out index by words: 8192 of 16384 bytes, no room in memory. " + slower}[name]
		for _, row := range rows {
			if strings.Contains(row, "| family.search.read.p95 |") && (!strings.Contains(row, said) || strings.Contains(row, "into the memory of") != (said != "") || strings.Contains(row, slower) != (name == "b")) {
				t.Errorf("%s says beside run %s's search times %s, want %q of what its machine holds of search_items", shapesReportMarkdownFile, name, row, said)
			}
		}
		for _, want := range wants {
			if !strings.Contains(strings.Join(rows, "\n"), want) {
				t.Errorf("%s posts no %q for run %s:\n%s", shapesReportMarkdownFile, want, name, strings.Join(rows, "\n"))
			}
		}
	}
}

func TestARunWithASearchOfTheKindListsWithoutAReasonIsNoPass(t *testing.T) {
	root := t.TempDir()
	sum, _ := runShapesReportIn(t, root, nil, shared("a", 3000, withLine(passingLines(), gatedLine(measureSearchKindLists, measureFail))))
	if run := shapeNamed(t, sum, "a").Runs[0]; run.Passes {
		t.Errorf("a run whose %s failed passes", measureSearchKindLists)
	}
}
