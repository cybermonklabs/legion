package pmdoc

import "github.com/sjawhar/envoy/internal/dispatch/excerpt"

type (
	SearchCut     = excerpt.SearchCut
	displayPlaces = excerpt.Places
	sourcePiece   = excerpt.Piece
	textRange     = excerpt.Range
)

func PartsHeadline(headline, split, source, start, stop string) (string, bool) {
	return excerpt.PartsHeadline(headline, split, source, start, stop)
}

func appendPiece(pieces []sourcePiece, from, to, at int) []sourcePiece {
	return excerpt.AppendPiece(pieces, from, to, at)
}

func mergedRanges(ranges []textRange) []textRange { return excerpt.MergedRanges(ranges) }

func directivePunctuation(char rune) bool { return excerpt.DirectivePunctuation(char) }
