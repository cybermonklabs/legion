package compare_test

import (
	"context"
	"maps"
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
	longest := strings.Repeat("b", compare.LargeBlock)
	same := doctext.Go()
	escaping := writingBack(func(text string) string { return strings.ReplaceAll(text, "_", `\_`) })
	spelling := writingBack(func(text string) string { return strings.Replace(text, "zebra", "**zebra**", 1) })
	for name, c := range map[string]struct {
		editor   doctext.Codec
		markdown string
		want     compare.LargeBlocks
	}{
		"a paragraph between others":         {same, "# one\n\n" + large + "\n\n- two\n", compare.LargeBlocks{Blocks: 1, Same: 1}},
		"two blocks, one in a list":          {same, large + "\n\n- " + large + "\n", compare.LargeBlocks{Blocks: 2, Same: 1, Different: 1, Spellings: map[string]int{`"- aa" as "* aa"`: 1}}},
		"just short enough to be left out":   {same, longest + "\n\nb\n", compare.LargeBlocks{}},
		"one letter more":                    {same, longest + "b\n\nb\n", compare.LargeBlocks{Blocks: 1, Same: 1}},
		"many short blocks":                  {same, strings.Repeat("a b\n\n", compare.LargeBlock), compare.LargeBlocks{}},
		"a backslash that the list explains": {escaping, large + "\n", compare.LargeBlocks{Blocks: 1, Different: 1, Spellings: map[string]int{"a sign that needs no backslash": 1}}},
		"marks that it does not explain":     {spelling, "one\n\n" + large + "\n", compare.LargeBlocks{Blocks: 1, Different: 1, Spellings: map[string]int{`"aaaa" as "**aa"`: 1}}},
		"other line ends":                    {same, "one\r\n\r\n" + large + "\r\nand\r\n", compare.LargeBlocks{Blocks: 1, Different: 1, Spellings: map[string]int{`"a\r\na" as "a\naa"`: 1}}},
		"a document that it does not write":  {same, large + "\n\n<div>a</div>\n", compare.LargeBlocks{Blocks: 1, Unwritten: 1}},
	} {
		report := compare.NewReport(compare.Documents{Pmdoc: doctext.Go(), Editor: c.editor, Listed: compare.Spellings}, nil)
		report.CountLargeBlocks(t.Context(), c.markdown)
		got := report.LargeBlocks
		if !maps.Equal(got.Spellings, c.want.Spellings) || got.Blocks != c.want.Blocks || got.Same != c.want.Same || got.Different != c.want.Different || got.Unwritten != c.want.Unwritten || report.WithoutAnswer != 0 {
			t.Errorf("%s: %+v, want %+v", name, got, c.want)
		}
	}
}
