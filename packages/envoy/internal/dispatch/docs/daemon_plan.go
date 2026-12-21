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

// Cut the tree before rendering so nested ranges, enclosing fences and block metadata agree.
func withoutOwnerPlanTasks(tree *pmdoc.Node) (*pmdoc.Node, bool) {
	return withoutBlocksFilled(tree, func(node *pmdoc.Node) bool {
		return node.Type == "plan_task" && node.Attrs.Block["run"] == "none"
	})
}

// DaemonPlanVersion renders a stored version for a daemon. Live block endpoints at a cut list
// all blocks, whereas a version endpoint lists only typed blocks.
func DaemonPlanVersion(stored string, withBlocks, typedOnly bool) (string, []model.ArtifactBlock, error) {
	if !withBlocks && !strings.Contains(stored, ownerPlanTaskOpener) {
		return stored, nil, nil
	}
	tree, err := parseVersionBlocksTree(stored)
	if err != nil {
		return "", nil, err
	}
	view, cut := withoutOwnerPlanTasks(tree)
	if !withBlocks {
		if !cut {
			return stored, nil, nil
		}
		markdown, err := documentMarkdown(view)
		return markdown, nil, err
	}
	markdown, blocks, err := documentBlocks(view)
	if err != nil {
		return "", nil, err
	}
	if typedOnly {
		blocks = slices.DeleteFunc(blocks, func(block model.ArtifactBlock) bool {
			return !pmdoc.IsTypedBlock(block.Type)
		})
	}
	return markdown, blocks, nil
}

func (s *Service) DaemonPlanText(ctx context.Context, artifactID string, withText, withBlocks, kept bool) (AskedText, error) {
	tree, _, err := s.loadTree(ctx, artifactID)
	if err != nil || tree == nil {
		return AskedText{}, err
	}
	view, cut := withoutOwnerPlanTasks(tree)
	if !withText {
		_, blocks, err := documentBlocks(view)
		return AskedText{Blocks: blocks}, err
	}
	if !cut {
		return s.askedFrom(ctx, artifactID, withBlocks, kept, askedRead{tree: tree})
	}
	// Version lookup and edit preconditions still identify the source document, not a stored
	// version of the projected bytes (which does not exist).
	original, err := keptMarkdown(tree, nil)
	if err != nil {
		return AskedText{}, err
	}
	token, err := nodeToken(tree)
	if err != nil {
		return AskedText{}, err
	}
	return s.servedText(ctx, artifactID, AskedText{Markdown: original, Token: token}, view, withBlocks, kept, true)
}

func (s *Service) DaemonPlanBlockPath(ctx context.Context, artifactID, blockID string) (model.BlockPath, error) {
	tree, _, err := s.loadTree(ctx, artifactID)
	if err != nil {
		return model.BlockPath{}, err
	}
	if tree == nil {
		return model.BlockPath{}, pmdoc.ErrTargetNotFound
	}
	view, _ := withoutOwnerPlanTasks(tree)
	path, err := pmdoc.BlockPathOf(view, blockID)
	if err != nil {
		return model.BlockPath{}, err
	}
	return modelBlockPath(path), nil
}

func (s *Service) DaemonPlanVersionText(ctx context.Context, artifactID, stored string, withBlocks, kept bool) (AskedText, error) {
	if !withBlocks && !strings.Contains(stored, ownerPlanTaskOpener) {
		return s.VersionAskedText(ctx, artifactID, stored, false, kept)
	}
	tree, err := parseVersionBlocksTree(stored)
	if err != nil {
		return AskedText{}, err
	}
	view, cut := withoutOwnerPlanTasks(tree)
	return s.servedText(ctx, artifactID, AskedText{Markdown: stored}, view, withBlocks, kept, cut)
}
