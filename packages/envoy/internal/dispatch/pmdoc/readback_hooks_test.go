//go:build testhooks

package pmdoc

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"testing"
)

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
			fragment, err := ParseFragment(test.with, NewWriteBudget())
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

//nolint:paralleltest // it counts the read-backs of the whole process (CountReadBacksForTest), which a test beside it would add to.
func TestATextThatIsRefusedIsParsedOnceToMeasureItAndOnceToJudgeIt(t *testing.T) {
	doc := parsedDoc(t, "Intro.\n\nfoo <div>x</div> bar\n")
	doc.Children[1].Children = doc.Children[1].Children[1:]
	stored := renderedMarkdown(t, doc)
	want, err := RefuseMisreadStored(nil, "", doc, stored, nil)
	if err != nil || !errors.Is(want.Refusal, ErrRenderingRefused) {
		t.Fatalf("the text %q is judged %+v, %v; want it refused", stored, want, err)
	}
	var parsed []int
	defer CountReadBacksForTest(func(bytes int) { parsed = append(parsed, bytes) })()
	var kept WrittenReadBack

	MeasureRendering(doc, stored, &kept)
	got, err := RefuseMisreadStored(nil, "", doc, stored, &kept)

	if err != nil || fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("the text is judged %+v, %v once it was measured; want %+v", got, err, want)
	}
	if !slices.Equal(parsed, []int{len(stored), len(stored)}) {
		t.Errorf("measuring and judging the text parsed %v bytes, want its %d bytes twice", parsed, len(stored))
	}
}

//nolint:paralleltest // it installs another block schema, which the whole process reads (useTestBlockSchema).
func TestAKeptReadBackAnswersOnlyUnderTheSchemaItWasReadWith(t *testing.T) {
	const before = "Intro.\n\nBody.\n"
	doc, edited := parsedDoc(t, before), parsedDoc(t, before+"\n:::requirement{#r1}\nIt holds.\n:::\n")
	EnsureBlockIDs(doc)
	EnsureBlockIDs(edited)
	stored := renderedMarkdown(t, edited)
	var kept WrittenReadBack
	if err := RefuseMisreadWrite(doc, edited, &kept); err != nil || kept.Tree == nil || kept.Markdown != stored {
		t.Fatalf("the added requirement is refused as %v and the reading of %q is kept, want it taken and the reading of %q", err, kept.Markdown, stored)
	}
	var older BlockSchema
	if err := json.Unmarshal(manifestAsOf(t, 2), &older); err != nil {
		t.Fatal(err)
	}
	useTestBlockSchema(t, older)
	want, err := RefuseMisreadStored(doc, before, edited, stored, nil)
	if err != nil || !errors.Is(want.Refusal, ErrUnknownElement) {
		t.Fatalf("a new read-back, once a schema without requirements is installed, answers %+v, %v; want ErrUnknownElement", want, err)
	}
	got, err := RefuseMisreadStored(doc, before, edited, stored, &kept)
	if err != nil || fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("the kept read-back, once a schema without requirements is installed, answers %+v, %v; want the new one's %+v", got, err, want)
	}
}

//nolint:paralleltest // it installs another block schema, which the whole process reads (useTestBlockSchema).
func TestTheChangedBlocksDecideOnlyUnderTheSchemaTheDocumentWasReadWith(t *testing.T) {
	doc := parsedDoc(t, "Intro.\n\nOne.\n\nTwo.\n\nThree.\n\nFour.\n\nThe last paragraph is longer than the ones before it are together.\n")
	EnsureBlockIDs(doc)
	before, _ := readWhole(t, "before", doc)
	edited := cloneNode(doc)
	edited.Children[1].Children = []*Node{{Type: "text", Text: "Changed."}}
	after, _ := readWhole(t, "after", edited)
	read := func() bool {
		return before.ReadChanges(edited, after.Markdown, after.Layout, before.RunsTo(edited), nil).Known()
	}
	if !read() {
		t.Fatal("the changed block does not decide under the schema the document was read with")
	}
	var older BlockSchema
	if err := json.Unmarshal(manifestAsOf(t, 2), &older); err != nil {
		t.Fatal(err)
	}
	useTestBlockSchema(t, older)
	if read() {
		t.Error("the changed block decides under a schema that the rest of the document was not read with")
	}
}
