package docs

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

type carryCase struct {
	change  string
	neutral func(tree *pmdoc.Node, input carryInput, approved bool) (*pmdoc.Node, bool)
	mask    pmdoc.CarryMask
}

var answerCase = carryCase{
	change: "the approver's answers to its ask blocks, given after the approval",
	mask:   pmdoc.CarryAnswer,
	neutral: func(tree *pmdoc.Node, input carryInput, _ bool) (*pmdoc.Node, bool) {
		if len(input.approverAnswered) == 0 {
			return tree, false
		}
		return withoutBlocksFilled(tree, func(node *pmdoc.Node) bool {
			return pmdoc.TypeWaitsOnPerson(node.Type) && input.approverAnswered[node.ID()]
		})
	},
}

var readingCase = carryCase{
	change: "the readings of its decisions and of its answered asks, which change no decision",
	mask:   pmdoc.CarryReading,
	neutral: func(tree *pmdoc.Node, input carryInput, _ bool) (*pmdoc.Node, bool) {
		return withoutReadings(tree, input.answered)
	},
}

var attributeRemovalCase = carryCase{
	change: "the server-owned attributes of its ask blocks, which hold no answer",
	mask:   pmdoc.CarryAttributes,
	neutral: func(tree *pmdoc.Node, _ carryInput, _ bool) (*pmdoc.Node, bool) {
		return withoutAskServerAttributes(tree)
	},
}

var checkMarksCase = carryCase{
	change: "the marks its check blocks gained, subject or program, that the approved blocks lacked",
	mask:   pmdoc.CarryCheckMarks,
	neutral: func(tree *pmdoc.Node, input carryInput, approved bool) (*pmdoc.Node, bool) {
		if approved {
			return tree, false
		}
		return withoutGainedCheckMarks(tree, input.approved)
	},
}

// kept for one release: decisions-step
var restoreCase = carryCase{
	change: "the ask blocks its Decisions part holds again, which changed where they stand and not their words",
	neutral: func(tree *pmdoc.Node, input carryInput, approved bool) (*pmdoc.Node, bool) {
		if !input.steps.restore {
			return tree, false
		}
		tree, took := withoutBlocksFilled(tree, func(node *pmdoc.Node) bool {
			return pmdoc.TypeWaitsOnPerson(node.Type) && input.restored[node.ID()]
		})
		restored, restoredTook := withoutDecisionsPartBlocks(tree, input.pointerLinesTaken(approved), !approved && input.stepsOwnHeading())
		return restored, took || restoredTook
	},
}

// kept for one release: decisions-step
var conversionCase = carryCase{
	change: "the decisions its Decisions part holds in place of the pointer line to the issue's decisions document, " +
		"and the spec nodes its answered asks shaped, which an approval of a spec does not cover",
	neutral: func(tree *pmdoc.Node, input carryInput, approved bool) (*pmdoc.Node, bool) {
		if !input.steps.conversion {
			return tree, false
		}
		if approved {
			return withoutDecisionsPartBlocks(tree, input.pointerLinesTaken(true), false)
		}
		tree, took := withoutAddedShapedPointers(tree, input.steps.shaped, input.decided)
		converted, convertedTook := withoutDecisionsPartBlocks(tree, func(node *pmdoc.Node) bool {
			return node.Type == decisionType && input.steps.decisions[node.ID()]
		}, input.stepsOwnHeading())
		return converted, took || convertedTook
	},
}

// kept for one release: decisions-step
func (input carryInput) stepsOwnHeading() bool {
	return !hasDecisionsPart(input.approved) && (input.steps.headingAdded || len(input.steps.pointerLines) > 0)
}

var carryCases = [...]carryCase{answerCase, readingCase, attributeRemovalCase, checkMarksCase, restoreCase, conversionCase}

// kept for one release: decisions-step
type decisionStepCases struct {
	restore, conversion bool
	restored, decisions map[string]bool
	restoredShaped      map[string]restoredShape
	shaped              map[string][]string
	headingAdded        bool
	pointerLines        []string
}

type carryInput struct {
	approved              *pmdoc.Node
	approvedText          string
	approvedOtherRenderer bool
	version               *pmdoc.Node
	approverAnswered      map[string]bool
	answered              map[string]bool
	carriedTo             int
	// facts and the version's rendering select the ordinary-edit piece-stream path.
	facts    func() (*rereadEntry, error)
	markdown string
	offsets  []pmdoc.BlockOffset
	layout   *pmdoc.Layout
	// read answers the top-level blocks of version an agent edit never read (pmdoc.StandIn), from
	// the state the transaction's write left, for the whole-tree verdict an existing renderer
	// guard of the piece stream asks for (wholeCarryForGuard); nil where the caller reads none.
	read func(tops map[int]struct{}) (map[int]*pmdoc.Node, error)
	// kept for one release: decisions-step
	decided map[string]bool
	// kept for one release: decisions-step
	restored map[string]bool
	// kept for one release: decisions-step
	steps decisionStepCases
	// kept for one release: decisions-step
	pointersLeft *[]string
}

// kept for one release: decisions-step
func (input carryInput) pointerLinesTaken(approved bool) func(*pmdoc.Node) bool {
	if !approved || input.pointersLeft == nil || len(*input.pointersLeft) == 0 {
		return func(*pmdoc.Node) bool { return false }
	}
	left := input.pointersLeft
	return func(node *pmdoc.Node) bool {
		if node.Type != "paragraph" || len(*left) == 0 {
			return false
		}
		markdown, err := blockMarkdown(node)
		if err != nil {
			return false
		}
		index := slices.Index(*left, markdown)
		if index < 0 {
			return false
		}
		*left = slices.Delete(*left, index, index+1)
		return true
	}
}

func withoutAskServerAttributes(tree *pmdoc.Node) (*pmdoc.Node, bool) {
	return pmdoc.WithoutCarryAskAttributes(tree)
}

func withoutGainedCheckMarks(version, approved *pmdoc.Node) (*pmdoc.Node, bool) {
	return pmdoc.WithoutCarryCheckMarks(version, approvedCheckMarks(approved))
}

// CheckKeepsApprovedAssertion accepts an unchanged check or one that only adds a mark it lacked.
func CheckKeepsApprovedAssertion(approved, proposed *pmdoc.Node) bool {
	gained := pmdoc.CheckMarksOf(proposed) &^ pmdoc.CheckMarksOf(approved)
	if gained == 0 {
		return approved.Equal(proposed)
	}
	return approved.Equal(pmdoc.WithoutGainedCheckMarks(proposed, gained))
}

func approvedCheckMarks(tree *pmdoc.Node) map[string]pmdoc.CheckMarks {
	var blocks map[string]pmdoc.CheckMarks
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		if node.Type != "check" {
			return true
		}
		marks := pmdoc.CheckMarksOf(node)
		if marks == pmdoc.CheckSubjectMark|pmdoc.CheckProgramMark {
			return true
		}
		if blocks == nil {
			blocks = map[string]pmdoc.CheckMarks{}
		}
		blocks[node.ID()] = marks
		return true
	})
	return blocks
}

func holdsCheckMark(tree *pmdoc.Node) bool {
	held := false
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		held = node.Type == "check" && pmdoc.CheckMarksOf(node) != 0
		return !held
	})
	return held
}

func withoutReadings(tree *pmdoc.Node, answered map[string]bool) (*pmdoc.Node, bool) {
	return pmdoc.WithoutCarryReadings(tree, answered)
}

func withoutBlocks(tree *pmdoc.Node, drop func(*pmdoc.Node) bool) (*pmdoc.Node, bool) {
	return cutBlocks(tree, drop, false)
}

func withoutBlocksFilled(tree *pmdoc.Node, drop func(*pmdoc.Node) bool) (*pmdoc.Node, bool) {
	return cutBlocks(tree, drop, true)
}

func cutBlocks(tree *pmdoc.Node, drop func(*pmdoc.Node) bool, fill bool) (*pmdoc.Node, bool) {
	return pmdoc.CutCarryBlocks(tree, drop, fill)
}

func carryVerdict(input carryInput) (string, bool, error) {
	if input.steps.restore || input.steps.conversion || input.layout == nil {
		return carryVerdictOver(input, carryCases[:])
	}
	return carryVerdictFromBlocks(input, carryCases[:])
}

func carryVerdictOver(input carryInput, cases []carryCase) (string, bool, error) {
	approvedText, err := pmdoc.Render(input.approved)
	if err != nil || approvedText != input.approvedText && !input.approvedOtherRenderer {
		return "", false, err
	}
	skipped := make([]bool, len(cases))
	approved, version, took := input.neutral(cases, skipped)
	if !took {
		return "", false, nil
	}
	if same, err := renderSame(approved, version); err != nil || !same {
		return "", false, err
	}
	if !blockIDsStand(approved, version) {
		return "", false, nil
	}
	var changes []string
	for index, carried := range cases {
		skipped[index] = true
		approvedWithout, versionWithout, _ := input.neutral(cases, skipped)
		same, err := renderSame(approvedWithout, versionWithout)
		if err != nil {
			return "", false, err
		}
		if !same {
			skipped[index] = false
			changes = append(changes, carried.change)
		}
	}
	if len(changes) == 0 {
		return "", false, nil
	}
	if input.carriedTo > 0 {
		return strings.Join(changes, ", and ") + fmt.Sprintf(carriedChainReasonEnd, input.carriedTo), true, nil
	}
	return strings.Join(changes, ", and ") + carriedReasonEnd, true, nil
}

func (input carryInput) neutral(cases []carryCase, skipped []bool) (approved, version *pmdoc.Node, took bool) {
	left := slices.Clone(input.steps.pointerLines)
	input.pointersLeft = &left
	approved, version = input.approved, input.version
	for index, carried := range cases {
		if skipped[index] {
			continue
		}
		var tookApproved, tookVersion bool
		approved, tookApproved = carried.neutral(approved, input, true)
		version, tookVersion = carried.neutral(version, input, false)
		took = took || tookApproved || tookVersion
	}
	return approved, version, took
}

var turnCases = []carryCase{attributeRemovalCase}

func changesAskAttributesAlone(ctx context.Context, tx pgx.Tx, artifactID string, earlier, number int, rendered renderedTree, read func(tops map[int]struct{}) (map[int]*pmdoc.Node, error)) (bool, error) {
	logger := ledgerFrom(ctx).logger()
	if rendered.tree == nil {
		parsed, err := versions.Stored{Text: rendered.markdown, SchemaVersion: rendered.declared}.Tree()
		if err != nil {
			return false, skipUnreadableVersion(logger, artifactID, number, err)
		}
		rendered.tree = parsed
	}
	shown, agrees, err := asksAgreeWithTheirNodes(ctx, tx, artifactID, rendered, read)
	if err != nil || !agrees || len(shown.nodes) == 0 {
		return false, err
	}
	input, readable, err := approvedCarryVersion(ctx, logger, tx, artifactID, earlier)
	if err != nil || !readable {
		return false, err
	}
	input.version, input.read = rendered.tree, read
	input.markdown, input.offsets, input.layout = rendered.markdown, rendered.offsets, rendered.layout
	var alone bool
	if input.layout != nil {
		_, alone, err = carryVerdictFromBlocks(input, turnCases)
	} else {
		input.approved, err = pmdoc.ParseRendering(input.approvedText)
		if err == nil {
			_, alone, err = carryVerdictOver(input, turnCases)
		}
	}
	if err != nil {
		return false, skipUnreadableVersion(logger, artifactID, number, err)
	}
	return alone, nil
}

func renderSame(a, b *pmdoc.Node) (bool, error) {
	aText, err := pmdoc.Render(a)
	if err != nil {
		return false, err
	}
	bText, err := pmdoc.Render(b)
	return err == nil && aText == bText, err
}

func blockIDsStand(approved, version *pmdoc.Node) bool {
	standing := typedBlockIDs(version)
	stands := true
	pmdoc.Walk(approved, func(node *pmdoc.Node) bool {
		if _, typed := pmdoc.BlockTypeAttributes(node.Type); typed {
			id := node.ID()
			if _, held := standing[id]; !held {
				stands = false
			}
		}
		return stands
	})
	return stands
}

func typedBlockIDs(tree *pmdoc.Node) map[string]struct{} {
	ids := map[string]struct{}{}
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		if _, typed := pmdoc.BlockTypeAttributes(node.Type); typed {
			ids[node.ID()] = struct{}{}
		}
		return true
	})
	return ids
}
