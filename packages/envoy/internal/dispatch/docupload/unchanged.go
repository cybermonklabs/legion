package docupload

import (
	"context"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// Unchanged says whether next, a paragraph of an upload, holds what live holds once its Markdown is
// read. Other words are another text in either copy, so codec is asked only where the words are the same.
func Unchanged(ctx context.Context, codec doctext.Codec, next, live *pmdoc.Node) (bool, error) {
	if pmdoc.SameContent(next, live) {
		return true, nil
	}
	if next.Type != live.Type || !sameWords(pmdoc.QuotableText(next), pmdoc.QuotableText(live)) {
		return false, nil
	}
	labels := pmdoc.CalledFootnoteLabels(live)
	writings, err := codec.Write(ctx, []doctext.Run{{Blocks: []*pmdoc.Node{live}, Place: doctext.Inside, Footnotes: labels}})
	if err != nil || writings[0].Markdown == "" {
		return false, err
	}
	readings, err := codec.Read(ctx, []doctext.Piece{{Markdown: writings[0].Markdown, Source: doctext.Stored, Place: doctext.Inside, Footnotes: labels}})
	if err != nil {
		return false, err
	}
	return len(readings[0].Blocks) == 1 && pmdoc.SameContent(next, readings[0].Blocks[0]), nil
}

func sameWords(one, other string) bool {
	for {
		one, other = strings.TrimLeftFunc(one, unicode.IsSpace), strings.TrimLeftFunc(other, unicode.IsSpace)
		if one == "" || other == "" {
			return one == other
		}
		end := strings.IndexFunc(one, unicode.IsSpace)
		if end < 0 {
			end = len(one)
		}
		rest, found := strings.CutPrefix(other, one[:end])
		if next, _ := utf8.DecodeRuneInString(rest); !found || rest != "" && !unicode.IsSpace(next) {
			return false
		}
		one, other = one[end:], rest
	}
}
