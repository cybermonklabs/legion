package compare_test

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/doctext/compare"
	"github.com/sjawhar/envoy/internal/dispatch/doctext/doctexttest"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

const everyBackslash = "every backslash in a large paragraph"

func replacing(pairs ...string) doctexttest.Codec {
	replacer := strings.NewReplacer(pairs...)
	return writing(func(written *doctext.Writing) {
		at := func(place int) int { return len(replacer.Replace(written.Markdown[:place])) }
		for index, start := range written.Starts {
			written.Starts[index] = at(start)
		}
		for index, offset := range written.Offsets {
			written.Offsets[index].From, written.Offsets[index].To = at(offset.From), at(offset.To)
		}
		written.Markdown = replacer.Replace(written.Markdown)
	})
}

func TestALargeParagraphMayHaveEveryBackslash(t *testing.T) {
	t.Parallel()
	const address = "https://a.test/b_c"
	writtenIn := func(size int) string { return "a_b " + strings.Repeat("c", size-len(`a\_b `)) }
	large, short := writtenIn(compare.LargeParagraph), writtenIn(compare.LargeParagraph-1)
	editor, otherMarks := replacing(address, "<"+address+">", "_", `\_`), replacing("**", "__")
	for _, row := range []struct {
		name, markdown string
		editor         doctext.Codec
		want           []compare.Kind
		spellings      []string
	}{
		{"a paragraph", large + "\n", editor, nil, []string{everyBackslash}},
		{"one byte less", short + "\n", editor, []compare.Kind{compare.AddedMark}, []string{"a sign that needs no backslash"}},
		{"a heading", "## " + large + "\n", editor, nil, []string{everyBackslash}},
		{"a table cell", "| a |\n| --- |\n| " + large + " |\n", editor, nil, []string{everyBackslash}},
		{"an item in a quote", "> - " + large + "\n", editor, nil, []string{everyBackslash}},
		{"an address", large + " " + address + "\n", editor, nil, []string{everyBackslash}},
		{"an address whose words are its text", large + " <https:./u.test>\n", replacing("[https:./u.test](https:./u.test)", "<https:./u.test>", "_", `\_`), nil, []string{everyBackslash}},
		{"two large ones around a small one", large + "\n\na b\n\n" + large + "\n", editor, nil, []string{everyBackslash}},
		{"a small one with a backslash beside it", large + "\n\na_b\n", editor, []compare.Kind{compare.AddedMark}, []string{everyBackslash, "a sign that needs no backslash"}},
		{"another mark in it", "**d** " + large + "\n", otherMarks, []compare.Kind{compare.UnlistedSpelling, compare.AddedMark}, nil},
	} {
		found := compared(t, compare.Documents{Pmdoc: doctext.Go(), Editor: row.editor, Listed: compare.Spellings}, row.markdown)
		if kinds := kindsOf(found); !slices.Equal(kinds, row.want) {
			t.Errorf("%s: the faults %q, want %q", row.name, kinds, row.want)
		}
		if row.spellings != nil && !slices.Equal(found.Spellings, row.spellings) {
			t.Errorf("%s: the spellings %q, want %q", row.name, found.Spellings, row.spellings)
		}
	}
}

func TestTheReportCountsTheLargeParagraphsThatTheEditorWritesAsTheyStand(t *testing.T) {
	t.Parallel()
	letters := func(bytes int) string { return strings.Repeat("b", bytes) }
	large, short := letters(compare.LargeParagraph), letters(compare.LargeParagraph-1)
	escaping := doctexttest.Codec{ReadFunc: func(ctx context.Context, pieces []doctext.Piece) ([]doctext.Reading, error) {
		readings, err := doctext.Go().Read(ctx, pieces)
		for _, reading := range readings {
			if reading.Written != nil {
				reading.Written.Markdown = strings.ReplaceAll(strings.ReplaceAll(reading.Written.Markdown, `\_`, "_"), "_", `\_`)
			}
		}
		return readings, err
	}}
	refusing := doctexttest.Codec{ReadFunc: func(ctx context.Context, pieces []doctext.Piece) ([]doctext.Reading, error) {
		readings, err := doctext.Go().Read(ctx, pieces)
		for index := range readings {
			readings[index].Written = &doctext.Writing{Refused: pmdoc.ErrSchema}
		}
		return readings, err
	}}
	type sized = compare.SizedParagraphs
	for name, c := range map[string]struct {
		editor   doctext.Codec
		markdown string
		want     []sized
	}{
		"each size": {doctext.Go(), strings.Join([]string{
			large, letters(16<<10 - 1), letters(16 << 10), letters(32 << 10), letters(128<<10 - 1), letters(128 << 10), letters(129 << 10),
		}, "\n\n") + "\n", []sized{
			{From: 4 << 10, Paragraphs: 2, Known: 2},
			{From: 16 << 10, Paragraphs: 1, Known: 1},
			{From: 32 << 10, Paragraphs: 2, Known: 2},
			{From: 128 << 10, Paragraphs: 2, Known: 2},
		}},
		"one byte short":                    {doctext.Go(), short + "\n", nil},
		"a long list of short ones":         {doctext.Go(), strings.Repeat("- a b\n", compare.LargeParagraph), nil},
		"a heading, an item and a cell":     {doctext.Go(), "# " + large + "\n\n* " + large + "\n\n| a |\n| --- |\n| " + large + " |\n", []sized{{From: 4 << 10, Paragraphs: 3, Known: 3}}},
		"large with the backslashes alone":  {escaping, short + "_\n", []sized{{From: 4 << 10, Paragraphs: 1}}},
		"one of two stored with them":       {escaping, large + "\\_\n\n" + large + "_\n", []sized{{From: 4 << 10, Paragraphs: 2, Known: 1}}},
		"a document that it does not read":  {doctext.Go(), large + "\n\n<div>a</div>\n\n" + short + "\n", []sized{{From: 4 << 10, Paragraphs: 1, Unwritten: 1}}},
		"a document that it does not write": {refusing, large + "\n\na\n", []sized{{From: 4 << 10, Paragraphs: 1, Unwritten: 1}}},
	} {
		report := compare.NewReport(compare.Documents{Pmdoc: doctext.Go(), Editor: c.editor, Listed: compare.Spellings}, nil)
		report.CountLargeParagraphs(t.Context(), c.markdown)
		got := slices.DeleteFunc(slices.Clone(report.LargeParagraphs), func(row sized) bool { return row.Paragraphs == 0 })
		if !slices.Equal(got, c.want) || report.WithoutAnswer != 0 {
			t.Errorf("%s: %+v with %d calls unanswered, want %+v", name, got, report.WithoutAnswer, c.want)
		}
	}
}
