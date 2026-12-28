package pmdoc

import (
	"reflect"
	"strings"
	"testing"

	"github.com/reearth/ygo/crdt"
)

func TestLiveEditFinderMatchesTheWholeEditFinder(t *testing.T) {
	t.Parallel()
	zero, one, past := 0, 1, 7
	rows := []struct {
		name, markdown, quote, method string
		occurrence                    *int
	}{
		{name: "normalized inside beats exact span", markdown: "A\n\nB\n\nA  B\n", quote: "A B", method: "written", occurrence: &zero},
		{name: "spelling inside beats exact span", markdown: "A\n\nB\n\nA  B\n", quote: "A B", method: "spelling", occurrence: &zero},
		{name: "span ignores occurrence", markdown: "A\n\nB\n", quote: "A B", method: "written", occurrence: &past},
		{name: "spelling span ignores occurrence", markdown: "A\n\nB\n", quote: "A B", method: "spelling", occurrence: &past},
		{name: "gap remains inside preceding image paragraph", markdown: "a![image](https://example.com/image)\n\nb\n", quote: "a ", method: "written"},
		{name: "heading markdown", markdown: "## **Ready**\n\nAfter.\n", quote: "# **Ready**", method: "spelling"},
		{name: "list markdown", markdown: "- ship **now**\n\nAfter.\n", quote: "- ship **now**", method: "list"},
		{name: "task markdown", markdown: "- [x] ship **now**\n", quote: "- [x] ship **now**", method: "list"},
		{name: "selected repeated markdown", markdown: "**word word word**\n", quote: "**word**", method: "spelling", occurrence: &one},
		{name: "unicode positions", markdown: "😀 **go**.\n", quote: "**go**", method: "spelling"},
		{name: "link spelling", markdown: "Send [this](https://example.com/one \"First\") now.\n", quote: "[this](https://example.com/two \"Second\")", method: "spelling"},
		{name: "literal markdown spells nothing", markdown: "`**word**`\n", quote: "**word**", method: "spelling"},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			tree, err := ParseRendering(row.markdown)
			if err != nil {
				t.Fatal(err)
			}
			valid, err := ValidateDocument(tree, "the spelling finder test")
			if err != nil {
				t.Fatal(err)
			}
			whole := valid.EditQuoteFinder()
			var want Range
			var wantSpelling Spelling
			switch row.method {
			case "written":
				want, err = whole.FindWritten(row.quote, row.occurrence)
			case "list":
				want, wantSpelling, err = whole.FindListItem(row.quote, row.occurrence)
			default:
				want, wantSpelling, err = whole.FindSpelling(row.quote, row.occurrence, nil)
			}
			if err != nil {
				t.Fatalf("whole edit finder: %v", err)
			}
			doc, fragment := writeTree(t, tree)
			var got Range
			var needle string
			var reads int
			if err := doc.TransactE(func(txn *crdt.Transaction) error {
				live := NewLiveFinder(txn, fragment)
				var err error
				switch row.method {
				case "written":
					got, err = live.FindWritten(row.quote, row.occurrence)
				case "list":
					got, needle, err = live.FindListItem(row.quote, row.occurrence)
				default:
					got, needle, err = live.FindSpelling(row.quote, row.occurrence, nil)
				}
				reads = live.WholeReads()
				return err
			}); err != nil {
				t.Fatal(err)
			}
			if got != want || reads != 0 {
				t.Fatalf("streamed range %+v, whole reads %d; want %+v and no whole read", got, reads, want)
			}
			var gotSpelling Spelling
			if needle != "" {
				at, found := ContainingTextblock(tree, got.From)
				if !found {
					t.Fatal("selected markdown match has no textblock")
				}
				var spelled bool
				gotSpelling, spelled = at.SpellingOf(CurrentSchemaContext(), got, needle)
				if !spelled {
					t.Fatal("selected markdown match has no local spelling")
				}
			}
			if !reflect.DeepEqual(gotSpelling, wantSpelling) {
				t.Errorf("streamed spelling %+v; want whole spelling %+v", gotSpelling, wantSpelling)
			}
		})
	}
}

//nolint:paralleltest // testing.AllocsPerRun changes GOMAXPROCS.
func TestLiveEditFinderSelectsARepeatedMarkdownOccurrenceWithoutPerMatchAllocations(t *testing.T) {
	measure := func(repeats int) float64 {
		tree := document(paragraphOf(textOf(strings.TrimSpace(strings.Repeat("word ", repeats)), Mark{Type: "strong"})))
		doc, fragment := writeTree(t, tree)
		occurrence := repeats - 1
		var got Range
		var needle string
		var reads int
		var findErr error
		allocs := testing.AllocsPerRun(5, func() {
			doc.Transact(func(txn *crdt.Transaction) {
				finder := NewLiveFinder(txn, fragment)
				got, needle, findErr = finder.FindSpelling("**word**", &occurrence, nil)
				reads = finder.WholeReads()
			})
		})
		want := Range{From: 1 + occurrence*5, To: 5 + occurrence*5}
		if findErr != nil || got != want || needle != "**word**" || reads != 0 {
			t.Fatalf("%d matches: range %+v, needle %q, whole reads %d, error %v; want %+v, markdown needle and no whole read", repeats, got, needle, reads, findErr, want)
		}
		return allocs
	}
	small, large := measure(8), measure(512)
	if large > small+4 {
		t.Errorf("selecting among 512 matches allocates %.0f times, versus %.0f among 8; want no per-match allocation", large, small)
	}
}
