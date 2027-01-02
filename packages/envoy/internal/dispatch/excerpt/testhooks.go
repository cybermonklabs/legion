//go:build testhooks

package excerpt

import "sync/atomic"

var scanWork atomic.Uint64

// ScanWork returns the bytes that the searches for the end of a comment read, each through the end that it finds,
// or to the end of the text where it finds none.
func ScanWork() uint64 { return scanWork.Load() }

func countScanSearch(length, found, matchLength int) {
	if found < 0 {
		scanWork.Add(uint64(length))
		return
	}
	scanWork.Add(uint64(found + matchLength))
}

var (
	BalanceCutMarkdownForTest = balanceCutMarkdown
	HeadlineTagsForTest       = headlineTags
	SnippetLineStartForTest   = snippetLineStart
	SnippetLineEndForTest     = snippetLineEnd
	PlacesInForTest           = Places.in
	DrawsOutsideForTest       = Places.drawsOutside
)

type SetBackForTest struct {
	Headline, Start, Stop string
	At, End               int
}

func (setBack SetBackForTest) Pieces(pieces []Piece, offset, from, to int) []Piece {
	return headlineSetBack{
		headline: setBack.Headline, start: setBack.Start, stop: setBack.Stop, at: setBack.At, end: setBack.End,
	}.pieces(pieces, offset, from, to)
}

func SearchCutForTest(markdown string, pieces []Piece) SearchCut {
	return SearchCut{Markdown: markdown, pieces: pieces}
}
