package textparts_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/textparts"
)

func TestItemsAreTheLinesThatOpenOne(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, text string
		want       []int
		sign, gap  string
		first      int
	}{
		{name: "bullets", text: "- a\n- b\n-\n- c", want: []int{0, 4, 8, 10}, sign: "-", gap: "\n"},
		{name: "numbers", text: "9. a\n   b\n10. c\n    - d", want: []int{0, 10}, sign: ".", gap: "\n", first: 9},
		{name: "empty lines between all", text: "* a\n\n* b\n\n  c\n\n* d", want: []int{0, 5, 15}, sign: "*", gap: "\n\n"},
		{name: "one item", text: "1) a\n\n   b", want: []int{0}, sign: ")", first: 1},
		{name: "no list", text: "a"},
		{name: "nothing", text: ""},
		{name: "text below it", text: "- a\nb"},
		{name: "text that its item does not hold", text: "-   a\n  b"},
		{name: "text below an empty item and an empty line", text: "-\n\n  a"},
		{name: "two signs", text: "- a\n* b"},
		{name: "two delimiters", text: "1. a\n2) b"},
		{name: "a tab", text: "- a\n\tb"},
		{name: "a tab after the sign", text: "-\ta"},
		{name: "an empty line between some", text: "- a\n- b\n\n- c"},
		{name: "an empty line in an item of a list without", text: "- a\n\n  b\n- c"},
		{name: "two empty lines", text: "- a\n\n\n- b"},
		{name: "an empty line before it", text: "\n- a"},
	} {
		list, ok := textparts.Items(test.text)
		if ok != (test.want != nil) || ok && (!slices.Equal(list.Starts, test.want) || list.Sign != test.sign || list.Gap != test.gap || list.First != test.first) {
			t.Errorf("%s: Items = %+v, %t, want %v with %q, %q and %d", test.name, list, ok, test.want, test.sign, test.gap, test.first)
		}
	}
}

func TestItemsAloneReadsTheItemsThatComeOrGo(t *testing.T) {
	t.Parallel()
	const bullets, numbers, spaced = "- a\n- b\n  more\n- c\n- d\n- e", "3. a\n4. b\n5. c\n6. d", "- a\n\n- b\n\n- c"
	for _, test := range []struct {
		name, stored, next string
		want               []string
	}{
		{name: "one between", stored: bullets, next: "- a\n- new\n- b\n  more\n- c\n- d\n- e", want: []string{"", "- new\n"}},
		{name: "one at the start", stored: bullets, next: "- new\n" + bullets, want: []string{"", "- new\n"}},
		{name: "one at the end", stored: bullets, next: bullets + "\n- new", want: []string{"", "- new\n"}},
		{name: "one goes", stored: bullets, next: "- a\n- c\n- d\n- e", want: []string{"- b\n  more\n", ""}},
		{name: "the last goes", stored: bullets, next: "- a\n- b\n  more\n- c\n- d", want: []string{"- e\n", ""}},
		{name: "two places", stored: bullets, next: "- a\n- new\n- b\n  more\n- c\n- d\n- other\n- e", want: []string{"", "- new\n", "", "- other\n"}},
		{name: "one comes and the one before changes", stored: bullets, next: "- a\n- b\n  other\n- new\n- c\n- d\n- e", want: []string{"- b\n  more\n", "- b\n  other\n- new\n"}},
		{name: "one that starts as the one after", stored: bullets, next: "- a\n- b\n- b\n  more\n- c\n- d\n- e", want: []string{"", "- b\n"}},
		{name: "with empty lines", stored: spaced, next: spaced + "\n\n- new", want: []string{"", "- new\n\n"}},
		{name: "the last goes, with empty lines", stored: spaced, next: "- a\n\n- b", want: []string{"- c\n\n", ""}},
		{name: "a number at the end", stored: numbers, next: numbers + "\n7. new", want: []string{"", "7. new\n"}},
		{name: "the last number goes", stored: numbers, next: "3. a\n4. b\n5. c", want: []string{"6. d\n", ""}},
		{name: "a number between", stored: numbers, next: "3. a\n4. new\n5. b\n6. c\n7. d", want: []string{"4. b\n5. c\n6. d\n", "4. new\n5. b\n6. c\n7. d\n"}},
		{name: "a number between that no other follows", stored: numbers, next: "3. a\n4. new\n4. b\n5. c\n6. d"},
		{name: "another first number", stored: numbers, next: "1. a\n4. b\n5. c\n6. d\n7. e"},
		{name: "as many items", stored: bullets, next: strings.Replace(bullets, "c", "new", 1)},
		{name: "every item", stored: bullets, next: "- x\n- y"},
		{name: "one item is left", stored: bullets, next: "- a"},
		{name: "empty lines come", stored: "- a\n- b", next: "- a\n\n- b\n\n- c"},
		{name: "another sign", stored: "- a\n- b", next: "* a\n* b\n* c"},
		{name: "no list any more", stored: bullets, next: bullets + "\ntext"},
	} {
		list, parts, ok := textparts.ItemsAlone(test.stored, test.next)
		var got []string
		for _, part := range parts {
			got = append(got, (test.stored + list.Gap)[part.Stored.Start:part.Stored.End], (test.next + list.Gap)[part.New.Start:part.New.End])
		}
		if ok != (test.want != nil) || !slices.Equal(got, test.want) {
			t.Errorf("%s: ItemsAlone = %q, %t, want %q", test.name, got, ok, test.want)
		}
	}
}
