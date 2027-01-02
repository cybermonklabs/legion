package docs

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

type givenBlocks struct {
	document pmdoc.ValidDocument
	laidOut  []pmdoc.LaidOutBlock
	markdown string
	given    map[int]editorGiven
}

func (r editorRun) blocks() (*givenBlocks, error) {
	laidOut, blocks := r.before.Layout.Blocks(), len(r.start.Node().Children)
	if len(laidOut) != blocks {
		return nil, fmt.Errorf("the stored text has %d blocks, and its document %d", len(laidOut), blocks)
	}
	return &givenBlocks{document: r.start, laidOut: laidOut, markdown: r.before.Markdown, given: map[int]editorGiven{}}, nil
}

func (b *givenBlocks) whole() bool { return len(b.given) == len(b.laidOut) }

func (b *givenBlocks) add(blocks []int) error {
	all := b.document.Node().Children
	var added []int
	var nodes []*pmdoc.Node
	for _, at := range slices.Compact(slices.Sorted(slices.Values(blocks))) {
		if at < 0 || at >= len(all) {
			return fmt.Errorf("it asks for the block %d of %d", at, len(all))
		}
		if _, given := b.given[at]; !given {
			added, nodes = append(added, at), append(nodes, all[at])
		}
	}
	if len(added) == 0 {
		return nil
	}
	encoded, err := pmdoc.EncodeBlocks(nodes)
	if err != nil {
		return err
	}
	var written []json.RawMessage
	if err := json.Unmarshal(encoded, &written); err != nil {
		return err
	}
	for index, at := range added {
		block := b.laidOut[at]
		b.given[at] = editorGiven{Is: "block", Unit: editorUnit{At: at, Node: written[index], Markdown: b.markdown[block.From:block.To]}}
	}
	return nil
}

func (b *givenBlocks) addAll() error {
	every := make([]int, len(b.laidOut))
	for at := range every {
		every[at] = at
	}
	return b.add(every)
}

func (b *givenBlocks) inOrder() []editorGiven {
	given := make([]editorGiven, 0, len(b.given))
	for _, at := range slices.Sorted(maps.Keys(b.given)) {
		given = append(given, b.given[at])
	}
	return given
}

type touchedBlocks struct {
	blocks []int
	words  []string
	ids    map[string]int
}

func (b *givenBlocks) touchedBy(changes []editorChange) touchedBlocks {
	t := touchedBlocks{words: []string{}, ids: map[string]int{}}
	repairs := false
	for _, change := range changes {
		for _, span := range change.At {
			for at := span.From.Block[0]; at <= span.To.Block[0]; at++ {
				t.blocks = append(t.blocks, at)
			}
		}
		if len(change.At) > 0 {
			continue
		}
		repairs = true
		if change.Block != "" {
			t.ids[change.Block] = 0
		}
		if change.Find != "" {
			t.words = append(t.words, change.Find)
		}
		for _, anchor := range []string{change.After, change.Before, change.Into} {
			if id, named := strings.CutPrefix(anchor, "block:"); named && id != "" {
				t.ids[id] = 0
			} else if title, named := strings.CutPrefix(anchor, "heading:"); named && title != "" {
				t.words = append(t.words, title)
			} else if anchor == "start" && len(b.laidOut) > 0 {
				t.blocks = append(t.blocks, 0)
			} else if anchor == "end" && len(b.laidOut) > 0 {
				t.blocks = append(t.blocks, len(b.laidOut)-1)
			} else if !named && anchor != "" {
				t.words = append(t.words, anchor)
			}
		}
	}
	slices.Sort(t.words)
	t.words = slices.Compact(t.words)
	t.blocks = append(t.blocks, b.document.BlocksNamed(t.ids)...)
	for _, words := range t.words {
		t.blocks = append(t.blocks, b.document.BlocksHolding(words)...)
	}
	t.blocks = b.document.WithNeighbours(t.blocks)
	if repairs {
		t.blocks = append(t.blocks, b.document.BlocksToRepair()...)
	}
	return t
}

func (r *editorRequest) give(needs []editorNeed, all bool) error {
	blocks := r.from
	had := blocks.whole()
	for _, need := range needs {
		var add []int
		switch {
		case need.Is == "fresh ids" && need.Count > len(r.FreshIDs) && need.Count <= pmdoc.MaxDocumentElements:
			r.mint(need.Count)
		case need.Is == "count of ids" && len(need.IDs) > 0:
			counted := make(map[string]int, len(need.IDs))
			for _, id := range need.IDs {
				counted[id] = 0
			}
			add = blocks.document.BlocksNamed(counted)
			maps.Copy(r.HeldIDs, counted)
		case need.Is == "blocks with words" && len(need.Words) > 0:
			r.Words = append(r.Words, need.Words...)
			for _, words := range need.Words {
				add = append(add, blocks.document.BlocksHolding(words)...)
			}
			add = blocks.document.WithNeighbours(add)
		case need.Is == "blocks" && len(need.At) > 0 && !had:
			add = need.At
		case need.Is == "document" && !had:
			if err := blocks.addAll(); err != nil {
				return err
			}
		default:
			return fmt.Errorf("it asks for %q, which it has or cannot have", need.Is)
		}
		if err := blocks.add(add); err != nil {
			return err
		}
	}
	if all {
		if err := blocks.addAll(); err != nil {
			return err
		}
	}
	r.Given = blocks.inOrder()
	return nil
}
