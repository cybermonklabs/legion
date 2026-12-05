// This file is the skill-scenario rig's, not Dispatch's: dispatch-blocks.ts adds it to the docs
// package of the checkout it builds dispatch-blocks.go in (`go build -overlay`), so that program
// reaches the steps an upload over a document and an edit take of the document's text alone,
// which docs keeps unexported behind the store. Each function here runs those steps of the build
// it is compiled into, in their order, and leaves out each step that reads or writes the
// database or the live room: the block pointers' targets and a check's recorded result
// (refuseBlockPointers, refuseCICheckBlocks), the asks rows an edit's dropped ask block is read
// against (refuseBatchDroppedAskBlocks), the open anchors an upload marks again, the margin and
// the live state's decode bound. The rig's stand-in refuses none of those either.

package docs

import (
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// SkillScenariosReplace is what an upload of markdown over live, the document it replaces,
// stores, or its refusal: ReplaceText's steps of the text (its parse over live, which carries the
// id of each block live holds that the markdown leaves unchanged and refuses a block id named on
// two blocks that live does not already name twice; its asks' content rule; its render), and then,
// where the rendering changed, applyLiveOperation's weigh of what the write leaves (refuseGrowth)
// and its rule of a check block's own attributes (refuseCICheckText). A refusal of the text alone
// is answered as ReplaceText answers it, unwrapped.
func SkillScenariosReplace(live *pmdoc.Node, markdown string) (*pmdoc.Node, string, error) {
	before, err := renderTree(live)
	if err != nil {
		return nil, "", err
	}
	target, _, err := parseWrittenReplacing(live, markdown)
	if err != nil {
		return nil, "", err
	}
	if err := refuseChangedAsks(live, target, readWrittenAskBlockStrictly, newAskMarkdown()); err != nil {
		return nil, "", &ErrInvalidAskBlock{Reason: err}
	}
	canonical, _, _, err := renderTreeWithLayout(target)
	if err != nil {
		return nil, "", err
	}
	if canonical == before {
		return target, canonical, nil
	}
	if err := refuseWrittenText(live, target, before, canonical); err != nil {
		return nil, "", err
	}
	return target, canonical, nil
}

// SkillScenariosEdit is what an edit's ops leave of live, or their refusal, as ApplyOps answers
// an edit that names no precondition (applyOpsUnconditional): the missing ask block ids stamped,
// the batch applied (applyBatch), and finishBatch's steps of the text (the ids the result lacks,
// the asks' content rule, the outcome and, where the batch changed the document, its read-back),
// then applyLiveOperation's weigh and check-block rule of what the batch leaves. Its error is
// ApplyOps', an edit's refusal as the batch made it and any other wrapped as ApplyOps wraps it.
func SkillScenariosEdit(live *pmdoc.Node, ops []model.EditOp) (EditOutcome, *pmdoc.Node, error) {
	outcome, written, err := skillScenariosEdit(live, ops)
	if err != nil {
		err = invalidBlockPointerOp(err)
		if !isEditRefusal(err) {
			err = fmt.Errorf("apply live document operations: %w", err)
		}
		return EditOutcome{}, nil, err
	}
	return outcome, written, nil
}

func skillScenariosEdit(live *pmdoc.Node, ops []model.EditOp) (EditOutcome, *pmdoc.Node, error) {
	before, err := renderTree(live)
	if err != nil {
		return EditOutcome{}, nil, err
	}
	start := newBatchTree(live)
	stampAskBlockIDs(start.node)
	batch, err := applyBatch(start, ops, nil, "")
	if err != nil {
		return EditOutcome{}, nil, err
	}
	next := batch.tree
	pmdoc.EnsureBlockIDs(next)
	if err := validateEditedAskBlocks(start.node, next); err != nil {
		return EditOutcome{}, nil, &ErrInvalidAskBlock{Reason: err}
	}
	outcome, written, err := batch.outcome(len(ops))
	if err != nil {
		return EditOutcome{}, nil, err
	}
	if outcome.Changed {
		if outcome.Written, err = batch.readBack(written); err != nil {
			return EditOutcome{}, nil, err
		}
	}
	after, err := renderTree(written.Node())
	if err != nil {
		return EditOutcome{}, nil, joinedSchemaError(err, func() error { return nil })
	}
	if after != before {
		if err := refuseWrittenText(start.node, written.Node(), before, after); err != nil {
			return EditOutcome{}, nil, err
		}
	}
	return outcome, written.Node(), nil
}

// refuseWrittenText is applyLiveOperation's refusal of a write that changed the rendering from
// before to after, its tree from prior to tree: refuseGrowth's weigh of that rendering (no margin
// record changes, since the stand-in keeps none), then the rule of a check block's own attributes
// (refuseCICheckText) over the check blocks the write introduced.
func refuseWrittenText(prior, tree *pmdoc.Node, before, after string) error {
	if err := refuseGrowth(growth{
		before:      before,
		after:       after,
		margin:      &marginWatch{},
		anchors:     anchorWatch{before: prior, after: tree},
		serverState: func() bool { return tree.EqualOutsideServerState(prior) },
	}); err != nil {
		return err
	}
	return refuseCICheckText(introducedCIChecks(tree, prior))
}
