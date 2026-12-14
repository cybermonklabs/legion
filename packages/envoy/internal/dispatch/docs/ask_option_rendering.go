package docs

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// AskTextRendering is renderer-written text with the grammar it reads in.
type AskTextRendering struct {
	Markdown string
	Read     pmdoc.RenderingRead
}

type AskOptionRendering struct {
	Option      model.AskOption
	Label       AskTextRendering
	Description AskTextRendering
}

// AskBlockOptionRenderings reads the native options of each named ask block of a stored version,
// keyed by block id. A block the version does not hold has no entry.
func AskBlockOptionRenderings(markdown string, blockIDs []string, stamp *int) (map[string][]AskOptionRendering, error) {
	tree, err := pmdoc.ParseStoredRendering(markdown, stamp)
	if err != nil {
		return nil, fmt.Errorf("parse the document: %w", err)
	}
	return askOptionRenderings(tree, blockIDs)
}

// AskOptionRenderings is AskBlockOptionRenderings over the document's current reading, read once
// for every block. A reading keeps its tree only where the document holds an ask.
func (s *Service) AskOptionRenderings(ctx context.Context, artifactID string, blockIDs []string) (map[string][]AskOptionRendering, error) {
	read, tree, err := s.readDocumentForAsks(ctx, artifactID)
	if err != nil {
		return nil, err
	}
	if tree == nil && read != nil {
		tree = read.tree
	}
	return askOptionRenderings(tree, blockIDs)
}

func askOptionRenderings(tree *pmdoc.Node, blockIDs []string) (map[string][]AskOptionRendering, error) {
	renderings := make(map[string][]AskOptionRendering, len(blockIDs))
	if tree == nil {
		return renderings, nil
	}
	blocks, invalid, err := collectAskBlocksForSettlement(tree)
	if err != nil {
		return nil, err
	}
	for _, blockID := range blockIDs {
		block, _, err := editableAskBlock(blocks, invalid, blockID)
		if errors.Is(err, pmdoc.ErrTargetNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		var options []AskOptionRendering
		for _, list := range askBlockLists(block.node) {
			for _, item := range list.Children {
				line := item.Children[0]
				raw := pmdoc.TextContent(line)
				split := splitOptionText(raw)
				option := AskOptionRendering{Option: split.option}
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
		renderings[blockID] = options
	}
	return renderings, nil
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
	markdown, math, err := renderTreeWritingMath(&pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{{Type: "paragraph", Children: children}}})
	if err != nil {
		return AskTextRendering{}, err
	}
	return AskTextRendering{Markdown: strings.TrimRight(markdown, "\n"), Read: pmdoc.RenderingRead{Rendered: true, Math: math}}, nil
}
