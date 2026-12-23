package docs

import (
	"fmt"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// SkillScenariosAsk is one entry of a captured text read's asks member. It is an input to the
// checkout's own ask-attribute writer, not a second definition of which attributes it stores.
type SkillScenariosAsk struct {
	BlockID            string    `json:"block_id"`
	State              string    `json:"state,omitempty"`
	AnsweredBy         string    `json:"answered_by,omitempty"`
	AnsweredAt         string    `json:"answered_at,omitempty"`
	Selected           *[]string `json:"selected,omitempty"`
	Answer             *string   `json:"answer,omitempty"`
	CopiedFrom         string    `json:"copied_from,omitempty"`
	CopiedFromDocument string    `json:"copied_from_document,omitempty"`
}

// SkillScenariosCapturedAsks restores the captured asks onto tree, in place, after their blocks
// have their captured ids, or the ids an upload carries from the live document, and before the
// tree is rendered.
func SkillScenariosCapturedAsks(tree *pmdoc.Node, entries []SkillScenariosAsk) error {
	type captured struct {
		ask    model.Ask
		copied string
	}
	byBlock := make(map[string]captured, len(entries))
	for _, entry := range entries {
		if entry.State == "" {
			continue
		}
		ask := model.Ask{ID: entry.CopiedFrom, State: entry.State}
		if entry.AnsweredBy != "" {
			at, err := time.Parse(time.RFC3339Nano, entry.AnsweredAt)
			if err != nil {
				return fmt.Errorf("read captured ask %s answer time: %w", entry.BlockID, err)
			}
			ask.Answer = &model.AskAnswer{User: entry.AnsweredBy, At: at, Text: entry.Answer}
			if entry.Selected != nil {
				ask.Answer.Selected = *entry.Selected
			}
		}
		byBlock[entry.BlockID] = captured{ask: ask, copied: entry.CopiedFromDocument}
	}
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		if node.Type == "ask" {
			if held, ok := byBlock[pmdoc.SkillScenariosBlockID(node)]; ok {
				skillScenariosSetCapturedAsk(node, held.ask, held.copied)
			}
		}
		return true
	})
	return nil
}

// SkillScenariosServedBlocks renders the text reader's tree only when it differs from the stored
// tree. Its blocks index the served markdown, not the stored rendering's byte offsets.
func SkillScenariosServedBlocks(tree *pmdoc.Node) (string, []model.ArtifactBlock, bool, error) {
	served, changed := skillScenariosServedAskTree(tree)
	if !changed {
		return "", nil, false, nil
	}
	markdown, blocks, err := documentBlocks(served)
	return markdown, blocks, true, err
}

// SkillScenariosBlocks is tree's rendering and its blocks as GET /api/v1/artifacts/{id}/blocks
// lists them before describeBlocks writes onto each what the document's rows say of it
// (documentBlocks): each block at any depth, placed in the rendering, with its token, a typed
// block's attributes, and a table's rows and the blocks it holds.
func SkillScenariosBlocks(tree *pmdoc.Node) (string, []model.ArtifactBlock, error) {
	return documentBlocks(tree)
}

// SkillScenariosReplace is what an upload of markdown over live, the document it replaces,
// stores, or its refusal: ReplaceText's steps of the text (its parse over live, which carries the
// id of each block live holds that the markdown leaves unchanged and refuses a block id named on
// two blocks that live does not already name twice; its asks' content rule, as the written-ask
// glue's form holds it, skillScenariosReplaceAskCheck; its render, the layout glue's form's
// skillScenariosReplaceRender), and then, where the rendering changed, applyLiveOperation's checks
// of the text the write leaves (refuseWrittenText). Its refusal is answered as ReplaceText answers
// it (skillScenariosReplaceRefusal, the docs glue's form's).
func SkillScenariosReplace(live *pmdoc.Node, markdown string) (*pmdoc.Node, string, error) {
	target, canonical, err := skillScenariosReplace(live, markdown)
	if err != nil {
		return nil, "", skillScenariosReplaceRefusal(err)
	}
	return target, canonical, nil
}

func skillScenariosReplace(live *pmdoc.Node, markdown string) (*pmdoc.Node, string, error) {
	before, err := skillScenariosRenderTree(live)
	if err != nil {
		return nil, "", err
	}
	target, err := skillScenariosParseWrittenReplacing(live, markdown)
	if err != nil {
		return nil, "", err
	}
	if err := refuseChangedAsks(live, target, skillScenariosReplaceAskCheck, newAskMarkdown()); err != nil {
		return nil, "", &ErrInvalidAskBlock{Reason: err}
	}
	canonical, err := skillScenariosReplaceRender(target)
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

// SkillScenariosTokens is the token of a document the stand-in holds and the token of each of its
// blocks by id, as the stand-in's own reads of it give them, which are made up as its versions
// are: the tokens an edit's precondition is checked against.
type SkillScenariosTokens struct {
	Document string            `json:"document"`
	Blocks   map[string]string `json:"blocks"`
}

// SkillScenariosEdit is what an edit's ops leave of live, or their refusal, as ApplyOps answers
// them under precondition, nil for an edit that names none: a batch of no operation leaves live
// as it stands once the precondition is checked; any other has the precondition checked
// (skillScenariosPrecondition, then the layout glue's form's skillScenariosPreconditionRefusal),
// the missing ask block ids stamped, the batch applied (applyBatch), the blocks it resolves held to
// the precondition (the coverage glue's form's skillScenariosCoverage, requirePreconditionCoverage),
// and finishBatch's steps of the text (the ids the result lacks, the asks' content rule, the
// outcome and, where the batch changed the document, what the read-back glue's form reads back,
// skillScenariosReadBack), the blocks the coverage answered put on the outcome where the commit's
// ApplyOps puts them (skillScenariosUnguarded), then applyLiveOperation's checks of the text the
// batch leaves (refuseWrittenText). Its error is ApplyOps', an edit's refusal as the batch made it
// and any other wrapped as ApplyOps wraps it.
func SkillScenariosEdit(live *pmdoc.Node, ops []model.EditOp, precondition *model.EditPrecondition, tokens SkillScenariosTokens) (EditOutcome, *pmdoc.Node, error) {
	if len(ops) == 0 {
		if precondition != nil {
			if err := skillScenariosPrecondition(*precondition, tokens); err != nil {
				return EditOutcome{}, nil, err
			}
		}
		return EditOutcome{}, live, nil
	}
	outcome, written, err := skillScenariosEdit(live, ops, precondition, tokens)
	if err != nil {
		err = invalidBlockPointerOp(err)
		if !isEditRefusal(err) {
			err = fmt.Errorf("apply live document operations: %w", err)
		}
		return EditOutcome{}, nil, err
	}
	return outcome, written, nil
}

func skillScenariosEdit(live *pmdoc.Node, ops []model.EditOp, precondition *model.EditPrecondition, tokens SkillScenariosTokens) (EditOutcome, *pmdoc.Node, error) {
	before, err := skillScenariosRenderTree(live)
	if err != nil {
		return EditOutcome{}, nil, err
	}
	start := newBatchTree(live)
	if precondition != nil {
		if err := skillScenariosPrecondition(*precondition, tokens); err != nil {
			return EditOutcome{}, nil, skillScenariosPreconditionRefusal(start, ops, err)
		}
	}
	skillScenariosStampAskBlockIDs(start.node)
	batch, err := skillScenariosApplyBatch(start, ops)
	if err != nil {
		return EditOutcome{}, nil, err
	}
	var unguarded []model.EditBlockPrecondition
	if precondition != nil {
		if unguarded, err = skillScenariosCoverage(start, ops, *precondition, tokens); err != nil {
			return EditOutcome{}, nil, err
		}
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
		if outcome, err = skillScenariosReadBack(batch, outcome, written); err != nil {
			return EditOutcome{}, nil, err
		}
	}
	outcome = skillScenariosUnguarded(outcome, unguarded)
	after, err := skillScenariosRenderTree(written.Node())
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
	return skillScenariosCheckText(prior, tree)
}

func skillScenariosPrecondition(precondition model.EditPrecondition, tokens SkillScenariosTokens) error {
	if err := validateEditPrecondition(precondition); err != nil {
		return err
	}
	current := tokens.Document
	if precondition.Document != "" {
		if precondition.Document == current {
			return nil
		}
		return &ErrPreconditionFailed{
			CurrentDocument: current,
			Mismatches: []model.EditPreconditionMismatch{{
				Scope: "document", Expected: precondition.Document, Current: &current,
			}},
		}
	}
	mismatches := make([]model.EditPreconditionMismatch, 0)
	for _, expected := range precondition.Blocks {
		token, found := tokens.Blocks[expected.ID]
		if !found {
			mismatches = append(mismatches, model.EditPreconditionMismatch{
				Scope: "block", BlockID: expected.ID, Expected: expected.Token,
			})
			continue
		}
		if expected.Token != token {
			mismatches = append(mismatches, model.EditPreconditionMismatch{
				Scope: "block", BlockID: expected.ID, Expected: expected.Token, Current: &token,
			})
		}
	}
	if len(mismatches) == 0 {
		return nil
	}
	return &ErrPreconditionFailed{CurrentDocument: current, Mismatches: mismatches}
}
