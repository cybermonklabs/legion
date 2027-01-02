package docs

import (
	"fmt"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func benchTable(table, rows, goes int) string {
	var out strings.Builder
	out.WriteString("| Key | What it says | Why |\n| --- | --- | --- |\n")
	for row := range rows {
		fmt.Fprintf(&out, "| key %[2]d of %[1]d | Part %[2]d of %[1]d says what it says. %[3]s | Since %[2]d. |\n", table, row, strings.Repeat("It goes on. ", goes))
	}
	return out.String() + "\n"
}

func BenchmarkPlaces(b *testing.B) {
	type place struct{ table, row int }
	every := func(count, tables, rows int) []place {
		var places []place
		for at := range count {
			places = append(places, place{at % tables, (at*rows/count + 3) % rows})
		}
		return places
	}
	var twelve, fifty, list strings.Builder
	for table := range 12 {
		twelve.WriteString("## Part\n\nWhat it holds.\n\n" + benchTable(table, 160, 28))
	}
	for part := range 200 {
		fmt.Fprintf(&fifty, "Part %d of 0 says what it says. %s\n\n", part, strings.Repeat("It goes on. ", 18))
		fmt.Fprintf(&list, "- Part %d of 0 says what it says. %s\n", part, strings.Repeat("It goes on. ", 18))
	}
	large := benchTable(0, 2000, 28)
	for _, bench := range []struct {
		name, markdown     string
		comments, changes  []place
	}{
		{"800KB table, no comment, 96 changes", large, nil, every(96, 1, 2000)},
		{"800KB table, one comment in another row, 96 changes", large, []place{{0, 1}}, every(96, 1, 2000)},
		{"800KB table, a comment in each changed cell, 96 changes", large, every(96, 1, 2000), every(96, 1, 2000)},
		{"800KB table, a comment in the changed cell, 1 change", large, []place{{0, 3}}, []place{{0, 3}}},
		{"12 tables, 100 comments, 96 changes", twelve.String(), every(100, 12, 160), every(96, 12, 160)},
		{"12 tables, 100 comments, 1 change", twelve.String(), every(100, 12, 160), []place{{0, 3}}},
		{"50KB paragraphs, 100 comments, 40 changes", fifty.String(), every(100, 1, 200), every(40, 1, 200)},
		{"50KB paragraphs, 100 comments, 1 change", fifty.String(), every(100, 1, 200), []place{{0, 3}}},
		{"50KB list, 100 comments, 40 changes", list.String(), every(100, 1, 200), every(40, 1, 200)},
		{"50KB list, 100 comments, 1 change", list.String(), every(100, 1, 200), []place{{0, 3}}},
	} {
		b.Run(strings.ReplaceAll(bench.name, " ", "_"), func(b *testing.B) {
			tree, err := pmdoc.ParseWithBlockIDs(bench.markdown, pmdoc.MintBlockID)
			if err != nil {
				b.Fatal(err)
			}
			wanted := map[string]string{}
			for index, at := range bench.comments {
				wanted[fmt.Sprintf("Part %d of %d says", at.row, at.table)] = fmt.Sprint("c", index)
			}
			pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
				if node.Type != "paragraph" || len(node.Children) != 1 {
					return true
				}
				text := node.Children[0]
				if words := strings.SplitN(text.Text, " ", 6); len(words) == 6 {
					quote := strings.Join(words[:5], " ")
					if id, held := wanted[quote]; held {
						marked := &pmdoc.Node{Type: "text", Text: quote}
						pmdoc.AddMarks(marked, []pmdoc.Mark{MarkSpec{Kind: MarkComment, ID: id, By: model.Actor{Kind: "user", ID: "alice"}}.pmMark()})
						node.Children = []*pmdoc.Node{marked, {Type: "text", Text: text.Text[len(quote):]}}
						delete(wanted, quote)
					}
				}
				return true
			})
			if len(wanted) > 0 {
				b.Fatalf("no place for %v", wanted)
			}
			valid, err := pmdoc.ValidateDocument(tree, "test")
			if err != nil {
				b.Fatal(err)
			}
			var ops []model.EditOp
			for _, at := range bench.changes {
				says := fmt.Sprintf("Part %d of %d says what it says.", at.row, at.table)
				ops = append(ops, model.EditOp{Op: "replace", Find: says, With: "Now: " + says + " Yes."})
			}
			b.ReportAllocs()
			for b.Loop() {
				start, err := editTree(valid, func() (*pmdoc.Node, error) { return tree, nil })
				if err != nil {
					b.Fatal(err)
				}
				if _, err := runBatch(start, ops, nil, newBlockReadBacks(), notInTransaction); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func BenchmarkAccept(b *testing.B) {
	tree, err := pmdoc.ParseWithBlockIDs(benchTable(0, 2000, 28), pmdoc.MintBlockID)
	if err != nil {
		b.Fatal(err)
	}
	var blocks []pmdoc.BlockSpan
	for _, block := range everyTextblock(tree) {
		if strings.HasPrefix(pmdoc.TextContent(block.Node), "Part ") {
			blocks = append(blocks, block)
		}
	}
	for at := range 100 {
		block := blocks[at*20]
		tree = withCommentOn(tree, fmt.Sprint("c", at), pmdoc.Range{From: block.Content.From, To: block.Content.From + 6})
	}
	at := pmdoc.Range{From: blocks[40].Content.From, To: blocks[40].Content.To}
	tree = withMarkOn(tree, MarkSpec{Kind: MarkSuggestion, ID: "s0", By: model.Actor{Kind: "user", ID: "alice"}}, at)
	valid, err := pmdoc.ValidateDocument(tree, "test")
	if err != nil {
		b.Fatal(err)
	}
	with := "Now: " + pmdoc.TextContent(blocks[40].Node)
	for _, keep := range []bool{false, true} {
		b.Run(fmt.Sprint("places_kept=", keep), func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				next, err := acceptedSuggestionTree(valid, at, "s0", with)
				if err != nil {
					b.Fatal(err)
				}
				if keep {
					places := pmdoc.PlaceKeeper{DistinctIDs: pmdoc.BlockIDRepairCount(tree) == 0}
					if next = places.KeepPlaces(tree, next); len(pmdoc.ListMarks(next)) < 100 {
						b.Fatal(len(pmdoc.ListMarks(next)))
					}
				}
				pmdoc.KeepMarksWithin(next, map[pmdoc.MarkRef][]pmdoc.Range{{Type: string(MarkSuggestion), ID: "s0"}: nil})
			}
		})
	}
}
