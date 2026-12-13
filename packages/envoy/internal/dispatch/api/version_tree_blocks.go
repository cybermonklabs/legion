package api

import (
	"context"
	"log/slog"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// versionTreeBlocks is the typed blocks of tree, the display tree a version answer serves for
// markdown, in document order, in the shape the switch build's route answers (#8766): the
// installed schema, not the client, decides which nodes are typed blocks and which attributes
// hold block references. An empty text has no tree and holds no typed block, so it answers an
// empty list. exact is whether the strict read takes markdown whole (pmdoc.DisplayExact). A tree
// drawn from a text the strict read refuses, whether its refused part shows as literal characters
// or as a block no fence closes, and a tree this process could not build or decode, are no
// reading of the text this build stores, so both answer nil, which leaves typed_blocks out: a
// client then never reads such a version as holding fewer typed blocks than its text writes.
//
// A typed block repeating the non-empty id of a typed block before it is not listed, since the
// block index takes the first holder of an id for its node and lists no pointer of the repeat
// (pmdoc.BlockPointers). A block whose markdown names no id repeats nothing and is always listed.
func versionTreeBlocks(ctx context.Context, markdown string, tree displaymodel.DisplayTree, exact bool) *[]model.VersionTypedBlock {
	blocks := make([]model.VersionTypedBlock, 0)
	if markdown == "" {
		return &blocks
	}
	if !exact {
		return nil
	}
	if len(tree) == 0 {
		slog.WarnContext(ctx, "dispatch: a version's typed blocks were left out: its display tree was not built")
		return nil
	}
	doc, err := pmdoc.FromJSON(tree)
	if err != nil {
		slog.WarnContext(ctx, "dispatch: a version's typed blocks were left out: its display tree does not decode", "error", err)
		return nil
	}
	held := make(map[string]struct{})
	pmdoc.Walk(doc, func(node *pmdoc.Node) bool {
		if !pmdoc.IsTypedBlock(node.Type) {
			return true
		}
		id := node.ID()
		if id != "" {
			if _, repeated := held[id]; repeated {
				return true
			}
			held[id] = struct{}{}
		}
		block := model.VersionTypedBlock{ID: id, Type: node.Type}
		// The node's own attributes alone, so a typed block nested inside it lends it none of
		// its references.
		for _, pointer := range pmdoc.BlockPointers(&pmdoc.Node{Type: node.Type, Attrs: node.Attrs}) {
			target := pointer.Target
			primary := target.IssueKey != "" && target.ID == "spec"
			slug := target.ID
			if primary {
				slug = ""
			}
			block.Refs = append(block.Refs, model.VersionBlockRef{
				Attribute: pointer.Attribute, Text: pointer.Ref, Issue: target.IssueKey, Project: target.Project,
				Primary: primary, Slug: slug, Block: target.Block, Pin: target.Pin,
			})
		}
		blocks = append(blocks, block)
		return true
	})
	return &blocks
}
