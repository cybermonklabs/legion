package docs

import (
	"context"
	"fmt"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

type AskTextRendering struct {
	Markdown string              `json:"markdown"`
	Read     pmdoc.RenderingRead `json:"read"`
}

type AskOptionRendering struct {
	Option      model.AskOption
	Label       AskTextRendering
	Description AskTextRendering
}

func AskBlockOptionRenderings(markdown, blockID string, stamp *int) ([]AskOptionRendering, error) {
	tree, err := pmdoc.ParseStoredRendering(markdown, stamp)
	if err != nil {
		return nil, fmt.Errorf("parse the document: %w", err)
	}
	return askOptionRenderings(tree, blockID)
}

func (s *Service) AskOptionRenderings(ctx context.Context, artifactID, blockID string) ([]AskOptionRendering, error) {
	read, tree, err := s.readDocumentForAsks(ctx, artifactID)
	if err != nil {
		return nil, err
	}
	if tree == nil && read != nil {
		tree = read.tree
		if tree == nil {
			tree, err = pmdoc.ParseRendered(read.markdown, read.math)
			if err != nil {
				return nil, err
			}
		}
	}
	if tree == nil {
		return nil, fmt.Errorf("%w: the document %s holds no ask block %s", pmdoc.ErrTargetNotFound, artifactID, blockID)
	}
	return askOptionRenderings(tree, blockID)
}

func askOptionRenderings(tree *pmdoc.Node, blockID string) ([]AskOptionRendering, error) {
	block, _, err := askBlockToEdit(tree, blockID)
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
	markdown, math, err := renderTreeWritingMath(&pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{{Type: "paragraph", Children: children}}})
	if err != nil {
		return AskTextRendering{}, err
	}
	return AskTextRendering{Markdown: strings.TrimRight(markdown, "\n"), Read: pmdoc.RenderingRead{Rendered: true, Math: math}}, nil
}
