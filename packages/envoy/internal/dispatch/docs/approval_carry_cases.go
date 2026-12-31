package docs

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/versions"
)

type carryCase struct {
	change  string
	neutral func(tree *pmdoc.Node, input carryInput, approved bool) (*pmdoc.Node, bool)
}

var answerCase = carryCase{
	change: "the approver's answers to its ask blocks, given after the approval",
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
	neutral: func(tree *pmdoc.Node, input carryInput, _ bool) (*pmdoc.Node, bool) {
		return withoutReadings(tree, input.answered)
	},
}

var attributeRemovalCase = carryCase{
	change: "the server-owned attributes of its ask blocks, which hold no answer",
	neutral: func(tree *pmdoc.Node, _ carryInput, _ bool) (*pmdoc.Node, bool) {
		return withoutAskServerAttributes(tree)
	},
}

var checkMarksCase = carryCase{
	change: "the marks its check blocks gained, subject or program, that the approved blocks lacked",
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
	return withBlocksOfTypeChanged(tree, pmdoc.TypeWaitsOnPerson, func(node *pmdoc.Node) (*pmdoc.Node, bool) {
		var stripped pmdoc.BlockValues
		for _, name := range pmdoc.ServerAttributes(node.Type) {
			if _, held := node.Attrs.Block[name]; held {
				if stripped == nil {
					stripped = maps.Clone(node.Attrs.Block)
				}
				delete(stripped, name)
			}
		}
		if stripped == nil {
			return node, false
		}
		shown := *node
		shown.Attrs.Block = stripped
		return &shown, true
	})
}

func withoutGainedCheckMarks(version, approved *pmdoc.Node) (*pmdoc.Node, bool) {
	blocks := approvedCheckMarks(approved)
	if len(blocks) == 0 {
		return version, false
	}
	return withBlocksOfTypeChanged(version, func(typeName string) bool { return typeName == "check" }, func(node *pmdoc.Node) (*pmdoc.Node, bool) {
		earlier, exists := blocks[node.ID()]
		if !exists {
			return node, false
		}
		return withoutNewCheckMarks(node, earlier)
	})
}

// CheckKeepsApprovedAssertion accepts an unchanged check or one that only adds a mark it lacked.
func CheckKeepsApprovedAssertion(approved, proposed *pmdoc.Node) bool {
	shown, _ := withoutNewCheckMarks(proposed, checkMarksOf(approved))
	return approved.Equal(shown)
}

func withoutNewCheckMarks(node *pmdoc.Node, earlier checkMarks) (*pmdoc.Node, bool) {
	now := checkMarksOf(node)
	gainedSubject := !earlier.subject && now.subject
	gainedProgram := !earlier.program && now.program
	if !gainedSubject && !gainedProgram {
		return node, false
	}
	shown := *node
	shown.Attrs.Block = maps.Clone(node.Attrs.Block)
	view := pmdoc.CheckOf(&shown)
	if gainedSubject {
		view.ClearSubject()
	}
	if gainedProgram {
		view.ClearProgram()
	}
	return &shown, true
}

type checkMarks struct {
	subject bool
	program bool
}

func checkMarksOf(node *pmdoc.Node) checkMarks {
	view := pmdoc.CheckOf(node)
	_, subject := view.Subject()
	_, program := view.Program()
	return checkMarks{subject: subject, program: program}
}

func approvedCheckMarks(tree *pmdoc.Node) map[string]checkMarks {
	var blocks map[string]checkMarks
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		if node.Type != "check" {
			return true
		}
		marks := checkMarksOf(node)
		if marks.subject && marks.program {
			return true
		}
		if blocks == nil {
			blocks = map[string]checkMarks{}
		}
		blocks[node.ID()] = marks
		return true
	})
	return blocks
}

func holdsCheckMark(tree *pmdoc.Node) bool {
	held := false
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		held = node.Type == "check" && checkBlockMarked(node)
		return !held
	})
	return held
}

func checkBlockMarked(node *pmdoc.Node) bool {
	marks := checkMarksOf(node)
	return marks.subject || marks.program
}

func withoutReadings(tree *pmdoc.Node, answered map[string]bool) (*pmdoc.Node, bool) {
	if tree.Type == "text" || len(tree.Children) == 0 {
		return tree, false
	}
	children, took := tree.Children, false
	if tree.Type == decisionType || pmdoc.TypeWaitsOnPerson(tree.Type) && answered[tree.ID()] {
		if content, admitted := pmdoc.TypedContent(tree); len(admitted) > 0 {
			children, took = slices.Clip(content), true
		}
	}
	var below []*pmdoc.Node
	for index, child := range children {
		next, tookBelow := withoutReadings(child, answered)
		if !tookBelow {
			continue
		}
		if below == nil {
			below = slices.Clone(children)
		}
		below[index] = next
	}
	if below != nil {
		children, took = below, true
	}
	if !took {
		return tree, false
	}
	copied := *tree
	copied.Children = children
	return &copied, true
}

func withoutBlocks(tree *pmdoc.Node, drop func(*pmdoc.Node) bool) (*pmdoc.Node, bool) {
	return cutBlocks(tree, drop, false)
}

func withoutBlocksFilled(tree *pmdoc.Node, drop func(*pmdoc.Node) bool) (*pmdoc.Node, bool) {
	return cutBlocks(tree, drop, true)
}

func cutBlocks(tree *pmdoc.Node, drop func(*pmdoc.Node) bool, fill bool) (*pmdoc.Node, bool) {
	if tree.Type == "text" || len(tree.Children) == 0 {
		return tree, false
	}
	var children []*pmdoc.Node
	took := false
	for index, child := range tree.Children {
		if drop(child) {
			if children == nil {
				children = slices.Clone(tree.Children[:index])
			}
			took = true
			continue
		}
		next, tookBelow := cutBlocks(child, drop, fill)
		if tookBelow && children == nil {
			children = slices.Clone(tree.Children[:index])
		}
		if children != nil {
			children = append(children, next)
		}
		took = took || tookBelow
	}
	if !took {
		return tree, false
	}
	if fill && len(children) == 0 {
		children = append(children, &pmdoc.Node{Type: "paragraph"})
	}
	copied := *tree
	copied.Children = children
	return &copied, true
}

func carryVerdict(input carryInput) (string, bool, error) {
	return carryVerdictOver(input, carryCases[:])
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

func changesAskAttributesAlone(ctx context.Context, tx pgx.Tx, artifactID string, earlier, number int, stored versions.Stored, tree *pmdoc.Node, overtaken bool) (bool, error) {
	logger, served := ledgerFrom(ctx).logger(), pmdoc.ServedSchema()
	if tree == nil {
		parsed, err := stored.Tree()
		if err != nil {
			return false, skipUnreadableVersion(logger, artifactID, number, err)
		}
		tree, overtaken = parsed, false
	} else if overtaken && !textSaysTree(stored.Text, tree) {
		return false, nil
	}
	shown, agrees, err := asksAgreeWithTheirNodes(ctx, tx, artifactID, tree)
	if err != nil || !agrees || len(shown.nodes) == 0 {
		return false, err
	}
	approved, approvedText, otherRenderer, readable, err := approvedVersion(ctx, logger, tx, artifactID, earlier)
	if err != nil || !readable {
		return false, err
	}
	_, alone, err := carryVerdictOver(carryInput{approved: approved, approvedText: approvedText, approvedOtherRenderer: otherRenderer, version: tree}, turnCases)
	if overtaken && pmdoc.ServedSchema() != served {
		return false, nil
	}
	if err != nil {
		return false, skipUnreadableVersion(logger, artifactID, number, err)
	}
	return alone, nil
}

func textSaysTree(markdown string, tree *pmdoc.Node) bool {
	parsed, err := pmdoc.ParseRendering(markdown)
	if err != nil {
		return false
	}
	same, err := renderSame(parsed, tree)
	return err == nil && same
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
