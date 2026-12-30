//go:build testhooks

package pmdoc

import "testing"

//nolint:paralleltest // it counts the read-backs of the whole process (CountReadBacksForTest), which a test beside it would add to.
func TestTheThreeChecksParseTheSameMarkdownOnce(t *testing.T) {
	const before = "Intro.\n\nBody.\n\nMiddle.\n\n- kept\n- too\n\nBeside.\n"
	for _, test := range []struct {
		name, replaced, with string
		added                bool
		stored               string
		settling, parses     int
	}{
		{name: "an added paragraph", replaced: "Body.", with: "Added.", added: true, settling: 0, parses: 1,
			stored: "Intro.\n\nBody.\n\nAdded.\n\nMiddle.\n\n- kept\n- too\n\nBeside.\n"},
		{name: "a paragraph replaced by two", replaced: "Body.", with: "One.\n\nTwo.", settling: 0, parses: 1,
			stored: "Intro.\n\nOne.\n\nTwo.\n\nMiddle.\n\n- kept\n- too\n\nBeside.\n"},
		{name: "a paragraph replaced by a list whose spacing agrees", replaced: "Body.", with: "- one\n- two", settling: 1, parses: 1,
			stored: "Intro.\n\n- one\n- two\n\nMiddle.\n\n- kept\n- too\n\nBeside.\n"},
		{name: "a paragraph beside a list replaced by a list", replaced: "Beside.", with: "- one\n- two", settling: 1, parses: 1,
			stored: "Intro.\n\nBody.\n\nMiddle.\n\n- kept\n- too\n\n* one\n* two\n"},
		{name: "an item's paragraph replaced by blocks that spread the item", replaced: "kept", with: "One.\n\nTwo.\n\n- three", settling: 1, parses: 2,
			stored: "Intro.\n\nBody.\n\nMiddle.\n\n- One.\n\n  Two.\n\n  - three\n- too\n\nBeside.\n"},
	} {
		t.Run(test.name, func(t *testing.T) {
			doc := parsedDoc(t, before)
			EnsureBlockIDs(doc)
			valid, err := ValidateDocument(doc, "Splice")
			if err != nil {
				t.Fatal(err)
			}
			fragment, err := ParseFragment(test.with, false, NewWriteBudget())
			if err != nil {
				t.Fatal(err)
			}
			_, at := blockOfText(t, doc, test.replaced)
			first, last, err := valid.BlockIndexes(Range{From: at.From + 1, To: at.To - 1})
			if err != nil {
				t.Fatal(err)
			}
			if test.added {
				at.From = at.To
			}
			after, err := valid.Splice(at, fragment)
			if err != nil {
				t.Fatal(err)
			}
			var parsed []int
			defer CountReadBacksForTest(func(bytes int) { parsed = append(parsed, bytes) })()

			var kept WrittenReadBack
			settled := AgreeWithReadBack(doc, after, first, last+len(after.Children)-len(doc.Children), true, &kept)
			settling := len(parsed)
			refused := RefuseMisreadWrite(doc, settled, &kept)
			stored := renderedMarkdown(t, settled)
			verdict, err := RefuseMisreadStored(doc, before, settled, stored, &kept)

			if refused != nil || verdict.Refusal != nil || err != nil {
				t.Fatalf("the edit is refused: %v, %v, %v", refused, verdict.Refusal, err)
			}
			if stored != test.stored {
				t.Errorf("the document is stored as %q, want %q", stored, test.stored)
			}
			if settling != test.settling || len(parsed) != test.parses {
				t.Errorf("the three checks parsed documents of %v bytes, %d of them to settle the spacing of lists; want %d and %d", parsed, settling, test.parses, test.settling)
			}
		})
	}
}
