package pmdoc

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"testing"
)

func TestMultiblockRangeIsTheTextblocksTheEditorReads(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("L", 250)
	for _, test := range []struct {
		name, markdown, quote string
		ok, whole             bool
	}{
		{"two whole paragraphs", "abc\n\nNext\n", "abc Next", true, true},
		{"a whole heading into a table's first cell", "# abc\n\n| Next | b |\n| --- | --- |\n| c | d |\n", "abc Next", true, true},
		{"from part of a paragraph", "Intro abc\n\nNext\n", "abc Next", true, true},
		{"across four textblocks", "abc\n\n| H | I |\n| --- | --- |\n| Next | d |\n", "abc H I Next", false, false},
		{"a one-character paragraph and two cells", "a\n\n| b![i](x.png) |\n| --- |\n| c![j](y.png) |\n", "a b c", true, false},
		{"more than 240 characters", long + "\n\nNext\n", long + " Next", false, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			doc, err := Parse(test.markdown)
			if err != nil {
				t.Fatal(err)
			}
			quote, err := FindQuote(doc, test.quote, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			first, _ := ContainingTextblock(doc, quote.From)
			last, _ := ContainingTextblock(doc, quote.To)
			got, ok := MultiblockRange(doc, quote)
			if ok != test.ok {
				t.Fatalf("MultiblockRange(%q) reports %v, want %v", test.quote, ok, test.ok)
			}
			if whole := got == (Range{From: first.Content.From, To: last.Content.To}); ok && whole != test.whole {
				t.Fatalf("MultiblockRange(%q) = %v, the quote's textblocks run %v to %v", test.quote, got, first.Content, last.Content)
			}
		})
	}
}

func TestVerifyQuoteSourceRangeChecksTheSelectedTree(t *testing.T) {
	t.Parallel()
	const source = `{"type":"doc","content":[
		{"type":"paragraph","attrs":{"blockId":"distant"},"content":[{"type":"text","text":"Out"}]},
		{"type":"heading","attrs":{"blockId":"heading","level":2},"content":[{"type":"text","text":"📒 "},{"type":"text","text":"ledger","marks":[{"type":"strong"}]}]},
		{"type":"ordered_list","attrs":{"blockId":"list","order":4},"content":[
			{"type":"list_item","attrs":{"blockId":"item"},"content":[
				{"type":"paragraph","attrs":{"blockId":"inside"},"content":[
					{"type":"image","attrs":{"src":"/one.png","alt":"picture"}},{"type":"hardbreak","attrs":{"isInline":true}},{"type":"text","text":"A<>&\u2028\u2029"}
				]}
			]}
		]},
		{"type":"paragraph","attrs":{"blockId":"second"},"content":[{"type":"text","text":"mirror follows"}]},
		{"type":"paragraph","attrs":{"blockId":"after"},"content":[{"type":"text","text":"After"}]}
	]}`
	const encoding = `[["heading",3],["second",6],[[0,"heading","heading","",["2"],null],[1,"text","","ledger",null,[["strong"]]],[0,"ordered_list","list","",null,null],[1,"list_item","item","",["","4"],null],[2,"paragraph","inside","",null,null],[3,"image","","",["/one.png","picture",""],null],[3,"hardbreak","","",["true"],null],[3,"text","","A<>&\u2028\u2029",null,null],[0,"paragraph","second","",null,null],[1,"text","","mirror",null,null]]]` + "\n"
	sum := sha256.Sum256([]byte(encoding))
	digest := hex.EncodeToString(sum[:])
	first, last := QuoteSourcePoint{BlockID: "heading", Offset: 3}, QuoteSourcePoint{BlockID: "second", Offset: 6}
	for _, row := range []struct {
		name, from, to string
		start, end     QuoteSourcePoint
		want           error
	}{
		{"unchanged", "", "", first, last, nil},
		{"distant insertion", `"text":"Out"`, `"text":"A longer distant paragraph"`, first, last, nil},
		{"outside the end offset", `"mirror follows"`, `"mirror outside"`, first, last, nil},
		{"comment mark splits text", `{"type":"text","text":"ledger","marks":[{"type":"strong"}]}`, `{"type":"text","text":"led","marks":[{"type":"strong"},{"type":"proofComment","attrs":{"id":"other","by":"human:alice"}}]},{"type":"text","text":"ger","marks":[{"type":"strong"}]}`, first, last, nil},
		{"formatting changed", `"strong"`, `"emphasis"`, first, last, ErrTargetNotFound},
		{"selected image changed", `"/one.png"`, `"/two.png"`, first, last, ErrTargetNotFound},
		{"list changed", `"order":4`, `"order":8`, first, last, ErrTargetNotFound},
		{"text changed", `"mirror follows"`, `"silver follows"`, first, last, ErrTargetNotFound},
		{"duplicate endpoint ID", `"blockId":"after"`, `"blockId":"heading"`, first, last, ErrTargetNotFound},
		{"duplicate interior ID", `"blockId":"after"`, `"blockId":"inside"`, first, last, ErrTargetNotFound},
		{"reordered endpoints", "", "", last, first, ErrTargetNotFound},
		{"empty selection", "", "", first, first, ErrTargetNotFound},
		{"longer than block", "", "", first, QuoteSourcePoint{BlockID: "second", Offset: 500}, ErrTargetNotFound},
		{"split astral character", "", "", QuoteSourcePoint{BlockID: "heading", Offset: 1}, last, ErrTargetNotFound},
		{"edited extent", "", "", first, QuoteSourcePoint{BlockID: "second", Offset: 7}, ErrTargetNotFound},
	} {
		t.Run(row.name, func(t *testing.T) {
			tree, err := FromJSON(strings.Replace(source, row.from, row.to, 1))
			if err != nil {
				t.Fatal(err)
			}
			doc, err := ValidateDocument(tree, "verify quote source range")
			if err != nil {
				t.Fatal(err)
			}
			if err := doc.VerifyQuoteSourceRange(row.start, row.end, digest, false); !errors.Is(err, row.want) {
				t.Fatalf("VerifyQuoteSourceRange: got %v, want %v", err, row.want)
			}
		})
	}
}

func TestVerifyQuoteSourceRangeReadsOnlyTheSelectedTableCells(t *testing.T) {
	t.Parallel()
	const encoding = `[["cell-0-0",0],["cell-1-1",0],[[0,"table","table","",null,null],[1,"table_header_row","row-0","",null,null],[2,"table_header","cell-0-0","",["1","1","none"],null],[3,"paragraph","","",null,null],[4,"text","","Ledger",null,null],[2,"table_header","cell-0-1","",["1","1","none"],null],[3,"paragraph","","",null,null],[4,"text","","Mirror",null,null],[1,"table_row","row-1","",null,null],[2,"table_cell","cell-1-0","",["1","1","none"],null],[3,"paragraph","","",null,null],[4,"text","","Audit",null,[["strong"]]],[2,"table_cell","cell-1-1","",["1","1","none"],null],[3,"paragraph","","",null,null],[4,"text","","Review",null,[["emphasis"]]]]]` + "\n"
	digest := sha256.Sum256([]byte(encoding))
	for _, row := range []struct {
		name, audit, outside string
		want                 error
	}{
		{"rectangle unchanged", "**Audit**", "Other", nil},
		{"unselected third column", "**Audit**", "Unselected long edit", nil},
		{"selected cell formatting", "*Audit*", "Other", ErrTargetNotFound},
	} {
		t.Run(row.name, func(t *testing.T) {
			tree, err := Parse("| Ledger | Mirror | Hidden |\n| --- | --- | --- |\n| " + row.audit + " | *Review* | " + row.outside + " |\n")
			if err != nil {
				t.Fatal(err)
			}
			table := tree.Children[0]
			table.Attrs.BlockID = Some("table")
			for r, line := range table.Children {
				line.Attrs.BlockID = Some(fmt.Sprintf("row-%d", r))
				for c, cell := range line.Children {
					cell.Attrs.BlockID = Some(fmt.Sprintf("cell-%d-%d", r, c))
				}
			}
			doc, err := ValidateDocument(tree, "verify table quote")
			if err != nil {
				t.Fatal(err)
			}
			from, to := QuoteSourcePoint{BlockID: "cell-0-0"}, QuoteSourcePoint{BlockID: "cell-1-1"}
			if err := doc.VerifyQuoteSourceRange(from, to, hex.EncodeToString(digest[:]), true); !errors.Is(err, row.want) {
				t.Fatalf("table range: got %v, want %v", err, row.want)
			}
		})
	}
}
