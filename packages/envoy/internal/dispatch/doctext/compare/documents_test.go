package compare_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/doctext/compare"
	"github.com/sjawhar/envoy/internal/dispatch/doctext/doctexttest"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

const (
	plainText  = "one\n\ntwo\n"
	heading    = "# one\n"
	callout    = ":::callout{#c1 kind=\"note\" title=\"T\"}\nhi\n:::\n"
	codeInItem = "- item\n\n  ```\n  a\n\n  b\n  ```\n"
	oldAsk     = ":::ask{#a urgency=\"med\" multiple=\"false\" state=\"open\"}\nWhich?\n\n- REST: a\n- gRPC: b\n\nmore\n:::\n"
)

func reading(change func(read *doctext.Reading)) doctexttest.Codec {
	return doctexttest.Codec{
		WriterNumber: doctext.EditorWriter,
		ReadFunc: func(ctx context.Context, pieces []doctext.Piece) ([]doctext.Reading, error) {
			readings, err := doctext.Go().Read(ctx, pieces)
			for index := range readings {
				change(&readings[index])
			}
			return readings, err
		},
	}
}

func writing(change func(written *doctext.Writing)) doctexttest.Codec {
	return doctexttest.Codec{
		WriterNumber: doctext.EditorWriter,
		WriteFunc: func(ctx context.Context, runs []doctext.Run) ([]doctext.Writing, error) {
			writings, err := doctext.Go().Write(ctx, runs)
			for index := range writings {
				change(&writings[index])
			}
			return writings, err
		},
	}
}

func writingText(text string) doctexttest.Codec {
	return rewriting(func(string) string { return text })
}

func rewriting(rewrite func(text string) string) doctexttest.Codec {
	return writing(func(written *doctext.Writing) {
		old, text := written.Markdown, rewrite(written.Markdown)
		from, after := 0, 0
		for from < min(len(old), len(text)) && old[from] == text[from] {
			from++
		}
		for after < min(len(old), len(text))-from && old[len(old)-1-after] == text[len(text)-1-after] {
			after++
		}
		end, by := len(old)-after, len(text)-len(old)
		for index, start := range written.Starts {
			if start > from && start >= end {
				written.Starts[index] += by
			}
		}
		for index, offset := range written.Offsets {
			if offset.From > from && offset.From >= end {
				written.Offsets[index].From += by
			}
			if offset.To >= end {
				written.Offsets[index].To += by
			}
		}
		written.Markdown = text
	})
}

func placing(change func(places *doctext.Places)) doctexttest.Codec {
	return doctexttest.Codec{
		WriterNumber: doctext.EditorWriter,
		PlacesFunc: func(ctx context.Context, pieces []doctext.Piece) ([]doctext.Places, error) {
			places, err := doctext.Go().Places(ctx, pieces)
			for index := range places {
				change(&places[index])
			}
			return places, err
		},
	}
}

func refusing(err error) doctexttest.Codec {
	return reading(func(read *doctext.Reading) { *read = doctext.Reading{Refused: err} })
}

func compared(t *testing.T, documents compare.Documents, markdown string) compare.Found {
	t.Helper()
	found, err := documents.Compare(t.Context(), markdown)
	if err != nil {
		t.Fatalf("Compare(%q): %v", markdown, err)
	}
	return found
}

func kindsOf(found compare.Found) []compare.Kind {
	var kinds []compare.Kind
	for _, fault := range found.Faults {
		if !slices.Contains(kinds, fault.Kind) {
			kinds = append(kinds, fault.Kind)
		}
	}
	return kinds
}

func TestTheJudgeTellsEachFault(t *testing.T) {
	t.Parallel()
	size := func(limit int) error { return fmt.Errorf("%w: more than %d elements", pmdoc.ErrTooManyElements, limit) }
	for _, row := range []struct {
		name, markdown string
		editor         doctexttest.Codec
		want           compare.Kind
	}{
		{"another type", plainText, reading(func(read *doctext.Reading) { read.Blocks[1].Type = "blockquote" }), compare.AnotherBlock},
		{"a block less", plainText, reading(func(read *doctext.Reading) { read.Blocks, read.Starts = read.Blocks[:1], read.Starts[:1] }), compare.AnotherBlock},
		{"another letter", plainText, reading(func(read *doctext.Reading) { read.Blocks[1].Children[0].Text = "twO" }), compare.AnotherBlock},
		{"a lost mark", "a **b**\n", reading(func(read *doctext.Reading) { read.Blocks[0].Children[1].Marks = nil }), compare.AnotherMark},
		{"a lost id", callout, reading(func(read *doctext.Reading) { read.Blocks[0].Attrs.BlockID = pmdoc.Null[string]() }), compare.AnotherID},
		{"another attribute", heading, reading(func(read *doctext.Reading) {
			read.Blocks[0].Attrs.Core = pmdoc.HeadingAttrs{Level: pmdoc.Some(2.0)}
		}), compare.AnotherAttribute},
		{"another attribute of a typed block", callout, reading(func(read *doctext.Reading) { read.Blocks[0].Attrs.Block["title"] = "U" }), compare.AnotherAttribute},
		{"another start", plainText, reading(func(read *doctext.Reading) { read.Starts[1]-- }), compare.AnotherStart},
		{"a link definition that one copy overlooks", plainText, reading(func(read *doctext.Reading) { read.Links = true }), compare.AnotherDefinition},
		{"another place of a typed block", callout, reading(func(read *doctext.Reading) { read.Source[0].Typed.To-- }), compare.AnotherPlace},
		{"another saved attribute of a typed block", callout, reading(func(read *doctext.Reading) { read.Source[0].Typed.Attributes = nil }), compare.AnotherPlace},
		{"a refusal that one copy gives", plainText, refusing(pmdoc.ErrBlockHTML), compare.AnotherRefusal},
		{"another refusal of the same kind", "<div>\n", refusing(fmt.Errorf("%w: line 2", pmdoc.ErrBlockHTML)), compare.AnotherRefusal},
		{"a broken typed block that one copy overlooks", oldAsk, reading(func(read *doctext.Reading) { read.Broken = nil }), compare.AnotherRefusal},
		{"another verdict on size", plainText, refusing(size(10)), compare.AnotherSize},
		{"another answer whether a reference stands in code", "`CORE-1`\n", placing(func(places *doctext.Places) { places.Code = nil }), compare.AnotherCode},
		{"another question", oldAsk, placing(func(places *doctext.Places) { places.Questions[0].ID = "b" }), compare.AnotherQuestion},
		{"a text that one copy does not write", plainText, writing(func(written *doctext.Writing) { *written = doctext.Writing{Refused: pmdoc.ErrSchema} }), compare.NotWritten},
		{"a text that does not read back for its own writer", plainText, writing(func(written *doctext.Writing) {
			written.Same, written.Refused = false, pmdoc.ErrMisreadRendering
		}), compare.NotWritten},
		{"a text that reads as another document", plainText, writingText("# one\n\ntwo\n"), compare.ReadsOtherwise},
		{"another place of a written block", plainText, writing(func(written *doctext.Writing) { written.Offsets[1].From-- }), compare.AnotherOffset},
		{"another start of a written block", plainText, writing(func(written *doctext.Writing) { written.Starts[1]-- }), compare.AnotherOffset},
	} {
		found := compared(t, compare.Documents{Pmdoc: doctext.Go(), Editor: row.editor}, row.markdown)
		if kinds := kindsOf(found); !slices.Equal(kinds, []compare.Kind{row.want}) {
			t.Errorf("%s: %+v, want only %q", row.name, found.Faults, row.want)
		}
	}
}

func TestTheJudgeTakesWhatIsTheSameDocument(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, markdown string
		pmdoc, editor  doctext.Codec
		spelling       string
	}{
		{"the same answers", plainText + "\n" + callout, doctext.Go(), doctexttest.Renumbered(doctext.EditorWriter), ""},
		{"an address written twice", "a <https:./u.test>\n", writingText("a [https:./u.test](https:./u.test)\n"), writingText("a <https:./u.test>\n"), "an address written twice"},
		{"a mail address written twice", "a <b@c.test>\n", writingText("a [b@c.test](mailto:b@c.test)\n"), writingText("a <b@c.test>\n"), "an address written twice"},
		{"a backslash for a reference", "a\\_b\n", writingText("a&#95;b\n"), writingText("a\\_b\n"), "a backslash for a reference"},
		{"a space less at the end of an empty line", codeInItem, doctext.Go(), rewriting(func(text string) string {
			return strings.Replace(text, "a\n  \n", "a\n\n", 1)
		}), "spaces that code does not show"},
	} {
		found := compared(t, compare.Documents{Pmdoc: row.pmdoc, Editor: row.editor, Listed: compare.Spellings}, row.markdown)
		if len(found.Faults) > 0 {
			t.Errorf("%s: %+v, want no fault", row.name, found.Faults)
		}
		if got := strings.Join(found.Spellings, ", "); got != row.spelling {
			t.Errorf("%s: the spelling %q, want %q", row.name, got, row.spelling)
		}
	}
}

func TestTheServersCopyMayEndABlockElsewhereOnlyInTheNamedForms(t *testing.T) {
	t.Parallel()
	const (
		early = "an end before the last empty lines or link definitions of a quote, a list or an item"
		late  = "an end behind the empty last lines of a code block or a footnote"
	)
	ending := func(to int) doctexttest.Codec {
		return reading(func(read *doctext.Reading) {
			read.Source = []pmdoc.SourceBlock{{Path: "0", Type: read.Blocks[0].Type, To: to}}
		})
	}
	moved := reading(func(read *doctext.Reading) {
		read.Source = []pmdoc.SourceBlock{{Path: "0", Type: "blockquote", From: 1, To: len("> a\n>")}}
	})
	for _, row := range []struct {
		name, markdown string
		server, editor string
		codec          doctext.Codec
		want           []string
	}{
		{"an empty line of a quote", "> a\n>\n\nb\n", "> a", "> a\n>", nil, []string{early}},
		{"a link definition at the end of a list", "- a\n\n  [b]: /c\n\n[b]\n", "- a", "- a\n\n  [b]: /c", nil, []string{early}},
		{"words at the end of a quote", "> a\n> b\n\nc\n", "> a", "> a\n> b", nil, nil},
		{"an empty line of a paragraph", "a\n\nb\n", "a", "a\n", nil, nil},
		{"an empty line below a code block", "```\na\n```\n\nb\n", "```\na\n```\n", "```\na\n```", nil, []string{late}},
		{"words below a code block", "```\na\n```\nb\n", "```\na\n```\nb", "```\na\n```", nil, nil},
		{"an empty line that only the editor counts to a code block", "```\na\n```\n\nb\n", "```\na\n```", "```\na\n```\n", nil, nil},
		{"another start too", "> a\n>\n\nb\n", "> a", "", moved, nil},
	} {
		editor := row.codec
		if editor == nil {
			editor = ending(len(row.editor))
		}
		found := compared(t, compare.Documents{Pmdoc: ending(len(row.server)), Editor: editor}, row.markdown)
		if row.want != nil && (len(found.Faults) > 0 || !slices.Equal(found.PlaceForms, row.want)) {
			t.Errorf("%s: %+v and the forms %q, want no fault and %q", row.name, found.Faults, found.PlaceForms, row.want)
		}
		if row.want == nil && !slices.Equal(kindsOf(found), []compare.Kind{compare.AnotherPlace}) {
			t.Errorf("%s: %+v, want %q", row.name, found.Faults, compare.AnotherPlace)
		}
	}
}

func TestAnIssueInFrontMatterIsCountedApart(t *testing.T) {
	t.Parallel()
	noCode := doctexttest.Codec{
		WriterNumber: doctext.EditorWriter,
		PlacesFunc: func(_ context.Context, pieces []doctext.Piece) ([]doctext.Places, error) {
			return make([]doctext.Places, len(pieces)), nil
		},
	}
	const (
		issue = "an issue of an existing project in a code span in front matter"
		words = "words like a reference in a code span in front matter"
		other = "a code span in front matter"
	)
	documents := compare.Documents{Pmdoc: doctext.Go(), Editor: noCode, Projects: map[string]bool{"CORE": true}}
	for _, row := range []struct {
		words string
		want  []string
	}{
		{"`CORE-1`", []string{issue}},
		{"`see dispatch://CORE-1`", []string{other, words, issue}},
		{"`UTF-8`", []string{words}},
		{"`core-1`", []string{other}},
		{"`#3`", []string{words}},
	} {
		markdown := "---\na: " + row.words + "\n---\n\nb\n"
		if found := compared(t, documents, markdown); !slices.Equal(found.CodeForms, row.want) {
			t.Errorf("%q: the forms %q, want %q", markdown, found.CodeForms, row.want)
		}
	}
}

func TestABrokenTypedBlockThatBothCopiesNameMayReadOtherwise(t *testing.T) {
	t.Parallel()
	apart := func(read *doctext.Reading) {
		read.Blocks = slices.Concat(read.Blocks[0].Children, read.Blocks[1:])
		read.Starts = slices.Concat(make([]int, len(read.Blocks)-len(read.Starts)+1), read.Starts[1:])
	}
	if found := compared(t, compare.Documents{Pmdoc: doctext.Go(), Editor: reading(apart)}, oldAsk); len(found.Faults) > 0 || !found.Broken || found.Written {
		t.Errorf("a question with text after its options, read as its blocks: %+v, want no fault, no text and Broken", found)
	}
	if found := compared(t, compare.Documents{Pmdoc: doctext.Go(), Editor: reading(apart)}, callout); !slices.Equal(kindsOf(found), []compare.Kind{compare.AnotherBlock}) || found.Broken {
		t.Errorf("a typed block that keeps its rule, read as its blocks: %+v, want %q", found, compare.AnotherBlock)
	}
}

func TestAnEntryOfTheListHidesNoAddedMark(t *testing.T) {
	t.Parallel()
	hiding := compare.Spelling{Name: "any backslash", Reason: "the control of this test", Form: func(text string) string {
		return strings.ReplaceAll(text, `\`, "")
	}}
	for _, row := range []struct {
		name, markdown, editor string
		listed                 []compare.Spelling
		want                   []compare.Kind
	}{
		{"a backslash more", "pg_textsearch\n", "pg\\_textsearch\n", compare.Spellings, []compare.Kind{compare.AddedMark}},
		{"a backslash more that an entry allows", "pg_textsearch\n", "pg\\_textsearch\n", []compare.Spelling{hiding}, []compare.Kind{compare.AddedMark}},
		{"a spelling that no entry allows", "a\n\n***\n", "a\n\n* * *\n", compare.Spellings, []compare.Kind{compare.UnlistedSpelling, compare.AddedMark}},
	} {
		found := compared(t, compare.Documents{Pmdoc: doctext.Go(), Editor: writingText(row.editor), Listed: row.listed}, row.markdown)
		if kinds := kindsOf(found); !slices.Equal(kinds, row.want) {
			t.Errorf("%s: %+v, want %q", row.name, found.Faults, row.want)
		}
		generated := compared(t, compare.Documents{Pmdoc: doctext.Go(), Editor: writingText(row.editor)}, row.markdown)
		if len(generated.Faults) > 0 || len(generated.Spellings) != 1 {
			t.Errorf("%s, with no list: %+v and the spellings %q, want no fault and one spelling", row.name, generated.Faults, generated.Spellings)
		}
	}
}

func TestOtherWordsOfTheSameDocumentAreAFault(t *testing.T) {
	t.Parallel()
	documents := compare.Documents{Pmdoc: doctext.Go(), Editor: writingText("1. a\n1. b\n")}
	if found := compared(t, documents, "1. a\n2. b\n"); !slices.Equal(kindsOf(found), []compare.Kind{compare.OtherWords}) {
		t.Errorf("another number of a list's second item: %+v, want %q", found.Faults, compare.OtherWords)
	}
}

func TestBothCopiesRefuse(t *testing.T) {
	t.Parallel()
	const wide = "| a | b |\n| - | - |\n| 1 | 2 | 3 |\n"
	size := func(limit int) error { return fmt.Errorf("%w: more than %d elements", pmdoc.ErrTooManyElements, limit) }
	for _, row := range []struct {
		name, markdown string
		pmdoc, editor  doctext.Codec
		want           string
	}{
		{"a row wider than its heading", wide, doctext.Go(), doctexttest.Renumbered(doctext.EditorWriter), "the schema"},
		{"a size that each copy counts for itself", plainText, refusing(size(10)), refusing(size(12)), "size"},
	} {
		found := compared(t, compare.Documents{Pmdoc: row.pmdoc, Editor: row.editor}, row.markdown)
		if len(found.Faults) > 0 || found.Refused[doctext.Sent] != row.want || found.Written {
			t.Errorf("%s: %+v; want no fault, no text and the refusal %q", row.name, found, row.want)
		}
	}
}

func TestACallWithoutAnAnswerIsNoDifference(t *testing.T) {
	t.Parallel()
	documents := compare.Documents{Pmdoc: doctext.Go(), Editor: doctexttest.Failing(doctext.ErrLimit)}
	if found, err := documents.Compare(t.Context(), plainText); !errors.Is(err, doctext.ErrNoAnswer) {
		t.Errorf("Compare: %+v, %v; want %v", found, err, doctext.ErrNoAnswer)
	}
}
