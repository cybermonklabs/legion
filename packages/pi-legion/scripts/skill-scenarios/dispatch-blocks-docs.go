// This file is the skill-scenario rig's, not Dispatch's: dispatch-blocks.ts adds it to the docs
// package of the checkout it builds dispatch-blocks.go in (`go build -overlay`), so that program
// reaches the steps a read of a document's blocks, an upload over a document and an edit take of
// the document's text alone, which docs keeps unexported behind the store. Each function here runs
// those steps of the build it is compiled into, in their order, and leaves out each step that
// reads or writes the database or the live room: what a blocks read writes onto each block from the
// document's rows (the api package's describeBlocks), the block pointers' targets and a check's
// recorded result (refuseBlockPointers, refuseCICheckBlocks), the asks rows an edit's dropped ask
// block is read against (refuseBatchDroppedAskBlocks), the open anchors an upload marks again, the
// margin and the live state's decode bound. The rig's stand-in refuses none of those either.
//
// The steps of a write that read the text alone, which a commit's docs package declares in one of
// three ways, are the form's of the docs glue that dispatch-blocks.ts adds beside this file, the
// one whose names the checkout's docs package declares: dispatch-blocks-docs-with-renderings.go,
// for a docs package that declares SeedRendering, ReplacementRendering, refuseCICheckText and
// introducedCIChecks as functions, which it calls,
// dispatch-blocks-docs-with-service-renderings.go, for one that declares SeedRendering and
// ReplacementRendering as methods of its Service, or dispatch-blocks-docs-without-renderings.go,
// for one that declares none of them, which calls the steps SeedText and ReplaceText run there.
// Each defines SkillScenariosDocsGlue, SkillScenariosSeed, SkillScenariosReplacement,
// skillScenariosReplaceRefusal and skillScenariosCheckText; the functions here call the last
// two. A step every form runs alike, refuseGrowth's weigh of a changed rendering, is here
// (refuseWrittenText).
//
// How a commit's docs package keeps an ask's state is the ask-state glue's, the form
// dispatch-blocks.ts adds beside this file that the checkout's declarations choose:
// dispatch-blocks-docs-with-ask-attributes.go, for a docs package that writes the state onto the
// ask block (setAskServerAttributes), or dispatch-blocks-docs-with-node-asks.go, for one that
// keeps it on the ask's node and serves its text routes an attribute-free tree beside an asks
// member (keptAskState, servedAskTree). Each defines skillScenariosSetCapturedAsk, which
// SkillScenariosCapturedAsks calls, skillScenariosServedAskTree, which SkillScenariosServedBlocks
// calls, and SkillScenariosSeparateAsks, whether the text routes answer that asks member.
//
// Five steps a commit's docs package declares in more than one way are each a glue of its own,
// whose form dispatch-blocks.ts adds beside this file as the checkout's declarations choose
// (dispatch-blocks-glue.ts). The written-ask glue holds the ask rules of a written text:
// dispatch-blocks-docs-with-written-ask-reads.go (readWrittenAskBlockStrictly,
// validateWrittenAskBlocks, askRefusalInstead), dispatch-blocks-docs-with-written-ask-blocks.go
// (readAskBlockStrictly, validateWrittenAskBlocks) or dispatch-blocks-docs-with-ask-content-errors.go
// (pmdoc.AskContentError); each defines skillScenariosReplaceAskCheck, which skillScenariosReplace
// calls, and skillScenariosSeedAsks and skillScenariosAskRefusalInstead, which the docs glue's form
// without renderings calls. The layout glue holds ReplaceText's render and ApplyOps' refusal of a
// precondition: dispatch-blocks-docs-with-layout.go (renderTreeWithLayout,
// adviseRemovedPreconditionBlock), dispatch-blocks-docs-with-searched-layout.go (the same, with
// renderTreeWithLayout a method of writeSearches) or dispatch-blocks-docs-without-layout.go
// (renderTree, and no advice); each defines skillScenariosReplaceRender and
// skillScenariosPreconditionRefusal. The
// read-back glue holds what finishBatch reads back of a batch that changed the document:
// dispatch-blocks-docs-with-read-back.go (editBatch.readBack of a valid document),
// dispatch-blocks-docs-with-rendered-read-back.go (readBack of the node, rendering and offsets),
// dispatch-blocks-docs-with-searched-read-back.go (the same, rendered through the write's
// searches) or dispatch-blocks-docs-without-read-back.go (nothing read back); each defines
// skillScenariosReadBack, which skillScenariosEdit calls, and SkillScenariosWritten, the edit's
// `written` where the route answers one. The coverage glue holds ApplyOps' hold of a block guard to
// the blocks its batch requires: dispatch-blocks-docs-with-unguarded-blocks.go
// (requirePreconditionCoverage, which also answers the typed blocks a replace rewrote that the
// guard left unnamed, and EditOutcome.UnguardedBlocks),
// dispatch-blocks-docs-with-searched-coverage.go (the same, with the write's searches first),
// dispatch-blocks-docs-without-unguarded-blocks.go (the batch-tree call answering its refusal
// alone), or dispatch-blocks-docs-with-node-coverage.go (the older three-argument node-tree
// call); each defines skillScenariosCoverage and skillScenariosUnguarded, which skillScenariosEdit
// calls. Selecting the node-tree coverage call does not adapt the rest of this file to commits
// without batchTree: Go's compiler still judges those other calls. The searches glue holds the
// render of a tree, the parse of an upload's text over the live document, the stamp of an edit's
// ask blocks and the apply of its batch: dispatch-blocks-docs-with-searches.go, for a docs package
// whose renderTree is a method of writeSearches, calls each through a service's searches, and
// dispatch-blocks-docs-without-searches.go calls each as a function; each defines
// skillScenariosRenderTree, skillScenariosParseWrittenReplacing, skillScenariosStampAskBlockIDs and
// skillScenariosApplyBatch, which skillScenariosReplace and skillScenariosEdit call.
//
// A node's block id is read and written through the block-id glue's form in the pmdoc package,
// pmdoc.SkillScenariosBlockID, as the checkout's pmdoc package declares its attributes
// (dispatch-blocks-pmdoc-with-attribute-map.go or dispatch-blocks-pmdoc-with-attribute-struct.go).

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

// refuseWrittenText is applyLiveOperation's refusal of a write that changed the rendering from
// before to after, its tree from prior to tree, by its checks of the text alone (applyLiveWritten):
// refuseGrowth's weigh of that rendering (no margin record changes, since the stand-in keeps
// none), which every commit the program serves runs, then the checks after it that the form's
// docs package runs of the text alone (skillScenariosCheckText, the form's).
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

// skillScenariosPrecondition is checkEditPrecondition over tokens, the stand-in's own: a
// malformed precondition refused as validateEditPrecondition refuses it, then each token it names
// that is not the one tokens give its document or its block refused as ErrPreconditionFailed,
// whose route renders the refusal (editPreconditionBody).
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
