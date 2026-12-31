package docs

import (
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/text/mentions"
)

type scannedRead [][2]int

func (s *Service) versionMentions(r *refs.Reader, markdown string, blocks []pmdoc.BlockOffset, index refs.BlockIndex, held []refs.Target) []text.Located {
	candidates := mentions.ScanCandidates(markdown)
	scan, derived := index.ScannedBlocks(blocks, held, candidates.Offsets())
	if !derived {
		return r.ScannedMentions(markdown, candidates)
	}
	return markdownMentions(r, markdown, scannedBlocks(blocks, scan), candidates)
}

func scannedBlocks(blocks []pmdoc.BlockOffset, scan []int) scannedRead {
	read := make(scannedRead, 0, len(scan))
	for _, position := range scan {
		block := blocks[position]
		read = append(read, [2]int{block.From, block.To})
	}
	return read
}

func markdownMentions(r *refs.Reader, markdown string, read scannedRead, candidates mentions.CandidateScan) []text.Located {
	selected, ok := candidates.Within(read)
	if !ok {
		return r.ScannedMentions(markdown, candidates)
	}
	return r.ScannedMentions(markdown, selected)
}
