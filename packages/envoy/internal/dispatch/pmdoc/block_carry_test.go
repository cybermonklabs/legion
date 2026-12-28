package pmdoc

import (
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"reflect"
	"strings"
	"testing"
)

func TestCarryStreamEqualsTheWholeRender(t *testing.T) {
	t.Parallel()
	const ask = ":::ask{#q1 urgency=\"low\" multiple=\"false\" state=\"open\"}\nWhich day?\n\n- Friday\n- Monday\n:::\n"
	const reading = ":::reading{#r1}\nFriday morning.\n:::\n"
	const decision = "::::decision{#d1}\nShip on Friday.\n\n" + reading + "::::\n"
	rows := editCostCorpus(t)
	for name, text := range map[string]string{
		"CE1 fence":                           decision,
		"CE2 marker flip":                     "- One\n\n" + ask + "\n- Two\n",
		"CE2 blockquote marker flip":          "> - One\n>\n> :::ask{#q1 urgency=\"low\"}\n> Which?\n> :::\n>\n> - Two\n",
		"CE3 spread":                          "- One.\n\n  :::ask{#q1 urgency=\"low\"}\n  Which?\n  :::\n\n- Two.\n",
		"nested callout":                      "::::callout{#c1 kind=\"note\"}\nContext.\n\n" + ask + "::::\n",
		"nested quote":                        "> :::ask{#q1 urgency=\"low\"}\n> Which?\n> :::\n\nAfter.\n",
		"nested decision":                     "::::decision{#d1}\nContext.\n\n" + ask + "::::\n",
		"nested decision reading in callout":  ":::::callout{#c1 kind=\"note\"}\n" + decision + ":::::\n",
		"nested decision reading in quote":    "> ::::decision{#d1}\n> Ship on Friday.\n>\n> :::reading{#r1}\n> Friday morning.\n> :::\n> ::::\n",
		"nested decision reading in list":     "- Intro.\n\n  ::::decision{#d1}\n  Ship on Friday.\n\n  :::reading{#r1}\n  Friday morning.\n  :::\n  ::::\n\n- Tail.\n",
		"nested check in callout":             "::::callout{#c1 kind=\"note\"}\n:::check{#k1 subject=\"code\" program=\"worker\"}\nThe check passes.\n:::\n::::\n",
		"hr first after drop":                 ask + "\n---\n\n- Keep.\n",
		"hr front matter scan":                ask + "\n---\n\nTitle\n\n---\n",
		"all dropped":                         ask,
		"one survivor":                        ask + "\nKeep.\n",
		"check marks":                         ":::check{#k1 subject=\"code\" program=\"worker\"}\nThe check passes.\n:::\n",
		"answered ask reading":                "::::ask{#q1 urgency=\"low\" state=\"answered\"}\nWhich?\n\n" + reading + "::::\n",
		"opaque list flip":                    "- One.\n\n" + ask + "\n- ***\n",
		"opaque list marker-sensitive dashes": "- One.\n\n" + ask + "\n- \\--\n",
		"check subject alone":                 ":::check{#k1 subject=\"code\"}\nThe check passes.\n:::\n",
		"check program alone":                 ":::check{#k1 program=\"worker\"}\nThe check passes.\n:::\n",
		"check empty program":                 ":::check{#k1 program=\"\"}\nThe check passes.\n:::\n",
		"check subject, empty program":        ":::check{#k1 subject=\"code\" program=\"\"}\nThe check passes.\n:::\n",
		"check carrying no id":                ":::check{subject=\"code\" program=\"worker\"}\nThe check passes.\n:::\n",
		"nested checks in callout":            "::::callout{#c1 kind=\"note\"}\n:::check{#k1 subject=\"code\"}\nFirst.\n:::\n\n:::check{#k2 program=\"\"}\nSecond.\n:::\n::::\n",
		"nested check in quote":               "> :::check{#k1 subject=\"code\" program=\"worker\"}\n> The check passes.\n> :::\n\nAfter.\n",
		"nested check in list":                "- Intro.\n\n  :::check{#k1 program=\"worker\"}\n  The check passes.\n  :::\n\n- Tail.\n",
		"nested check beside an ask":          "::::callout{#c1 kind=\"note\"}\n" + ask + "\n:::check{#k1 subject=\"code\" program=\"\"}\nAfter the ask.\n:::\n::::\n",
		"bare item before nested ask":         "-\n  -\n  - Kid\n\n  :::ask{#q1 urgency=\"low\"}\n  Which?\n  :::\n",
		"other-marker list holding an ask":    "- One\n\n* Two\n\n  :::ask{#q1 urgency=\"low\"}\n  Which?\n  :::\n",
		"other-marker list, nested list last": "- One\n\n* Two\n\n  :::ask{#q1 urgency=\"low\"}\n  Which?\n  :::\n\n  - Kid\n\n  * Other kid\n",
	} {
		rows = append(rows, editCostShape{name: name, tree: parsedTree(t, text)})
	}
	for name, seed := range map[string]string{
		"merged run in a simple ask": ":::ask{#q1 urgency=\"low\" state=\"answered\"}\nX\n:::\n",
		"merged run in a nested ask": "::::callout{#c1 kind=\"note\"}\n:::ask{#q1 urgency=\"low\" state=\"answered\"}\nX\n:::\n::::\n",
	} {
		rows = append(rows, editCostShape{name: name, tree: holdingInline(t, seed, mergedTailThenTab("d"))})
	}
	rows = append(rows, editCostShape{
		name: "merged run beside a leading content mark",
		tree: holdingInline(t, ask+"\nX\n", append([]*Node{textNode("\uFEFF", nil)}, mergedTailThenTab("d")...)),
	})
	rows = append(rows, editCostShape{
		name: "leading content mark after empty inline HTML",
		tree: holdingInline(t, ask+"\nX\n", []*Node{
			{Type: "html", Attrs: Attrs{Core: HTMLAttrs{Value: Some("")}}},
			textNode("\uFEFFLead", nil),
		}),
	})
	afterTable := parsedTree(t, "- | a |\n  | - |\n  | b |\n  - -\n    - Kid\n\n  :::ask{#q1 urgency=\"low\"}\n  Which?\n  :::\n")
	tightening(t, afterTable)
	rows = append(rows, editCostShape{name: "list after table before nested ask", tree: afterTable})
	// A null mark reads as the block not holding it, beside a mark held as a string in the same
	// check, top-level and nested.
	nullMarks := parsedTree(t, ":::check{#k1 program=\"worker\"}\nTop.\n:::\n\n::::callout{#c1 kind=\"note\"}\n:::check{#k2 subject=\"code\"}\nNested.\n:::\n::::\n")
	nullMarks.Children[0].Attrs.Block["subject"] = nil
	nullMarks.Children[1].Children[0].Attrs.Block["program"] = nil
	rows = append(rows, editCostShape{name: "null check marks", tree: nullMarks})
	// Nest the decision so removing its reading selects a structural carry record, not a simple variant.
	protected := parsedTree(t, ":::::callout{#c-protected kind=\"note\"}\n"+decision+":::::\n")
	protectedBlocks := parsedTree(t, "> ```\n> ::::::::\n> ```\n\n[^n]: Note.\n\n    ```\n    ::::::::::::\n    ```\n")
	protectedDecision := protected.Children[0].Children[0]
	protectedDecision.Children = append(protectedBlocks.Children, protectedDecision.Children...)
	rows = append(rows, editCostShape{name: "decision reading removal ignores quoted and footnote code colons", tree: protected})
	labelTree := parsedTree(t, ask+"\nA literal [^n] reference.\n\n[^n]: A note.\n")
	labelAsk := labelTree.Children[0]
	labelOption := labelAsk.Children[1].Children[0]
	labelOption.Children = append(labelOption.Children, labelTree.Children[len(labelTree.Children)-1])
	labelTree.Children = labelTree.Children[:len(labelTree.Children)-1]
	rows = append(rows, editCostShape{name: "CE4 ask footnote definition", tree: labelTree})
	nested := parsedTree(t, ask+"\nAfter.\n")
	inner := parsedTree(t, strings.ReplaceAll(ask, "q1", "q2")).Children[0]
	outerOption := nested.Children[0].Children[1].Children[0]
	outerOption.Children = append(outerOption.Children, inner)
	rows = append(rows, editCostShape{name: "ask inside an ask's option", tree: nested})
	duplicate := parsedTree(t, ":::callout{#holder kind=\"note\"}\nContext.\n:::\n")
	first, second := cloneNode(labelAsk), cloneNode(labelAsk)
	second.Attrs.BlockID = Some("q2")
	duplicate.Children[0].Children = append(duplicate.Children[0].Children, first, second)
	duplicate.Children = append(duplicate.Children, paragraphOf(textOf("A literal [^n] reference.")))
	rawIDs := parsedTree(t, decision)
	rawIDs.Children[0].Attrs.BlockID = Some("decision\x00id")
	_, rawReadings := TypedContent(rawIDs.Children[0])
	rawReadings[0].Attrs.BlockID = Some("reading\x00id")
	rows = append(rows, editCostShape{name: "two removable definitions of one label in one block", tree: duplicate})
	var generated strings.Builder
	for index := range 12 {
		generated.WriteString(strings.ReplaceAll(ask, "q1", fmt.Sprintf("q%d", index)))
		generated.WriteString("\n")
	}
	rows = append(rows, editCostShape{name: "generated changing answer sets", tree: parsedTree(t, generated.String())})
	checked, guarded := 0, 0
	random := rand.New(rand.NewPCG(1729, 41))
	type typedInput struct {
		Type     string
		Attrs    Attrs
		Readings []string
		Ask      *Node
	}
	typedInputs := func(tree *Node) []typedInput {
		var inputs []typedInput
		Walk(tree, func(node *Node) bool {
			if node.Type != "decision" && !TypeWaitsOnPerson(node.Type) {
				return true
			}
			input := typedInput{Type: node.Type, Attrs: node.Attrs}
			// The typed-node index keys ids with NUL replaced by U+FFFD (refs.TypedBlockID).
			if id, held := input.Attrs.BlockID.Get(); held {
				input.Attrs.BlockID = Some(nulAsReplacement(id))
			}
			_, admitted := TypedContent(node)
			for _, reading := range admitted {
				if reading.Type == "reading" {
					input.Readings = append(input.Readings, nulAsReplacement(reading.ID()))
				}
			}
			if TypeWaitsOnPerson(node.Type) {
				input.Ask = active.Load().carryAskFacts(node)
				input.Ask.Attrs = input.Attrs
			}
			inputs = append(inputs, input)
			return true
		})
		return inputs
	}
	for _, row := range rows {
		text, offsets, layout, err := RenderWithLayout(row.tree)
		if err != nil {
			t.Fatalf("%s render: %v", row.name, err)
		}
		measureLayout(t, text, layout, row.tree)
		if got, want := typedInputs(typedFacts(t, layout)), typedInputs(row.tree); !reflect.DeepEqual(got, want) {
			t.Fatalf("%s: recorded typed inputs %#v, whole-tree inputs %#v", row.name, got, want)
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
		// The first three checks take every combination of approvedMarkChoices, and a later one a
		// random choice, beside every answer subset.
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
						t.Fatalf("%s mask=%d version=%v marks=%v: NeutralCarry took=%v, the oracle took=%v", row.name, mask, version, approvedMarks, directTook, took)
					} else if directText, directErr := Render(direct); directText != want || fmt.Sprint(directErr) != fmt.Sprint(renderErr) {
						t.Fatalf("%s mask=%d version=%v marks=%v: NeutralCarry renders %q (%v), the oracle %q (%v)", row.name, mask, version, approvedMarks, directText, directErr, want, renderErr)
					}
					var got CarryStream
					var streamErr error
					wholeRenders, blockRenders, parses := RenderActivityForTest(func() {
						got, streamErr = layout.CarryStream(text, offsets, opts)
					})
					if wholeRenders != 0 || blockRenders != 0 || parses != 0 {
						t.Fatalf("%s mask=%d subset=%d version=%v: CarryStream rendered/parsed (whole=%d block=%d parse=%d)",
							row.name, mask, subset, version, wholeRenders, blockRenders, parses)
					}
					var whole *CarryWholeError
					if errors.As(streamErr, &whole) {
						if whole.Cause != causeBlankEmptyCode && whole.Cause != causeSpansPastTheBudget {
							t.Fatalf("%s: unauthorized guard %q", row.name, whole.Cause)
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
					ids := map[string]struct{}{}
					for _, id := range active.Load().carryTypedIDs(neutral) {
						ids[id] = struct{}{}
					}
					if typed := got.TypedIDs(); !maps.Equal(ids, typed) {
						t.Fatalf("%s mask=%d: typed ids %v, want %v", row.name, mask, typed, ids)
					}
					checked++
				}
			}
		}
	}
	// A render normalises raw ids too; the typed facts must retain the same keys the index
	// derives directly from a live tree, including its admitted reading ids.
	rawText, _, rawLayout, err := RenderWithLayout(rawIDs)
	if err != nil {
		t.Fatal(err)
	}
	measureLayout(t, rawText, rawLayout, rawIDs)
	if got, want := typedInputs(typedFacts(t, rawLayout)), typedInputs(rawIDs); !reflect.DeepEqual(got, want) {
		t.Fatalf("normalised typed inputs %#v, whole-tree inputs %#v", got, want)
	}
	t.Logf("%d corpus and counterexample shapes, %d exact streams, %d existing whole-path guards", len(rows), checked, guarded)
	// Deliberately unrelated piece boundaries exercise the two-cursor comparison itself.
	for index, pieces := range [][]carryPiece{{{text: "ab"}, {text: "c"}}, {{text: "a"}, {text: "bc"}}, {{text: ""}, {text: "abc"}, {text: ""}}} {
		stream := CarryStream{pieces: pieces}
		if !stream.Equal(CarryStream{pieces: []carryPiece{{text: "abc"}}}) || stream.Equal(CarryStream{pieces: []carryPiece{{text: fmt.Sprint(index)}}}) {
			t.Fatal("piece-boundary comparison")
		}
	}
}

// approvedMarkChoices are what an approved version can hold under a check's id: no check of that
// id, or one holding no mark, subject alone, program alone or both.
var approvedMarkChoices = []struct {
	marks CheckMarks
	held  bool
}{{0, false}, {0, true}, {CheckSubjectMark, true}, {CheckProgramMark, true}, {CheckSubjectMark | CheckProgramMark, true}}

// wholeCarryOracle is the whole-tree carry a piece stream must equal: NeutralCarry's answer,
// reading and attribute transforms, then the marks gainedMarksTakenOff takes off, a reading of
// checkMarksCase apart from WithoutCarryCheckMarks, CheckMarksOf and the stream's action bits,
// so a mistake in any of those differs from it.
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

// gainedMarksTakenOff is a copy of tree with each check's subject or program held as a string,
// an empty one included, taken off where approved holds the check's id without that mark, and
// whether it took any off. A null is no mark, and a check whose id approved does not hold keeps
// every mark.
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

// TestCarryStreamZeroRendersAndBoundedMemoryAcrossUnseenKeys exercises every cross-block and
// nested carry dependency on previously unseen answer keys after record creation and after a
// splice of an unrelated paragraph. It fails if CarryStream triggers any block/whole render or
// parse, or if retained carry memory grows across repeated unseen keys.
func TestCarryStreamZeroRendersAndBoundedMemoryAcrossUnseenKeys(t *testing.T) {
	t.Parallel()
	const reading1 = ":::reading{#r1}\nFriday morning.\n:::\n"
	const reading2 = ":::reading{#r2}\nSaturday noon.\n:::\n"
	const reading3 = ":::reading{#r3}\nSunday dusk.\n:::\n"
	const askA = ":::ask{#qa urgency=\"low\" state=\"open\"}\nQuestion A?\n\n- Yes\n- No\n:::\n"
	const askB = ":::ask{#qb urgency=\"med\" state=\"open\"}\nQuestion B?\n\n- Left\n- Right\n:::\n"
	const askC = "::::ask{#qc urgency=\"high\" state=\"answered\"}\nQuestion C?\n\n- Alpha\n- Beta\n\n" + reading3 + "::::\n"

	raw := strings.Join([]string{
		"Unrelated paragraph v0.",
		// Nested decisions with trailing readings inside callout, blockquote, list item, and directive.
		":::::callout{#c-dec kind=\"note\"}\n::::decision{#d-callout}\nCallout decision.\n\n" + reading1 + "::::\n:::::",
		"> ::::decision{#d-quote}\n> Quote decision.\n>\n> " + strings.ReplaceAll(strings.TrimSuffix(reading2, "\n"), "\n", "\n> ") + "\n> ::::",
		"- Spread item.\n\n  ::::decision{#d-list}\n  List decision.\n\n  :::reading{#r-list}\n  List reading.\n  :::\n  ::::\n\n  :::ask{#q-list urgency=\"low\" state=\"open\"}\n  Drop me?\n  :::\n\n- Second item.",
		// Blockquote holding [bullet L1, ask, bullet L2] (CE2 inside container) + empty-container fill.
		"> - First bullet\n>\n> :::ask{#q-bq urgency=\"low\" state=\"open\"}\n> Between bullets?\n> :::\n>\n> - Second bullet",
		"::::callout{#c-empty kind=\"note\"}\n" + askA + "::::",
		// Nested check with marks inside a callout.
		"::::callout{#c-check kind=\"note\"}\n:::check{#k-nested subject=\"code\" program=\"worker\"}\nNested check.\n:::\n::::",
		// Ask with reading and server attrs.
		strings.TrimSuffix(askC, "\n"),
		// Flip-opaque list with hr-first item after a droppable ask.
		"- List one.\n\n" + strings.TrimSuffix(askB, "\n") + "\n\n- ***",
		// Simple block and flipped list referencing footnote labels defined inside droppable asks below.
		"Plain ref [^fn1] and [^fn2].",
		":::decision{#d-ref}\nSimple ref [^fn1].\n:::",
		"- Flipped ref [^fn1].",
		"> Nested ref [^fn1] and [^fn2].",
	}, "\n\n") + "\n"

	tree := parsedTree(t, raw)
	// Attach two droppable asks whose options define [^fn1] and [^fn2].
	fn1Tree := parsedTree(t, ":::ask{#q-fn1 urgency=\"low\" state=\"open\"}\nKeep fn1?\n\n- Option\n:::\n\n[^fn1]: Note one.\n")
	fn1Ask := fn1Tree.Children[0]
	fn1Ask.Children[1].Children[0].Children = append(fn1Ask.Children[1].Children[0].Children, fn1Tree.Children[1])
	fn2Tree := parsedTree(t, ":::ask{#q-fn2 urgency=\"low\" state=\"open\"}\nKeep fn2?\n\n- Option\n:::\n\n[^fn2]: Note two.\n")
	fn2Ask := fn2Tree.Children[0]
	fn2Ask.Children[1].Children[0].Children = append(fn2Ask.Children[1].Children[0].Children, fn2Tree.Children[1])
	tree.Children = append(tree.Children, fn1Ask, fn2Ask)
	// Also insert an ask inside another ask's option.
	nestedAsk := parsedTree(t, ":::ask{#q-outer urgency=\"low\" state=\"open\"}\nOuter?\n\n- Branch\n:::\n").Children[0]
	innerAsk := parsedTree(t, ":::ask{#q-inner urgency=\"low\" state=\"open\"}\nInner?\n:::\n").Children[0]
	nestedAsk.Children[1].Children[0].Children = append(nestedAsk.Children[1].Children[0].Children, innerAsk)
	tree.Children = append(tree.Children, nestedAsk)

	text, offsets, layout, err := RenderWithLayout(tree)
	if err != nil {
		t.Fatalf("initial render: %v", err)
	}
	measureLayout(t, text, layout, tree)
	// Splice an edit to ONLY the unrelated paragraph at block 0.
	editedTree := cloneNode(tree)
	editedTree.Children[0] = paragraphOf(textOf("Unrelated paragraph v1."))
	runs := []BlockRun{{Edit: BlockChanged, Blocks: 1}, {Edit: BlockKept, Blocks: len(tree.Children) - 1}}
	splicedText, splicedOffsets, splicedLayout, ok, cause, extra := layout.AgentSplice(text, offsets, runs, func(index int) (*Node, error) {
		if index != 0 {
			t.Fatalf("AgentSplice read untouched block %d", index)
		}
		return editedTree.Children[0], nil
	})
	if !ok {
		t.Fatalf("AgentSplice declined: %s", cause)
	}
	if len(extra) != 0 {
		t.Fatalf("AgentSplice rendered extra blocks %v", extra)
	}

	_, partsBefore := splicedLayout.AddedBytesForTest()
	carryBefore := partsBefore["carry inputs"]
	if carryBefore <= 0 {
		t.Fatalf("AddedBytesForTest reported %d carry input bytes, want > 0 for recorded carry structures", carryBefore)
	}

	askIDs := []string{"qa", "qb", "qc", "q-list", "q-bq", "q-fn1", "q-fn2", "q-outer", "q-inner"}
	rng := rand.New(rand.NewPCG(9001, 17))
	for trial := range 40 {
		approver := map[string]bool{}
		answered := map[string]bool{}
		for i, id := range askIDs {
			if trial == 0 || rng.IntN(2) == 1 || (trial == 1 && i%2 == 0) {
				approver[id] = true
			}
			if trial%3 != 0 || rng.IntN(2) == 1 {
				answered[id] = true
			}
		}
		// The approved block of k-nested, which holds both marks, takes every choice across the
		// trials, each with and without the version side, and the records made once serve all.
		approvedMarks := map[string]CheckMarks{}
		if approved := approvedMarkChoices[(trial+1)%len(approvedMarkChoices)]; approved.held {
			approvedMarks["k-nested"] = approved.marks
		}
		for _, mask := range []CarryMask{
			CarryAnswer | CarryReading | CarryAttributes | CarryCheckMarks,
			CarryAnswer | CarryReading,
			CarryAnswer | CarryAttributes,
			CarryReading | CarryCheckMarks,
			CarryAnswer,
		} {
			opts := CarryOptions{Mask: mask, ApproverAnswered: approver, Answered: answered, ApprovedMarks: approvedMarks, Version: trial%2 == 1}
			wantTree, wantTook := wholeCarryOracle(editedTree, opts)
			wantText, err := Render(wantTree)
			if err != nil {
				t.Fatalf("trial %d mask %d oracle render: %v", trial, mask, err)
			}
			var got CarryStream
			var streamErr error
			wholeRenders, blockRenders, parses := RenderActivityForTest(func() {
				got, streamErr = splicedLayout.CarryStream(splicedText, splicedOffsets, opts)
			})
			if wholeRenders != 0 || blockRenders != 0 || parses != 0 {
				t.Fatalf("trial %d mask %d: CarryStream performed rendering/parsing (whole=%d block=%d parse=%d)",
					trial, mask, wholeRenders, blockRenders, parses)
			}
			if streamErr != nil {
				t.Fatalf("trial %d mask %d: CarryStream error: %v", trial, mask, streamErr)
			}
			if got.String() != wantText || got.Took != wantTook {
				t.Fatalf("trial %d mask %d: mismatch took=%v want=%v\ngot:  %q\nwant: %q",
					trial, mask, got.Took, wantTook, got.String(), wantText)
			}
			wantIDs := map[string]struct{}{}
			for _, id := range active.Load().carryTypedIDs(wantTree) {
				wantIDs[id] = struct{}{}
			}
			if !maps.Equal(got.TypedIDs(), wantIDs) {
				t.Fatalf("trial %d mask %d: typed ids %v, want %v", trial, mask, got.TypedIDs(), wantIDs)
			}
		}
	}

	_, partsAfter := splicedLayout.AddedBytesForTest()
	if partsAfter["carry inputs"] != carryBefore {
		t.Fatalf("carry inputs bytes grew from %d to %d across unseen keys", carryBefore, partsAfter["carry inputs"])
	}

	// Subtest: 24 independently keyed nested asks inside one complex container (2^24 > 16M subsets)
	// must record finite metadata in milliseconds and stay flat in memory across 64 distinct keys.
	t.Run("many independently keyed nested asks stay finite without powerset enumeration", func(t *testing.T) {
		t.Parallel()
		const count = 24
		var b strings.Builder
		b.WriteString("::::callout{#many kind=\"note\"}\nIntro.\n")
		for i := range count {
			fmt.Fprintf(&b, "\n:::ask{#many-%d urgency=\"low\" state=\"open\"}\nChoice %d?\n:::\n", i, i)
		}
		b.WriteString("::::\n")
		manyTree := parsedTree(t, b.String())
		manyText, manyOffsets, manyLayout, err := RenderWithLayout(manyTree)
		if err != nil {
			t.Fatal(err)
		}
		measureLayout(t, manyText, manyLayout, manyTree)
		_, beforeParts := manyLayout.AddedBytesForTest()
		beforeBytes := beforeParts["carry inputs"]
		localRand := rand.New(rand.NewPCG(4242, 7))
		for keyIndex := range 64 {
			approver := make(map[string]bool, count)
			for i := range count {
				if keyIndex == 0 || (keyIndex > 1 && localRand.IntN(2) == 1) {
					approver[fmt.Sprintf("many-%d", i)] = true
				}
			}
			opts := CarryOptions{Mask: CarryAnswer | CarryAttributes, ApproverAnswered: approver}
			var got CarryStream
			var streamErr error
			wholeRenders, blockRenders, parses := RenderActivityForTest(func() {
				got, streamErr = manyLayout.CarryStream(manyText, manyOffsets, opts)
			})
			if wholeRenders != 0 || blockRenders != 0 || parses != 0 {
				t.Fatalf("key %d: CarryStream rendered/parsed (whole=%d block=%d parse=%d)",
					keyIndex, wholeRenders, blockRenders, parses)
			}
			if streamErr != nil {
				t.Fatalf("key %d: %v", keyIndex, streamErr)
			}
			wantTree, wantTook := NeutralCarry(manyTree, opts)
			wantText, err := Render(wantTree)
			if err != nil {
				t.Fatal(err)
			}
			if got.String() != wantText || got.Took != wantTook {
				t.Fatalf("key %d: mismatch took=%v want=%v", keyIndex, got.Took, wantTook)
			}
		}
		_, afterParts := manyLayout.AddedBytesForTest()
		if afterParts["carry inputs"] != beforeBytes {
			t.Fatalf("carry inputs grew from %d to %d across 64 unseen keys", beforeBytes, afterParts["carry inputs"])
		}
	})

	t.Run("fence shrink from 4 to 3 escapes nested colons within reach", func(t *testing.T) {
		t.Parallel()
		// Inside a 4-colon decision holding a reading, a list item's second paragraph with
		// ":::" (2 spaces indented) does not close the 4-colon fence; stripping the reading
		// shrinks the fence to 3 colons and must escape that ":::" without re-rendering.
		doc := &Node{
			Type: "doc",
			Children: []*Node{
				paragraphOf(textOf("Header.")),
				{
					Type:  "decision",
					Attrs: Attrs{BlockID: Some("d-reach")},
					Children: []*Node{
						{
							Type:  "bullet_list",
							Attrs: Attrs{Core: BulletListAttrs{Spread: Some(false)}},
							Children: []*Node{
								{
									Type:  "list_item",
									Attrs: Attrs{Core: ListItemAttrs{Checked: Null[bool](), Label: Some("•"), ListType: Some("bullet"), Spread: Some(true)}},
									Children: []*Node{
										paragraphOf(textOf("Item.")),
										paragraphOf(textOf(":::")),
									},
								},
							},
						},
						{
							Type:     "reading",
							Attrs:    Attrs{BlockID: Some("r-reach")},
							Children: []*Node{paragraphOf(textOf("Note."))},
						},
					},
				},
			},
		}
		rendered, offs, lay, err := RenderWithLayout(doc)
		if err != nil {
			t.Fatal(err)
		}
		measureLayout(t, rendered, lay, doc)
		opts := CarryOptions{Mask: CarryReading}
		wantTree, wantTook := NeutralCarry(doc, opts)
		wantText, err := Render(wantTree)
		if err != nil {
			t.Fatal(err)
		}
		var got CarryStream
		var streamErr error
		wholeRenders, blockRenders, parses := RenderActivityForTest(func() {
			got, streamErr = lay.CarryStream(rendered, offs, opts)
		})
		if wholeRenders != 0 || blockRenders != 0 || parses != 0 {
			t.Fatalf("CarryStream rendered/parsed (whole=%d block=%d parse=%d)", wholeRenders, blockRenders, parses)
		}
		if streamErr != nil {
			t.Fatal(streamErr)
		}
		if got.String() != wantText || got.Took != wantTook {
			t.Fatalf("mismatch took=%v want=%v\ngot:  %q\nwant: %q", got.Took, wantTook, got.String(), wantText)
		}
	})

	t.Run("dropping an ask that flips list looseness triggers the existing blank-empty-code guard", func(t *testing.T) {
		t.Parallel()
		// Item 1 is tight with 2 written blocks (paragraph + ask), so loosenessReadsSpread is
		// initially false and item 2's empty code block renders bare. Dropping the ask makes
		// loosenessReadsSpread true, which must trigger causeBlankEmptyCode without rendering.
		emptyCode := &Node{Type: "code_block", Attrs: Attrs{Core: CodeBlockAttrs{Language: Null[string]()}}}
		callout := &Node{Type: "callout", Attrs: Attrs{BlockID: Some("c-code"), Block: BlockValues{"kind": "note", "title": ""}}, Children: []*Node{emptyCode}}
		dropAsk := parsedTree(t, ":::ask{#q-loose urgency=\"low\"}\nDrop?\n:::\n").Children[0]
		item1 := &Node{
			Type:     "list_item",
			Attrs:    Attrs{Core: ListItemAttrs{Checked: Null[bool](), Label: Some("•"), ListType: Some("bullet"), Spread: Some(false)}},
			Children: []*Node{paragraphOf(textOf("First.")), dropAsk},
		}
		item2 := &Node{
			Type:     "list_item",
			Attrs:    Attrs{Core: ListItemAttrs{Checked: Null[bool](), Label: Some("•"), ListType: Some("bullet"), Spread: Some(true)}},
			Children: []*Node{paragraphOf(textOf("Second.")), callout},
		}
		list := &Node{Type: "bullet_list", Attrs: Attrs{Core: BulletListAttrs{Spread: Some(false)}}, Children: []*Node{item1, item2}}
		doc := &Node{Type: "doc", Children: []*Node{paragraphOf(textOf("Intro.")), list}}
		rendered, offs, lay, err := RenderWithLayout(doc)
		if err != nil {
			t.Fatal(err)
		}
		measureLayout(t, rendered, lay, doc)
		opts := CarryOptions{Mask: CarryAnswer, ApproverAnswered: map[string]bool{"q-loose": true}}
		var streamErr error
		wholeRenders, blockRenders, parses := RenderActivityForTest(func() {
			_, streamErr = lay.CarryStream(rendered, offs, opts)
		})
		if wholeRenders != 0 || blockRenders != 0 || parses != 0 {
			t.Fatalf("CarryStream rendered/parsed (whole=%d block=%d parse=%d)", wholeRenders, blockRenders, parses)
		}
		var whole *CarryWholeError
		if !errors.As(streamErr, &whole) || whole.Cause != causeBlankEmptyCode {
			t.Fatalf("got err=%v, want CarryWholeError(%q)", streamErr, causeBlankEmptyCode)
		}
	})
}

// This is a renderer counterexample, not a valid Dispatch ask: definitions directly in an ask
// break its content rule, and definitions inside its options are refused by typedDefinitionRefusal.
// Dispatch therefore keeps its changing-answer-key test on valid asks and exercises this
// dropped-definition case here, below the invalid-ask carry refusal.
func TestCarryDroppingDefinitionPatchesUntouchedReferenceWithoutRendering(t *testing.T) {
	t.Parallel()
	const literal = "Literal [^fn1] in untouched paragraph."
	const escaped = `Literal \[^fn1] in untouched paragraph.`
	tree := parsedTree(t, ":::ask{#q4 urgency=\"low\"}\nDrop this ask?\n\n- Yes: Drop.\n- No: Keep.\n:::\n\n"+
		escaped+"\n\n[^fn1]: Defined inside ask.\n")
	ask := tree.Children[0]
	ask.Children = append(ask.Children, tree.Children[len(tree.Children)-1])
	tree.Children = tree.Children[:len(tree.Children)-1]
	if AskContentError(ask) == nil {
		t.Fatal("the primitive-only fixture unexpectedly satisfies the ask content rule")
	}
	text, offsets, layout, err := RenderWithLayout(tree)
	if err != nil {
		t.Fatal(err)
	}
	measureLayout(t, text, layout, tree)
	if !strings.Contains(text, escaped) || len(FootnoteDefinitionLabels(ask)) != 1 {
		t.Fatalf("the fixture does not define fn1 inside q4 and escape the untouched literal:\n%s", text)
	}
	for key, drop := range []bool{false, true, false, true} {
		opts := CarryOptions{Mask: CarryAnswer, ApproverAnswered: map[string]bool{"q4": drop}}
		neutral, wantTook := NeutralCarry(tree, opts)
		want, err := Render(neutral)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(want, escaped) != !drop || drop && (!strings.Contains(want, literal) || len(FootnoteDefinitionLabels(neutral)) != 0) {
			t.Fatalf("key %d: dropping q4=%t does not toggle the untouched escape and remove its definition:\n%s", key, drop, want)
		}
		var got CarryStream
		var streamErr error
		whole, blocks, parses := RenderActivityForTest(func() {
			got, streamErr = layout.CarryStream(text, offsets, opts)
		})
		if whole != 0 || blocks != 0 || parses != 0 {
			t.Fatalf("key %d: carry rendered/parsed whole=%d blocks=%d parses=%d, want zero, including the untouched reference", key, whole, blocks, parses)
		}
		if streamErr != nil || got.String() != want || got.Took != wantTook {
			t.Fatalf("key %d: stream took=%t error=%v text=%q; whole-tree oracle took=%t text=%q",
				key, got.Took, streamErr, got.String(), wantTook, want)
		}
		t.Logf("key %d: drop q4=%t; untouched escape=%t; whole renders=%d block renders=%d parses=%d",
			key, drop, strings.Contains(want, escaped), whole, blocks, parses)
	}
}

// strongMark is a strong mark storing marker, as a transaction can set it.
func strongMark(marker string) Mark {
	return Mark{Type: "strong", Attrs: MarkAttrs{Core: StrongAttrs{Marker: Some(marker)}}}
}

// emphasisMark is an emphasis mark storing marker, as a transaction can set it.
func emphasisMark(marker string) Mark {
	return Mark{Type: "emphasis", Attrs: MarkAttrs{Core: EmphasisAttrs{Marker: Some(marker)}}}
}

// mergedTailThenTab is bold x (`*`), bold-italic `!` (bold `_`, italic `*`), bold-italic d (bold
// `*`, italic `_`) and a tab under bold (`*`), the tab's bold continuing d's.
func mergedTailThenTab(d string) []*Node {
	return []*Node{
		textNode("x", []Mark{strongMark("*")}),
		textNode("!", []Mark{strongMark("_"), emphasisMark("*")}),
		textNode(d, []Mark{strongMark("*"), emphasisMark("_")}),
		textNode("\t", []Mark{strongMark("*")}),
	}
}

// holdingInline is seed, read with block ids, with the children of the textblock that holds its
// first text holding X set to nodes.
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

// tightening sets spread false on every list and list item, as the editor's Enter and Tab make
// tight lists.
func tightening(t *testing.T, doc *Node) {
	Walk(doc, func(node *Node) bool {
		if isList(node) || node.Type == "list_item" {
			setListSpread(node, Some(false))
		}
		return true
	})
}

// typedFacts is layout's typed-facts tree (Layout.TypedFactsTree), whose records the caller has
// measured (measureLayout).
func typedFacts(t testing.TB, layout *Layout) *Node {
	t.Helper()
	tree, ok := layout.TypedFactsTree()
	if !ok {
		t.Fatal("the layout's records are not measured")
	}
	return tree
}
