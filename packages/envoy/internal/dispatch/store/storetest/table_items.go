package storetest

// The inventories of the tables: each table and item whose size the tests measure, with the
// fixture of production's shape that measures it (IssueTableItems), and each table that keeps its
// rows by a rule, with the test that holds the rule and its restore (IssueTableCases). A measuring
// test records each size through TableSizes and a rule test each case through RuleCases, and the
// recorder fails the test, naming the table, for an entry it left out. So a table that drops out
// of a test fails that test rather than leaving a hole in the measurements.

import (
	"context"
	"slices"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// The fixtures of production's shape that measure the tables: the block-text fixture
// (refs/blocktexttest, measured by docs' TestTheBlockTextRuleHoldsTheStatedBytesPerItem), the
// 300 documents of api's TestTheBlockLinkAndSearchTablesAreSizedOnProductionsShape, and the 1,000
// documents of docs' TestTheDocUpdatesFixtureIsShapedLikeProductions.
const (
	FixtureBlockTexts        = "block-texts"
	FixtureBlocksLinksSearch = "blocks-links-search"
	FixtureDocUpdates        = "doc-updates"
)

// The items a table's bytes are divided by: a row of the table itself, a (document, block) pair,
// an indexed version (document_indexed_versions), a block of a document's latest version, a block
// (a document_blocks row), a link (a block_refs row) and a document.
const (
	ItemRow               = "row"
	ItemDocumentBlockPair = "document_block_pair"
	ItemIndexedVersion    = "indexed_version"
	ItemCurrentBlock      = "current_block"
	ItemBlock             = "block"
	ItemLink              = "link"
	ItemDocument          = "document"
)

// TableItem is one size the tests measure: a table's bytes divided by an item, measured on Fixture
// by the test Test.
type TableItem struct {
	Table   string
	Item    string
	Fixture string
	Test    string
}

// IssueTableItems is each table and item whose size the tests measure, with the fixture that
// measures it: document_block_texts, document_blocks, block_refs, document_search and doc_updates,
// and document_block_spans, which holds the block texts under the rule.
var IssueTableItems = []TableItem{
	{"document_block_texts", ItemRow, FixtureBlockTexts, "TestTheBlockTextRuleHoldsTheStatedBytesPerItem"},
	{"document_block_texts", ItemDocumentBlockPair, FixtureBlockTexts, "TestTheBlockTextRuleHoldsTheStatedBytesPerItem"},
	{"document_block_texts", ItemIndexedVersion, FixtureBlockTexts, "TestTheBlockTextRuleHoldsTheStatedBytesPerItem"},
	{"document_block_texts", ItemCurrentBlock, FixtureBlockTexts, "TestTheBlockTextRuleHoldsTheStatedBytesPerItem"},
	{"document_block_spans", ItemRow, FixtureBlockTexts, "TestTheBlockTextRuleHoldsTheStatedBytesPerItem"},
	{"document_block_spans", ItemDocumentBlockPair, FixtureBlockTexts, "TestTheBlockTextRuleHoldsTheStatedBytesPerItem"},
	{"document_block_spans", ItemIndexedVersion, FixtureBlockTexts, "TestTheBlockTextRuleHoldsTheStatedBytesPerItem"},
	{"document_block_spans", ItemCurrentBlock, FixtureBlockTexts, "TestTheBlockTextRuleHoldsTheStatedBytesPerItem"},
	{"document_blocks", ItemRow, FixtureBlocksLinksSearch, "TestTheBlockLinkAndSearchTablesAreSizedOnProductionsShape"},
	{"document_blocks", ItemBlock, FixtureBlocksLinksSearch, "TestTheBlockLinkAndSearchTablesAreSizedOnProductionsShape"},
	{"block_refs", ItemRow, FixtureBlocksLinksSearch, "TestTheBlockLinkAndSearchTablesAreSizedOnProductionsShape"},
	{"block_refs", ItemLink, FixtureBlocksLinksSearch, "TestTheBlockLinkAndSearchTablesAreSizedOnProductionsShape"},
	{"document_search", ItemRow, FixtureBlocksLinksSearch, "TestTheBlockLinkAndSearchTablesAreSizedOnProductionsShape"},
	{"document_search", ItemDocument, FixtureBlocksLinksSearch, "TestTheBlockLinkAndSearchTablesAreSizedOnProductionsShape"},
	{"doc_updates", ItemRow, FixtureDocUpdates, "TestTheDocUpdatesFixtureIsShapedLikeProductions"},
	{"doc_updates", ItemDocument, FixtureDocUpdates, "TestTheDocUpdatesFixtureIsShapedLikeProductions"},
}

// The two cases each table that keeps its rows by a rule is tested by: its rule, the table's rows
// after the change as the rule states them, and its restore, the same reads answered from the
// database Restore made.
const (
	CaseRule    = "rule"
	CaseRestore = "restore"
)

// TableCases is one table that keeps its rows by a rule, the test that holds its rule and its
// restore, and the cases that test marks.
type TableCases struct {
	Table string
	Test  string
	Cases []string
}

// IssueTableCases is each of the four tables that keep their rows by a rule, with the test that
// holds its rule and its restore.
var IssueTableCases = []TableCases{
	{"document_blocks", "TestAVersionThatDropsABlockAndALinkDeletesTheirRows", []string{CaseRule, CaseRestore}},
	{"block_refs", "TestAVersionThatDropsABlockAndALinkDeletesTheirRows", []string{CaseRule, CaseRestore}},
	{"document_search", "TestDocumentSearchKeepsOneRowPerDocumentAcrossItsVersions", []string{CaseRule, CaseRestore}},
	{"doc_updates", "TestACompactedDocumentKeepsOneFoldedRowAndItsYoungRows", []string{CaseRule, CaseRestore}},
}

// LogTableSize logs one table-size: line, the form the tables' measurements are read from: the
// fixture, the table and its rows, the item and how many of them, the table's bytes (its
// pg_total_relation_size, heap, TOAST and indexes) and those bytes a row and an item.
func LogTableSize(t testing.TB, fixture, table, item string, rows, items, bytes int64) {
	t.Helper()
	t.Logf("table-size: fixture=%s table=%s rows=%d item=%s items=%d bytes=%d bytes_per_row=%d bytes_per_item=%d",
		fixture, table, rows, item, items, bytes, perItem(bytes, rows), perItem(bytes, items))
}

// perItem is bytes over items, rounded down, and 0 for no item.
func perItem(bytes, items int64) int64 {
	if items <= 0 {
		return 0
	}
	return bytes / items
}

// MeasureTable is table's row count and its pg_total_relation_size in database.
func MeasureTable(t testing.TB, database *store.Store, table string) (rows, bytes int64) {
	t.Helper()
	if err := database.Pool.QueryRow(context.Background(),
		`select (select count(*) from `+pgx.Identifier{table}.Sanitize()+`), pg_total_relation_size($1::regclass)`,
		table,
	).Scan(&rows, &bytes); err != nil {
		t.Fatalf("measure %s: %v", table, err)
	}
	return rows, bytes
}

// tableItem names an entry a recorder keeps: a table and an item of IssueTableItems within its
// fixture, or a table and a case of IssueTableCases.
type tableItem struct{ table, item string }

// TableSizeRecorder records the sizes one measuring test logs on its fixture (TableSizes).
type TableSizeRecorder struct {
	t       testing.TB
	fixture string
	mu      sync.Mutex
	// measured is the items each entry was measured over, by its table and item.
	measured map[tableItem]int64
}

// TableSizes is the recorder of the sizes a measuring test takes on fixture: each Record or
// Measure logs its table-size: line, and when the test ends the recorder fails it, naming the
// table and the item, for each entry of IssueTableItems on fixture that it did not measure or
// measured over no item. A size of a table and item that no entry of the fixture names fails it
// too.
func TableSizes(t testing.TB, fixture string) *TableSizeRecorder {
	t.Helper()
	var entries []TableItem
	for _, entry := range IssueTableItems {
		if entry.Fixture == fixture {
			entries = append(entries, entry)
		}
	}
	if len(entries) == 0 {
		t.Fatalf("storetest.TableSizes: no entry of storetest.IssueTableItems is measured on the fixture %q", fixture)
	}
	recorder := &TableSizeRecorder{t: t, fixture: fixture, measured: map[tableItem]int64{}}
	testcleanup.Add(t, func() {
		recorder.mu.Lock()
		defer recorder.mu.Unlock()
		for _, entry := range entries {
			items, measured := recorder.measured[tableItem{entry.Table, entry.Item}]
			switch {
			case !measured:
				t.Errorf("table-size: the fixture %s did not measure table %s by item %s, which storetest.IssueTableItems names for it",
					fixture, entry.Table, entry.Item)
			case items <= 0:
				t.Errorf("table-size: the fixture %s measured table %s by item %s over %d items, want at least one",
					fixture, entry.Table, entry.Item, items)
			}
		}
	})
	return recorder
}

// Record logs the table-size: line of table by item on the recorder's fixture and records that
// the entry was measured over items.
func (r *TableSizeRecorder) Record(table, item string, rows, items, bytes int64) {
	r.t.Helper()
	if !fixtureNames(r.fixture, table, item) {
		r.t.Errorf("table-size: the fixture %s measured table %s by item %s, which no entry of storetest.IssueTableItems names for it",
			r.fixture, table, item)
	}
	LogTableSize(r.t, r.fixture, table, item, rows, items, bytes)
	r.mu.Lock()
	defer r.mu.Unlock()
	r.measured[tableItem{table, item}] = items
}

// Measure reads table's rows and bytes in database (MeasureTable) and records them by item over
// items (Record).
func (r *TableSizeRecorder) Measure(database *store.Store, table, item string, items int64) {
	r.t.Helper()
	rows, bytes := MeasureTable(r.t, database, table)
	r.Record(table, item, rows, items, bytes)
}

// fixtureNames reports whether an entry of IssueTableItems names table by item on fixture.
func fixtureNames(fixture, table, item string) bool {
	return slices.ContainsFunc(IssueTableItems, func(entry TableItem) bool {
		return entry.Table == table && entry.Item == item && entry.Fixture == fixture
	})
}

// RuleCaseRecorder records the cases one rule test has passed (RuleCases).
type RuleCaseRecorder struct {
	t      testing.TB
	tables map[string][]string
	mu     sync.Mutex
	passed map[tableItem]bool
}

// RuleCases is the recorder of the cases a rule test passes: the test marks each case of each of
// tables (Pass) once its assertion has passed, and when the test ends the recorder fails it, naming
// the table and the case, for each case of IssueTableCases of those tables that it did not mark.
// A table IssueTableCases does not name fails the test at once.
func RuleCases(t testing.TB, tables ...string) *RuleCaseRecorder {
	t.Helper()
	recorder := &RuleCaseRecorder{t: t, tables: map[string][]string{}, passed: map[tableItem]bool{}}
	for _, table := range tables {
		index := slices.IndexFunc(IssueTableCases, func(entry TableCases) bool { return entry.Table == table })
		if index < 0 {
			t.Fatalf("storetest.RuleCases: storetest.IssueTableCases names no table %s", table)
		}
		recorder.tables[table] = IssueTableCases[index].Cases
	}
	testcleanup.Add(t, func() {
		recorder.mu.Lock()
		defer recorder.mu.Unlock()
		for _, table := range tables {
			for _, kase := range recorder.tables[table] {
				if !recorder.passed[tableItem{table, kase}] {
					t.Errorf("rule-case: table %s: the test did not pass its %s case, which storetest.IssueTableCases names", table, kase)
				}
			}
		}
	})
	return recorder
}

// Pass marks the case kase of table as passed.
func (r *RuleCaseRecorder) Pass(table, kase string) {
	r.t.Helper()
	if !slices.Contains(r.tables[table], kase) {
		r.t.Errorf("rule-case: table %s has no case %s among the tables this recorder was made for", table, kase)
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.passed[tableItem{table, kase}] = true
}
