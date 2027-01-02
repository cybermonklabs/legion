package pmdoc

import "github.com/sjawhar/envoy/internal/dispatch/text"

func PieceMarkdown(piece string) string { return text.PieceMarkdown(piece) }

func WordsOf(value string, known map[string]int32) []int32 { return text.WordsOf(value, known) }

func SharedWords(one, other []int32, needed int) (shared, read int) {
	return text.SharedWords(one, other, needed)
}

func ShareMoreThanHalf(one, other []int32) (alike bool, read int) {
	return text.ShareMoreThanHalf(one, other)
}
