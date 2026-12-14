package docs

import (
	"context"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// AskTextRendering is renderer-written text with the grammar it reads in. Formula says whether
// the text holds a formula of its own, and a text that does is written in the math grammar; a
// build that creates math writes every text in that grammar, so the grammar alone does not say so.
type AskTextRendering struct {
	Markdown string
	Read     pmdoc.RenderingRead
	Formula  bool
}

type AskOptionRendering struct {
	Option      model.AskOption
	Label       AskTextRendering
	Description AskTextRendering
}

// AskBlockOptionRenderings reads the native options of each named ask block of a stored version,
// keyed by block id. A block the version does not hold, or that settlement cannot read, has no
// entry, and neither does any block of a version that does not parse: each is a state of the
// document, whose reader keeps the ask row's options.
func AskBlockOptionRenderings(markdown string, blockIDs []string, stamp *int) map[string][]AskOptionRendering {
	tree, err := pmdoc.ParseStoredRendering(markdown, stamp)
	if err != nil {
		return map[string][]AskOptionRendering{}
	}
	return askOptionRenderings(tree, blockIDs)
}

// AskOptionRenderings is AskBlockOptionRenderings over the document's current reading, read once
// for every block. A reading keeps its tree only where the document holds an ask. Only a failure
// to read the document is an error.
func (s *Service) AskOptionRenderings(ctx context.Context, artifactID string, blockIDs []string) (map[string][]AskOptionRendering, error) {
	read, tree, err := s.readDocumentForAsks(ctx, artifactID)
	if err != nil {
		return nil, err
	}
	if tree == nil && read != nil {
		tree = read.tree
	}
	return askOptionRenderings(tree, blockIDs), nil
}

// askOptionRenderings leaves out each block it cannot read whole: a missing block, one
// settlement cannot parse, every block of a document holding a duplicate ask id, and a block an
// option of which does not render.
func askOptionRenderings(tree *pmdoc.Node, blockIDs []string) map[string][]AskOptionRendering {
	renderings := make(map[string][]AskOptionRendering, len(blockIDs))
	if tree == nil {
		return renderings
	}
	blocks, invalid, err := collectAskBlocksForSettlement(tree)
	if err != nil {
		return renderings
	}
	for _, blockID := range blockIDs {
		block, _, err := editableAskBlock(blocks, invalid, blockID)
		if err != nil {
			continue
		}
		if options, err := blockOptionRenderings(block); err == nil {
			renderings[blockID] = options
		}
	}
	return renderings
}

func blockOptionRenderings(block askBlock) ([]AskOptionRendering, error) {
	var options []AskOptionRendering
	for _, list := range askBlockLists(block.node) {
		for _, item := range list.Children {
			line := item.Children[0]
			raw := pmdoc.TextContent(line)
			split := splitOptionText(raw)
			option := AskOptionRendering{Option: split.option}
			var err error
			option.Label, err = optionRangeRendering(line, rawTextOffset(raw, split.labelFrom), rawTextOffset(raw, split.labelTo))
			if err != nil {
				return nil, err
			}
			if split.option.Description != "" {
				option.Description, err = optionRangeRendering(line, rawTextOffset(raw, split.descriptionFrom), rawTextOffset(raw, split.descriptionTo))
				if err != nil {
					return nil, err
				}
			}
			options = append(options, option)
		}
	}
	return options, nil
}

func optionRangeRendering(line *pmdoc.Node, from, to int) (AskTextRendering, error) {
	var children []*pmdoc.Node
	at := 0
	for _, node := range line.Children {
		plain := pmdoc.TextContent(node)
		end := at + len(plain)
		switch {
		case at >= from && end <= to:
			children = append(children, node)
		case end > from && at < to:
			left, right := max(0, from-at), min(len(plain), to-at)
			// A boundary inside a native atom is a cut of its plain projection, not a new formula.
			children = append(children, &pmdoc.Node{Type: "text", Text: pmdoc.LineFeeds(plain[left:right]), Marks: node.Marks})
		}
		at = end
	}
	text := &pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{{Type: "paragraph", Children: children}}}
	markdown, math, err := renderTreeWritingMath(text)
	if err != nil {
		return AskTextRendering{}, err
	}
	return AskTextRendering{
		Markdown: strings.TrimRight(markdown, "\n"),
		Read:     pmdoc.RenderingRead{Rendered: true, Math: math},
		Formula:  pmdoc.HoldsFormula(text),
	}, nil
}
