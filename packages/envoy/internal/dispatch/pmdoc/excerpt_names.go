package pmdoc

import "github.com/sjawhar/envoy/internal/dispatch/excerpt"

type (
	SearchCut     = excerpt.SearchCut
	displayPlaces = excerpt.Places
	sourcePiece   = excerpt.Piece
	textRange     = excerpt.Range
)

func SearchSnippet(headline, source, start, stop string, mode DisplayMode) SearchCut {
	return excerpt.SearchSnippet(headline, source, start, stop, func(markdown string) displayPlaces {
		return readDisplayPlaces(markdown, mode, start, stop)
	}, PieceMarkdown)
}

func PartsHeadline(headline, split, source, start, stop string) (string, bool) {
	return excerpt.PartsHeadline(headline, split, source, start, stop)
}

func CodeSpans(text string) [][2]int { return excerpt.CodeSpans(text) }

func WithoutBacktickEscapes(text string) string { return excerpt.WithoutBacktickEscapes(text) }

func appendPiece(pieces []sourcePiece, from, to, at int) []sourcePiece {
	return excerpt.AppendPiece(pieces, from, to, at)
}

func mergedRanges(ranges []textRange) []textRange { return excerpt.MergedRanges(ranges) }

func escapedByBackslashes[T string | []byte](value T, index int) bool {
	return excerpt.EscapedByBackslashes(value, index)
}

func literalEnd(char rune) bool { return excerpt.LiteralEnd(char) }

func directivePunctuation(char rune) bool { return excerpt.DirectivePunctuation(char) }
