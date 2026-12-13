package docs

import (
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// A live document can hold a table row short, since a browser edit reaches the room as a tree and
// not through the markdown parser, which pads every row it reads. Rejecting an insert, or
// accepting a delete, that takes text out of such a row and cuts no cell pads every short row of
// the table at its end, as the browser editor pads them: the row whose text changed and the short
// row above it each keep their own cell first, and no row loses a cell.
func TestASuggestionInsideAShortRowPadsEachShortRowAtItsEnd(t *testing.T) {
	t.Parallel()
	alice := model.Actor{ActorRecord: dispatchwire.ActorRecord{Kind: "user", ID: "alice"}}
	for _, test := range []struct {
		name, kind string
		decide     func(service *Service, artifactID string) error
	}{
		{"rejecting an insert", "insert", func(service *Service, artifactID string) error {
			return joinedRejectSuggestion(service, artifactID, "s1", alice)
		}},
		{"accepting a delete", "delete", func(service *Service, artifactID string) error {
			return joinedAcceptSuggestion(service, artifactID, "s1", "", alice)
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			service, artifactID := newTestService(t)
			service.settle = time.Hour
			seedServiceText(t, service, artifactID, "| H1 | H2 |\n| --- | --- |\n| A | B |\n| X | x |\n| YQ | y |\n| C | D |\n")
			shortenLiveRows(t, service, artifactID, 2, 3)
			browserMarkWithAttrs(t, service, artifactID, "proofSuggestion", "Q", pmdoc.MarkAttrs{Core: pmdoc.SuggestionMarkAttrs{
				ID: pmdoc.Some("s1"), By: pmdoc.Some("user:bob"), Kind: pmdoc.Some(test.kind),
			}})
			assertLiveRowWidths(t, service, artifactID, 2, 2, 1, 1, 2)

			if err := test.decide(service, artifactID); err != nil {
				t.Fatalf("%s: %v", test.name, err)
			}

			assertLiveCells(t, service, artifactID, [][]string{{"H1", "H2"}, {"A", "B"}, {"X", ""}, {"Y", ""}, {"C", "D"}})
			if _, _, ok := pmdoc.FindMark(liveTree(t, service, artifactID), "proofSuggestion", "s1"); ok {
				t.Fatalf("the suggestion's mark survived %s", test.name)
			}
			waitForDocumentText(t, service, artifactID, "| H1 | H2 |\n| --- | --- |\n| A | B |\n| X |  |\n| Y |  |\n| C | D |\n")
		})
	}
}

// A reject whose insert ran from a paragraph into a table's header row takes a cell from that row,
// which takes its empty cell at its start, where the cell the insert emptied stood, as the browser
// editor's reject leaves it. A row the live document already held short below it is no row the
// reject cut, and it takes its empty cell at its end.
func TestRejectingAnInsertIntoTheHeaderRowPadsOnlyThatRowAtItsStart(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "Intro QQ\n\n| ZZH1 | H2 |\n| --- | --- |\n| A | B |\n| X | x |\n")
	shortenLiveRows(t, service, artifactID, 2)
	for _, run := range []string{"QQ", "ZZ"} {
		browserMarkWithAttrs(t, service, artifactID, "proofSuggestion", run, testInsertMarkAttrs("s1", "user:bob"))
	}
	assertLiveRowWidths(t, service, artifactID, 2, 2, 1)

	if err := joinedRejectSuggestion(service, artifactID, "s1", model.Actor{ActorRecord: dispatchwire.ActorRecord{Kind: "user", ID: "alice"}}); err != nil {
		t.Fatalf("reject: %v", err)
	}

	assertLiveCells(t, service, artifactID, [][]string{{"", "H2"}, {"A", "B"}, {"X", ""}})
	waitForDocumentText(t, service, artifactID, "Intro H1\n\n|  | H2 |\n| --- | --- |\n| A | B |\n| X |  |\n")
}

// shortenLiveRows leaves each of rows, the header row 0, of the live document's one table with its
// first cell alone, as a browser edit writes the tree to the room.
func shortenLiveRows(t *testing.T, service *Service, artifactID string, rows ...int) {
	t.Helper()
	editLiveTree(t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
		table := liveTableRows(t, tree)
		for _, index := range rows {
			table[index].Children = table[index].Children[:1]
		}
		return tree
	})
}

// assertLiveRowWidths fails t unless the rows of the live document's one table hold widths cells,
// row by row, as the room holds them.
func assertLiveRowWidths(t *testing.T, service *Service, artifactID string, widths ...int) {
	t.Helper()
	var got []int
	for _, row := range liveTableRows(t, liveTree(t, service, artifactID)) {
		got = append(got, len(row.Children))
	}
	if !slices.Equal(got, widths) {
		t.Fatalf("the live table's rows hold %v cells, want %v", got, widths)
	}
}

// assertLiveCells fails t unless the cells of the live document's one table hold want's text, row
// by row, as the room holds them.
func assertLiveCells(t *testing.T, service *Service, artifactID string, want [][]string) {
	t.Helper()
	var got [][]string
	for _, row := range liveTableRows(t, liveTree(t, service, artifactID)) {
		cells := make([]string, 0, len(row.Children))
		for _, cell := range row.Children {
			cells = append(cells, pmdoc.TextContent(cell))
		}
		got = append(got, cells)
	}
	if !slices.EqualFunc(got, want, slices.Equal[[]string]) {
		t.Fatalf("the live table's rows hold %q, want %q", got, want)
	}
}

// liveTableRows is the rows of the one table tree holds at its top level.
func liveTableRows(t *testing.T, tree *pmdoc.Node) []*pmdoc.Node {
	t.Helper()
	var rows []*pmdoc.Node
	for _, block := range tree.Children {
		if block.Type != "table" {
			continue
		}
		if rows != nil {
			t.Fatal("the document holds more than one table")
		}
		rows = block.Children
	}
	if rows == nil {
		t.Fatal("the document holds no table")
	}
	return rows
}
