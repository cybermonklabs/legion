//go:build testhooks

package documents_test

import (
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
)

const (
	notesHeader  = "Notes on what each owner still owes this week"
	notesOpening = "Notes on what each owner still owes this…"
)

func TestBlocksListATablesRowsAndCellsWhereTheBlockRoutePlacesThem(t *testing.T) {
	t.Parallel()
	documentService, handler, _ := testserver.BrowserDocumentService(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Table rows",
		"Intro.\n\n| # | Line | Due |\n| --- | --- | --- |\n| 1 | Backfill | Oct 1 |\n| 2 | Red-team loop | Today |\n")
	peer := apitest.ConnectBrowserPeer(t, documentService, issue.PrimaryArtifactID)
	testcleanup.Add(t, peer.Close)
	peer.Edit(t, func(tree *pmdoc.Node) error {
		tree.Children = append(tree.Children, spannedCellsTable())
		return nil
	})
	peer.Barrier(t)

	blocks := apitest.DecodeBody[[]model.ArtifactBlock](t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/blocks", nil, "alice"))
	if len(blocks) != 3 || blocks[0].Type != "paragraph" || blocks[1].Type != "table" || blocks[2].Type != "table" {
		t.Fatalf("GET /blocks = %#v, want the paragraph and the two tables alone", blocks)
	}
	if blocks[0].Table != nil {
		t.Fatalf("the paragraph carries table rows: %#v", blocks[0].Table)
	}
	plain, spanned := blocks[1], blocks[2]
	requirePlacedAsTheBlockRoute(t, handler, issue.PrimaryArtifactID, plain, [][]string{
		{"#", "Line", "Due"}, {"1", "Backfill", "Oct 1"}, {"2", "Red-team loop", "Today"},
	})
	requirePlacedAsTheBlockRoute(t, handler, issue.PrimaryArtifactID, spanned, [][]string{
		{"Owner", "Due", notesOpening}, {"Sami", "Oct 1", "late"}, {"Oct 2", "soon"},
	})
	if due := spanned.Table.Rows[0].Cells[1]; due.Text != "Due" || due.Column != 1 || due.Header != "Due" {
		t.Fatalf("spanned Due = %#v, want column 1 headed Due", due)
	}
	if below := spanned.Table.Rows[2].Cells[0]; below.Text != "Oct 2" || below.Column != 0 || below.Header != "Owner" {
		t.Fatalf("the cell under a rowspan = %#v, want column 0 drawn under Owner", below)
	}

	byIssue := apitest.DecodeBody[[]model.ArtifactBlock](t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/artifacts/spec/blocks", nil, "alice"))
	if len(byIssue) != 3 || byIssue[2].Table == nil || len(byIssue[2].Table.Rows) != 3 || byIssue[2].Table.Rows[1].Cells[2].ID != spanned.Table.Rows[1].Cells[2].ID {
		t.Fatalf("the issue route's blocks = %#v, want the artifact route's rows", byIssue)
	}
}

func TestBlocksOfAHeldDocumentShareOneSpanBudget(t *testing.T) {
	t.Parallel()
	documentService, handler, _ := testserver.BrowserDocumentService(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Spanned tables", "Intro.\n")
	peer := apitest.ConnectBrowserPeer(t, documentService, issue.PrimaryArtifactID)
	testcleanup.Add(t, peer.Close)
	peer.Edit(t, func(tree *pmdoc.Node) error {
		tree.Children = append(tree.Children, spannedCellsTable())
		for range 6 {
			tree.Children = append(tree.Children, budgetSpendingTable())
		}
		tree.Children = append(tree.Children, spannedCellsTable())
		return nil
	})
	peer.Barrier(t)

	blocksPath := "/api/v1/artifacts/" + issue.PrimaryArtifactID + "/blocks"
	listed := apitest.DispatchRequest(t, handler, http.MethodGet, blocksPath, nil, "alice")
	tables := tablesOf(apitest.DecodeBody[[]model.ArtifactBlock](t, listed))
	if len(tables) != 8 {
		t.Fatalf("GET /blocks lists %d tables, want 8", len(tables))
	}
	for _, spending := range tables[1:7] {
		if spending.Table == nil || len(spending.Table.Rows) != 101 {
			t.Fatalf("a budget-spending table is listed as %#v, want its 101 rows", spending.Table)
		}
	}
	covered, past := tables[0], tables[7]
	texts := [][]string{{"Owner", "Due", notesOpening}, {"Sami", "Oct 1", "late"}, {"Oct 2", "soon"}}
	requirePlacedAsTheBlockRoute(t, handler, issue.PrimaryArtifactID, covered, texts)
	requirePlacedAsTheBlockRoute(t, handler, issue.PrimaryArtifactID, past, texts)
	if oct1 := covered.Table.Rows[1].Cells[1]; oct1.Header != "Owner" {
		t.Fatalf("the covered table's Oct 1 is listed under %q, want Owner, whose span covers its column", oct1.Header)
	}
	if oct1 := past.Table.Rows[1].Cells[1]; oct1.Header != "Due" {
		t.Fatalf("the table past the budget lists Oct 1 under %q, want Due, as GET /text draws it", oct1.Header)
	}
	markdown := testserver.DocumentMarkdown(t, handler, issue.PrimaryArtifactID)
	spannedLine, wideLine, unspannedLine := strings.Index(markdown, "| Owner |  | Due | "+notesHeader+" |"), strings.Index(markdown, "| Wide |"), strings.LastIndex(markdown, "| Owner | Due | "+notesHeader+" |")
	if spannedLine < 0 || wideLine < spannedLine || unspannedLine < wideLine {
		t.Fatalf("GET /text draws the small tables at %d and %d around the wide ones at %d, want the first with Owner's span and the last without it", spannedLine, unspannedLine, wideLine)
	}

	sami := past.Table.Rows[1]
	edited := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/artifacts/"+issue.PrimaryArtifactID+"/edits", map[string]any{
		"ops":          []map[string]any{{"op": "delete_row", "block": past.ID, "index": sami.Index}},
		"precondition": apitest.UploadBase(t, handler, issue.PrimaryArtifactID),
	}, "alice")
	if edited.Code != http.StatusOK {
		t.Fatalf("delete_row %d: status=%d body=%s", sami.Index, edited.Code, edited.Body.String())
	}
	for _, table := range tablesOf(apitest.DecodeBody[[]model.ArtifactBlock](t, apitest.DispatchRequest(t, handler, http.MethodGet, blocksPath, nil, "alice"))) {
		switch table.ID {
		case past.ID:
			if got, want := cellTexts(table.Table), [][]string{{"Owner", "Due", notesOpening}, {"Oct 2", "soon"}}; !equalRows(got, want) {
				t.Fatalf("after delete_row %d the table past the budget holds %q, want %q", sami.Index, got, want)
			}
		case covered.ID:
			if got := cellTexts(table.Table); !equalRows(got, texts) {
				t.Fatalf("delete_row on the last table changed the first to %q", got)
			}
		}
	}
}

func TestDeleteColumnWithAListedColumnRemovesThatCell(t *testing.T) {
	t.Parallel()
	documentService, handler, _ := testserver.BrowserDocumentService(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Listed column", "Intro.\n")
	peer := apitest.ConnectBrowserPeer(t, documentService, issue.PrimaryArtifactID)
	testcleanup.Add(t, peer.Close)
	peer.Edit(t, func(tree *pmdoc.Node) error {
		tree.Children = append(tree.Children, spannedCellsTable())
		return nil
	})
	peer.Barrier(t)

	blocks := apitest.DecodeBody[[]model.ArtifactBlock](t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/blocks", nil, "alice"))
	table := apitest.TableBlockOf(t, blocks)
	if table.Table == nil {
		t.Fatalf("the table's entry lists no rows: %#v", table)
	}
	due := table.Table.Rows[0].Cells[1]
	if due.Text != "Due" {
		t.Fatalf("header cell 1 = %#v, want Due", due)
	}
	edited := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/artifacts/"+issue.PrimaryArtifactID+"/edits", map[string]any{
		"ops":          []map[string]any{{"op": "delete_column", "block": table.ID, "index": due.Column}},
		"precondition": apitest.UploadBase(t, handler, issue.PrimaryArtifactID),
	}, "alice")
	if edited.Code != http.StatusOK {
		t.Fatalf("delete_column %d: status=%d body=%s", due.Column, edited.Code, edited.Body.String())
	}
	after := apitest.TableBlockOf(t, apitest.DecodeBody[[]model.ArtifactBlock](t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/blocks", nil, "alice")))
	if after.ID != table.ID {
		t.Fatalf("table id after delete_column = %q, want %q", after.ID, table.ID)
	}
	var want [][]string
	for _, row := range table.Table.Rows {
		var kept []string
		for _, cell := range row.Cells {
			if cell.Column != due.Column {
				kept = append(kept, cell.Text)
			}
		}
		want = append(want, kept)
	}
	if literal := [][]string{{"Owner", notesOpening}, {"Sami", "late"}, {"Oct 2"}}; !equalRows(want, literal) {
		t.Fatalf("the listing without column %d = %q, want %q", due.Column, want, literal)
	}
	if got := cellTexts(after.Table); !equalRows(got, want) {
		t.Fatalf("rows after delete_column %d = %q, want %q: each row without the cell listed at that column", due.Column, got, want)
	}
}

func spannedCellsTable() *pmdoc.Node {
	table := &pmdoc.Node{Type: "table", Children: []*pmdoc.Node{
		{Type: "table_header_row", Children: []*pmdoc.Node{pastedCell("table_header", "Owner", 2, 1), pastedCell("table_header", "Due", 1, 1), pastedCell("table_header", notesHeader, 1, 1)}},
		{Type: "table_row", Children: []*pmdoc.Node{pastedCell("table_cell", "Sami", 1, 2), pastedCell("table_cell", "Oct 1", 1, 1), pastedCell("table_cell", "late", 1, 1)}},
		{Type: "table_row", Children: []*pmdoc.Node{pastedCell("table_cell", "Oct 2", 1, 1), pastedCell("table_cell", "soon", 1, 1)}},
	}}
	pmdoc.EnsureBlockIDs(table)
	return table
}

func budgetSpendingTable() *pmdoc.Node {
	table := &pmdoc.Node{Type: "table", Children: []*pmdoc.Node{{Type: "table_header_row", Children: []*pmdoc.Node{pastedCell("table_header", "Wide", 1_000, 101)}}}}
	for row := range 100 {
		table.Children = append(table.Children, &pmdoc.Node{Type: "table_row", Children: []*pmdoc.Node{pastedCell("table_cell", strconv.Itoa(row), 1, 1)}})
	}
	pmdoc.EnsureBlockIDs(table)
	return table
}

func pastedCell(kind, value string, colspan, rowspan int) *pmdoc.Node {
	return &pmdoc.Node{
		Type: kind,
		Attrs: pmdoc.Attrs{Core: pmdoc.TableCellAttrs{
			Alignment: pmdoc.Null[string](), Colspan: pmdoc.Some(float64(colspan)),
			Colwidth: pmdoc.Null[[]float64](), Rowspan: pmdoc.Some(float64(rowspan)),
		}},
		Children: []*pmdoc.Node{{Type: "paragraph", Children: []*pmdoc.Node{{Type: "text", Text: value}}}},
	}
}

func requirePlacedAsTheBlockRoute(t *testing.T, handler http.Handler, artifactID string, table model.ArtifactBlock, texts [][]string) {
	t.Helper()
	if table.Table == nil {
		t.Fatalf("table %s lists no rows", table.ID)
	}
	if got := cellTexts(table.Table); !equalRows(got, texts) {
		t.Fatalf("table %s rows = %q, want %q", table.ID, got, texts)
	}
	place := func(id string) model.BlockPath {
		t.Helper()
		if id == "" {
			t.Fatalf("table %s lists a row or cell with no block id: %#v", table.ID, table.Table)
		}
		routed := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/artifacts/"+artifactID+"/blocks/"+id, nil, "alice")
		if routed.Code != http.StatusOK {
			t.Fatalf("GET /blocks/%s: status=%d body=%s", id, routed.Code, routed.Body.String())
		}
		path := apitest.DecodeBody[model.BlockPath](t, routed)
		if path.Table == nil || path.Table.ID != table.ID || path.Table.Row == nil {
			t.Fatalf("GET /blocks/%s = %#v, want a place in table %s", id, path, table.ID)
		}
		return path
	}
	headers := map[string]string{"": ""}
	for _, header := range table.Table.Rows[0].Cells {
		path := place(header.ID)
		if path.Table.Header == nil {
			t.Fatalf("GET /blocks/%s names no header for a header cell", header.ID)
		}
		headers[*path.Table.Header] = header.Text
	}
	for _, row := range table.Table.Rows {
		if path := place(row.ID); path.Type != "table_row" && path.Type != "table_header_row" || *path.Table.Row != row.Index || path.Table.Column != nil {
			t.Fatalf("row %s listed at index %d, the block route places it %#v", row.ID, row.Index, path.Table)
		}
		for _, cell := range row.Cells {
			path := place(cell.ID)
			if *path.Table.Row != cell.Row || cell.Row != row.Index || path.Table.Column == nil || *path.Table.Column != cell.Column || path.Table.Header == nil {
				t.Fatalf("cell %q listed at row %d, column %d; the block route places it %#v", cell.Text, cell.Row, cell.Column, path.Table)
			}
			if want, named := headers[*path.Table.Header]; !named || cell.Header != want {
				t.Fatalf("cell %q listed under %q; the block route draws it under %q, which the header row lists as %q", cell.Text, cell.Header, *path.Table.Header, want)
			}
		}
	}
}

func tablesOf(blocks []model.ArtifactBlock) []model.ArtifactBlock {
	var tables []model.ArtifactBlock
	for _, block := range blocks {
		if block.Type == "table" {
			tables = append(tables, block)
		}
	}
	return tables
}

func cellTexts(table *model.BlockTable) [][]string {
	if table == nil {
		return nil
	}
	rows := make([][]string, len(table.Rows))
	for index, row := range table.Rows {
		rows[index] = make([]string, len(row.Cells))
		for column, cell := range row.Cells {
			rows[index][column] = cell.Text
		}
	}
	return rows
}

func equalRows(got, want [][]string) bool {
	if len(got) != len(want) {
		return false
	}
	for index := range got {
		if strings.Join(got[index], "\x00") != strings.Join(want[index], "\x00") || len(got[index]) != len(want[index]) {
			return false
		}
	}
	return true
}
