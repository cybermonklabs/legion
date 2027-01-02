package compare_test

import (
	"context"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/doctext/compare"
	"github.com/sjawhar/envoy/internal/dispatch/doctext/doctexttest"
)

func writingBack(rewrite func(text string) string) doctexttest.Codec {
	return doctexttest.Codec{ReadFunc: func(ctx context.Context, pieces []doctext.Piece) ([]doctext.Reading, error) {
		readings, err := doctext.Go().Read(ctx, pieces)
		for _, reading := range readings {
			if reading.Written == nil {
				continue
			}
			var text strings.Builder
			for index, start := range reading.Written.Starts {
				end := len(reading.Written.Markdown)
				if index+1 < len(reading.Written.Starts) {
					end = reading.Written.Starts[index+1]
				}
				reading.Written.Starts[index] = text.Len()
				text.WriteString(rewrite(reading.Written.Markdown[start:end]))
			}
			reading.Written.Markdown = text.String()
		}
		return readings, err
	}}
}

func TestTheReportCountsTheLargeBlocksThatTheEditorWritesAsTheyStand(t *testing.T) {
	t.Parallel()
	large := strings.Repeat("zebra_quokka é48151 ", compare.LargeBlock/20+1) + "end"
	letters := func(kibibytes int) string { return strings.Repeat("b", kibibytes<<10) }
	same := doctext.Go()
	escaping := writingBack(func(text string) string { return strings.ReplaceAll(text, "_", `\_`) })
	spelling := writingBack(func(text string) string { return strings.Replace(text, "zebra", "**zebra**", 1) })
	type sized = compare.SizedBlocks
	for name, c := range map[string]struct {
		editor    doctext.Codec
		markdown  string
		want      []sized
		spellings map[string]int
	}{
		"a paragraph between others":         {same, "# one\n\n" + large + "\n\n- two\n", []sized{{From: 1 << 10, Blocks: 1, Same: 1}}, nil},
		"two blocks, one in a list":          {same, large + "\n\n- " + large + "\n", []sized{{From: 1 << 10, Blocks: 2, Same: 1}}, map[string]int{`"- aa" as "* aa"`: 1}},
		"one letter too short":               {same, letters(1)[1:] + "\n\nb\n", nil, nil},
		"just long enough":                   {same, letters(1) + "\n\nb\n", []sized{{From: 1 << 10, Blocks: 1, Same: 1}}, nil},
		"many short blocks":                  {same, strings.Repeat("a b\n\n", compare.LargeBlock), nil, nil},
		"a backslash that the list explains": {escaping, large + "\n", []sized{{From: 1 << 10, Blocks: 1}}, map[string]int{"a sign that needs no backslash": 1}},
		"marks that it does not explain":     {spelling, "one\n\n" + large + "\n", []sized{{From: 1 << 10, Blocks: 1}}, map[string]int{`"aaaa" as "**aa"`: 1}},
		"other line ends":                    {same, "one\r\n\r\n" + large + "\r\nand\r\n", []sized{{From: 1 << 10, Blocks: 1}}, map[string]int{`"a\r\na" as "a\naa"`: 1}},
		"a document that it does not write":  {same, large + "\n\n<div>a</div>\n", []sized{{From: 1 << 10, Blocks: 1, Unwritten: 1}}, nil},
		"each size": {
			same,
			strings.Join([]string{letters(4)[1:], letters(4), letters(16)[1:], letters(16), letters(32), letters(128)[1:], letters(128), letters(129)}, "\n\n") + "\n",
			[]sized{{From: 1 << 10, Blocks: 1, Same: 1}, {From: 4 << 10, Blocks: 2, Same: 2}, {From: 16 << 10, Blocks: 1, Same: 1}, {From: 32 << 10, Blocks: 2, Same: 2}, {From: 128 << 10, Blocks: 2, Same: 2}},
			nil,
		},
	} {
		report := compare.NewReport(compare.Documents{Pmdoc: doctext.Go(), Editor: c.editor, Listed: compare.Spellings}, nil)
		report.CountLargeBlocks(t.Context(), c.markdown)
		got := slices.DeleteFunc(slices.Clone(report.LargeBlocks.Sizes), func(row sized) bool { return row.Blocks == 0 })
		if spellings := report.LargeBlocks.Spellings; !slices.Equal(got, c.want) || !maps.Equal(spellings, c.spellings) || report.WithoutAnswer != 0 {
			t.Errorf("%s: %+v spelled %v, want %+v spelled %v", name, got, spellings, c.want, c.spellings)
		}
	}
}
