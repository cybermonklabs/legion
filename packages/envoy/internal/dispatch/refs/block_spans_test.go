package refs

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"
)

// holdRow is one row HoldTexts takes: a block id and its text, nil for a deletion.
type holdRow struct {
	id   string
	text *string
}

// runeSubstr is substr(s, start + 1, length) as Postgres reads it over a UTF-8 database: length
// characters from character start, both counted in runes.
func runeSubstr(s string, start, length int) string {
	runes := []rune(s)
	if start < 0 || length < 0 || start+length > len(runes) {
		return "\x00out of range"
	}
	return string(runes[start : start+length])
}

// holdTextsByScanning is HoldTexts as the rule states it, each holder searched from its start
// for every row: the reference HoldTexts' search of a long holder through its suffix array is
// held to.
func holdTextsByScanning(ids []string, texts []*string) []BlockSpan {
	spans := make([]BlockSpan, len(texts))
	var order []int
	for row, text := range texts {
		if text != nil && *text != "" {
			order = append(order, row)
		}
	}
	slices.SortFunc(order, func(a, b int) int {
		if len(*texts[a]) != len(*texts[b]) {
			return len(*texts[b]) - len(*texts[a])
		}
		return strings.Compare(ids[a], ids[b])
	})
	var holders []int
	for _, row := range order {
		held := false
		for _, holder := range holders {
			if at := strings.Index(*texts[holder], *texts[row]); at >= 0 {
				spans[row] = BlockSpan{HeldIn: ids[holder], Start: utf8.RuneCountInString((*texts[holder])[:at]), Length: utf8.RuneCountInString(*texts[row])}
				held = true
				break
			}
		}
		if !held {
			holders = append(holders, row)
		}
	}
	return spans
}

// longHolderRows is a list of 400 numbered items, about 14 KB of text with a multibyte arrow in
// each item, its items, and two more rows equal to an item well past the list's first 4,096
// bytes, so the list is searched past them through its suffix array and its rune offsets are
// counted from its marks.
func longHolderRows() []holdRow {
	words := []string{"repo → clone", "clone → workspace", "issue ID → repo", "daemon → controller", "port → legion"}
	var list strings.Builder
	var rows []holdRow
	for item := 1; item <= 400; item++ {
		body := fmt.Sprintf("Item %d resolves %s", item, words[item%len(words)])
		fmt.Fprintf(&list, "- %s\n", body)
		rows = append(rows, holdRow{fmt.Sprintf("p%d", item), &body})
	}
	return append(rows, holdRow{"again-a", rows[389].text}, holdRow{"again-b", rows[389].text}, holdRow{"list", new(list.String())})
}

// manyHolderRows is 20 paragraphs that hold no other, so a row is looked up past the first
// scanHolders holders in the version's texts: one row that only a short paragraph holds, and
// one, "onehead", that only the end of one text and the start of the next spell in HoldTexts'
// order, which no text holds.
func manyHolderRows() []holdRow {
	var rows []holdRow
	for n := 1; n <= 20; n++ {
		rows = append(rows, holdRow{fmt.Sprintf("p%02d", n), new(fmt.Sprintf("Paragraph %d of its own, %s.", n, strings.Repeat("and more", n)))})
	}
	pairEnd := "A straddling pair ends with tail-one"
	pairStart := "head-two starts the pair"
	pairStart += strings.Repeat("!", len(pairEnd)-len(pairStart))
	return append(rows, holdRow{"sa", &pairEnd}, holdRow{"sb", &pairStart}, holdRow{"straddle", new("onehead")},
		holdRow{"only-p03", new("Paragraph 3 of its own")})
}

// A version's stored form holds each text in the longest text that contains it, so a byte of the
// version is stored once: each held row's span of its holder reads back its text byte for byte,
// no holder is held, and a deletion takes no part. Every row is also stored as the rule's own
// statement stores it, each holder searched from its start (holdTextsByScanning).
func TestHoldTextsStoresEachByteOfAVersionOnce(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		rows []holdRow
		// want is each held row's span, by id; every row with a text that is not named is its own
		// text, and every deletion the zero span. A nil want holds the rows to the reference alone,
		// and held of them held.
		want map[string]BlockSpan
		held int
	}{{
		name: "a nested list",
		rows: []holdRow{
			{"list", new("- one\n- two\n  - inner\n  - other\n- three")},
			{"p-one", new("one")},
			{"p-two", new("two")},
			{"inner-list", new("- inner\n  - other")},
			{"p-inner", new("inner")},
			{"p-other", new("other")},
			{"p-three", new("three")},
		},
		want: map[string]BlockSpan{
			"p-one":      {HeldIn: "list", Start: 2, Length: 3},
			"p-two":      {HeldIn: "list", Start: 8, Length: 3},
			"inner-list": {HeldIn: "list", Start: 14, Length: 17},
			"p-inner":    {HeldIn: "list", Start: 16, Length: 5},
			"p-other":    {HeldIn: "list", Start: 26, Length: 5},
			"p-three":    {HeldIn: "list", Start: 34, Length: 5},
		},
	}, {
		name: "A inside B inside C is held in C",
		rows: []holdRow{
			{"a", new("beta")},
			{"b", new("alpha beta gamma")},
			{"c", new("> alpha beta gamma\n> delta")},
		},
		want: map[string]BlockSpan{
			"a": {HeldIn: "c", Start: 8, Length: 4},
			"b": {HeldIn: "c", Start: 2, Length: 16},
		},
	}, {
		name: "two equal texts, the lower id holds",
		rows: []holdRow{
			{"p9", new("The same paragraph.")},
			{"p10", new("The same paragraph.")},
		},
		// "p10" sorts before "p9" byte for byte.
		want: map[string]BlockSpan{"p9": {HeldIn: "p10", Start: 0, Length: 19}},
	}, {
		name: "multibyte text before and inside the span",
		rows: []holdRow{
			{"quote", new("> Ünïcödé — before; the span: «naïve café» ends")},
			{"inner", new("«naïve café»")},
		},
		want: map[string]BlockSpan{"inner": {HeldIn: "quote", Start: 30, Length: 12}},
	}, {
		name: "an empty text is its own",
		rows: []holdRow{
			{"code", new("```\n\n```")},
			{"empty", new("")},
			{"empty-too", new("")},
		},
		want: map[string]BlockSpan{},
	}, {
		name: "a repeat inside one holder is held at its first occurrence",
		rows: []holdRow{
			{"list", new("- again\n- between\n- again")},
			{"first", new("again")},
			{"second", new("again")},
			{"between", new("between")},
		},
		want: map[string]BlockSpan{
			"between": {HeldIn: "list", Start: 10, Length: 7},
			"first":   {HeldIn: "list", Start: 2, Length: 5},
			"second":  {HeldIn: "list", Start: 2, Length: 5},
		},
	}, {
		name: "no containment",
		rows: []holdRow{
			{"h", new("# A heading")},
			{"p", new("A paragraph of its own.")},
			{"t", new("| a | b |\n| --- | --- |\n| 1 | 2 |")},
		},
		want: map[string]BlockSpan{},
	}, {
		name: "deletion rows take no part",
		rows: []holdRow{
			{"gone", nil},
			{"list", new("- kept\n- also")},
			{"kept", new("kept")},
			{"gone-too", nil},
		},
		want: map[string]BlockSpan{"kept": {HeldIn: "list", Start: 2, Length: 4}},
	}, {
		name: "a long holder, its items past its first bytes and a repeat of one",
		rows: longHolderRows(),
		held: 402,
	}, {
		name: "many holders, a row held past the first of them and none across two texts",
		rows: manyHolderRows(),
		held: 1,
	}} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			ids := make([]string, len(c.rows))
			texts := make([]*string, len(c.rows))
			byID := make(map[string]*string, len(c.rows))
			for index, r := range c.rows {
				ids[index], texts[index] = r.id, r.text
				byID[r.id] = r.text
			}
			spans := HoldTexts(ids, texts)
			if len(spans) != len(c.rows) {
				t.Fatalf("HoldTexts answered %d spans for %d rows", len(spans), len(c.rows))
			}
			reference := holdTextsByScanning(ids, texts)
			holders := map[string]bool{}
			held := 0
			for index, span := range spans {
				id := ids[index]
				if c.want != nil && span != c.want[id] {
					t.Errorf("row %s is stored as %+v, want %+v", id, span, c.want[id])
				}
				if span != reference[index] {
					t.Errorf("row %s is stored as %+v, and the rule searching each holder from its start stores it as %+v", id, span, reference[index])
				}
				if texts[index] == nil || span.HeldIn == "" {
					continue
				}
				held++
				holders[span.HeldIn] = true
				holder := byID[span.HeldIn]
				if holder == nil {
					t.Errorf("row %s is held in %s, which has no text", id, span.HeldIn)
					continue
				}
				if got := runeSubstr(*holder, span.Start, span.Length); got != *texts[index] {
					t.Errorf("row %s reads %q from its holder %s, want its text %q byte for byte", id, got, span.HeldIn, *texts[index])
				}
			}
			for index, span := range spans {
				if holders[ids[index]] && span.HeldIn != "" {
					t.Errorf("holder %s is itself held in %s", ids[index], span.HeldIn)
				}
			}
			if c.want == nil && held != c.held {
				t.Errorf("%d of the %d rows are held, want %d", held, len(c.rows), c.held)
			}
		})
	}
}
