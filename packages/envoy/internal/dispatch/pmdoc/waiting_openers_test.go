package pmdoc

import (
	"slices"
	"strings"
	"testing"
)

// useWaitingCopy makes the manifest the shipped one with poll, a copy of ask, waiting on a person
// in ask's place (WaitingCopySchemaForTest), for the rest of t.
func useWaitingCopy(t *testing.T) {
	t.Helper()
	schema, err := WaitingCopySchemaForTest("poll")
	if err != nil {
		t.Fatalf("make poll the waiting type: %v", err)
	}
	useTestBlockSchema(t, schema)
	if types := WaitingTypes(); !slices.Equal(types, []string{"poll"}) {
		t.Fatalf("the waiting types are %q, want poll alone", types)
	}
}

// useAskAndPollWaiting makes the manifest the shipped one with poll, a copy of ask, waiting on a
// person beside ask, ask first, for the rest of t: a reader of the waiting types that reads only the
// first or only the last of them misses one of the two.
func useAskAndPollWaiting(t *testing.T) {
	t.Helper()
	schema, err := WaitingCopySchemaForTest("poll")
	if err != nil {
		t.Fatalf("make poll a waiting type: %v", err)
	}
	at := slices.IndexFunc(schema.Types, func(typ BlockTypeSchema) bool { return typ.Name == "ask" })
	schema.Types[at].WaitsOnPerson = true
	useTestBlockSchema(t, schema)
	if types := WaitingTypes(); !slices.Equal(types, []string{"ask", "poll"}) {
		t.Fatalf("the waiting types are %q, want ask then poll", types)
	}
}

// The test the text routes make of a stored text for a block that waits on a person
// (HoldsWaitingOpener) finds one in the rendering of every tree that holds one, wherever the
// renderer writes it: at the top, in a list item, in a blockquote, and in a typed block, whose own
// fence the renderer writes one colon longer. It finds none in a plan document's, whose
// `:::plan_task{` opener holds `ask{`. Under a manifest where poll waits on a person and ask does
// not, it finds a poll block in each of those places and beside a plan task, and neither an ask
// block nor a plan document. Under one where ask and poll both wait, ask first, it finds a block of
// each type in each of those places.
func TestHoldsWaitingOpenerFindsAnOpenerWhereverTheRendererWritesOne(t *testing.T) {
	type row struct {
		name, markdown string
		holdsWaiting   bool
	}
	placements := func(typeName string) []row {
		block := ":::" + typeName + "{#a1}\nShip it?\n:::\n"
		return []row{
			{name: "a " + typeName + " block at the top", markdown: block, holdsWaiting: true},
			{name: "a " + typeName + " block in a list item", markdown: "- Context\n\n  :::" + typeName + "{#a1}\n  Ship it?\n  :::\n", holdsWaiting: true},
			{name: "a " + typeName + " block in a blockquote", markdown: "> :::" + typeName + "{#a1}\n> Ship it?\n> :::\n", holdsWaiting: true},
			{name: "a " + typeName + " block in a callout", markdown: "::::callout{#c1 kind=\"note\" title=\"T\"}\nA note.\n\n" + block + "::::\n", holdsWaiting: true},
		}
	}
	const plan = ":::plan_task{#t1}\nRead the version.\n:::\n"
	check := func(t *testing.T, rows []row) {
		t.Helper()
		for _, test := range rows {
			tree, err := Parse(test.markdown)
			if err != nil {
				t.Fatalf("parse %q: %v", test.markdown, err)
			}
			if held := HoldsAskBlock(tree); held != test.holdsWaiting {
				t.Fatalf("%s: the tree of %q holds a block that waits on a person: %t, want %t", test.name, test.markdown, held, test.holdsWaiting)
			}
			rendered, err := Render(tree)
			if err != nil {
				t.Fatalf("render %q: %v", test.markdown, err)
			}
			if found := HoldsWaitingOpener(rendered); found != test.holdsWaiting {
				t.Errorf("%s: HoldsWaitingOpener of the rendering %q = %t, want %t, as its tree holds a block that waits on a person or not", test.name, rendered, found, test.holdsWaiting)
			}
		}
	}
	t.Run("shipped", func(t *testing.T) {
		check(t, append(placements("ask"),
			row{name: "a plan document", markdown: plan},
			row{name: "a plan task beside an ask block", markdown: plan + "\n:::ask{#a1}\nShip it?\n:::\n", holdsWaiting: true},
		))
	})
	t.Run("poll waits", func(t *testing.T) {
		useWaitingCopy(t)
		check(t, append(placements("poll"),
			row{name: "an ask block alone", markdown: ":::ask{#a1}\nShip it?\n:::\n"},
			row{name: "a plan document", markdown: plan},
			row{name: "a plan task beside a poll block", markdown: plan + "\n:::poll{#a1}\nShip it?\n:::\n", holdsWaiting: true},
		))
	})
	t.Run("ask and poll wait", func(t *testing.T) {
		useAskAndPollWaiting(t)
		check(t, append(append(placements("ask"), placements("poll")...), row{name: "a plan document", markdown: plan}))
	})
}

// Some opener WaitingOpeners gives for an id, after the fence's first two colons, stands in the
// markdown of a block that waits on a person and holds that id, as it is written and as Render
// writes it, whatever the id holds: a space, a quote, LIKE's wildcards or a colon. A written
// opener may hold no other attribute, and the rendering writes each attribute's default after the
// id, so the written form with the id alone is the one that ends at the closing brace. No opener
// stands in the markdown of the same block under a longer id that begins with the id, or of a plan
// task under the id, even with no fence before it, as the copies read looks for one. Under a
// manifest where poll waits on a person and ask does not, the same holds of poll blocks, and no
// opener stands in an ask block's markdown. Under one where ask and poll both wait, ask first, the
// same holds of the blocks of each type.
func TestWaitingOpenersFindTheBlockAsItsMarkdownIsWrittenAndRendered(t *testing.T) {
	ids := []string{"q1", "a b", `a"b`, "100%_done", "q:1"}
	written := func(typeName, id, rest string) string {
		return ":::" + typeName + "{" + TypedBlockIDAttribute(id) + rest + "}\nShip it?\n:::\n"
	}
	forms := func(typeName, id string) []string {
		return []string{written(typeName, id, ""), written(typeName, id, ` urgency="med"`)}
	}
	// holds reports whether markdown and its rendering each hold an opener of id after fence.
	holds := func(t *testing.T, markdown, id, fence string) (inWritten, inRendered bool) {
		t.Helper()
		tree, err := Parse(markdown)
		if err != nil {
			t.Fatalf("parse %q: %v", markdown, err)
		}
		rendered, err := Render(tree)
		if err != nil {
			t.Fatalf("render %q: %v", markdown, err)
		}
		for _, opener := range WaitingOpeners(id) {
			inWritten = inWritten || strings.Contains(markdown, fence+opener)
			inRendered = inRendered || strings.Contains(rendered, fence+opener)
		}
		return inWritten, inRendered
	}
	check := func(t *testing.T, waiting, other string) {
		t.Helper()
		for _, id := range ids {
			for _, markdown := range forms(waiting, id) {
				if inWritten, inRendered := holds(t, markdown, id, "::"); !inWritten || !inRendered {
					t.Errorf("an opener of %q stands in the written %q: %t, and in its rendering: %t; want both", id, markdown, inWritten, inRendered)
				}
			}
			refused := append(forms(waiting, id+"-other"), ":::plan_task{"+TypedBlockIDAttribute(id)+"}\nRead it.\n:::\n")
			if other != "" {
				refused = append(refused, forms(other, id)...)
			}
			for _, markdown := range refused {
				if inWritten, inRendered := holds(t, markdown, id, ""); inWritten || inRendered {
					t.Errorf("an opener of %q stands in the written %q: %t, and in its rendering: %t; want neither", id, markdown, inWritten, inRendered)
				}
			}
		}
	}
	t.Run("shipped", func(t *testing.T) { check(t, "ask", "") })
	t.Run("poll waits", func(t *testing.T) {
		useWaitingCopy(t)
		check(t, "poll", "ask")
	})
	t.Run("ask and poll wait", func(t *testing.T) {
		useAskAndPollWaiting(t)
		check(t, "ask", "")
		check(t, "poll", "")
	})
}
