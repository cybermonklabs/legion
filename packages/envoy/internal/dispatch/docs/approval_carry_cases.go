package docs

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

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

var checkBecomesCICase = carryCase{
	change: "the ci_check its check blocks gained in place of their run, which leaves what they assert unchanged",
	neutral: func(tree *pmdoc.Node, input carryInput, approved bool) (*pmdoc.Node, bool) {
		if approved {
			return tree, false
		}
		return withoutGainedCIChecks(tree, input.approved)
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

// executionCarryCases are the edits of how a document's work runs: a check's run, a check that
// becomes CI's in place of its run, and moved prose. A parent architect's approval, which no other
// case carries, carries over them too: editing only execution instructions needs no new approval.
var executionCarryCases = []carryCase{checkBecomesCICase, checkRunCase, movedProseCase}

var carryCases = [...]carryCase{answerCase, readingCase, attributeRemovalCase, checkMarksCase, checkBecomesCICase, checkRunCase, movedProseCase}

type carryInput struct {
	approved              *pmdoc.Node
	approvedText          string
	approvedOtherRenderer bool
	version               *pmdoc.Node
	approverAnswered      map[string]bool
	answered              map[string]bool
	carriedTo             int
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

func withoutGainedCIChecks(version, approved *pmdoc.Node) (*pmdoc.Node, bool) {
	checks := map[string]*pmdoc.Node{}
	pmdoc.Walk(approved, func(node *pmdoc.Node) bool {
		if node.Type == "check" {
			checks[node.ID()] = node
		}
		return true
	})
	return withBlocksOfTypeChanged(version, func(typeName string) bool { return typeName == "check" }, func(node *pmdoc.Node) (*pmdoc.Node, bool) {
		earlier, exists := checks[node.ID()]
		if !exists {
			return node, false
		}
		shown := withoutGainedCICheck(node, earlier)
		return shown, shown != node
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

// withoutProseOf leaves out each top-level block of tree outside the typed blocks whose Markdown
// other holds at its top level too, as many times as other holds it, so that prose moved to
// another place leaves both trees and prose added, removed or reworded stays in one of them.
func withoutProseOf(tree, other *pmdoc.Node) (*pmdoc.Node, bool) {
	held := map[string]int{}
	for _, child := range other.Children {
		if markdown, prose := untypedBlockMarkdown(child); prose {
			held[markdown]++
		}
	}
	kept, took := make([]*pmdoc.Node, 0, len(tree.Children)), false
	for _, child := range tree.Children {
		if markdown, prose := untypedBlockMarkdown(child); prose && held[markdown] > 0 {
			held[markdown]--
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

func untypedBlockMarkdown(node *pmdoc.Node) (string, bool) {
	if _, typed := pmdoc.BlockTypeAttributes(node.Type); typed {
		return "", false
	}
	markdown, err := pmdoc.Render(&pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{node}})
	return markdown, err == nil
}

// CheckKeepsApprovedAssertion accepts an unchanged check, one that only adds a mark it lacked, and
// one that only becomes CI's: it held a run, gains a ci_check it lacked, keeps to the rules of a
// check proved by CI, and so drops its run, with its words, its negative control and its other
// attributes unchanged.
func CheckKeepsApprovedAssertion(approved, proposed *pmdoc.Node) bool {
	shown, _ := withoutNewCheckMarks(proposed, checkMarksOf(approved))
	shown = withoutGainedCICheck(shown, approved)
	return approved.Equal(shown)
}

func withoutGainedCICheck(node, approved *pmdoc.Node) *pmdoc.Node {
	earlier, now := CheckAttributesOf(approved), CheckAttributesOf(node)
	if earlier.Run == "" || CarriesCICheck(earlier) || !CarriesCICheck(now) || CICheckRule(now) != "" || introducesCIOK(now, "") {
		return node
	}
	shown := *node
	shown.Attrs.Block = maps.Clone(node.Attrs.Block)
	view := pmdoc.CheckOf(&shown)
	view.ClearCICheck()
	if run, held := pmdoc.CheckOf(approved).Run(); held {
		view.SetRun(run)
	}
	return &shown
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
	logger := ledgerFrom(ctx).logger()
	if tree == nil {
		parsed, err := stored.Tree()
		if err != nil {
			return false, skipUnreadableVersion(logger, artifactID, number, err)
		}
		tree, overtaken = parsed, false
	} else if !provedByItsText(overtaken, stored.Text, tree) {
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
	if err != nil {
		return false, skipUnreadableVersion(logger, artifactID, number, err)
	}
	return alone, nil
}

func provedByItsText(overtaken bool, markdown string, tree *pmdoc.Node) bool {
	if !overtaken {
		return true
	}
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
