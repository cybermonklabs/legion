package storetest

import (
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
)

// A measuring test that leaves out one entry of its fixture fails, naming the entry's table and
// item; one that measures an entry over no item fails the same way; one that measures every entry
// passes, and each measure is logged as its table-size: line.
func TestARecorderFailsForAnItemItDidNotMeasure(t *testing.T) {
	t.Parallel()
	var entries []TableItem
	for _, entry := range IssueTableItems {
		if entry.Fixture == FixtureBlocksLinksSearch {
			entries = append(entries, entry)
		}
	}
	left := entries[len(entries)/2]
	for _, row := range []struct {
		name    string
		measure func(TableItem) (int64, bool)
		want    []string
	}{{
		name:    "every entry measured",
		measure: func(TableItem) (int64, bool) { return 300, true },
	}, {
		name:    "one entry left out",
		measure: func(entry TableItem) (int64, bool) { return 300, entry != left },
		want:    []string{"did not measure table " + left.Table + " by item " + left.Item},
	}, {
		name: "one entry measured over no item",
		measure: func(entry TableItem) (int64, bool) {
			if entry == left {
				return 0, true
			}
			return 300, true
		},
		want: []string{"measured table " + left.Table + " by item " + left.Item + " over 0 items"},
	}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			stand := &standInTB{TB: t}
			recorder := TableSizes(stand, FixtureBlocksLinksSearch)
			for _, entry := range entries {
				if items, measured := row.measure(entry); measured {
					recorder.Record(entry.Table, entry.Item, 1200, items, 3_600_000)
				}
			}
			failures, logged := stand.end()
			requireFailures(t, failures, row.want)
			measured := 0
			for _, entry := range entries {
				items, ok := row.measure(entry)
				if !ok {
					continue
				}
				measured++
				line := fmt.Sprintf("table-size: fixture=%s table=%s rows=1200 item=%s items=%d bytes=3600000 bytes_per_row=3000 bytes_per_item=%d",
					FixtureBlocksLinksSearch, entry.Table, entry.Item, items, perItem(3_600_000, items))
				if !slices.Contains(logged, line) {
					t.Errorf("the recorder logged %q, want the line %q among them", logged, line)
				}
			}
			if len(logged) != measured {
				t.Errorf("the recorder logged %d lines for %d measures: %q", len(logged), measured, logged)
			}
		})
	}
	t.Run("a table the fixture does not name", func(t *testing.T) {
		t.Parallel()
		stand := &standInTB{TB: t}
		recorder := TableSizes(stand, FixtureDocUpdates)
		recorder.Record("doc_updates", ItemRow, 3, 3, 24576)
		recorder.Record("doc_updates", ItemDocument, 3, 1, 24576)
		recorder.Record("document_search", ItemDocument, 1, 1, 8192)
		failures, _ := stand.end()
		requireFailures(t, failures, []string{"measured table document_search by item document, which no entry"})
	})
}

// A rule test that marks every case of its tables but one table's restore fails, naming that
// table and the restore; one that marks every case passes.
func TestARuleRecorderFailsForACaseItDidNotRun(t *testing.T) {
	t.Parallel()
	tables := []string{"document_blocks", "block_refs"}
	for _, row := range []struct {
		name string
		skip string
		want []string
	}{
		{name: "every case passed"},
		{name: "one table's restore left out", skip: "block_refs", want: []string{"table block_refs: the test did not pass its restore case"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			stand := &standInTB{TB: t}
			recorder := RuleCases(stand, tables...)
			for _, table := range tables {
				recorder.Pass(table, CaseRule)
				if table != row.skip {
					recorder.Pass(table, CaseRestore)
				}
			}
			failures, _ := stand.end()
			requireFailures(t, failures, row.want)
		})
	}
	t.Run("a case of a table the recorder was not made for", func(t *testing.T) {
		t.Parallel()
		stand := &standInTB{TB: t}
		recorder := RuleCases(stand, "doc_updates")
		recorder.Pass("doc_updates", CaseRule)
		recorder.Pass("doc_updates", CaseRestore)
		recorder.Pass("document_search", CaseRule)
		failures, _ := stand.end()
		requireFailures(t, failures, []string{"table document_search has no case rule"})
	})
}

func requireFailures(t *testing.T, failures, want []string) {
	t.Helper()
	if len(failures) != len(want) {
		t.Fatalf("the recorder reported %q, want %d failures holding %q", failures, len(want), want)
	}
	for index, holding := range want {
		if !strings.Contains(failures[index], holding) {
			t.Errorf("the recorder's failure %d is %q, want it to hold %q", index, failures[index], holding)
		}
	}
}

type standInTB struct {
	testing.TB
	mu       sync.Mutex
	cleanups []func()
	failures []string
	logged   []string
}

func (s *standInTB) Helper() {}

func (s *standInTB) Cleanup(cleanup func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cleanups = append(s.cleanups, cleanup)
}

func (s *standInTB) Errorf(format string, args ...any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.failures = append(s.failures, fmt.Sprintf(format, args...))
}

func (s *standInTB) Logf(format string, args ...any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.logged = append(s.logged, fmt.Sprintf(format, args...))
}

func (s *standInTB) end() (failures, logged []string) {
	s.mu.Lock()
	cleanups := s.cleanups
	s.cleanups = nil
	s.mu.Unlock()
	for _, cleanup := range slices.Backward(cleanups) {
		cleanup()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.failures), slices.Clone(s.logged)
}
