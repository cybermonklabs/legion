package docs

import (
	"context"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// An attributed directive starts with at least three colons immediately followed by its name
// and '{' (pmdoc.ParseTypedDirectiveOpen). Legacy bare openers cannot carry run.
const ownerPlanTaskOpener = ":::plan_task{"

func isOwnerPlanTask(node *pmdoc.Node) bool {
	return node.Type == "plan_task" && node.Attrs.Block["run"] == "none"
}

func holdsOwnerPlanTask(tree *pmdoc.Node) bool {
	return isOwnerPlanTask(tree) || slices.ContainsFunc(tree.Children, holdsOwnerPlanTask)
}

// Cut the tree before rendering so nested ranges, enclosing fences and block metadata agree.
func withoutOwnerPlanTasks(tree *pmdoc.Node) (*pmdoc.Node, bool) {
	return withoutBlocksFilled(tree, isOwnerPlanTask)
}

func clearPlanBlockTokens(blocks []model.ArtifactBlock) {
	for i := range blocks {
		blocks[i].Token = ""
	}
}

// DaemonPlanVersion renders a stored version for a daemon. Live block endpoints at a cut list
// all blocks, whereas a version endpoint lists only typed blocks.
func DaemonPlanVersion(stored string, withBlocks, typedOnly bool) (markdown string, blocks []model.ArtifactBlock, cut bool, err error) {
	if !withBlocks && !strings.Contains(stored, ownerPlanTaskOpener) {
		return stored, nil, false, nil
	}
	tree, err := parseVersionBlocksTree(stored)
	if err != nil {
		return "", nil, false, err
	}
	view, cut := withoutOwnerPlanTasks(tree)
	if !withBlocks {
		if !cut {
			return stored, nil, false, nil
		}
		markdown, err := documentMarkdown(view)
		return markdown, nil, true, err
	}
	markdown, blocks, err = documentBlocks(view)
	if err != nil {
		return "", nil, false, err
	}
	if typedOnly {
		blocks = slices.DeleteFunc(blocks, func(block model.ArtifactBlock) bool {
			return !pmdoc.IsTypedBlock(block.Type)
		})
	}
	if cut {
		clearPlanBlockTokens(blocks)
	}
	return markdown, blocks, cut, nil
}

// The ordinary rendering already answers documents without owner tasks. Otherwise project
// the tree of that same read, never the Markdown, which does not preserve all block IDs.
func liveDaemonPlanView(read *documentRead, tree *pmdoc.Node) (source, view *pmdoc.Node, cut bool) {
	if read != nil {
		if !read.ownerTasks {
			return tree, tree, false
		}
		if tree == nil {
			tree = read.tree
		}
	} else if tree == nil {
		return nil, nil, false
	}
	view, cut = withoutOwnerPlanTasks(tree)
	return tree, view, cut
}

func (s *Service) DaemonPlanText(ctx context.Context, artifactID string, withText, withBlocks, kept bool) (AskedText, error) {
	mode := readRenderedWithOwnerTasks
	if withText {
		mode |= readRenderedWithAsks
	}
	read, tree, err := s.readDocumentMode(ctx, artifactID, mode)
	if err != nil {
		return AskedText{}, err
	}
	source, view, cut := liveDaemonPlanView(read, tree)
	if !withText {
		if !cut && read != nil {
			return AskedText{Blocks: slices.Clone(read.blocks)}, nil
		}
		if view == nil {
			return AskedText{}, nil
		}
		_, blocks, err := documentBlocks(view)
		if cut {
			clearPlanBlockTokens(blocks)
		}
		return AskedText{Blocks: blocks}, err
	}
	if !cut {
		return s.askedFrom(ctx, artifactID, withBlocks, kept, askedRead{read: read, tree: tree})
	}
	// Match the unfiltered text to its stored version without returning its edit token.
	var rendered *renderedDocument
	if read != nil {
		rendered = &renderedDocument{markdown: read.markdown}
	}
	original, err := keptMarkdown(source, rendered)
	if err != nil {
		return AskedText{}, err
	}
	return s.servedText(ctx, artifactID, AskedText{Markdown: original}, view, withBlocks, kept, true)
}

func (s *Service) DaemonPlanBlockPath(ctx context.Context, artifactID, blockID string) (model.BlockPath, error) {
	read, tree, err := s.readDocumentMode(ctx, artifactID, readRenderedWithOwnerTasks)
	if err != nil {
		return model.BlockPath{}, err
	}
	_, view, cut := liveDaemonPlanView(read, tree)
	if cut {
		read = nil
	}
	if read == nil && view == nil {
		return model.BlockPath{}, pmdoc.ErrTargetNotFound
	}
	return blockPathFromRead(read, view, blockID)
}

func (s *Service) DaemonPlanVersionText(ctx context.Context, artifactID, stored, token string, withBlocks, kept bool) (AskedText, error) {
	if !withBlocks && !strings.Contains(stored, ownerPlanTaskOpener) {
		text, err := s.VersionAskedText(ctx, artifactID, stored, false, kept)
		text.Token = token
		return text, err
	}
	tree, err := parseVersionBlocksTree(stored)
	if err != nil {
		return AskedText{}, err
	}
	view, cut := withoutOwnerPlanTasks(tree)
	return s.servedText(ctx, artifactID, AskedText{Markdown: stored, Token: token}, view, withBlocks, kept, cut)
}
