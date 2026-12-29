package docs

import (
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/text/mentions"
)

type scannedBlock struct {
	id string
	ordinal int
	from, to int
}

type scannedRead struct {
	blocks []scannedBlock
	tiles bool
}

func (s *Service) versionMentions(r *refs.Reader, markdown string, blocks []pmdoc.BlockOffset, index refs.BlockIndex, held []refs.Target) []text.Located {
	scan, derived := index.ScannedBlocks(blocks, held, mentions.CandidateOffsets(markdown))
	if !derived {
		return r.Mentions(markdown)
	}
	read := scannedBlocks(markdown, blocks, scan)
	if located, ok := markdownMentions(r, markdown, read.blocks); ok {
		return located
	}
	return r.Mentions(markdown)
}

func scannedBlocks(markdown string, blocks []pmdoc.BlockOffset, scan []int) scannedRead {
	read := scannedRead{blocks: make([]scannedBlock, 0, len(scan)), tiles: true}
	next, end, ordinal, top := 0, 0, -1, -1
	for position, block := range blocks {
		if top >= 0 && block.From <= blocks[top].To {
			continue
		}
		top, ordinal = position, ordinal+1
		if block.From != end {
			read.tiles = false
		}
		end = block.To + len("\n\n")
		if next >= len(scan) || scan[next] != position {
			continue
		}
		next++
		read.blocks = append(read.blocks, scannedBlock{id: block.ID, ordinal: ordinal, from: block.From, to: block.To})
	}
	if top >= 0 && blocks[top].To+len("\n") != len(markdown) {
		read.tiles = false
	}
	return read
}

func markdownMentions(r *refs.Reader, markdown string, read []scannedBlock) ([]text.Located, bool) {
	starts := make([]int, len(read))
	for at, block := range read {
		starts[at] = block.from
	}
	contexts := text.CodeAtOffsets(markdown, starts)
	return r.CollectMentions(markdown, func(resolver mentions.Resolver) ([]text.Located, bool) {
		return scanMarkdownMentions(resolver, markdown, r.Origins(), read, contexts)
	})
}

func scanMarkdownMentions(resolver mentions.Resolver, markdown string, origins text.Origins, read []scannedBlock, contexts []text.CodeAt) ([]text.Located, bool) {
	located := make([]text.Located, 0, len(read))
	for at, block := range read {
		if contexts[at].Indented {
			return nil, false
		}
		own, prefix := markdown[block.from:block.to], 0
		if line := contexts[at].FenceLine(); line != "" {
			own, prefix = line+"\n"+own, len(line)+1
		} else if block.from > 0 {
			piece := pmdoc.PieceMarkdown(own)
			own, prefix = piece, len(piece)-len(own)
		}
		found, err := mentions.Mentions(own, origins, resolver)
		if err != nil {
			return nil, false
		}
		for _, mention := range found {
			mention.Offset += block.from-prefix
			located = append(located, mention)
		}
	}
	return located, true
}
