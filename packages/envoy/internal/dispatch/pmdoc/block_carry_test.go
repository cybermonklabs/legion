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
		"CE1 fence":            decision,
		"CE2 marker flip":      "- One\n\n" + ask + "\n- Two\n",
		"CE3 spread":           "- One.\n\n  :::ask{#q1 urgency=\"low\"}\n  Which?\n  :::\n\n- Two.\n",
		"nested callout":       "::::callout{#c1 kind=\"note\"}\nContext.\n\n" + ask + "::::\n",
		"nested quote":         "> :::ask{#q1 urgency=\"low\"}\n> Which?\n> :::\n\nAfter.\n",
		"nested decision":      "::::decision{#d1}\nContext.\n\n" + ask + "::::\n",
		"hr first after drop":  ask + "\n---\n\n- Keep.\n",
		"hr front matter scan": ask + "\n---\n\nTitle\n\n---\n",
		"all dropped":          ask,
		"one survivor":         ask + "\nKeep.\n",
		"check marks":          ":::check{#k1 subject=\"code\" program=\"worker\"}\nThe check passes.\n:::\n",
		"answered ask reading": "::::ask{#q1 urgency=\"low\" state=\"answered\"}\nWhich?\n\n" + reading + "::::\n",
		"opaque list flip":     "- One.\n\n" + ask + "\n- ***\n",
	} {
		rows = append(rows, editCostShape{name: name, tree: parsedTree(t, text)})
	}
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
				input.Ask = carryAskFacts(node)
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
		if got, want := typedInputs(layout.TypedFactsTree()), typedInputs(row.tree); !reflect.DeepEqual(got, want) {
			t.Fatalf("%s: recorded typed inputs %#v, whole-tree inputs %#v", row.name, got, want)
		}
		var asks []string
		unmarked := map[string]struct{}{}
		Walk(row.tree, func(node *Node) bool {
			if TypeWaitsOnPerson(node.Type) {
				asks = append(asks, node.ID())
			}
			if node.Type == "check" {
				unmarked[node.ID()] = struct{}{}
			}
			return true
		})
		subsets := 1 << min(len(asks), 10)
		for subset := range subsets {
			answered, approver := map[string]bool{}, map[string]bool{}
			for index, id := range asks {
				answered[id] = true
				approver[id] = len(asks) <= 10 && subset&(1<<index) != 0 || len(asks) > 10 && random.IntN(2) == 1
			}
			for mask := range CarryMask(16) {
				for _, version := range []bool{false, true} {
					opts := CarryOptions{Mask: mask, ApproverAnswered: approver, Answered: answered, Unmarked: unmarked, Version: version}
					neutral, took := NeutralCarry(row.tree, opts)
					want, renderErr := Render(neutral)
					got, streamErr := layout.CarryStream(text, offsets, opts)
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
					for _, id := range carryTypedIDs(neutral) {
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
	_, _, rawLayout, err := RenderWithLayout(rawIDs)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := typedInputs(rawLayout.TypedFactsTree()), typedInputs(rawIDs); !reflect.DeepEqual(got, want) {
		t.Fatalf("normalised typed inputs %#v, whole-tree inputs %#v", got, want)
	}
	t.Logf("%d corpus and counterexample shapes, %d exact streams, %d existing whole-path guards", len(rows), checked, guarded)
	// Deliberately unrelated piece boundaries exercise the two-cursor comparison itself.
	for index, pieces := range [][]carryPiece{{{text: "ab"}, {data: []byte("c")}}, {{data: []byte("a")}, {text: "bc"}}, {{text: ""}, {text: "abc"}, {data: []byte{}}}} {
		stream := CarryStream{pieces: pieces}
		if !stream.Equal(CarryStream{pieces: []carryPiece{{text: "abc"}}}) || stream.Equal(CarryStream{pieces: []carryPiece{{text: fmt.Sprint(index)}}}) {
			t.Fatal("piece-boundary comparison")
		}
	}
}
