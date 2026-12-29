package docs

import (
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
)

func TestASuggestionInsideAShortRowPadsEachShortRowAtItsEnd(t *testing.T) {
	t.Parallel()
	alice := model.Actor{Kind: "user", ID: "alice"}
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

	if err := joinedRejectSuggestion(service, artifactID, "s1", model.Actor{Kind: "user", ID: "alice"}); err != nil {
		t.Fatalf("reject: %v", err)
	}

	assertLiveCells(t, service, artifactID, [][]string{{"", "H2"}, {"A", "B"}, {"X", ""}})
	waitForDocumentText(t, service, artifactID, "Intro H1\n\n|  | H2 |\n| --- | --- |\n| A | B |\n| X |  |\n")
}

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
