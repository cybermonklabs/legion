package docs

import (
	"fmt"
	"time"

	"github.com/cybermonklabs/legion/dispatch/internal/model"
	"github.com/cybermonklabs/legion/dispatch/internal/pmdoc"
)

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

func SkillScenariosServedBlocks(tree *pmdoc.Node) (string, []model.ArtifactBlock, bool, error) {
	served, changed := skillScenariosServedAskTree(tree)
	if !changed {
		return "", nil, false, nil
	}
	markdown, blocks, err := documentBlocks(served)
	return markdown, blocks, true, err
}

func SkillScenariosBlocks(tree *pmdoc.Node) (string, []model.ArtifactBlock, error) {
	return documentBlocks(tree)
}

func SkillScenariosReplace(live *pmdoc.Node, markdown string) (*pmdoc.Node, string, error) {
	target, canonical, err := skillScenariosReplace(live, markdown)
	if err != nil {
		return nil, "", skillScenariosReplaceRefusal(err)
	}
	return target, canonical, nil
}

func skillScenariosReplace(live *pmdoc.Node, markdown string) (*pmdoc.Node, string, error) {
	before, err := renderTree(live)
	if err != nil {
		return nil, "", err
	}
	target, err := parseReplacing(live, markdown)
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

type SkillScenariosTokens struct {
	Document string            `json:"document"`
	Blocks   map[string]string `json:"blocks"`
}

func SkillScenariosEdit(live *pmdoc.Node, ops []model.EditOp, precondition *model.EditPrecondition, tokens SkillScenariosTokens, removalNeedsToken bool) (EditOutcome, *pmdoc.Node, error) {
	if len(ops) == 0 {
		if precondition != nil {
			if err := skillScenariosPrecondition(*precondition, tokens); err != nil {
				return EditOutcome{}, nil, err
			}
		}
		return EditOutcome{}, live, nil
	}
	outcome, written, err := skillScenariosEdit(live, ops, precondition, tokens, removalNeedsToken)
	if err != nil {
		err = invalidBlockPointerOp(err)
		if !isEditRefusal(err) {
			err = fmt.Errorf("apply live document operations: %w", err)
		}
		return EditOutcome{}, nil, err
	}
	return outcome, written, nil
}

func skillScenariosEdit(live *pmdoc.Node, ops []model.EditOp, precondition *model.EditPrecondition, tokens SkillScenariosTokens, removalNeedsToken bool) (EditOutcome, *pmdoc.Node, error) {
	before, err := renderTree(live)
	if err != nil {
		return EditOutcome{}, nil, err
	}
	start := newBatchTree(live)
	if precondition != nil {
		if err := skillScenariosPrecondition(*precondition, tokens); err != nil {
			return EditOutcome{}, nil, skillScenariosPreconditionRefusal(start, ops, err)
		}
	}
	stampAskBlockIDs(start.node)
	apply := skillScenariosBatch
	if removalNeedsToken && precondition == nil {
		apply = skillScenariosJudgedBatch
	}
	batch, err := apply(start, ops)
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
