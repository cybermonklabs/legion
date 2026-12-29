package pmdoc

import (
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"strings"
	"testing"
	"unsafe"
)

type carryShape struct {
	name string
	tree *Node
}

func carryParsed(t testing.TB, markdown string) *Node {
	t.Helper()
	tree, err := Parse(markdown)
	if err != nil {
		t.Fatalf("parse %q: %v", markdown, err)
	}
	return tree
}

func carryText(text string, marks ...Mark) *Node {
	return &Node{Type: "text", Text: text, Marks: marks}
}

func carryParagraph(inline ...*Node) *Node {
	return &Node{Type: "paragraph", Children: inline}
}

const (
	carryAsk      = ":::ask{#q1 urgency=\"low\" multiple=\"false\" state=\"open\"}\nWhich day?\n\n- Friday\n- Monday\n:::\n"
	carryReading  = ":::reading{#r1}\nFriday morning.\n:::\n"
	carryDecision = "::::decision{#d1}\nShip on Friday.\n\n" + carryReading + "::::\n"
)

func carryShapes(t *testing.T) []carryShape {
	var rows []carryShape
	for _, document := range corpusMarkdown(t) {
		rows = append(rows, carryShape{name: document.name, tree: carryParsed(t, document.markdown)})
	}
	for name, text := range map[string]string{
		"fence":                               carryDecision,
		"marker flip":                         "- One\n\n" + carryAsk + "\n- Two\n",
		"blockquote marker flip":              "> - One\n>\n> :::ask{#q1 urgency=\"low\"}\n> Which?\n> :::\n>\n> - Two\n",
		"spread":                              "- One.\n\n  :::ask{#q1 urgency=\"low\"}\n  Which?\n  :::\n\n- Two.\n",
		"nested callout":                      "::::callout{#c1 kind=\"note\"}\nContext.\n\n" + carryAsk + "::::\n",
		"nested quote":                        "> :::ask{#q1 urgency=\"low\"}\n> Which?\n> :::\n\nAfter.\n",
		"nested decision":                     "::::decision{#d1}\nContext.\n\n" + carryAsk + "::::\n",
		"nested decision reading in callout":  ":::::callout{#c1 kind=\"note\"}\n" + carryDecision + ":::::\n",
		"nested decision reading in quote":    "> ::::decision{#d1}\n> Ship on Friday.\n>\n> :::reading{#r1}\n> Friday morning.\n> :::\n> ::::\n",
		"nested decision reading in list":     "- Intro.\n\n  ::::decision{#d1}\n  Ship on Friday.\n\n  :::reading{#r1}\n  Friday morning.\n  :::\n  ::::\n\n- Tail.\n",
		"nested check in callout":             "::::callout{#c1 kind=\"note\"}\n:::check{#k1 subject=\"code\" program=\"worker\"}\nThe check passes.\n:::\n::::\n",
		"hr first after drop":                 carryAsk + "\n---\n\n- Keep.\n",
		"hr front matter scan":                carryAsk + "\n---\n\nTitle\n\n---\n",
		"hr first beside a plain quote":       carryAsk + "\n---\n\n> Quoted.\n",
		"all dropped":                         carryAsk,
		"one survivor":                        carryAsk + "\nKeep.\n",
		"check marks":                         ":::check{#k1 subject=\"code\" program=\"worker\"}\nThe check passes.\n:::\n",
		"answered ask reading":                "::::ask{#q1 urgency=\"low\" state=\"answered\"}\nWhich?\n\n" + carryReading + "::::\n",
		"opaque list flip":                    "- One.\n\n" + carryAsk + "\n- ***\n",
		"opaque list marker-sensitive dashes": "- One.\n\n" + carryAsk + "\n- \\--\n",
		"check subject alone":                 ":::check{#k1 subject=\"code\"}\nThe check passes.\n:::\n",
		"check program alone":                 ":::check{#k1 program=\"worker\"}\nThe check passes.\n:::\n",
		"check empty program":                 ":::check{#k1 program=\"\"}\nThe check passes.\n:::\n",
		"check subject, empty program":        ":::check{#k1 subject=\"code\" program=\"\"}\nThe check passes.\n:::\n",
		"nested checks in callout":            "::::callout{#c1 kind=\"note\"}\n:::check{#k1 subject=\"code\"}\nFirst.\n:::\n\n:::check{#k2 program=\"\"}\nSecond.\n:::\n::::\n",
		"nested check in quote":               "> :::check{#k1 subject=\"code\" program=\"worker\"}\n> The check passes.\n> :::\n\nAfter.\n",
		"nested check in list":                "- Intro.\n\n  :::check{#k1 program=\"worker\"}\n  The check passes.\n  :::\n\n- Tail.\n",
		"nested check beside an ask":          "::::callout{#c1 kind=\"note\"}\n" + carryAsk + "\n:::check{#k1 subject=\"code\" program=\"\"}\nAfter the ask.\n:::\n::::\n",
		"bare item before nested ask":         "-\n  -\n  - Kid\n\n  :::ask{#q1 urgency=\"low\"}\n  Which?\n  :::\n",
		"other-marker list holding an ask":    "- One\n\n* Two\n\n  :::ask{#q1 urgency=\"low\"}\n  Which?\n  :::\n",
		"other-marker list, nested list last": "- One\n\n* Two\n\n  :::ask{#q1 urgency=\"low\"}\n  Which?\n  :::\n\n  - Kid\n\n  * Other kid\n",
	} {
		rows = append(rows, carryShape{name: name, tree: carryParsed(t, text)})
	}
	for name, seed := range map[string]string{
		"merged run in a simple ask": ":::ask{#q1 urgency=\"low\" state=\"answered\"}\nX\n:::\n",
		"merged run in a nested ask": "::::callout{#c1 kind=\"note\"}\n:::ask{#q1 urgency=\"low\" state=\"answered\"}\nX\n:::\n::::\n",
	} {
		rows = append(rows, carryShape{name: name, tree: holdingInline(t, seed, mergedTailThenTab("d"))})
	}
	rows = append(rows, carryShape{
		name: "merged run beside a leading content mark",
		tree: holdingInline(t, carryAsk+"\nX\n", append([]*Node{textNode("\uFEFF", nil)}, mergedTailThenTab("d")...)),
	})
	rows = append(rows, carryShape{
		name: "leading content mark after empty inline HTML",
		tree: holdingInline(t, carryAsk+"\nX\n", []*Node{
			{Type: "html", Attrs: Attrs{Core: HTMLAttrs{Value: Some("")}}},
			textNode("\uFEFFLead", nil),
		}),
	})
	afterTable := carryParsed(t, "- | a |\n  | - |\n  | b |\n  - -\n    - Kid\n\n  :::ask{#q1 urgency=\"low\"}\n  Which?\n  :::\n")
	tightening(afterTable)
	rows = append(rows, carryShape{name: "list after table before nested ask", tree: afterTable})
	nullMarks := carryParsed(t, ":::check{#k1 program=\"worker\"}\nTop.\n:::\n\n::::callout{#c1 kind=\"note\"}\n:::check{#k2 subject=\"code\"}\nNested.\n:::\n::::\n")
	nullMarks.Children[0].Attrs.Block["subject"] = nil
	nullMarks.Children[1].Children[0].Attrs.Block["program"] = nil
	rows = append(rows, carryShape{name: "null check marks", tree: nullMarks})
	protected := carryParsed(t, ":::::callout{#c-protected kind=\"note\"}\n"+carryDecision+":::::\n")
	protectedBlocks := carryParsed(t, "> ```\n> ::::::::\n> ```\n\n[^n]: Note.\n\n    ```\n    ::::::::::::\n    ```\n")
	protectedDecision := protected.Children[0].Children[0]
	protectedDecision.Children = append(protectedBlocks.Children, protectedDecision.Children...)
	rows = append(rows, carryShape{name: "decision reading removal ignores quoted and footnote code colons", tree: protected})
	labelTree := carryParsed(t, carryAsk+"\nA literal [^n] reference.\n\n[^n]: A note.\n")
	labelAsk := labelTree.Children[0]
	labelOption := labelAsk.Children[1].Children[0]
	labelOption.Children = append(labelOption.Children, labelTree.Children[len(labelTree.Children)-1])
	labelTree.Children = labelTree.Children[:len(labelTree.Children)-1]
	rows = append(rows, carryShape{name: "ask footnote definition", tree: labelTree})
	nested := carryParsed(t, carryAsk+"\nAfter.\n")
	inner := carryParsed(t, strings.ReplaceAll(carryAsk, "q1", "q2")).Children[0]
	outerOption := nested.Children[0].Children[1].Children[0]
	outerOption.Children = append(outerOption.Children, inner)
	rows = append(rows, carryShape{name: "ask inside an ask's option", tree: nested})
	duplicate := carryParsed(t, ":::callout{#holder kind=\"note\"}\nContext.\n:::\n")
	first, second := cloneNode(labelAsk), cloneNode(labelAsk)
	second.Attrs.BlockID = Some("q2")
	duplicate.Children[0].Children = append(duplicate.Children[0].Children, first, second)
	duplicate.Children = append(duplicate.Children, carryParagraph(carryText("A literal [^n] reference.")))
	rows = append(rows, carryShape{name: "two removable definitions of one label in one block", tree: duplicate})
	var generated strings.Builder
	for index := range 12 {
		generated.WriteString(strings.ReplaceAll(carryAsk, "q1", fmt.Sprintf("q%d", index)))
		generated.WriteString("\n")
	}
	rows = append(rows, carryShape{name: "generated changing answer sets", tree: carryParsed(t, generated.String())})
	return rows
}

// TestCarryStreamEqualsTheWholeRender composes, from the records a whole render made, the carry of
// every corpus document and counterexample, for every answer subset, case mask and side, and
// requires the bytes and the surviving typed ids of rendering the whole-tree carry.
func TestCarryStreamEqualsTheWholeRender(t *testing.T) {
	t.Parallel()
	rows := carryShapes(t)
	checked, guarded := 0, 0
	random := rand.New(rand.NewPCG(1729, 41))
	for _, row := range rows {
		text, _, layout, err := RenderWithLayout(row.tree)
		if err != nil {
			t.Fatalf("%s render: %v", row.name, err)
		}
		var asks, checks []string
		Walk(row.tree, func(node *Node) bool {
			if TypeWaitsOnPerson(node.Type) {
				asks = append(asks, node.ID())
			}
			if node.Type == "check" {
				checks = append(checks, node.ID())
			}
			return true
		})
		subsets := 1 << min(len(asks), 10)
		approvals := 1
		for range min(len(checks), 3) {
			approvals *= len(approvedMarkChoices)
		}
		for trial := range max(subsets, approvals) {
			subset, approval := trial%subsets, trial%approvals
			answered, approver := map[string]bool{}, map[string]bool{}
			for index, id := range asks {
				answered[id] = true
				approver[id] = len(asks) <= 10 && subset&(1<<index) != 0 || len(asks) > 10 && random.IntN(2) == 1
			}
			approvedMarks := map[string]CheckMarks{}
			for index, id := range checks {
				choice := approval % len(approvedMarkChoices)
				approval /= len(approvedMarkChoices)
				if index >= 3 {
					choice = random.IntN(len(approvedMarkChoices))
				}
				if approved := approvedMarkChoices[choice]; approved.held {
					approvedMarks[id] = approved.marks
				}
			}
			for mask := range CarryMask(16) {
				for _, version := range []bool{false, true} {
					opts := CarryOptions{Mask: mask, ApproverAnswered: approver, Answered: answered, ApprovedMarks: approvedMarks, Version: version}
					neutral, took := wholeCarryOracle(row.tree, opts)
					want, renderErr := Render(neutral)
					if direct, directTook := NeutralCarry(row.tree, opts); directTook != took {
						t.Fatalf("%s mask=%d version=%v: NeutralCarry took=%v, the oracle took=%v", row.name, mask, version, directTook, took)
					} else if directText, directErr := Render(direct); directText != want || fmt.Sprint(directErr) != fmt.Sprint(renderErr) {
						t.Fatalf("%s mask=%d version=%v: NeutralCarry renders %q (%v), the oracle %q (%v)", row.name, mask, version, directText, directErr, want, renderErr)
					}
					var got CarryStream
					var streamErr error
					if wholes, blocks, parses := RenderActivityForTest(func() { got, streamErr = layout.CarryStream(text, opts) }); wholes+blocks+parses != 0 {
						t.Fatalf("%s mask=%d version=%v: the carry rendered %d documents and %d blocks and parsed %d", row.name, mask, version, wholes, blocks, parses)
					}
					var whole *CarryWholeError
					if errors.As(streamErr, &whole) {
						if whole.Cause != causeBlankEmptyCode && whole.Cause != causeSpansPastTheBudget {
							t.Fatalf("%s: carry asked for the whole render with the unlisted cause %q", row.name, whole.Cause)
						}
						guarded++
						continue
					}
					if renderErr != nil || streamErr != nil {
						if (renderErr == nil) != (streamErr == nil) {
							t.Fatalf("%s mask=%d version=%v: whole=%v stream=%v", row.name, mask, version, renderErr, streamErr)
						}
						continue
					}
					if got.String() != want || got.Took != took || !got.Equal(CarryStream{pieces: []carryPiece{{text: want}}}) {
						t.Fatalf("%s mask=%d subset=%d version=%v took=%v want=%v\nstream: %q\nwhole:  %q", row.name, mask, subset, version, got.Took, took, got.String(), want)
					}
					wantIDs := map[string]struct{}{}
					Walk(neutral, func(node *Node) bool {
						if IsTypedBlock(node.Type) {
							wantIDs[node.ID()] = struct{}{}
						}
						return true
					})
					if typed := got.TypedIDs(); !maps.Equal(wantIDs, typed) {
						t.Fatalf("%s mask=%d: typed ids %v, want %v", row.name, mask, typed, wantIDs)
					}
					checked++
				}
			}
		}
	}
	if checked == 0 {
		t.Fatal("no carry stream was compared")
	}
	t.Logf("%d corpus and counterexample shapes, %d exact streams, %d listed whole-render causes", len(rows), checked, guarded)
	for index, pieces := range [][]carryPiece{{{text: "ab"}, {text: "c"}}, {{text: "a"}, {text: "bc"}}, {{text: ""}, {text: "abc"}, {text: ""}}} {
		stream := CarryStream{pieces: pieces}
		if !stream.Equal(CarryStream{pieces: []carryPiece{{text: "abc"}}}) || stream.Equal(CarryStream{pieces: []carryPiece{{text: fmt.Sprint(index)}}}) {
			t.Fatal("piece-boundary comparison")
		}
	}
}

// TestCarryStreamAllocatesNothingForUntouchedBlocks composes the same carry over documents that
// differ only in how many plain paragraphs no case reads: a carry that read, rendered or copied an
// untouched block would allocate more for the larger document.
func TestCarryStreamAllocatesNothingForUntouchedBlocks(t *testing.T) {
	// Not parallel: testing.AllocsPerRun counts the allocations of every running goroutine.
	const typed = ":::::callout{#c1 kind=\"note\"}\n" + carryDecision + ":::::\n\n" + carryAsk + "\n:::check{#k1 subject=\"code\" program=\"worker\"}\nThe check passes.\n:::\n"
	opts := CarryOptions{
		Mask:             CarryAnswer | CarryReading | CarryAttributes | CarryCheckMarks,
		ApproverAnswered: map[string]bool{"q1": true}, Answered: map[string]bool{"q1": true},
		ApprovedMarks: map[string]CheckMarks{"k1": 0}, Version: true,
	}
	allocations := map[int]float64{}
	for _, untouched := range []int{8, 2048} {
		var markdown strings.Builder
		for index := range untouched {
			fmt.Fprintf(&markdown, "Plain paragraph %d with *emphasis* and a [link](https://example.com/%d).\n\n", index, index)
		}
		markdown.WriteString(typed)
		tree := carryParsed(t, markdown.String())
		text, _, layout, err := RenderWithLayout(tree)
		if err != nil {
			t.Fatal(err)
		}
		neutral, _ := NeutralCarry(tree, opts)
		want, err := Render(neutral)
		if err != nil {
			t.Fatal(err)
		}
		if got, err := layout.CarryStream(text, opts); err != nil || got.String() != want {
			t.Fatalf("%d untouched paragraphs: stream %q (%v), want %q", untouched, got.String(), err, want)
		}
		allocations[untouched] = testing.AllocsPerRun(20, func() {
			if _, err := layout.CarryStream(text, opts); err != nil {
				t.Fatal(err)
			}
		})
	}
	t.Logf("allocations per carry: %v", allocations)
	if allocations[2048] != allocations[8] {
		t.Fatalf("a carry allocates %v times beside 2048 untouched paragraphs and %v beside 8", allocations[2048], allocations[8])
	}
}

// TestASpliceKeepsTheCarryCensusOfUntouchedBlocks edits one plain paragraph of a document whose
// other blocks hold every kind of carry dependency. The splice reads only the edited block, shares
// the census it keeps, and the spliced layout composes each carry as the whole render does.
func TestASpliceKeepsTheCarryCensusOfUntouchedBlocks(t *testing.T) {
	t.Parallel()
	raw := strings.Join([]string{
		"Unrelated paragraph v0.",
		":::::callout{#c-dec kind=\"note\"}\n::::decision{#d-callout}\nCallout decision.\n\n" + carryReading + "::::\n:::::",
		"- Spread item.\n\n  ::::decision{#d-list}\n  List decision.\n\n  :::reading{#r-list}\n  List reading.\n  :::\n  ::::\n\n  :::ask{#q-list urgency=\"low\" state=\"open\"}\n  Drop me?\n  :::\n\n- Second item.",
		"> - First bullet\n>\n> :::ask{#q-bq urgency=\"low\" state=\"open\"}\n> Between bullets?\n> :::\n>\n> - Second bullet",
		"::::callout{#c-check kind=\"note\"}\n:::check{#k-nested subject=\"code\" program=\"worker\"}\nNested check.\n:::\n::::",
		"- List one.\n\n:::ask{#qb urgency=\"med\" state=\"open\"}\nQuestion B?\n:::\n\n- ***",
		"Plain ref [^fn1].",
	}, "\n\n") + "\n"
	tree := carryParsed(t, raw)
	fn1Tree := carryParsed(t, ":::ask{#q-fn1 urgency=\"low\" state=\"open\"}\nKeep fn1?\n\n- Option\n:::\n\n[^fn1]: Note one.\n")
	fn1Ask := fn1Tree.Children[0]
	fn1Ask.Children[1].Children[0].Children = append(fn1Ask.Children[1].Children[0].Children, fn1Tree.Children[1])
	tree.Children = append(tree.Children, fn1Ask)
	text, offsets, layout, err := RenderWithLayout(tree)
	if err != nil {
		t.Fatal(err)
	}
	edited := cloneNode(tree)
	edited.Children[0] = carryParagraph(carryText("Unrelated paragraph v1."))
	runs := []BlockRun{{Edit: BlockChanged, Blocks: 1}, {Edit: BlockKept, Blocks: len(tree.Children) - 1}}
	splicedText, splicedOffsets, spliced, ok, cause, _ := layout.AgentSplice(text, offsets, runs, func(index int) (*Node, error) {
		if index != 0 {
			t.Fatalf("the splice read untouched block %d", index)
		}
		return edited.Children[0], nil
	})
	if !ok {
		t.Fatalf("the splice declined: %s", cause)
	}
	if spliced.census != layout.census {
		t.Fatal("the splice copied the census of blocks it kept in place")
	}
	asks := []string{"q-list", "q-bq", "qb", "q-fn1"}
	random := rand.New(rand.NewPCG(9001, 17))
	for trial := range 32 {
		approver, answered := map[string]bool{}, map[string]bool{}
		for _, id := range asks {
			approver[id] = trial == 0 || random.IntN(2) == 1
			answered[id] = random.IntN(2) == 1
		}
		approvedMarks := map[string]CheckMarks{}
		if approved := approvedMarkChoices[trial%len(approvedMarkChoices)]; approved.held {
			approvedMarks["k-nested"] = approved.marks
		}
		for _, mask := range []CarryMask{CarryAnswer | CarryReading | CarryAttributes | CarryCheckMarks, CarryAnswer, CarryReading | CarryCheckMarks} {
			opts := CarryOptions{Mask: mask, ApproverAnswered: approver, Answered: answered, ApprovedMarks: approvedMarks, Version: trial%2 == 1}
			wantTree, wantTook := wholeCarryOracle(edited, opts)
			want, err := Render(wantTree)
			if err != nil {
				t.Fatal(err)
			}
			var got CarryStream
			if wholes, blocks, parses := RenderActivityForTest(func() { got, err = spliced.CarryStream(splicedText, opts) }); wholes+blocks+parses != 0 {
				t.Fatalf("trial %d mask %d: the spliced carry rendered %d documents and %d blocks and parsed %d", trial, mask, wholes, blocks, parses)
			}
			if err != nil || got.String() != want || got.Took != wantTook {
				t.Fatalf("trial %d mask %d: stream took=%v %q (%v), whole took=%v %q", trial, mask, got.Took, got.String(), err, wantTook, want)
			}
		}
	}
	movedTree := cloneNode(edited)
	movedTree.Children = append([]*Node{movedTree.Children[0], carryParagraph(carryText("Inserted second."))}, movedTree.Children[1:]...)
	insert := []BlockRun{{Edit: BlockKept, Blocks: 1}, {Edit: BlockInserted, Blocks: 1}, {Edit: BlockKept, Blocks: len(edited.Children) - 1}}
	movedText, _, moved, ok, cause, _ := spliced.AgentSplice(splicedText, splicedOffsets, insert, func(index int) (*Node, error) {
		if index != 1 {
			t.Fatalf("the insert read untouched block %d", index)
		}
		return movedTree.Children[1], nil
	})
	if !ok {
		t.Fatalf("the insert declined: %s", cause)
	}
	if len(*moved.census) != len(*spliced.census) {
		t.Fatalf("the insert holds %d units, the layout it spliced %d", len(*moved.census), len(*spliced.census))
	}
	for at, held := range *moved.census {
		if old := (*spliced.census)[at]; held.unit != old.unit || held.block != old.block+1 {
			t.Fatalf("unit %d moved to block %d, not as its block %d moved", at, held.block, old.block)
		}
	}
	opts := CarryOptions{Mask: CarryAnswer | CarryReading, ApproverAnswered: map[string]bool{"q-fn1": true, "qb": true}, Answered: map[string]bool{}}
	wantTree, _ := wholeCarryOracle(movedTree, opts)
	want, err := Render(wantTree)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := moved.CarryStream(movedText, opts); err != nil || got.String() != want {
		t.Fatalf("after an insert the stream is %q (%v), the whole render %q", got.String(), err, want)
	}
}

// TestCarryAskNodesAgreeWithTheTree reads each ask's agreement facts from a layout's census and
// requires the attributes, the question and the options that a walk of the whole tree reads.
func TestCarryAskNodesAgreeWithTheTree(t *testing.T) {
	t.Parallel()
	for _, row := range carryShapes(t) {
		_, _, layout, err := RenderWithLayout(row.tree)
		if err != nil {
			t.Fatalf("%s: %v", row.name, err)
		}
		nodes, ok := layout.CarryAskNodes()
		want := map[string]*Node{}
		repeated := false
		Walk(row.tree, func(node *Node) bool {
			if TypeWaitsOnPerson(node.Type) {
				if _, seen := want[node.ID()]; seen {
					repeated = true
				}
				want[node.ID()] = node
			}
			return true
		})
		if ok == repeated {
			t.Fatalf("%s: census answers ok=%v for a tree with repeated ask ids %v", row.name, ok, repeated)
		}
		if repeated {
			continue
		}
		if len(nodes) != len(want) {
			t.Fatalf("%s: census holds %d asks, the tree %d", row.name, len(nodes), len(want))
		}
		for id, node := range want {
			fact := nodes[id]
			if fact == nil || !maps.EqualFunc(fact.Attrs.Block, node.Attrs.Block, func(a, b any) bool { return fmt.Sprint(a) == fmt.Sprint(b) }) || fact.Attrs.BlockID != node.Attrs.BlockID {
				t.Fatalf("%s: ask %s facts %+v, tree %+v", row.name, id, fact, node)
			}
			factContent, factReadings := TypedContent(fact)
			content, readings := TypedContent(node)
			if (len(factReadings) > 0) != (len(readings) > 0) || len(factContent) != len(content) {
				t.Fatalf("%s: ask %s facts hold %d parts and readings=%v, tree %d and %v", row.name, id, len(factContent), len(factReadings) > 0, len(content), len(readings) > 0)
			}
			for index, part := range content {
				if factContent[index].Type != part.Type || part.Type == "paragraph" && TextContent(factContent[index]) != TextContent(part) {
					t.Fatalf("%s: ask %s part %d reads %q, tree %q", row.name, id, index, TextContent(factContent[index]), TextContent(part))
				}
			}
		}
	}
}

var approvedMarkChoices = []struct {
	marks CheckMarks
	held  bool
}{{0, false}, {0, true}, {CheckSubjectMark, true}, {CheckProgramMark, true}, {CheckSubjectMark | CheckProgramMark, true}}

func wholeCarryOracle(tree *Node, opts CarryOptions) (*Node, bool) {
	marks := opts.Mask&CarryCheckMarks != 0 && opts.Version
	opts.Mask &^= CarryCheckMarks
	neutral, took := NeutralCarry(tree, opts)
	if !marks {
		return neutral, took
	}
	taken, tookMarks := gainedMarksTakenOff(neutral, opts.ApprovedMarks)
	return taken, took || tookMarks
}

func gainedMarksTakenOff(tree *Node, approved map[string]CheckMarks) (*Node, bool) {
	marks := [...]struct {
		name string
		mark CheckMarks
	}{{"subject", CheckSubjectMark}, {"program", CheckProgramMark}}
	gained := func(node *Node, take bool) bool {
		earlier, held := approved[node.ID()]
		found := false
		for _, mark := range marks {
			if _, written := node.Attrs.Block[mark.name].(string); node.Type == "check" && held && written && earlier&mark.mark == 0 {
				found = true
				if take {
					delete(node.Attrs.Block, mark.name)
				}
			}
		}
		return found
	}
	found := false
	Walk(tree, func(node *Node) bool {
		found = gained(node, false)
		return !found
	})
	if !found {
		return tree, false
	}
	copied := cloneNode(tree)
	Walk(copied, func(node *Node) bool {
		gained(node, true)
		return true
	})
	return copied, true
}

func strongMark(marker string) Mark {
	return Mark{Type: "strong", Attrs: MarkAttrs{Core: StrongAttrs{Marker: Some(marker)}}}
}

func emphasisMark(marker string) Mark {
	return Mark{Type: "emphasis", Attrs: MarkAttrs{Core: EmphasisAttrs{Marker: Some(marker)}}}
}

func mergedTailThenTab(d string) []*Node {
	return []*Node{
		textNode("x", []Mark{strongMark("*")}),
		textNode("!", []Mark{strongMark("_"), emphasisMark("*")}),
		textNode(d, []Mark{strongMark("*"), emphasisMark("_")}),
		textNode("\t", []Mark{strongMark("*")}),
	}
}

func holdingInline(t *testing.T, seed string, nodes []*Node) *Node {
	t.Helper()
	doc, err := ParseWithBlockIDs(seed, counterBlockIDs())
	if err != nil {
		t.Fatalf("ParseWithBlockIDs(%q): %v", seed, err)
	}
	var find func(node *Node) []*Node
	find = func(node *Node) []*Node {
		if node.Type == "text" && strings.Contains(node.Text, "X") {
			return []*Node{node}
		}
		for _, child := range node.Children {
			if path := find(child); path != nil {
				return append([]*Node{node}, path...)
			}
		}
		return nil
	}
	path := find(doc)
	if path == nil {
		t.Fatalf("no text of %q holds X", seed)
	}
	path[len(path)-2].Children = nodes
	return doc
}

func tightening(doc *Node) {
	Walk(doc, func(node *Node) bool {
		if isList(node) || node.Type == "list_item" {
			setListSpread(node, Some(false))
		}
		return true
	})
}

func carryCensusSize(census *[]blockCarryUnit) int {
	if census == nil {
		return 0
	}
	size := int(unsafe.Sizeof(*census)) + len(*census)*int(unsafe.Sizeof(blockCarryUnit{}))
	for _, held := range *census {
		size += carryUnitSize(held.unit)
	}
	return size
}

func carryUnitSize(unit *carryUnit) int {
	size := int(unsafe.Sizeof(*unit)) + len(unit.nodes)*int(unsafe.Sizeof(carryNode{})) + len(unit.flip)*int(unsafe.Sizeof(uint32(0)))
	labels := func(held []string) int {
		bytes := len(held) * int(unsafe.Sizeof(""))
		for _, one := range held {
			bytes += len(one)
		}
		return bytes
	}
	writing := func(held carryWriting) int {
		bytes := len(held.text) + len(held.escapes)*int(unsafe.Sizeof(carryEscape{}))
		for _, escape := range held.escapes {
			bytes += len(escape.label)
		}
		return bytes
	}
	for _, node := range unit.nodes {
		size += len(node.id) + len(node.typ)
		if node.held == nil {
			continue
		}
		size += int(unsafe.Sizeof(*node.held)) + len(node.held.block)*int(unsafe.Sizeof(carryAttr{}))
		for _, part := range node.held.parts {
			size += int(unsafe.Sizeof(part)) + len(part.text) + len(part.options)*int(unsafe.Sizeof(carryAskOption{}))
			for _, option := range part.options {
				size += len(option.text)
			}
		}
		if ids := node.held.ids; ids != nil {
			size += int(unsafe.Sizeof(*ids)) + labels(ids.dropIDs) + labels(ids.readingIDs) + labels(ids.admittedReadings) + labels(ids.defs)
		}
	}
	if source := unit.source; source != nil {
		size += int(unsafe.Sizeof(*source)) + cap(source.nodes)*int(unsafe.Sizeof(carrySourceNode{}))
		for _, node := range source.nodes {
			size += len(node.typ) + int(node.attrs.HeapBytes()) + cap(node.block)*int(unsafe.Sizeof(carryAttr{}))
			for _, attribute := range node.block {
				size += len(attribute.name) + int(boxedWeight(attribute.value))
			}
			size += cap(node.parts)*int(unsafe.Sizeof(carryAskPart{})) + cap(node.readings)*int(unsafe.Sizeof(""))
			for _, part := range node.parts {
				size += len(part.typ) + len(part.text) + cap(part.options)*int(unsafe.Sizeof(carryAskOption{}))
				for _, option := range part.options {
					size += len(option.typ) + len(option.text)
				}
			}
			for _, id := range node.readings {
				size += len(id)
			}
		}
	}
	if more := unit.more; more != nil {
		size += int(unsafe.Sizeof(*more)) + labels(more.defs) + labels(more.refs) + writing(carryWriting{escapes: more.escapes})
		if more.leading != nil {
			size += int(unsafe.Sizeof(*more.leading)) + writing(*more.leading)
		}
		size += carryRecordSize(more.record)
	}
	if vary := unit.vary; vary != nil {
		size += int(unsafe.Sizeof(*vary))
		if whole := vary.whole; whole != nil {
			size += int(unsafe.Sizeof(*whole)) + len(whole.readings)*int(unsafe.Sizeof(uint32(0)))
			for _, held := range whole.writings {
				size += writing(held)
			}
			for _, zero := range []*carryZero{whole.zero, whole.template} {
				if zero != nil {
					size += int(unsafe.Sizeof(*zero)) + writing(zero.writing)
				}
			}
		}
	}
	return size
}

func carryRecordSize(record *carryRecord) int {
	if record == nil || record == &carryEmptyRecord {
		return 0
	}
	size := int(unsafe.Sizeof(*record)) + len(record.typ) + len(record.checkbox) + len(record.definition) + len(record.children)*int(unsafe.Sizeof(record))
	for _, attrs := range record.attrs {
		size += len(attrs)
	}
	if record.codeColons != nil {
		size += int(unsafe.Sizeof(*record.codeColons))
	}
	for _, leaf := range record.leaves {
		size += int(unsafe.Sizeof(leaf)) + len(leaf.head.line) + len(leaf.head.footnote)
		for _, held := range leaf.writings {
			size += len(held.text) + len(held.escapes)*int(unsafe.Sizeof(carryEscape{}))
		}
	}
	for _, child := range record.children {
		size += carryRecordSize(child)
	}
	return size
}
