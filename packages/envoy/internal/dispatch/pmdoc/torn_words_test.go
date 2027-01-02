package pmdoc

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
)

func tornRecord(t *testing.T, parts string) string {
	t.Helper()
	if parts == "" {
		return ""
	}
	var record []TornPart
	for _, part := range strings.Split(parts, "|") {
		block, words, _ := strings.Cut(part, "=")
		record = append(record, TornPart{BlockID: block, Words: words})
	}
	encoded, err := json.Marshal(record)
	if err != nil {
		t.Fatalf("encode the record %q: %v", parts, err)
	}
	return string(encoded)
}

func markedTable(cells ...string) *Node {
	rowOf := func(kind, cell string, marks []Mark, texts []string) *Node {
		row := &Node{Type: kind}
		for _, text := range texts {
			row.Children = append(row.Children, &Node{Type: cell, Children: []*Node{{Type: "paragraph", Children: []*Node{{Type: "text", Text: text, Marks: marks}}}}})
		}
		return row
	}
	return &Node{Type: "table", Children: []*Node{rowOf("table_header_row", "table_header", nil, cells), rowOf("table_row", "table_cell", []Mark{placeMark}, cells)}}
}

func TestTornWordsBelongToTheirRowByTheirBlockOrTheirWords(t *testing.T) {
	t.Parallel()
	const halves = "own=blue|y=sky"
	for _, row := range []struct {
		name, text, quote, recorded string
		want, reads                 string
		beside                      []string
		records                     string
	}{
		{"parted", "own:A [blue]|x:x|y:[ sky].", "blue sky", "", "own:A [blue]|x:x|y: sky.", "blue", []string{" sky"}, halves},
		{"parted, and this part changed", "own:A [azure]|x:x|y:[ sky].", "blue sky", "", "own:A [azure]|x:x|y: sky.", "azure", []string{" sky"}, "own=azure|y=sky"},
		{"parted, and the other part changed", "own:A [blue]|x:x|y:[ sea].", "blue sky", "", "own:A [blue]|x:x|y: sea.", "blue", []string{" sea"}, "own=blue|y=sea"},
		{"parted, beside a changed copy", "own:[blue]|x:x|y:[ sky]|z:[grey sky]", "blue sky", "", "own:[blue]|x:x|y: sky|z:grey sky", "blue", []string{" sky", "grey sky"}, halves},
		{"never torn: a changed copy beside the changed original", "own:[azure sky]|x:x|y:[grey sky]", "blue sky", "", "own:[azure sky]|x:x|y:grey sky", "azure sky", []string{"grey sky"}, ""},
		{"still apart", "own:A [blue]|x:x|y:[ sky].", "blue", halves, "own:A [blue]|x:x|y: sky.", "blue", []string{" sky"}, halves},
		{"together", "own:A [blue]|y:[ sky].", "blue", halves, "own:A [blue]|y:[ sky].", "blue  sky", nil, ""},
		{"together with no record", "own:A [blue]|y:[ sky].", "blue", "", "own:A [blue]|y: sky.", "blue", []string{" sky"}, ""},
		{"together, and both changed in that step", "own:A [azure]|y:[ sea].", "blue", halves, "own:A [azure]|y:[ sea].", "azure  sea", nil, ""},
		{"together in one paragraph", "own:A [blue sky].", "blue", halves, "own:A [blue sky].", "blue sky", nil, ""},
		{"together in one paragraph, and changed in that step", "own:A [azure sky].", "blue", halves, "own:A [azure sky].", "azure sky", nil, ""},
		{"the other part deleted", "own:A [blue]|x:x", "blue", halves, "own:A [blue]|x:x", "blue", nil, halves},
		{"the other part deleted, and a word typed behind this one", "own:A [blue moon]|x:x", "blue", halves, "own:A [blue moon]|x:x", "blue moon", nil, "own=blue moon|y=sky"},
		{"the quote deleted, and the other part left", "x:x|y:[ sky].", "blue", halves, "x:x|y:[ sky].", " sky", nil, "y=sky|own=blue"},
		{"the quote deleted, and a changed copy of it left beside the other part", "x:x|y:[ sky].|z:[blues]", "blue", halves, "x:x|y:[ sky].|z:blues", " sky", []string{"blues"}, "y=sky|own=blue"},
		{"an edited copy directly beside this part, the other deleted", "own:[blue]|z:[grey]", "blue", halves, "own:[blue]|z:grey", "blue", []string{"grey"}, halves},
		{"an exact copy directly beside this part", "own:[blue]|z:[blue]|y:[sky]", "blue", halves, "own:[blue]|z:blue|y:sky", "blue", []string{"sky"}, halves},
		{"an exact copy above, and this part changed in that step", "z:[blue]|own:[azure]|x:x|y:[sky]", "blue", halves, "z:blue|own:[azure]|x:x|y:sky", "azure", []string{"sky"}, "own=azure|y=sky"},
		{"an edited copy with the block id of the other part", "own:[blue]|y:[sea]|x:x|y:[sky]", "blue", halves, "own:[blue]|y:sea|x:x|y:sky", "blue", []string{"sea", "sky"}, halves},
		{"white space left in the block of the other part", "own:A [blue]|y:[ ]now.", "blue", halves, "own:A [blue]|y: now.", "blue", []string{" "}, halves},
		{"the other part in another block", "own:[blue]|x:x|z:[sky]", "blue", halves, "own:[blue]|x:x|z:sky", "blue", []string{"sky"}, "own=blue|z=sky"},
		{"the other part torn again", "own:[red]|x:x|y:[blue]|w:w|z:[ sky]", "red", "own=red|y=blue sky", "own:[red]|x:x|y:blue|w:w|z: sky", "red", []string{"blue", " sky"}, "own=red|y=blue|z=sky"},
		{"the other part torn again, and a piece of it is the quote", "own:[blue]|x:x|y:[ sky]|w:w|z:[blue]", "blue", "own=blue|y=sky blue", "own:[blue]|x:x|y: sky|w:w|z:blue", "blue", []string{" sky", "blue"}, "own=blue|y=sky|z=blue"},
		{"the other part torn again, and its last piece is the quote and stands in the other piece too", "own:[a]|x:x|y:[ banan]|w:w|z:[a]", "a", "own=a|y=banana", "own:[a]|x:x|y: banan|w:w|z:a", "a", []string{" banan", "a"}, "own=a|y=banan|z=a"},
		{"parted, and the id of the other block holds a character that the database stores in no text", "own:[blue]|x:x|y\x00:[ sky]", "blue sky", "", "own:[blue]|x:x|y\x00: sky", "blue", []string{" sky"}, "own=blue|=sky"},
		{"the other part is edited until it is the quote", "own>a:[pump]|x:x|b:[pump]", "pump", "a=pump|b=pump twice", "own>a:[pump]|x:x|b:pump", "pump", []string{"pump"}, "a=pump|b=pump"},
		{"a copy of the quote, which the other part holds too", "own>a:[pump]|x:x|b:[pump twice]|z:[pump]", "pump", "a=pump|b=pump twice", "own>a:[pump]|x:x|b:pump twice|z:pump", "pump", []string{"pump twice"}, "a=pump|b=pump twice"},
		{"the parts change places", "own>b:[pump twice]|x:x|a:[pump]", "pump", "a=pump|b=pump twice", "own>b:pump twice|x:x|a:[pump]", "pump", []string{"pump twice"}, "b=pump twice|a=pump"},
		{"together, and both parts hold the quote", "own>a:[pump]|own>b:[pump twice]", "pump", "a=pump|b=pump twice", "own>a:[pump]|own>b:[pump twice]", "pump pump twice", nil, ""},
		{"more parts than the record names, apart", "own:[blue]|x:x|y:[blue]", "blue", "=", "own:[blue]|x:x|y:blue", "blue", []string{"blue"}, "="},
		{"more parts than the record names, together", "own:[blue]|y:[sky]", "blue", "=", "own:[blue]|y:sky", "blue", []string{"sky"}, "="},
		{"more parts than the record names, the others deleted", "own:[blue]|x:x", "blue", "=", "own:[blue]|x:x", "blue", nil, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			doc := placeLayout(row.text)
			find := PlaceRow{Mark: MarkRef{Type: "proofComment", ID: "c1"}, Quote: row.quote, BlockID: "own", TornParts: tornRecord(t, row.recorded)}
			place, found, err := NewPlaceFinder(NewQuoteFinder(doc), []PlaceRow{find}).Find(find)
			if err != nil || !found {
				t.Fatalf("find the place: %t, %v", found, err)
			}
			at := layoutOf(doc, func(position int, _ bool) bool { return place.Range.From <= position && position < place.Range.To })
			if beside := quotesOf(place.Beside); at != row.want || place.Quote != row.reads || !slices.Equal(beside, row.beside) {
				t.Errorf("the place is %q, reads %q, beside it %q; want %q, %q, %q", at, place.Quote, beside, row.want, row.reads, row.beside)
			}
			if want := tornRecord(t, row.records); place.TornParts != want {
				t.Errorf("the record is %s, want %s", place.TornParts, want)
			}
		})
	}
}

func TestAMarkOnFrontMatterIsNoTextOfItsComment(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ layout, quote, recorded, beside, want string }{
		{"own:[blue]|x:x|y:[sky]", "blue sky", "", "sky", "own=blue|y=sky"},
		{"own:[blue]|x:x|y:[sky]", "blue", "own=blue|y=sky", "sky", "own=blue|y=sky"},
		{"x:x|own:A [blue]", "blue sky", "", "", ""},
		{"x:x|own:A [blue]", "blue", "own=blue|y=sky", "", "own=blue|y=sky"},
		{"x:x|own:A [blue]", "blue", "=sky|own=blue", "", "own=blue|=sky"},
	} {
		doc := placeLayout(row.layout)
		doc.Children = slices.Insert(doc.Children, 0, &Node{Type: "frontmatter", Children: []*Node{{Type: "text", Text: "sky", Marks: []Mark{placeMark}}}})
		find := PlaceRow{Mark: MarkRef{Type: "proofComment", ID: "c1"}, Quote: row.quote, BlockID: "own", TornParts: tornRecord(t, row.recorded)}
		place, found, err := NewPlaceFinder(NewQuoteFinder(doc), []PlaceRow{find}).Find(find)
		if err != nil || !found {
			t.Fatalf("%q with the record %q: find the place: %t, %v", row.layout, row.recorded, found, err)
		}
		if beside, want := strings.Join(quotesOf(place.Beside), "|"), tornRecord(t, row.want); place.Quote != "blue" || beside != row.beside || place.TornParts != want {
			t.Errorf("%q with the record %q: the place reads %q with %q beside it and the record %s; want blue, %q and %s", row.layout, row.recorded, place.Quote, beside, place.TornParts, row.beside, want)
		}
	}
}

func TestAPanicInTheSearchOfAPlaceIsItsError(t *testing.T) {
	t.Parallel()
	for name, row := range map[string]PlaceRow{
		"before the place is chosen": {Quote: "blue", TornParts: tornRecord(t, "own=blue|y=sky")},
		"after the place is chosen":  {Quote: "blue sky"},
	} {
		row.Mark, row.BlockID = MarkRef{Type: "proofComment", ID: "c1"}, "own"
		finder := NewPlaceFinder(NewQuoteFinder(placeLayout("own:[blue]|x:x|y:[sky]")), []PlaceRow{row})
		finder.textblocks = nil
		if place, found, err := finder.Find(row); !errors.Is(err, ErrPanic) || found || place.Quote != "" {
			t.Errorf("%s: a finder that lost its blocks answers the place %q, %t and the error %v, want no place and ErrPanic", name, place.Quote, found, err)
		}
	}
}

func TestACopyAboveATornPartStaysOutBesideATableOfTheSameWords(t *testing.T) {
	t.Parallel()
	doc := placeLayout("y:[b1 b2]|own:[b1 b2]|x:x")
	doc.Children = append(doc.Children, markedTable("b1", "b2"))
	find := PlaceRow{Mark: MarkRef{Type: "proofComment", ID: "c1"}, Quote: "b1 b2", BlockID: "own", TornParts: tornRecord(t, "own=b1 b2|gone=b3")}
	place, found, err := NewPlaceFinder(NewQuoteFinder(doc), []PlaceRow{find}).Find(find)
	if err != nil || !found {
		t.Fatalf("find the place: %t, %v", found, err)
	}
	if place.Quote != "b1 b2" || len(place.Beside) > 0 || place.TornParts != find.TornParts {
		t.Errorf("the place reads %q with %q beside it and the record %s; want b1 b2 alone and the record as it was", place.Quote, quotesOf(place.Beside), place.TornParts)
	}
}

func TestTheRecordOfTornWordsNamesEachBlockUpToItsBound(t *testing.T) {
	t.Parallel()
	for _, blocks := range []int{MaxTornParts, MaxTornParts + 1} {
		var layout, quote []string
		for block := range blocks {
			name := fmt.Sprintf("b%d", block)
			layout, quote = append(layout, name+":[w"+name+"]", fmt.Sprintf("x%d:x", block)), append(quote, "w"+name)
		}
		find := PlaceRow{Mark: MarkRef{Type: "proofComment", ID: "c1"}, Quote: strings.Join(quote, " "), BlockID: "b0"}
		place, found, err := NewPlaceFinder(NewQuoteFinder(placeLayout(strings.Join(layout, "|"))), []PlaceRow{find}).Find(find)
		if err != nil || !found {
			t.Fatalf("find the place in %d blocks: %t, %v", blocks, found, err)
		}
		var record []TornPart
		if err := json.Unmarshal([]byte(place.TornParts), &record); err != nil {
			t.Fatalf("read the record of %d blocks, %q: %v", blocks, place.TornParts, err)
		}
		if named := blocks <= MaxTornParts; named && len(record) != blocks || !named && !slices.Equal(record, []TornPart{{}}) {
			t.Errorf("the record of %d blocks has %d entries, the first %+v", blocks, len(record), record[0])
		}
	}
}

func TestTornWordsTakeNoTextOfAnotherRowOfTheirMark(t *testing.T) {
	t.Parallel()
	doc := placeLayout("own:[blue]|other:[sky]|x:x")
	mark := MarkRef{Type: "proofComment", ID: "c1"}
	row := PlaceRow{Mark: mark, Quote: "blue", BlockID: "own", TornParts: tornRecord(t, "own=blue|gone=sky")}
	for _, rows := range [][]PlaceRow{{row}, {row, {Mark: mark, Quote: "sky", BlockID: "other"}}} {
		want, recorded := "blue sky", ""
		if len(rows) > 1 {
			want, recorded = "blue", row.TornParts
		}
		place, found, err := NewPlaceFinder(NewQuoteFinder(doc), rows).Find(row)
		if err != nil || !found {
			t.Fatalf("find the place among %d rows: %t, %v", len(rows), found, err)
		}
		if place.Quote != want || len(place.Beside) > 0 || place.TornParts != recorded {
			t.Errorf("among %d rows the place reads %q with %q beside it and the record %q, want %q, nothing and %q",
				len(rows), place.Quote, quotesOf(place.Beside), place.TornParts, want, recorded)
		}
	}
}
