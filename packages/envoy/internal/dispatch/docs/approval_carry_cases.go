package docs

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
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

// checkRunCase is a check's run: how the check is run, such as the name of the test it runs. The
// body, negative_control, when, serves, surface and every other attribute of the check stay part of
// what was approved, and so does each check added or removed.
var checkRunCase = carryCase{
	change: "the run of its check blocks, which says how a check is run and not what it asserts",
	neutral: func(tree *pmdoc.Node, input carryInput, approved bool) (*pmdoc.Node, bool) {
		if approved {
			return tree, false
		}
		return withApprovedCheckRuns(tree, input.approved)
	},
}

// movedProseCase is prose outside the typed blocks, such as a document's queue instructions, moved
// to another place with its words unchanged. Prose added, removed or reworded is no move.
var movedProseCase = carryCase{
	change: "the place of its prose outside its blocks, moved with its words unchanged",
	neutral: func(tree *pmdoc.Node, input carryInput, approved bool) (*pmdoc.Node, bool) {
		if approved {
			return withoutProseOf(tree, input.version)
		}
		return withoutProseOf(tree, input.approved)
	},
}

// executionCarryCases are the edits of how a document's work runs. A parent architect's approval,
// which no other case carries, carries over them too: editing only execution instructions needs no
// new approval.
var executionCarryCases = []carryCase{checkRunCase, movedProseCase}

var carryCases = [...]carryCase{answerCase, readingCase, attributeRemovalCase, checkMarksCase, checkRunCase, movedProseCase}

type carryInput struct {
	approved         *pmdoc.Node
	approvedText     doctext.Text
	version          *pmdoc.Node
	approverAnswered map[string]bool
	answered         map[string]bool
	carriedTo        int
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

type checkRun struct {
	run  string
	held bool
}

func checkRunOf(node *pmdoc.Node) checkRun {
	run, held := pmdoc.CheckOf(node).Run()
	return checkRun{run: run, held: held}
}

// withApprovedCheckRuns shows each check block of version that the approved tree also holds with
// the approved block's run, so a version that changes only runs renders as the approved one.
func withApprovedCheckRuns(version, approved *pmdoc.Node) (*pmdoc.Node, bool) {
	runs := map[string]checkRun{}
	pmdoc.Walk(approved, func(node *pmdoc.Node) bool {
		if node.Type == "check" {
			runs[node.ID()] = checkRunOf(node)
		}
		return true
	})
	return withBlocksOfTypeChanged(version, func(typeName string) bool { return typeName == "check" }, func(node *pmdoc.Node) (*pmdoc.Node, bool) {
		earlier, exists := runs[node.ID()]
		if !exists || checkRunOf(node) == earlier {
			return node, false
		}
		shown := *node
		shown.Attrs.Block = maps.Clone(node.Attrs.Block)
		view := pmdoc.CheckOf(&shown)
		if earlier.held {
			view.SetRun(earlier.run)
		} else {
			view.ClearRun()
		}
		return &shown, true
	})
}

// withoutProseOf leaves out each top-level block of tree outside the typed blocks that other holds
// at its top level too, as many times as other holds it, so that prose moved to another place leaves
// both trees and prose added, removed or reworded stays in one of them.
func withoutProseOf(tree, other *pmdoc.Node) (*pmdoc.Node, bool) {
	held := map[string]int{}
	for _, child := range other.Children {
		if sum, prose := untypedBlockSum(child); prose {
			held[sum]++
		}
	}
	kept, took := make([]*pmdoc.Node, 0, len(tree.Children)), false
	for _, child := range tree.Children {
		if sum, prose := untypedBlockSum(child); prose && held[sum] > 0 {
			held[sum]--
			took = true
			continue
		}
		kept = append(kept, child)
	}
	if !took {
		return tree, false
	}
	if len(kept) == 0 {
		kept = append(kept, &pmdoc.Node{Type: "paragraph"})
	}
	copied := *tree
	copied.Children = kept
	return &copied, true
}

func untypedBlockSum(node *pmdoc.Node) (string, bool) {
	if _, typed := pmdoc.BlockTypeAttributes(node.Type); typed {
		return "", false
	}
	return pmdoc.BlockSum(node), true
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

// holdsBlockOf reports whether tree holds a block of one of the named types, whose marks, run or
// moved prose a carry can be over.
func holdsBlockOf(tree *pmdoc.Node, types ...string) bool {
	held := false
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		held = slices.Contains(types, node.Type)
		return !held
	})
	return held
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

func withoutBlocksFilled(tree *pmdoc.Node, drop func(*pmdoc.Node) bool) (*pmdoc.Node, bool) {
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
		next, tookBelow := withoutBlocksFilled(child, drop)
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
	if len(children) == 0 {
		children = append(children, &pmdoc.Node{Type: "paragraph"})
	}
	copied := *tree
	copied.Children = children
	return &copied, true
}

func carryVerdictOver(ctx context.Context, codec doctext.Codec, input carryInput, cases []carryCase) (string, bool, error) {
	skipped := make([]bool, len(cases))
	approved, version, took := input.neutral(cases, skipped)
	if !took {
		return "", false, nil
	}
	if same, err := sameWriting(ctx, codec, approved, version); err != nil || !same {
		return "", false, err
	}
	if !blockIDsStand(approved, version) {
		return "", false, nil
	}
	var changes []string
	for index, carried := range cases {
		skipped[index] = true
		approvedWithout, versionWithout, _ := input.neutral(cases, skipped)
		same, err := sameWriting(ctx, codec, approvedWithout, versionWithout)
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
	if stands, err := standsAsWritten(ctx, codec, input.approvedText, input.approved); err != nil || !stands {
		return "", false, err
	}
	if input.carriedTo > 0 {
		return strings.Join(changes, ", and ") + fmt.Sprintf(carriedChainReasonEnd, input.carriedTo), true, nil
	}
	return strings.Join(changes, ", and ") + carriedReasonEnd, true, nil
}

func standsAsWritten(ctx context.Context, codec doctext.Codec, text doctext.Text, tree *pmdoc.Node) (bool, error) {
	writings, err := codec.Write(ctx, []doctext.Run{{Blocks: tree.Children, Place: doctext.Whole}})
	if err != nil {
		return false, err
	}
	if writings[0].Markdown == "" && writings[0].Refused != nil {
		return false, writings[0].Refused
	}
	writer := codec.Writer()
	return doctext.SameDocument(ctx, codec, text, doctext.Text{Markdown: writings[0].Markdown, Writer: &writer})
}

func (input carryInput) neutral(cases []carryCase, skipped []bool) (approved, version *pmdoc.Node, took bool) {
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

func changesAskAttributesAlone(ctx context.Context, tx pgx.Tx, codec doctext.Codec, artifactID string, earlier, number int, stored versions.Stored, tree *pmdoc.Node, overtaken bool) (bool, error) {
	logger := ledgerFrom(ctx).logger()
	if tree == nil {
		parsed, err := stored.TreeWith(ctx, codec)
		if err != nil {
			return false, skipUnreadableVersion(logger, artifactID, number, err)
		}
		tree, overtaken = parsed, false
	} else if proved, err := provedByItsText(ctx, codec, overtaken, stored.Text, tree); err != nil || !proved {
		return false, err
	}
	shown, agrees, err := asksAgreeWithTheirNodes(ctx, tx, artifactID, tree)
	if err != nil || !agrees || len(shown.nodes) == 0 {
		return false, err
	}
	approved, approvedText, readable, err := approvedVersion(ctx, logger, tx, codec, artifactID, earlier)
	if err != nil || !readable {
		return false, err
	}
	_, alone, err := carryVerdictOver(ctx, codec, carryInput{approved: approved, approvedText: approvedText, version: tree}, turnCases)
	if err != nil {
		return false, skipUnreadableVersion(logger, artifactID, number, err)
	}
	return alone, nil
}

func provedByItsText(ctx context.Context, codec doctext.Codec, overtaken bool, markdown string, tree *pmdoc.Node) (bool, error) {
	if !overtaken {
		return true, nil
	}
	parsed, _, err := doctext.ReadStored(ctx, codec, markdown, nil)
	if err != nil {
		return false, doctext.Unanswered(ctx, err)
	}
	same, err := sameWriting(ctx, codec, parsed, tree)
	return same && err == nil, doctext.Unanswered(ctx, err)
}

func sameWriting(ctx context.Context, codec doctext.Codec, a, b *pmdoc.Node) (bool, error) {
	for _, tree := range []*pmdoc.Node{a, b} {
		if err := tree.Validate(); err != nil {
			return false, err
		}
	}
	if len(a.Children) != len(b.Children) {
		return false, nil
	}
	for index, block := range a.Children {
		other := b.Children[index]
		if pmdoc.BlockSum(block) == pmdoc.BlockSum(other) {
			continue
		}
		if same, err := sameBlockWriting(ctx, codec, index, block, other); err != nil || !same {
			return false, err
		}
	}
	return true, nil
}

func sameBlockWriting(ctx context.Context, codec doctext.Codec, index int, a, b *pmdoc.Node) (bool, error) {
	place := doctext.Inside
	if index == 0 {
		place = doctext.Opening
	}
	writings, err := codec.Write(ctx, []doctext.Run{{Blocks: []*pmdoc.Node{a}, Place: place}, {Blocks: []*pmdoc.Node{b}, Place: place}})
	if err != nil {
		return false, err
	}
	for _, writing := range writings {
		if writing.Markdown == "" && writing.Refused != nil {
			return false, writing.Refused
		}
	}
	return writings[0].Markdown == writings[1].Markdown, nil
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
