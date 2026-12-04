package storetest

import (
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
)

// The inventory of the measured tables: document_block_texts, document_blocks, block_refs,
// document_search and doc_updates, and document_block_spans, which holds the block texts under the
// rule, are each measured by each of their items on one of the three fixtures of production's
// shape, and nothing else is listed. A table or an item that leaves the list fails here, and one
// that leaves its measuring test fails that test (TableSizes).
func TestEachIssueTableHasItsItemsAndAFixture(t *testing.T) {
	t.Parallel()
	blockTextItems := []string{ItemRow, ItemDocumentBlockPair, ItemIndexedVersion, ItemCurrentBlock}
	want := map[string]struct {
		items   []string
		fixture string
		test    string
	}{
		"document_block_texts": {blockTextItems, FixtureBlockTexts, "TestTheBlockTextRuleHoldsTheStatedBytesPerItem"},
		"document_block_spans": {blockTextItems, FixtureBlockTexts, "TestTheBlockTextRuleHoldsTheStatedBytesPerItem"},
		"document_blocks":      {[]string{ItemRow, ItemBlock}, FixtureBlocksLinksSearch, "TestTheBlockLinkAndSearchTablesAreSizedOnProductionsShape"},
		"block_refs":           {[]string{ItemRow, ItemLink}, FixtureBlocksLinksSearch, "TestTheBlockLinkAndSearchTablesAreSizedOnProductionsShape"},
		"document_search":      {[]string{ItemRow, ItemDocument}, FixtureBlocksLinksSearch, "TestTheBlockLinkAndSearchTablesAreSizedOnProductionsShape"},
		"doc_updates":          {[]string{ItemRow, ItemDocument}, FixtureDocUpdates, "TestTheDocUpdatesFixtureIsShapedLikeProductions"},
	}
	got := map[string][]string{}
	for _, entry := range IssueTableItems {
		wanted, listed := want[entry.Table]
		if !listed {
			t.Errorf("storetest.IssueTableItems lists table %s, which is not one of the six tables the tests measure", entry.Table)
			continue
		}
		if entry.Fixture != wanted.fixture || entry.Test != wanted.test {
			t.Errorf("table %s by item %s is measured on fixture %q by %s, want fixture %q by %s",
				entry.Table, entry.Item, entry.Fixture, entry.Test, wanted.fixture, wanted.test)
		}
		if slices.Contains(got[entry.Table], entry.Item) {
			t.Errorf("table %s lists item %s twice", entry.Table, entry.Item)
		}
		got[entry.Table] = append(got[entry.Table], entry.Item)
	}
	for table, wanted := range want {
		for _, item := range wanted.items {
			if !slices.Contains(got[table], item) {
				t.Errorf("storetest.IssueTableItems does not measure table %s by item %s", table, item)
			}
		}
		for _, item := range got[table] {
			if !slices.Contains(wanted.items, item) {
				t.Errorf("storetest.IssueTableItems measures table %s by item %s, which this test does not name for it", table, item)
			}
		}
	}
}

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
		name string
		// measure is the items each entry is measured over, and false for an entry left out.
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

// The inventory of the tables that keep their rows by a rule: each of the four, document_blocks,
// block_refs, document_search and doc_updates, names its rule case and its restore case and the
// one of the three rule tests that holds both, and no other table is listed.
func TestEachOtherTableHasARuleAndARestoreCase(t *testing.T) {
	t.Parallel()
	want := map[string]string{
		"document_blocks": "TestAVersionThatDropsABlockAndALinkDeletesTheirRows",
		"block_refs":      "TestAVersionThatDropsABlockAndALinkDeletesTheirRows",
		"document_search": "TestDocumentSearchKeepsOneRowPerDocumentAcrossItsVersions",
		"doc_updates":     "TestACompactedDocumentKeepsOneFoldedRowAndItsYoungRows",
	}
	seen := map[string]bool{}
	for _, entry := range IssueTableCases {
		test, listed := want[entry.Table]
		switch {
		case !listed:
			t.Errorf("storetest.IssueTableCases lists table %s, which is not one of the four tables that keep their rows by a rule", entry.Table)
			continue
		case seen[entry.Table]:
			t.Errorf("storetest.IssueTableCases lists table %s twice", entry.Table)
		case entry.Test != test:
			t.Errorf("table %s is held by %s, want %s", entry.Table, entry.Test, test)
		}
		seen[entry.Table] = true
		if !slices.Equal(entry.Cases, []string{CaseRule, CaseRestore}) {
			t.Errorf("table %s names the cases %q, want %q and %q", entry.Table, entry.Cases, CaseRule, CaseRestore)
		}
	}
	for table := range want {
		if !seen[table] {
			t.Errorf("storetest.IssueTableCases does not list table %s", table)
		}
	}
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

// requireFailures fails t unless failures holds exactly one failure holding each of want, and no
// other.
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

// standInTB is a testing.TB that keeps what a recorder reports, through Errorf, and logs, through
// Logf, rather than failing or logging in the test it wraps, and that holds the cleanups
// registered on it until end runs them, as the end of a test would.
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

// end runs the cleanups, last registered first, and answers what was reported and logged.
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
